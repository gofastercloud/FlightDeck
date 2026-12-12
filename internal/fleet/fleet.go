package fleet

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/dash"
	"github.com/gofastercloud/bordersquirrel/internal/gh"
	"github.com/gofastercloud/bordersquirrel/internal/roles"
)

// FleetRunner abstracts Rex CLI calls for cross-host fleet discovery and send.
type FleetRunner interface {
	ListHosts() ([]string, error)
	ListSessions(host string) ([]bsq.RexSessionInfo, error)
	SessionView(host, session string) (bsq.RexViewResponse, error)
	BlockMethod(host, session, blockID, method string) ([]byte, error)
	CapturePane(host, session, blockLabel string) (string, error)
	FetchRemoteMeta(host string) (map[string]bsq.SessionMeta, error)
	SendToBlock(host, session, blockLabel, message string) error
}

// RemoteHostDiscovery holds session metadata and per-session unread Fleet Board counts.
type RemoteHostDiscovery struct {
	Meta   map[string]bsq.SessionMeta `json:"meta,omitempty"`
	Unread map[string]int             `json:"unread,omitempty"`
}

// RemoteDiscoveryProber probes remote session metadata and unread Fleet Board counts in one RPC.
type RemoteDiscoveryProber interface {
	ProbeRemoteHost(host string, sessions []bsq.RexSessionInfo) (RemoteHostDiscovery, error)
}

// RemoteBoardIngester replicates a FleetBoardMessage to a remote host.
type RemoteBoardIngester interface {
	IngestRemoteBoardMessage(host, session string, msg bsq.FleetBoardMessage) (bsq.FleetBoardAck, error)
}

// RexFleetRunner is the default FleetRunner backed by local/SSH rex CLI invocations.
type RexFleetRunner struct {
	remoteClient *RexRemoteClient
}

type rexFleetRunner = RexFleetRunner

func (r *rexFleetRunner) remote() *RexRemoteClient {
	if r != nil && r.remoteClient != nil {
		return r.remoteClient
	}
	return NewRexRemoteClient(RexRemoteOptions{})
}

func (r *rexFleetRunner) baseArgs(host string) []string {
	var args []string
	if host != "" && host != "local" {
		args = append(args, "--server", host)
	}
	timeout := bsq.ResolveDurationConfig(nil, "", bsq.EnvRexTimeout, bsq.DefaultRexTimeout, false, nil)
	return append(args, "--timeout", timeout.String(), "--autostart=false")
}

func (r *rexFleetRunner) runRex(host string, stdin []byte, extra ...string) ([]byte, error) {
	cmd := exec.Command("rex", append(r.baseArgs(host), extra...)...)
	if len(stdin) > 0 {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil, bsq.FormatRexCmdErr(err, out)
	}
	return out, nil
}

func (r *rexFleetRunner) ListHosts() ([]string, error) {
	out, err := r.runRex("", nil, "hosts", "list", "--json")
	if err != nil {
		return nil, err
	}
	return parseRexHostsList(out)
}

func parseRexHostsList(data []byte) ([]string, error) {
	var resp struct {
		Hosts []struct {
			Host struct {
				Label     string   `json:"label"`
				Endpoints []string `json:"endpoints"`
			} `json:"host"`
			Held bool `json:"held"`
		} `json:"hosts"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return nil, fmt.Errorf("parse rex hosts list: %w", err)
	}
	seen := make(map[string]struct{}, len(resp.Hosts))
	var labels []string
	for _, entry := range resp.Hosts {
		if entry.Held {
			continue
		}
		label := strings.TrimSpace(entry.Host.Label)
		hasEndpoint := false
		for _, ep := range entry.Host.Endpoints {
			if strings.TrimSpace(ep) != "" {
				hasEndpoint = true
				break
			}
		}
		if label == "" || !hasEndpoint {
			continue
		}
		if _, ok := seen[label]; !ok {
			seen[label] = struct{}{}
			labels = append(labels, label)
		}
	}
	sort.Strings(labels)
	return labels, nil
}

func (r *rexFleetRunner) ListSessions(host string) ([]bsq.RexSessionInfo, error) {
	out, err := r.runRex(host, nil, "ls", "--json")
	if err != nil {
		return nil, err
	}
	var resp struct {
		Sessions []bsq.RexSessionInfo `json:"sessions"`
	}
	if err := json.Unmarshal(out, &resp); err != nil {
		return nil, fmt.Errorf("parse rex ls: %w", err)
	}
	return resp.Sessions, nil
}

func (r *rexFleetRunner) SessionView(host, session string) (bsq.RexViewResponse, error) {
	out, err := r.runRex(host, nil, "-s", session, "api", "call", "session.view", "{}")
	if err != nil {
		return bsq.RexViewResponse{}, err
	}
	var view bsq.RexViewResponse
	if err := json.Unmarshal(out, &view); err != nil {
		return bsq.RexViewResponse{}, fmt.Errorf("parse session.view: %w", err)
	}
	return view, nil
}

func (r *rexFleetRunner) BlockMethod(host, session, blockID, method string) ([]byte, error) {
	payload, err := json.Marshal(map[string]any{"block_id": blockID, "method": method, "args": map[string]any{}})
	if err != nil {
		return nil, err
	}
	return r.runRex(host, payload, "-s", session, "api", "call", "block.method", "-")
}

func (r *rexFleetRunner) CapturePane(host, session, blockLabel string) (string, error) {
	out, err := r.runRex(host, nil, "capture", "-s", session, "-b", blockLabel, "--trim")
	return string(out), err
}

func (r *rexFleetRunner) FetchRemoteMeta(host string) (map[string]bsq.SessionMeta, error) {
	disc, err := r.ProbeRemoteHost(host, nil)
	return disc.Meta, err
}

const remoteHostProbeScript = `for app in flightdeck bsq; do
state_root="${XDG_STATE_HOME:-$HOME/.local/state}/$app"
if [ -d "$state_root/sessions" ]; then
  for f in "$state_root/sessions"/*.json; do
    [ -f "$f" ] || continue
    printf '===FD_META:%s===\n' "$(basename "$f")"
    cat "$f"; printf '\n'
  done
fi
if [ -d "$state_root/boards" ]; then
  for f in "$state_root/boards"/*.jsonl; do
    [ -f "$f" ] || continue
    printf '===FD_BOARD:%s===\n' "$(basename "$f")"
    cat "$f"; printf '\n'
  done
  for d in "$state_root/boards"/*.cursors; do
    [ -d "$d" ] || continue
    bname="$(basename "$d")"
    for cf in "$d"/*.seq; do
      [ -f "$cf" ] || continue
      printf '===FD_CURSOR:%s:%s===\n' "$bname" "$(basename "$cf")"
      cat "$cf"; printf '\n'
    done
  done
fi
done`

func (r *rexFleetRunner) ProbeRemoteHost(host string, sessions []bsq.RexSessionInfo) (RemoteHostDiscovery, error) {
	session := ""
	for _, s := range sessions {
		if label := strings.TrimSpace(s.Label); label != "" {
			session = label
			break
		}
	}
	res, err := r.remote().Run(context.Background(), host, RemoteRunRequest{Session: session, Command: remoteHostProbeScript})
	if err != nil {
		return RemoteHostDiscovery{}, err
	}
	return parseRemoteHostDiscovery(res.Stdout), nil
}

func parseRemoteHostDiscovery(data []byte) RemoteHostDiscovery {
	disc := RemoteHostDiscovery{Meta: make(map[string]bsq.SessionMeta), Unread: make(map[string]int)}
	boards := make(map[string][]bsq.FleetBoardMessage)
	cursors := make(map[string]map[string]int64)
	const (
		secNone = iota
		secMeta
		secBoard
		secCursor
	)
	kind, key, sub := secNone, "", ""
	var buf bytes.Buffer

	flush := func() {
		content := strings.TrimSpace(buf.String())
		buf.Reset()
		if content == "" {
			return
		}
		switch kind {
		case secMeta:
			var meta bsq.SessionMeta
			if json.Unmarshal([]byte(content), &meta) != nil {
				return
			}
			k := strings.TrimSpace(meta.Session)
			if k == "" {
				k = strings.TrimSuffix(key, ".json")
				meta.Session = k
			}
			if k != "" {
				disc.Meta[k] = meta
			}
		case secBoard:
			projKey := strings.TrimSuffix(key, ".jsonl")
			sc := bsq.NewBoardScanner(strings.NewReader(content))
			for sc.Scan() {
				if line := strings.TrimSpace(sc.Text()); line != "" {
					var m bsq.FleetBoardMessage
					if json.Unmarshal([]byte(line), &m) == nil {
						boards[projKey] = append(boards[projKey], m)
					}
				}
			}
		case secCursor:
			projKey, sessKey := strings.TrimSuffix(key, ".cursors"), strings.TrimSuffix(sub, ".seq")
			if seq, err := strconv.ParseInt(content, 10, 64); err == nil && seq > 0 {
				if cursors[projKey] == nil {
					cursors[projKey] = make(map[string]int64)
				}
				cursors[projKey][sessKey] = seq
			}
		}
	}

	sc := bsq.NewBoardScanner(bytes.NewReader(data))
	for sc.Scan() {
		line := sc.Text()
		if strings.HasSuffix(line, "===") {
			switch {
			case strings.HasPrefix(line, "===FD_META:"):
				flush()
				kind, key, sub = secMeta, strings.TrimSuffix(strings.TrimPrefix(line, "===FD_META:"), "==="), ""
				continue
			case strings.HasPrefix(line, "===FD_BOARD:"):
				flush()
				kind, key, sub = secBoard, strings.TrimSuffix(strings.TrimPrefix(line, "===FD_BOARD:"), "==="), ""
				continue
			case strings.HasPrefix(line, "===FD_CURSOR:"):
				flush()
				kind = secCursor
				key, sub, _ = strings.Cut(strings.TrimSuffix(strings.TrimPrefix(line, "===FD_CURSOR:"), "==="), ":")
				continue
			}
		}
		if kind != secNone {
			buf.WriteString(line)
			buf.WriteByte('\n')
		}
	}
	flush()

	for sessName, meta := range disc.Meta {
		if strings.TrimSpace(meta.Project) == "" {
			continue
		}
		projKey, sessKey := bsq.SanitiseSessionName(meta.Project), bsq.SanitiseSessionName(sessName)
		cursor := cursors[projKey][sessKey]
		unread := 0
		for _, m := range boards[projKey] {
			if m.Seq > cursor && (m.To == sessName || m.To == "@all") {
				unread++
			}
		}
		disc.Unread[sessName] = unread
	}
	return disc
}

func (r *rexFleetRunner) IngestRemoteBoardMessage(host, session string, msg bsq.FleetBoardMessage) (bsq.FleetBoardAck, error) {
	payload, err := json.Marshal(msg)
	if err != nil {
		return bsq.FleetBoardAck{}, fmt.Errorf("marshal fleet board message: %w", err)
	}
	res, err := r.remote().Run(context.Background(), host, RemoteRunRequest{
		Session: session,
		Command: `PATH="$HOME/.local/bin:$PATH" bsq fleet board --ingest-json -`,
		Stdin:   payload,
	})
	if err != nil {
		return bsq.FleetBoardAck{}, err
	}
	var ack bsq.FleetBoardAck
	if err := json.Unmarshal(bytes.TrimSpace(res.Stdout), &ack); err != nil {
		return bsq.FleetBoardAck{}, fmt.Errorf("parse remote fleet board ack: %w", err)
	}
	if ack.AckedSeq <= 0 {
		return bsq.FleetBoardAck{}, fmt.Errorf("invalid remote fleet board ack: seq=%d", ack.AckedSeq)
	}
	if msg.MsgID != "" && ack.MsgID != "" && ack.MsgID != msg.MsgID {
		return bsq.FleetBoardAck{}, fmt.Errorf("mismatched fleet board ack msg_id: got %q, want %q", ack.MsgID, msg.MsgID)
	}
	return ack, nil
}

func (r *rexFleetRunner) SendToBlock(host, session, blockLabel, message string) error {
	remote := r.remote()
	timeout := remote.cfg.Timeout
	if timeout <= 0 {
		timeout = bsq.ResolveDurationConfig(nil, "", bsq.EnvRexTimeout, bsq.DefaultRexTimeout, false, nil)
	}
	if _, err := remote.runRexWithReconnect(context.Background(), timeout, append(r.baseArgs(host), "send", "-s", session, "-b", blockLabel, "--", message)); err != nil {
		return err
	}
	_, err := remote.runRexWithReconnect(context.Background(), timeout, append(r.baseArgs(host), "send-key", "-s", session, "-b", blockLabel, "enter"))
	return err
}

// FleetSession describes one BorderSquirrel session discovered on a local or remote Rex host.
type FleetSession struct {
	Host                string     `json:"host"`
	Session             string     `json:"session"`
	ParentSession       string     `json:"parent_session,omitempty"`
	WindowID            string     `json:"window_id,omitempty"`
	WindowName          string     `json:"window_name,omitempty"`
	OrchestratorBlockID string     `json:"orchestrator_block_id,omitempty"`
	SessionID           string     `json:"session_id,omitempty"`
	Project             string     `json:"project,omitempty"`
	Role                string     `json:"role"`
	Acorn               string     `json:"acorn,omitempty"`
	Backend             string     `json:"backend,omitempty"`
	Workspace           string     `json:"workspace,omitempty"`
	Repos               []string   `json:"repos,omitempty"`
	MaxParallelBuilders int        `json:"max_parallel_builders,omitempty"`
	State               string     `json:"state"`
	Stalled             bool       `json:"stalled,omitempty"`
	StalledWorkers      []string   `json:"stalled_workers,omitempty"`
	ActiveWorkers       int        `json:"active_workers"`
	WaitingWorkers      int        `json:"waiting_workers"`
	TotalWorkers        int        `json:"total_workers"`
	OpenPRs             int        `json:"open_prs"`
	TestsStatus         string     `json:"tests_status,omitempty"`
	TestsDetail         string     `json:"tests_detail,omitempty"`
	TestsLastRun        *time.Time `json:"tests_last_run,omitempty"`
	Escalation          string     `json:"escalation,omitempty"`
	LatestStatus        string     `json:"latest_status,omitempty"`
	UnreadMessages      int        `json:"unread_messages,omitempty"`
	WorktreeCount       int        `json:"worktree_count,omitempty"`
	LocalBranchCount    int        `json:"local_branch_count,omitempty"`
}

// RexSession returns the Rex session label hosting this fleet member.
func (s FleetSession) RexSession() string {
	if p := strings.TrimSpace(s.ParentSession); p != "" {
		return p
	}
	return s.Session
}

// UnreachableHost records a Rex host that failed to respond during discovery.
type UnreachableHost struct {
	Host  string `json:"host"`
	Error string `json:"error"`
}

// FleetReport aggregates discovered BorderSquirrel sessions across local and remote hosts.
type FleetReport struct {
	Project              string            `json:"project,omitempty"`
	GeneratedAt          time.Time         `json:"generated_at"`
	Sessions             []FleetSession    `json:"sessions"`
	UnreachableHosts     []UnreachableHost `json:"unreachable_hosts,omitempty"`
	Warnings             []string          `json:"warnings,omitempty"`
	LocalPermissionError string            `json:"local_permission_error,omitempty"`
	localErr             error
}

// LocalError returns an error when local fleet discovery was blocked by permissions.
func (r FleetReport) LocalError() error {
	if r.localErr != nil {
		return r.localErr
	}
	if strings.TrimSpace(r.LocalPermissionError) != "" {
		return errors.New(r.LocalPermissionError)
	}
	return nil
}

func (r *FleetReport) recordLocalError(err error) {
	if err == nil {
		return
	}
	if r.localErr == nil {
		r.localErr = err
	}
	if r.LocalPermissionError == "" {
		r.LocalPermissionError = err.Error()
	}
}

// FleetOptions configures DiscoverFleet.
type FleetOptions struct {
	Project   string
	LocalOnly bool
	Runner    FleetRunner
	StateDir  string
	BrainDir  string
	ClaudeDir string
}

// DiscoverFleet scans the local Rex server and remote Rex hosts for BorderSquirrel sessions.
func DiscoverFleet(opts FleetOptions) FleetReport {
	runner := opts.Runner
	if runner == nil {
		runner = &rexFleetRunner{}
	}
	stateDir := opts.StateDir
	if stateDir == "" {
		stateDir = bsq.SessionMetaDir()
	}
	brainDir := opts.BrainDir
	if brainDir == "" {
		brainDir = dash.DefaultBrainDir()
	}
	claudeDir := opts.ClaudeDir
	if claudeDir == "" {
		claudeDir = dash.DefaultClaudeDir()
	}
	report := FleetReport{Project: strings.TrimSpace(opts.Project), GeneratedAt: time.Now().UTC()}

	hosts := []string{"local"}
	if !opts.LocalOnly {
		if remoteHosts, err := runner.ListHosts(); err != nil {
			if bsq.IsPermissionError(err) {
				report.recordLocalError(err)
			} else {
				report.UnreachableHosts = append(report.UnreachableHosts, UnreachableHost{Host: "hosts", Error: err.Error()})
			}
		} else {
			for _, h := range remoteHosts {
				if h != "" && h != "local" {
					hosts = append(hosts, h)
				}
			}
		}
	}

	type hostResult struct {
		sessions    []FleetSession
		warnings    []string
		unreachable *UnreachableHost
		localErr    error
	}
	results := make([]hostResult, len(hosts))
	sem := make(chan struct{}, int(bsq.ResolveInt64Config(0, "", bsq.EnvFleetDiscoverConcurrency, bsq.DefaultFleetDiscoverConcurrency, nil)))
	var wg sync.WaitGroup
	for idx, host := range hosts {
		wg.Add(1)
		go func(i int, h string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			sessions, warnings, err := discoverHostSessions(h, runner, stateDir, brainDir, claudeDir)
			if err != nil {
				if h == "local" && bsq.IsPermissionError(err) {
					results[i] = hostResult{localErr: err}
				} else {
					results[i] = hostResult{unreachable: &UnreachableHost{Host: h, Error: err.Error()}}
				}
				return
			}
			results[i] = hostResult{sessions: sessions, warnings: warnings}
		}(idx, host)
	}
	wg.Wait()

	for _, res := range results {
		report.recordLocalError(res.localErr)
		if res.unreachable != nil {
			report.UnreachableHosts = append(report.UnreachableHosts, *res.unreachable)
		}
		report.Warnings = append(report.Warnings, res.warnings...)
		for _, s := range res.sessions {
			if report.Project == "" || s.Project == report.Project {
				report.Sessions = append(report.Sessions, s)
			}
		}
	}
	sort.Strings(report.Warnings)
	sort.Slice(report.Sessions, func(i, j int) bool {
		hi, hj := report.Sessions[i].Host, report.Sessions[j].Host
		if hi != hj {
			if hi == "local" {
				return true
			}
			if hj == "local" {
				return false
			}
			return hi < hj
		}
		return report.Sessions[i].Session < report.Sessions[j].Session
	})
	sort.Slice(report.UnreachableHosts, func(i, j int) bool {
		return report.UnreachableHosts[i].Host < report.UnreachableHosts[j].Host
	})
	return report
}

// IsBSQSessionLabel reports whether label is a BorderSquirrel-managed session label.
func IsBSQSessionLabel(label string) bool {
	return isBSQSessionLabel(label)
}

func isBSQSessionLabel(label string) bool {
	return bsq.IsManagedSessionName(label) || label == "builder"
}

func extractViewBlocks(view bsq.RexViewResponse, winIdx int) map[string]string {
	blocks := map[string]string{}
	addWin := func(wIdx int) {
		for _, layer := range view.Windows[wIdx].Layers {
			for _, blk := range layer.Blocks {
				if blk.Label != "" && blk.BlockID != "" {
					blocks[blk.Label] = blk.BlockID
				}
			}
		}
	}
	if winIdx >= 0 && winIdx < len(view.Windows) {
		addWin(winIdx)
	} else {
		for i := range view.Windows {
			addWin(i)
		}
	}
	return blocks
}

func discoverHostSessions(host string, runner FleetRunner, stateDir, brainDir, claudeDir string) ([]FleetSession, []string, error) {
	rawSessions, err := runner.ListSessions(host)
	if err != nil {
		return nil, nil, err
	}
	var fdSessions []bsq.RexSessionInfo
	for _, s := range rawSessions {
		if isBSQSessionLabel(s.Label) {
			fdSessions = append(fdSessions, s)
		}
	}
	if len(fdSessions) == 0 {
		return nil, nil, nil
	}

	var metaMap map[string]bsq.SessionMeta
	var remoteUnread map[string]int
	var warnings []string
	if host == "local" {
		if metaMap, err = bsq.ReadSessionMetaDirErr(stateDir); err != nil {
			return nil, nil, err
		}
	} else if prober, ok := runner.(RemoteDiscoveryProber); ok {
		if disc, err := prober.ProbeRemoteHost(host, fdSessions); err != nil {
			warnings = append(warnings, fmt.Sprintf("host %s: remote metadata probe failed: %v", host, err))
			metaMap = map[string]bsq.SessionMeta{}
		} else {
			metaMap, remoteUnread = disc.Meta, disc.Unread
		}
	} else if m, err := runner.FetchRemoteMeta(host); err == nil {
		metaMap = m
	} else {
		warnings = append(warnings, fmt.Sprintf("host %s: remote metadata probe failed: %v", host, err))
		metaMap = map[string]bsq.SessionMeta{}
	}

	out := make([]FleetSession, 0, len(fdSessions))
	for _, rs := range fdSessions {
		view, viewErr := runner.SessionView(host, rs.Label)
		if host == "local" && viewErr != nil && bsq.IsPermissionError(viewErr) {
			return nil, nil, viewErr
		}
		if viewErr == nil && len(view.Windows) > 1 {
			for winIdx := range view.Windows {
				fs, err := discoverWindowSession(host, rs, view, winIdx, metaMap, remoteUnread, runner, brainDir, claudeDir)
				if err != nil {
					return nil, nil, err
				}
				persistDiscoveredSessionMeta(host, stateDir, metaMap, fs)
				out = append(out, fs)
			}
			continue
		}
		blocks := map[string]string{}
		var winID, winLabel string
		if viewErr == nil {
			if len(view.Windows) == 1 {
				winID, winLabel = view.Windows[0].WindowID, view.Windows[0].Label
			}
			blocks = extractViewBlocks(view, -1)
		}
		fs, err := buildDiscoveredFleetSession(host, rs, rs.Label, "", winID, winLabel, blocks, metaMap, remoteUnread, runner, brainDir, claudeDir, "prs")
		if err != nil {
			return nil, nil, err
		}
		persistDiscoveredSessionMeta(host, stateDir, metaMap, fs)
		out = append(out, fs)
	}
	return out, warnings, nil
}

func discoverWindowSession(host string, rs bsq.RexSessionInfo, view bsq.RexViewResponse, winIdx int, metaMap map[string]bsq.SessionMeta, remoteUnread map[string]int, runner FleetRunner, brainDir, claudeDir string) (FleetSession, error) {
	win := view.Windows[winIdx]
	blocks := extractViewBlocks(view, winIdx)
	hasPMBlocks := blocks["fleet"] != "" || blocks["issues"] != ""
	memberSession := resolveWindowMemberSession(rs.Label, win.WindowID, win.Label, hasPMBlocks, metaMap)
	parentSession := ""
	if memberSession != rs.Label {
		parentSession = rs.Label
	}
	fs, err := buildDiscoveredFleetSession(host, rs, memberSession, parentSession, win.WindowID, win.Label, blocks, metaMap, remoteUnread, runner, brainDir, claudeDir, blocks["prs"])
	if err != nil {
		return FleetSession{}, err
	}
	if parentSession != "" && fs.Project == "" {
		if proj, ok := bsq.TrimPMSessionPrefix(rs.Label); ok {
			fs.Project = proj
		}
	}
	if parentSession == "" && (fs.Role == "" || fs.Role == "orchestrator") && (hasPMBlocks || bsq.IsPMSessionName(rs.Label)) {
		fs.Role = "pm"
	}
	return fs, nil
}

func persistDiscoveredSessionMeta(host, stateDir string, metaMap map[string]bsq.SessionMeta, fs FleetSession) {
	if host != "local" || stateDir == "" {
		return
	}
	meta, ok := metaMap[fs.Session]
	if !ok {
		return
	}
	changed := false
	if fs.OrchestratorBlockID != "" && meta.OrchestratorBlockID != fs.OrchestratorBlockID {
		meta.OrchestratorBlockID = fs.OrchestratorBlockID
		changed = true
	}
	if fs.WindowID != "" && meta.WindowID == "" {
		meta.WindowID = fs.WindowID
		changed = true
	}
	if fs.WindowName != "" && meta.WindowName == "" {
		meta.WindowName = fs.WindowName
		changed = true
	}
	if changed {
		meta.UpdatedAt = time.Now().UTC()
		metaMap[fs.Session] = meta
		_ = bsq.WriteSessionMetaToDir(stateDir, meta)
	}
}

func resolveWindowMemberSession(rexSession, winID, winLabel string, hasPMBlocks bool, metaMap map[string]bsq.SessionMeta) string {
	for _, m := range metaMap {
		if m.ParentSession == rexSession && ((winID != "" && m.WindowID == winID) || (winLabel != "" && m.WindowName == winLabel)) {
			return m.Session
		}
	}
	if winLabel == rexSession || hasPMBlocks || winLabel == "" {
		return rexSession
	}
	if !bsq.IsManagedSessionName(winLabel) {
		return bsq.DefaultSessionPrefix + winLabel
	}
	return winLabel
}

func buildDiscoveredFleetSession(host string, rs bsq.RexSessionInfo, memberSession, parentSession, winID, winLabel string, blocks map[string]string, metaMap map[string]bsq.SessionMeta, remoteUnread map[string]int, runner FleetRunner, brainDir, claudeDir, prsTarget string) (FleetSession, error) {
	fs := FleetSession{
		Host: host, Session: memberSession, ParentSession: parentSession,
		WindowID: winID, WindowName: winLabel, OrchestratorBlockID: blocks["orchestrator"],
		SessionID: rs.SessionID, Role: "orchestrator", State: "idle", OpenPRs: -1,
	}
	var backend string
	if meta, ok := metaMap[memberSession]; ok {
		if fs.OrchestratorBlockID == "" {
			fs.OrchestratorBlockID = strings.TrimSpace(meta.OrchestratorBlockID)
		}
		fs.Project = meta.Project
		if strings.TrimSpace(meta.Role) != "" {
			fs.Role = meta.Role
		}
		fs.Acorn = strings.TrimSpace(meta.Acorn)
		fs.Workspace = meta.Workspace
		fs.Repos = append([]string(nil), meta.Repos...)
		fs.Backend = meta.Backend
		fs.MaxParallelBuilders = meta.MaxParallelBuilders
		backend = meta.Backend
	}
	for _, blkName := range []string{"agents", "fleet"} {
		if blkID := blocks[blkName]; blkID != "" {
			if raw, err := runner.BlockMethod(host, rs.Label, blkID, "program_resume_records"); err == nil {
				applyResumeRecords(&fs, &backend, raw)
			}
		}
	}
	if fs.Backend == "" && backend != "" {
		fs.Backend = backend
	}

	if host == "local" {
		enrichLocalSession(&fs, backend, brainDir, claudeDir)
		if fs.Project != "" {
			if unread, err := bsq.ReadUnreadFleetMessages(fs.Project, fs.Session, false); err != nil {
				if bsq.IsPermissionError(err) {
					return FleetSession{}, err
				}
			} else {
				fs.UnreadMessages = len(unread)
			}
		}
	} else {
		if n, ok := remoteUnread[fs.Session]; ok {
			fs.UnreadMessages = n
		}
		for _, blkName := range []string{"agents", "fleet"} {
			if id := blocks[blkName]; id != "" {
				if raw, err := runner.BlockMethod(host, rs.Label, id, "program_status"); err == nil {
					applyAgentsProgramStatus(&fs, raw)
				}
				break
			}
		}
		if (fs.State == "" || fs.State == "idle") && blocks["orchestrator"] != "" {
			if raw, err := runner.BlockMethod(host, rs.Label, blocks["orchestrator"], "program_status"); err == nil {
				applyOrchProgramStatus(&fs, raw)
			}
		}
	}

	if testsID := blocks["tests"]; testsID != "" {
		if raw, err := runner.BlockMethod(host, rs.Label, testsID, "program_status"); err == nil {
			if status, detail, lastRun := parseTestsProgramStatusInfo(raw); status != "" {
				fs.TestsStatus, fs.TestsDetail, fs.TestsLastRun = status, detail, lastRun
			}
		}
	}
	if blocks["prs"] != "" && prsTarget != "" {
		if capOut, err := runner.CapturePane(host, rs.Label, prsTarget); err == nil {
			if n := parseOpenPRCount(capOut); n >= 0 {
				fs.OpenPRs = n
			}
		}
	}
	if fs.State == "" {
		fs.State = "idle"
	}
	return fs, nil
}

func enrichLocalSession(fs *FleetSession, backend, brainDir, claudeDir string) {
	if strings.TrimSpace(fs.Acorn) == "" && strings.TrimSpace(fs.Workspace) != "" {
		fs.Acorn = bsq.ResolveAcorn("", fs.Workspace, func(string) string { return "" })
	}
	now := time.Now()
	since := now.Add(-60 * time.Minute)
	var snap dash.Snapshot
	if strings.EqualFold(backend, string(bsq.BackendClaude)) {
		if !strings.EqualFold(fs.Role, "pm") {
			snap = dash.ScanClaude(dash.ClaudeScanOptions{ClaudeDir: claudeDir, Workdir: fs.Workspace, Acorn: fs.Acorn, Since: since, Now: now})
		}
	} else {
		snap = dash.ScanBrain(dash.ScanOptions{
			BrainDir: brainDir, Session: fs.Session, Workdir: fs.Workspace, Role: fs.Role,
			Acorn: fs.Acorn, StrictSession: strings.EqualFold(fs.Role, "pm"), Since: since, Now: now,
		})
	}
	fs.ActiveWorkers, fs.WaitingWorkers, fs.TotalWorkers = snap.ActiveWorkers, snap.WaitingWorkers, snap.TotalWorkers
	fs.LatestStatus = strings.TrimSpace(snap.LatestStatus)
	fs.State = deriveFleetSessionState(snap)
	if strings.TrimSpace(fs.Workspace) != "" {
		if wtCount, brCount, err := bsq.CountWorktreesAndBranches(fs.Workspace); err == nil {
			fs.WorktreeCount, fs.LocalBranchCount = wtCount, brCount
		}
	}
	if snap.ActiveEscalation != nil {
		reason, agent := strings.TrimSpace(snap.ActiveEscalation.Reason), strings.TrimSpace(snap.ActiveEscalation.Agent)
		switch {
		case agent != "" && reason != "":
			fs.Escalation = agent + ": " + reason
		case reason != "":
			fs.Escalation = reason
		default:
			fs.Escalation = agent
		}
	}
}

func deriveFleetSessionState(snap dash.Snapshot) string {
	if snap.ActiveEscalation != nil {
		return "approval_needed"
	}
	var hasError, hasWorking, hasBgCmd bool
	hasWaiting := snap.WaitingWorkers > 0
	for _, a := range snap.Agents {
		switch a.State {
		case dash.StateError:
			hasError = true
		case dash.StateWorking:
			hasWorking = true
		case dash.StateBgCmd:
			hasBgCmd = true
		case dash.StateWaiting:
			hasWaiting = true
		}
	}
	switch {
	case hasError:
		return "error"
	case hasWorking:
		return "working"
	case hasBgCmd:
		return "bg-cmd"
	case hasWaiting:
		return "waiting"
	default:
		return "idle"
	}
}

type programResumeRecord struct {
	Cwd     string            `json:"cwd"`
	Chosen  bool              `json:"chosen"`
	Command []string          `json:"command"`
	Env     map[string]string `json:"env,omitempty"`
}

func isFleetDashCommand(cmd []string) bool {
	if len(cmd) < 3 || !strings.Contains(filepath.Base(strings.TrimSpace(cmd[0])), "flightdeck") {
		return false
	}
	for i := 1; i+1 < len(cmd); i++ {
		if cmd[i] == "fleet" && cmd[i+1] == "dash" {
			return true
		}
	}
	return false
}

func applyResumeRecords(fs *FleetSession, backend *string, raw []byte) {
	var resp struct {
		Records []programResumeRecord `json:"records"`
	}
	if json.Unmarshal(raw, &resp) != nil || len(resp.Records) == 0 {
		return
	}
	rec := resp.Records[0]
	for _, r := range resp.Records {
		if r.Chosen {
			rec = r
			break
		}
	}
	if fs.Workspace == "" && strings.TrimSpace(rec.Cwd) != "" {
		fs.Workspace = strings.TrimSpace(rec.Cwd)
	}
	setRole := func(v string) {
		if v != "" && (fs.Role == "" || fs.Role == "orchestrator") {
			fs.Role = v
		}
	}
	setIfEmpty := func(dst *string, v string) {
		if *dst == "" && v != "" {
			*dst = v
		}
	}
	setRole(strings.TrimSpace(rec.Env["BSQ_ROLE"]))
	setIfEmpty(&fs.Project, strings.TrimSpace(rec.Env["BSQ_PROJECT"]))
	setIfEmpty(backend, strings.TrimSpace(rec.Env["BSQ_BACKEND"]))
	setIfEmpty(&fs.Acorn, strings.TrimSpace(rec.Env["BSQ_ACORN"]))
	if isFleetDashCommand(rec.Command) {
		setRole("pm")
	}
	for i := 0; i < len(rec.Command); i++ {
		arg := rec.Command[i]
		name, val, hasEq := strings.Cut(arg, "=")
		if !hasEq {
			if i+1 >= len(rec.Command) {
				continue
			}
			val = rec.Command[i+1]
		}
		val = strings.TrimSpace(val)
		switch name {
		case "--project":
			setIfEmpty(&fs.Project, val)
		case "--backend":
			setIfEmpty(backend, val)
		case "--role":
			setRole(val)
		case "--acorn":
			setIfEmpty(&fs.Acorn, val)
		default:
			continue
		}
		if !hasEq {
			i++
		}
	}
}

type programStatusRecord struct {
	ID        string `json:"id"`
	State     string `json:"state"`
	Kind      string `json:"kind"`
	App       string `json:"app"`
	Title     string `json:"title"`
	Msg       string `json:"msg"`
	UpdatedAt string `json:"updated_at,omitempty"`
	Timestamp string `json:"timestamp,omitempty"`
}

var (
	activeCountRe  = regexp.MustCompile(`(\d+)\s+active`)
	waitingCountRe = regexp.MustCompile(`(\d+)\s+waiting`)
	openPRsRe      = regexp.MustCompile(`(?i)(?:OPEN PULL REQUESTS\s*\((\d+)\)|PRs\s*\((\d+)\s+open\))`)
	testsStateMap  = map[string]string{"done": "PASS", "error": "FAIL", "blocked": "TIMEOUT", "working": "RUNNING", "idle": "NONE"}
)

func decodeStatusRecords(raw []byte) []programStatusRecord {
	var resp struct {
		Records []programStatusRecord `json:"records"`
	}
	if json.Unmarshal(raw, &resp) != nil {
		return nil
	}
	return resp.Records
}

func applyAgentsProgramStatus(fs *FleetSession, raw []byte) {
	records := decodeStatusRecords(raw)
	if len(records) == 0 {
		return
	}
	var rootState string
	var workerActive, workerWaiting, workerTotal int
	var gotCountsFromRoot bool
	for _, rec := range records {
		if rec.ID == "approval" || rec.State == "blocked" {
			fs.State = "approval_needed"
			if msg := strings.TrimSpace(rec.Msg); msg != "" {
				fs.Escalation = msg
			}
			continue
		}
		if rec.ID == "" && (rec.App == "flightdeck" || rec.App == "bsq") {
			rootState = rec.State
			if rec.State == "stalled" {
				fs.Stalled = true
			}
			if m := activeCountRe.FindStringSubmatch(rec.Msg); len(m) == 2 {
				if n, err := strconv.Atoi(m[1]); err == nil {
					fs.ActiveWorkers, gotCountsFromRoot = n, true
				}
			}
			if m := waitingCountRe.FindStringSubmatch(rec.Msg); len(m) == 2 {
				if n, err := strconv.Atoi(m[1]); err == nil {
					fs.WaitingWorkers, gotCountsFromRoot = n, true
				}
			}
			if gotCountsFromRoot {
				fs.TotalWorkers = fs.ActiveWorkers + fs.WaitingWorkers
			}
			continue
		}
		if strings.HasPrefix(rec.ID, "cto/") {
			workerTotal++
			switch rec.State {
			case "working":
				workerActive++
			case "idle", "waiting":
				workerWaiting++
			case "stalled":
				fs.Stalled = true
				if w := strings.TrimPrefix(rec.ID, "cto/"); w != "" {
					fs.StalledWorkers = append(fs.StalledWorkers, w)
				}
			}
		}
	}
	if !gotCountsFromRoot && workerTotal > 0 {
		fs.ActiveWorkers, fs.WaitingWorkers, fs.TotalWorkers = workerActive, workerWaiting, workerTotal
	}
	if fs.State != "approval_needed" {
		switch rootState {
		case "error", "stalled", "working", "bg-cmd", "waiting", "idle":
			fs.State = rootState
		}
		if fs.Stalled && fs.State != "error" {
			fs.State = "stalled"
		}
	}
}

func applyOrchProgramStatus(fs *FleetSession, raw []byte) {
	for _, rec := range decodeStatusRecords(raw) {
		switch rec.State {
		case "blocked":
			fs.State = "approval_needed"
			if fs.Escalation == "" {
				fs.Escalation = strings.TrimSpace(rec.Msg)
			}
			return
		case "stalled":
			fs.Stalled, fs.State = true, "stalled"
		case "error", "working":
			fs.State = rec.State
		}
	}
}

func parseTestsProgramStatus(raw []byte) string {
	status, _, _ := parseTestsProgramStatusInfo(raw)
	return status
}

func parseTestsProgramStatusInfo(raw []byte) (status, detail string, lastRun *time.Time) {
	for _, rec := range decodeStatusRecords(raw) {
		if rec.App != "bsq-tests" && rec.App != "flightdeck-tests" {
			continue
		}
		var ok bool
		if status, ok = testsStateMap[rec.State]; !ok {
			continue
		}
		for _, part := range strings.Split(rec.Title, ";") {
			k, v, found := strings.Cut(strings.TrimSpace(part), "=")
			if !found {
				continue
			}
			k, v = strings.TrimSpace(k), strings.TrimSpace(v)
			if k == "at" && lastRun == nil {
				if parsed, err := time.Parse(time.RFC3339Nano, v); err == nil {
					t := parsed.UTC()
					lastRun = &t
				}
			} else if k == "fail" && detail == "" {
				detail = v
			}
		}
		if lastRun == nil {
			for _, ts := range []string{rec.UpdatedAt, rec.Timestamp} {
				if ts = strings.TrimSpace(ts); ts != "" {
					if parsed, err := time.Parse(time.RFC3339Nano, ts); err == nil {
						t := parsed.UTC()
						lastRun = &t
						break
					}
				}
			}
		}
		if status == "FAIL" && detail == "" {
			detail = bsq.SummariseFailingPackages(rec.Msg)
		}
		return status, detail, lastRun
	}
	return "", "", nil
}

func parseOpenPRCount(capture string) int {
	for _, line := range strings.Split(capture, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if m := openPRsRe.FindStringSubmatch(line); len(m) == 3 {
			numStr := m[1]
			if numStr == "" {
				numStr = m[2]
			}
			if n, err := strconv.Atoi(numStr); err == nil {
				return n
			}
		}
		break
	}
	return -1
}

// FleetStatusRenderOptions configures RenderFleetStatusWithOptions.
type FleetStatusRenderOptions struct {
	Verbose            bool
	Now                time.Time
	StaleAfter         time.Duration
	ClockSkewTolerance time.Duration
	Workdir            string
	Getenv             func(string) string
	RateLimitResetAt   time.Time
}

func resolveTestsRenderTiming(report FleetReport, now time.Time, staleAfter, clockSkewTolerance time.Duration, workdir string, getenv func(string) string) (time.Time, time.Duration, time.Duration) {
	if now.IsZero() {
		if !report.GeneratedAt.IsZero() {
			now = report.GeneratedAt
		} else {
			now = time.Now()
		}
	}
	if staleAfter <= 0 {
		staleAfter = bsq.ResolveDurationConfig(nil, workdir, bsq.EnvTestsStaleAfter, bsq.DefaultTestsStaleAfter, false, getenv)
	}
	if clockSkewTolerance <= 0 {
		clockSkewTolerance = bsq.ResolveDurationConfig(nil, workdir, bsq.EnvClockSkewTolerance, bsq.DefaultClockSkewTolerance, true, getenv)
	}
	return now, staleAfter, clockSkewTolerance
}

func formatRelativeAge(now, then time.Time) string {
	d := now.Sub(then)
	switch {
	case d < time.Minute:
		return "<1m ago"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d/time.Minute))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d/time.Hour))
	default:
		return fmt.Sprintf("%dd ago", int(d/(24*time.Hour)))
	}
}

func formatTestsContext(s FleetSession, now time.Time, staleAfter, clockSkewTolerance time.Duration) (text string, stale bool) {
	if s.TestsStatus == "" {
		return "-", false
	}
	if s.TestsStatus != "FAIL" && s.TestsStatus != "TIMEOUT" {
		return s.TestsStatus, false
	}
	var parts []string
	if s.TestsStatus == "FAIL" {
		if d := strings.TrimSpace(s.TestsDetail); d != "" {
			parts = append(parts, d)
		}
	}
	if s.TestsLastRun != nil {
		skew := AdjustForClockSkew(*s.TestsLastRun, now, clockSkewTolerance)
		if !now.Before(skew.AdjustedTS) {
			parts = append(parts, formatRelativeAge(now, skew.AdjustedTS))
			if staleAfter > 0 && now.Sub(skew.AdjustedTS) >= staleAfter {
				stale = true
				parts = append(parts, "stale")
			}
		}
	}
	if len(parts) == 0 {
		return s.TestsStatus, false
	}
	return fmt.Sprintf("%s (%s)", s.TestsStatus, strings.Join(parts, ", ")), stale
}

// RenderFleetStatus renders a clean plain-text table for `bsq fleet status`.
func RenderFleetStatus(report FleetReport) string {
	return RenderFleetStatusWithOptions(report, FleetStatusRenderOptions{})
}

// RenderFleetStatusWithOptions renders a plain-text table for `bsq fleet status`.
func RenderFleetStatusWithOptions(report FleetReport, opts FleetStatusRenderOptions) string {
	var b strings.Builder
	if len(report.Sessions) == 0 {
		if report.Project != "" {
			fmt.Fprintf(&b, "No active BorderSquirrel sessions for project %q.\n", report.Project)
		} else {
			b.WriteString("No active BorderSquirrel sessions.\n")
		}
		writeUnreachablePlain(&b, report.UnreachableHosts)
		writeWarningsPlain(&b, report.Warnings)
		return b.String()
	}

	now, staleAfter, clockSkewTolerance := resolveTestsRenderTiming(report, opts.Now, opts.StaleAfter, opts.ClockSkewTolerance, opts.Workdir, opts.Getenv)
	testsTexts := make([]string, len(report.Sessions))
	testsColW := 8
	for i, s := range report.Sessions {
		tests := s.TestsStatus
		if tests == "" {
			tests = "-"
		}
		if opts.Verbose {
			if s.TestsStatus == "PASS" && s.TestsLastRun != nil {
				skew := AdjustForClockSkew(*s.TestsLastRun, now, clockSkewTolerance)
				if !now.Before(skew.AdjustedTS) {
					tests = fmt.Sprintf("PASS (%s)", formatRelativeAge(now, skew.AdjustedTS))
				}
			} else {
				tests, _ = formatTestsContext(s, now, staleAfter, clockSkewTolerance)
			}
			testsColW = max(testsColW, len([]rune(tests)))
		}
		testsTexts[i] = tests
	}

	rowFmt := fmt.Sprintf("%%-12s %%-18s %%-14s %%-12s %%-15s %%-8s %%-5s %%-10s %%-%ds %%s\n", testsColW)
	fmt.Fprintf(&b, rowFmt, "HOST", "SESSION", "PROJECT", "ROLE", "STATE", "AGENTS", "PRS", "GIT", "TESTS", "STATUS / ALERT")
	for i, s := range report.Sessions {
		proj := s.Project
		if proj == "" {
			proj = "-"
		}
		prs := "-"
		if s.OpenPRs >= 0 {
			prs = strconv.Itoa(s.OpenPRs)
		}
		stateText := s.State
		if (s.Stalled || s.State == "stalled") && s.State != "approval_needed" {
			stateText = "STALLED"
		}
		fmt.Fprintf(&b, rowFmt,
			truncateFleetCol(s.Host, 12), truncateFleetCol(s.Session, 18), truncateFleetCol(proj, 14),
			truncateFleetCol(s.Role, 12), truncateFleetCol(stateText, 15), formatAgentsSummary(s),
			prs, formatFleetGitSummary(s), testsTexts[i], formatStatusOrAlert(s),
		)
	}
	writeUnreachablePlain(&b, report.UnreachableHosts)
	writeWarningsPlain(&b, report.Warnings)
	if !opts.RateLimitResetAt.IsZero() {
		fmt.Fprintf(&b, "GitHub: %s\n", gh.FormatRateLimitStatus(opts.RateLimitResetAt))
	}
	return b.String()
}

// FleetWorkerSummary aggregates worker counts across all discovered fleet sessions.
type FleetWorkerSummary struct {
	Working int `json:"working"`
	Waiting int `json:"waiting"`
	Active  int `json:"active"`
	Total   int `json:"total"`
}

// AggregateFleetWorkers sums active, waiting, and total worker counts across all sessions in report.
func AggregateFleetWorkers(report FleetReport) FleetWorkerSummary {
	var sum FleetWorkerSummary
	for _, s := range report.Sessions {
		sum.Working += s.ActiveWorkers
		sum.Waiting += s.WaitingWorkers
		sum.Total += max(s.TotalWorkers, s.ActiveWorkers+s.WaitingWorkers)
	}
	sum.Active = sum.Working + sum.Waiting
	return sum
}

// FleetDashRenderOptions configures RenderFleetDashWithOptions.
type FleetDashRenderOptions struct {
	Width              int
	Backend            bsq.Backend
	Quota              *dash.QuotaSnapshot
	Now                time.Time
	StaleAfter         time.Duration
	ClockSkewTolerance time.Duration
	Workdir            string
	Getenv             func(string) string
	RateLimitResetAt   time.Time
}

// RenderFleetDash renders a 1-row-per-session ANSI dashboard for `bsq fleet dash`.
func RenderFleetDash(report FleetReport, width int) string {
	return RenderFleetDashWithOptions(report, FleetDashRenderOptions{Width: width})
}

// RenderFleetDashWithOptions renders a 1-row-per-session ANSI dashboard.
func RenderFleetDashWithOptions(report FleetReport, opts FleetDashRenderOptions) string {
	width := opts.Width
	if width <= 0 {
		width = 100
	}
	cols := computeFleetCols(width)
	now, staleAfter, clockSkewTolerance := resolveTestsRenderTiming(report, opts.Now, opts.StaleAfter, opts.ClockSkewTolerance, opts.Workdir, opts.Getenv)
	testsTexts := make([]string, len(report.Sessions))
	testsStale := make([]bool, len(report.Sessions))
	maxTestsLen := 0
	for i, s := range report.Sessions {
		txt, stale := formatTestsContext(s, now, staleAfter, clockSkewTolerance)
		testsTexts[i], testsStale[i] = txt, stale
		if s.TestsStatus == "FAIL" || s.TestsStatus == "TIMEOUT" {
			if l := len([]rune(txt)); l > 7 && l > maxTestsLen {
				maxTestsLen = l
			}
		}
	}
	if width >= 110 && maxTestsLen > cols.tests {
		if grow := min(min(maxTestsLen, 26)-cols.tests, max(0, cols.status-18)); grow > 0 {
			cols.tests += grow
			cols.status -= grow
		}
	}

	var b strings.Builder
	projLabel := report.Project
	if projLabel == "" {
		projLabel = "all"
	}
	var approvals, totalWT, totalBR int
	for _, s := range report.Sessions {
		if s.State == "approval_needed" {
			approvals++
		}
		totalWT += s.WorktreeCount
		totalBR += s.LocalBranchCount
	}
	headerRight := fmt.Sprintf("%d sessions", len(report.Sessions))
	plainRightLen := len([]rune(headerRight))
	if totalWT > 0 || totalBR > 0 {
		gitPart := fmt.Sprintf(" · wt:%d br:%d", totalWT, totalBR)
		headerRight += gitPart
		plainRightLen += len([]rune(gitPart))
	}
	if approvals > 0 {
		headerRight += fmt.Sprintf("  \033[1;31m▲ %d approval\033[0m", approvals)
		plainRightLen += len([]rune(fmt.Sprintf("  ▲ %d approval", approvals)))
	}
	if maxProj := width - len("FLEET    ()") - plainRightLen; maxProj >= 3 {
		projLabel = truncateFleetCol(projLabel, maxProj)
	}
	b.WriteString(dash.ClipVisible(fmt.Sprintf("\033[1mFLEET\033[0m  \033[36m%s\033[0m  \033[2m(%s)\033[0m", projLabel, headerRight), width) + "\n")

	workersLine := formatFleetWorkersLine(AggregateFleetWorkers(report), width)
	var quotaLines []string
	var leftW, rightW int
	sideBySide := false
	if opts.Backend != bsq.BackendClaude && opts.Quota != nil {
		quotaMaxW := width
		if width >= 96 {
			rightW, leftW, quotaMaxW, sideBySide = 46, width-3-46, 46, true
		}
		quotaLines = dash.RenderQuotaLinesCompact(opts.Quota, quotaMaxW)
	}
	if len(quotaLines) > 0 && sideBySide {
		for i, ql := range quotaLines {
			left := ""
			if i == 0 {
				left = workersLine
			}
			b.WriteString(dash.ClipVisible(dash.PadVisible(left, leftW)+"\033[2m │ \033[0m"+dash.ClipVisible(ql, rightW), width) + "\n")
		}
	} else {
		b.WriteString(dash.ClipVisible(workersLine, width) + "\n")
		for _, ql := range quotaLines {
			b.WriteString(dash.ClipVisible(ql, width) + "\n")
		}
	}
	b.WriteString("\033[2m" + strings.Repeat("─", min(width, 100)) + "\033[0m\n")

	if len(report.Sessions) == 0 {
		b.WriteString("\033[2m" + truncateFleetCol("No active BorderSquirrel sessions.", width) + "\033[0m\n")
	} else {
		rowFmt := fmt.Sprintf("%%-%ds %%-%ds %%-%ds %%-%ds %%-%ds %%-%ds %%-%ds %%s",
			cols.host, cols.session, cols.role, cols.state, cols.agents, cols.prs, cols.tests)
		headerRow := fmt.Sprintf("\033[2m"+rowFmt+"\033[0m",
			truncateFleetCol("HOST", cols.host), truncateFleetCol("SESSION", cols.session),
			truncateFleetCol("ROLE", cols.role), truncateFleetCol("STATE", cols.state),
			truncateFleetCol("AGENTS", cols.agents), truncateFleetCol("PRS", cols.prs),
			truncateFleetCol("TESTS", cols.tests), truncateFleetCol("STATUS / ALERT", cols.status),
		)
		b.WriteString(dash.ClipVisible(headerRow, width) + "\n")
		dataFmt := fmt.Sprintf("%%-%ds %%s %%s %%s %%-%ds %%-%ds %%s %%s", cols.host, cols.agents, cols.prs)
		for i, s := range report.Sessions {
			prs := "-"
			if s.OpenPRs >= 0 {
				prs = strconv.Itoa(s.OpenPRs)
			}
			testsDisplay, extraTestAlert := testsTexts[i], ""
			if (s.TestsStatus == "FAIL" || s.TestsStatus == "TIMEOUT") && testsDisplay != s.TestsStatus && cols.tests <= 10 && len([]rune(testsDisplay)) > cols.tests {
				testsDisplay = s.TestsStatus
				if testsStale[i] {
					testsDisplay += "*"
				}
				extraTestAlert = testsTexts[i]
			}
			effectiveState := s.State
			if (s.Stalled || s.State == "stalled") && s.State != "approval_needed" {
				effectiveState = "stalled"
			}
			alertText := formatStatusOrAlert(s)
			if extraTestAlert != "" {
				if alertText == "-" {
					alertText = extraTestAlert
				} else {
					alertText = extraTestAlert + " · " + alertText
				}
			}
			detail := truncateFleetCol(alertText, cols.status)
			if s.State == "approval_needed" {
				detail = "\033[33m" + detail + "\033[0m"
			} else if s.UnreadMessages > 0 {
				detail = "\033[36m" + detail + "\033[0m"
			}
			roleBadge := roles.Classify(s.Session, s.Role, s.Acorn)
			dataRow := fmt.Sprintf(dataFmt,
				truncateFleetCol(s.Host, cols.host),
				dash.PadVisible(roles.FormatNameANSI(roleBadge, truncateFleetCol(s.Session, cols.session)), cols.session),
				dash.PadVisible(roles.FormatBadgeANSI(roleBadge), cols.role),
				formatANSIState(effectiveState, cols.state),
				truncateFleetCol(formatAgentsSummary(s), cols.agents),
				truncateFleetCol(prs, cols.prs),
				formatANSITests(testsDisplay, s.TestsStatus, testsStale[i], cols.tests),
				detail,
			)
			b.WriteString(dash.ClipVisible(dataRow, width) + "\n")
		}
	}

	if names := sortedOfflineHostNames(report.UnreachableHosts); len(names) > 0 {
		b.WriteString("\n" + dash.ClipVisible("\033[2m"+truncateFleetCol(fmt.Sprintf("Offline (%d): %s", len(names), strings.Join(names, ", ")), width)+"\033[0m", width) + "\n")
	}
	for _, w := range report.Warnings {
		b.WriteString(dash.ClipVisible("\033[33m"+truncateFleetCol("Warning: "+w, width)+"\033[0m", width) + "\n")
	}
	if !opts.RateLimitResetAt.IsZero() {
		b.WriteString(dash.ClipVisible("\033[33m"+truncateFleetCol("GitHub: "+gh.FormatRateLimitStatus(opts.RateLimitResetAt), width)+"\033[0m", width) + "\n")
	}
	return b.String()
}

func formatFleetWorkersLine(summary FleetWorkerSummary, width int) string {
	workingColour, waitingColour := "\033[2m", "\033[2m"
	if summary.Working > 0 {
		workingColour = "\033[32m"
	}
	if summary.Waiting > 0 {
		waitingColour = "\033[33m"
	}
	if width < 60 {
		return fmt.Sprintf("\033[2mWorkers:\033[0m %s%dw\033[0m · %s%d wait\033[0m · \033[1m%d act\033[0m",
			workingColour, summary.Working, waitingColour, summary.Waiting, summary.Active)
	}
	return fmt.Sprintf("\033[2mWorkers:\033[0m %s%d working\033[0m · %s%d waiting\033[0m · \033[1m%d active\033[0m",
		workingColour, summary.Working, waitingColour, summary.Waiting, summary.Active)
}

type fleetCols struct {
	host, session, role, state, agents, prs, tests, status int
}

func computeFleetCols(width int) fleetCols {
	if width <= 0 {
		width = 100
	}
	c := fleetCols{host: 11, session: 18, role: 12, state: 18, agents: 7, prs: 4, tests: 7}
	const seps, minStatus = 7, 16
	fixed := func() int { return c.host + c.session + c.role + c.state + c.agents + c.prs + c.tests + seps }
	for _, spec := range []struct {
		ptr *int
		min int
	}{
		{&c.host, 7}, {&c.state, 11}, {&c.session, 13}, {&c.tests, 5}, {&c.agents, 5}, {&c.prs, 3}, {&c.role, 8},
	} {
		if over := fixed() + minStatus - width; over > 0 && *spec.ptr > spec.min {
			*spec.ptr -= min(over, *spec.ptr-spec.min)
		}
	}
	c.status = max(4, width-fixed())
	return c
}

func writeUnreachablePlain(b *strings.Builder, hosts []UnreachableHost) {
	if names := sortedOfflineHostNames(hosts); len(names) > 0 {
		fmt.Fprintf(b, "\nOffline (%d): %s\n", len(names), strings.Join(names, ", "))
	}
}

func writeWarningsPlain(b *strings.Builder, warnings []string) {
	for _, w := range warnings {
		fmt.Fprintf(b, "Warning: %s\n", w)
	}
}

func sortedOfflineHostNames(hosts []UnreachableHost) []string {
	if len(hosts) == 0 {
		return nil
	}
	names := make([]string, 0, len(hosts))
	for _, h := range hosts {
		if name := strings.TrimSpace(h.Host); name != "" {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

func formatAgentsSummary(s FleetSession) string {
	if s.TotalWorkers == 0 && s.ActiveWorkers == 0 && s.WaitingWorkers == 0 {
		return "0"
	}
	return fmt.Sprintf("%da/%dw", s.ActiveWorkers, s.WaitingWorkers)
}

func formatFleetGitSummary(s FleetSession) string {
	if s.WorktreeCount == 0 && s.LocalBranchCount == 0 {
		return "-"
	}
	return fmt.Sprintf("%dwt/%dbr", s.WorktreeCount, s.LocalBranchCount)
}

func formatStatusOrAlert(s FleetSession) string {
	var base string
	if s.State == "approval_needed" {
		base = "▲ APPROVAL NEEDED"
		if s.Escalation != "" {
			base += ": " + s.Escalation
		}
	} else if s.Stalled || s.State == "stalled" {
		base = "STALLED"
		if len(s.StalledWorkers) > 0 {
			base += " (" + strings.Join(s.StalledWorkers, ", ") + ")"
		}
		if s.LatestStatus != "" {
			base += " · " + singleLineSummary(s.LatestStatus, 50)
		}
	} else if s.LatestStatus != "" {
		base = singleLineSummary(s.LatestStatus, 60)
	}
	if s.UnreadMessages > 0 {
		badge := fmt.Sprintf("inbox: %d unread", s.UnreadMessages)
		if base == "" {
			return badge
		}
		return badge + " · " + base
	}
	if base == "" {
		return "-"
	}
	return base
}

func formatANSIState(state string, width int) string {
	label, colour := state, "\033[2m"
	switch state {
	case "approval_needed":
		label, colour = "▲ APPROVAL NEEDED", "\033[1;31m"
	case "stalled":
		label, colour = "STALLED", "\033[1;31m"
	case "error":
		colour = "\033[31m"
	case "working", "bg-cmd":
		colour = "\033[32m"
	case "waiting":
		colour = "\033[33m"
	}
	return colour + padVisible(truncateFleetCol(label, width), width) + "\033[0m"
}

func formatANSITests(display, status string, stale bool, width int) string {
	padded := padVisible(truncateFleetCol(display, width), width)
	colour := "\033[2m"
	switch status {
	case "PASS":
		colour = "\033[32m"
	case "FAIL":
		colour = "\033[31m"
		if stale {
			colour = "\033[2;31m"
		}
	case "TIMEOUT":
		colour = "\033[33m"
		if stale {
			colour = "\033[2;33m"
		}
	case "RUNNING":
		colour = "\033[36m"
	}
	return colour + padded + "\033[0m"
}

func padVisible(s string, width int) string {
	runes := []rune(s)
	if len(runes) >= width {
		return string(runes[:width])
	}
	return s + strings.Repeat(" ", width-len(runes))
}

func truncateFleetCol(s string, max int) string {
	if max <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= max {
		return s
	}
	if max <= 1 {
		return string(runes[:max])
	}
	return string(runes[:max-1]) + "…"
}

func singleLineSummary(s string, max int) string {
	return truncateFleetCol(strings.Join(strings.Fields(s), " "), max)
}

func minInt(a, b int) int {
	return min(a, b)
}

// IsDispatchMessage reports whether text carries a [dispatch] marker (case-insensitive).
func IsDispatchMessage(text string) bool {
	return strings.Contains(strings.ToLower(text), "[dispatch]")
}

// FleetSendOptions configures FleetSend.
type FleetSendOptions struct {
	Project      string
	Host         string
	Session      string
	From         string
	Message      string
	Direct       bool
	ForceWake    bool
	DisableWake  bool
	Workdir      string
	Runner       FleetRunner
	RemoteClient *RexRemoteClient
	StateDir     string
	BoardDir     string
	Getenv       func(string) string
}

// FleetSend delivers a message to a live BorderSquirrel session, enforcing project membership.
func FleetSend(opts FleetSendOptions) error {
	if opts.ForceWake && opts.DisableWake {
		return errors.New("--wake and --no-wake are mutually exclusive")
	}
	if opts.Direct && (opts.ForceWake || opts.DisableWake) {
		return errors.New("--direct cannot be combined with --wake or --no-wake")
	}
	project := strings.TrimSpace(opts.Project)
	if project == "" {
		return errors.New("fleet send requires a project (--project, BSQ_PROJECT, or bsq.env)")
	}
	if err := bsq.ValidateProjectName(project); err != nil {
		return err
	}
	session := strings.TrimSpace(opts.Session)
	if session == "" {
		return errors.New("fleet send requires a target session")
	}
	if strings.TrimSpace(opts.Message) == "" {
		return errors.New("fleet send requires a non-empty message")
	}

	runner := opts.Runner
	if runner == nil {
		runner = &rexFleetRunner{}
	}
	report := DiscoverFleet(FleetOptions{Project: project, LocalOnly: opts.Host == "local", Runner: runner, StateDir: opts.StateDir})
	if err := report.LocalError(); err != nil {
		return err
	}

	var matches []FleetSession
	for _, s := range report.Sessions {
		if s.Session == session && (opts.Host == "" || s.Host == opts.Host) {
			matches = append(matches, s)
		}
	}
	if len(matches) == 0 {
		return fmt.Errorf("refusing to send to %q: not a live session in project %q", session, project)
	}
	if len(matches) > 1 {
		hosts := make([]string, 0, len(matches))
		for _, m := range matches {
			hosts = append(hosts, m.Host)
		}
		return fmt.Errorf("session %q matches multiple hosts in project %q (%s); specify --host", session, project, strings.Join(hosts, ", "))
	}

	target := matches[0]
	rexSession := target.RexSession()
	blockTarget := resolveOrchestratorBlockTarget(runner, target, rexSession)
	if opts.Direct {
		return runner.SendToBlock(target.Host, rexSession, blockTarget, opts.Message)
	}

	getenv := bsq.ResolveGetenv(opts.Getenv)
	from := strings.TrimSpace(opts.From)
	if from == "" {
		from = bsq.ResolveSessionEnv(getenv)
	}
	if from == "" {
		from = "unknown"
	}

	boardDir, err := resolveFleetBoardDirWithState(opts.BoardDir, opts.StateDir, getenv)
	if err != nil {
		return err
	}
	posted, _, err := bsq.IngestFleetMessageRecordInDir(boardDir, bsq.FleetBoardMessage{
		MsgID: bsq.GenerateFleetMsgID(), OriginHost: "local", TS: time.Now().UTC().Format(time.RFC3339),
		Project: project, From: from, To: target.Session, Text: opts.Message,
	})
	if err != nil {
		return err
	}

	workdir := strings.TrimSpace(opts.Workdir)
	if workdir == "" && target.Host == "local" {
		workdir = strings.TrimSpace(target.Workspace)
	}
	if workdir == "" {
		workdir = "."
	}

	if target.Host != "local" {
		maxRetries := max(0, int(bsq.ResolveInt64Config(0, workdir, bsq.EnvBoardMaxRetries, bsq.DefaultBoardMaxRetries, getenv)))
		ingester, ok := runner.(RemoteBoardIngester)
		if !ok {
			ingester = &rexFleetRunner{remoteClient: opts.RemoteClient}
		}
		var ack bsq.FleetBoardAck
		var repErr error
		for attempt := 0; attempt <= maxRetries; attempt++ {
			if ack, repErr = ingester.IngestRemoteBoardMessage(target.Host, rexSession, posted); repErr == nil {
				break
			}
		}
		if repErr != nil {
			return fmt.Errorf("replicate #%d to %s: %w", posted.Seq, target.Host, repErr)
		}
		ackedAt := strings.TrimSpace(ack.AckedAt)
		if ackedAt == "" {
			ackedAt = time.Now().UTC().Format(time.RFC3339)
		}
		if err := bsq.MarkFleetMessageAckedInDir(boardDir, project, posted.MsgID, ackedAt); err != nil {
			return err
		}
	}

	if !opts.DisableWake && (opts.ForceWake || (bsq.ResolveBoolConfig(nil, workdir, bsq.EnvFleetAutoWake, bsq.DefaultFleetAutoWake, getenv) && IsHighSignalFleetMessage(opts.Message))) &&
		isOrchestratorPromptReady(runner, target, rexSession, blockTarget) {
		debounceStateDir := strings.TrimSpace(opts.StateDir)
		if debounceStateDir == "" {
			debounceStateDir = bsq.StateRootDir(getenv)
		}
		claim, claimErr := tryClaimFleetWakeLocked(debounceStateDir, project, target.Session, posted.Seq, time.Now().UTC(), DefaultFleetWakeDebounce, DefaultFleetRewakeCooldown, opts.ForceWake)
		if claimErr != nil {
			if bsq.IsPermissionError(claimErr) {
				return claimErr
			}
		} else if claim.Claimed {
			if err := runner.SendToBlock(target.Host, rexSession, blockTarget, FormatFleetWakePrompt(posted)); err != nil {
				rollbackFleetWakeClaim(claim)
				return fmt.Errorf("posted #%d to Fleet Board, but wake failed: %w", posted.Seq, err)
			}
		}
	}
	return nil
}

func resolveOrchestratorBlockTarget(runner FleetRunner, target FleetSession, rexSession string) string {
	if id := strings.TrimSpace(target.OrchestratorBlockID); id != "" {
		return id
	}
	if runner == nil {
		return "orchestrator"
	}
	view, err := runner.SessionView(target.Host, rexSession)
	if err != nil || len(view.Windows) == 0 {
		return "orchestrator"
	}

	type orchWindow struct {
		windowID, label, orchBlockID string
		hasPMBlocks                  bool
	}
	var candidates []orchWindow
	for _, win := range view.Windows {
		var orchID string
		var hasPM bool
		for _, layer := range win.Layers {
			for _, blk := range layer.Blocks {
				if blk.Label == "orchestrator" && orchID == "" && blk.BlockID != "" {
					orchID = blk.BlockID
				} else if blk.Label == "fleet" || blk.Label == "issues" {
					hasPM = true
				}
			}
		}
		if orchID != "" {
			candidates = append(candidates, orchWindow{windowID: win.WindowID, label: win.Label, orchBlockID: orchID, hasPMBlocks: hasPM})
		}
	}
	if len(candidates) == 0 {
		return "orchestrator"
	}
	if len(candidates) == 1 {
		return candidates[0].orchBlockID
	}

	matchSingle := func(pred func(orchWindow) bool) (string, bool) {
		var matched string
		for _, c := range candidates {
			if pred(c) {
				if matched != "" {
					return "", false
				}
				matched = c.orchBlockID
			}
		}
		return matched, matched != ""
	}
	if winID := strings.TrimSpace(target.WindowID); winID != "" {
		if id, ok := matchSingle(func(c orchWindow) bool { return c.windowID == winID }); ok {
			return id
		}
	}
	if winName := strings.TrimSpace(target.WindowName); winName != "" {
		if id, ok := matchSingle(func(c orchWindow) bool { return c.label == winName }); ok {
			return id
		}
	}
	if strings.TrimSpace(target.ParentSession) == "" {
		if id, ok := matchSingle(func(c orchWindow) bool { return c.label == rexSession || c.label == target.Session }); ok {
			return id
		}
		if id, ok := matchSingle(func(c orchWindow) bool { return c.hasPMBlocks }); ok {
			return id
		}
	} else {
		trimmed := bsq.TrimManagedSessionPrefix(target.Session)
		if id, ok := matchSingle(func(c orchWindow) bool { return c.label == target.Session || (trimmed != "" && c.label == trimmed) }); ok {
			return id
		}
	}
	return "orchestrator"
}

// FleetDashOptions configures RunFleetDash.
type FleetDashOptions struct {
	Interval          time.Duration
	ReconcileInterval time.Duration
	Debounce          time.Duration
	Once              bool
	EventHub          *RexEventHub
	Events            <-chan RexEvent
	ImmediateTrigger  <-chan struct{}
	Render            func(ctx context.Context) error
}

// RunFleetDash executes the fleet dashboard refresh loop.
func RunFleetDash(ctx context.Context, opts FleetDashOptions) error {
	if opts.Render == nil {
		return nil
	}
	if opts.Once {
		return opts.Render(ctx)
	}
	pollInterval := opts.Interval
	if pollInterval <= 0 {
		pollInterval = bsq.DefaultFleetDashInterval
	}
	pollInterval = gh.JitteredInterval(pollInterval, 0.15)
	reconcile := opts.ReconcileInterval
	if reconcile <= 0 {
		reconcile = dash.DefaultReconcileInterval
	}
	reconcile = max(reconcile, pollInterval)

	evCh := opts.Events
	if evCh == nil && opts.EventHub != nil {
		subCh, unsub := opts.EventHub.Subscribe()
		hubCtx, hubCancel := context.WithCancel(ctx)
		hubDone := make(chan struct{})
		go func() {
			defer close(hubDone)
			_ = opts.EventHub.Run(hubCtx)
		}()
		defer func() {
			hubCancel()
			<-hubDone
			unsub()
		}()
		evCh = subCh
	}

	var eventTrigger chan struct{}
	if evCh != nil {
		eventTrigger = make(chan struct{}, 1)
		bridgeCtx, bridgeCancel := context.WithCancel(ctx)
		defer bridgeCancel()
		go func() {
			defer close(eventTrigger)
			hostHealthy := make(map[string]bool)
			fallbackTicker := time.NewTicker(pollInterval)
			defer fallbackTicker.Stop()
			anyHealthy := false
			for {
				select {
				case <-bridgeCtx.Done():
					return
				case ev, ok := <-evCh:
					if !ok {
						return
					}
					hostHealthy[ev.Host] = ev.Kind != RexEventStreamError
					if ev.Kind != RexEventStreamError {
						dash.NotifyTrigger(eventTrigger)
					}
					anyHealthy = false
					for _, healthy := range hostHealthy {
						if healthy {
							anyHealthy = true
							break
						}
					}
				case <-fallbackTicker.C:
					if !anyHealthy {
						dash.NotifyTrigger(eventTrigger)
					}
				}
			}
		}()
	}

	var eventTriggerRO <-chan struct{}
	if eventTrigger != nil {
		eventTriggerRO = eventTrigger
	}
	return dash.RunRefreshLoop(ctx, dash.RefreshLoopOptions{
		PollInterval:      pollInterval,
		ReconcileInterval: reconcile,
		Debounce:          opts.Debounce,
		EventTrigger:      eventTriggerRO,
		ImmediateTrigger:  opts.ImmediateTrigger,
	}, opts.Render)
}

// DetectProjectRepos discovers repositories across all tagged FlightDeck
// sessions in project via DiscoverFleet, merges them with any explicit repos,
// deduplicates, and returns them sorted.
func DetectProjectRepos(project string, explicit []string, opts FleetOptions) []string {
	seen := make(map[string]struct{})
	add := func(r string) {
		if r = strings.TrimSpace(r); r != "" {
			seen[r] = struct{}{}
		}
	}
	for _, r := range explicit {
		add(r)
	}
	if p := strings.TrimSpace(project); p != "" {
		opts.Project = p
		for _, s := range DiscoverFleet(opts).Sessions {
			for _, r := range s.Repos {
				add(r)
			}
		}
	}
	if len(seen) == 0 {
		return nil
	}
	out := make([]string, 0, len(seen))
	for r := range seen {
		out = append(out, r)
	}
	sort.Strings(out)
	return out
}
