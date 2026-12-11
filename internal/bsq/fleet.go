package bsq

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/dash"
	"github.com/gofastercloud/bordersquirrel/internal/roles"
)

var validProjectRe = regexp.MustCompile(`^[a-zA-Z0-9._-]+$`)

// ValidateProjectName ensures a non-empty project tag contains only
// [a-zA-Z0-9._-]+ (no spaces, slashes, or control characters).
func ValidateProjectName(name string) error {
	if name == "" {
		return nil
	}
	if !validProjectRe.MatchString(name) {
		return fmt.Errorf("invalid project name %q: must match [a-zA-Z0-9._-]+", name)
	}
	return nil
}

// ResolveProject resolves the project tag with precedence:
// explicit flag -> BSQ_PROJECT env -> bsq.env / .bsq.env in workdir.
// Empty values are allowed and return ("", nil); non-empty values are validated.
func ResolveProject(explicit, workdir string, getenv func(string) string) (string, error) {
	raw := strings.TrimSpace(explicit)
	if raw == "" {
		raw = LookupEnv(getenv, "BSQ_PROJECT")
	}
	if raw == "" {
		dir := workdir
		if dir == "" {
			dir = "."
		}
		raw = ReadRepoEnvKey(dir, "BSQ_PROJECT")
	}
	if raw == "" {
		return "", nil
	}
	if err := ValidateProjectName(raw); err != nil {
		return "", err
	}
	return raw, nil
}

// SessionMeta stores local metadata for a FlightDeck Rex session so fleet
// discovery and `flightdeck ls` can map sessions to projects, roles, and repos.
type SessionMeta struct {
	Session             string    `json:"session"`
	ParentSession       string    `json:"parent_session,omitempty"`
	WindowID            string    `json:"window_id,omitempty"`
	WindowName          string    `json:"window_name,omitempty"`
	OrchestratorBlockID string    `json:"orchestrator_block_id,omitempty"`
	Project             string    `json:"project,omitempty"`
	Role                string    `json:"role,omitempty"` // "orchestrator" or "pm"
	Acorn               string    `json:"acorn,omitempty"`
	Workspace           string    `json:"workspace,omitempty"`
	Repos               []string  `json:"repos,omitempty"`
	Backend             string    `json:"backend,omitempty"`
	Yolo                bool      `json:"yolo,omitempty"`
	CosModel            string    `json:"cos_model,omitempty"`
	CtoModel            string    `json:"cto_model,omitempty"`
	WorkerModel         string    `json:"worker_model,omitempty"`
	MergePolicy         string    `json:"merge_policy,omitempty"`
	MaxParallelBuilders int       `json:"max_parallel_builders,omitempty"`
	BinaryVersion       string    `json:"binary_version,omitempty"`
	UpdatedAt           time.Time `json:"updated_at"`
}

// SessionMetaDir returns the directory where per-session metadata JSON files
// are persisted ($XDG_STATE_HOME/bsq/sessions or legacy $XDG_STATE_HOME/flightdeck/sessions).
func SessionMetaDir() string {
	return ResolveStateFile(nil, "sessions")
}

// WriteSessionMeta persists meta as <SessionMetaDir>/<session>.json.
func WriteSessionMeta(meta SessionMeta) error {
	return writeSessionMetaToDir(SessionMetaDir(), meta)
}

func writeSessionMetaToDir(dir string, meta SessionMeta) error {
	session := strings.TrimSpace(meta.Session)
	if session == "" {
		return errors.New("session name is required")
	}
	if strings.ContainsAny(session, `/\`) || session == "." || session == ".." {
		return fmt.Errorf("invalid session name %q for metadata file", session)
	}
	meta.Session = session
	if meta.UpdatedAt.IsZero() {
		meta.UpdatedAt = time.Now().UTC()
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return err
	}
	dst := filepath.Join(dir, session+".json")
	tmp := dst + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, dst)
}

// ReadSessionMetaDir reads all *.json session metadata files from dir,
// returning a map keyed by session name. Missing directories or malformed files
// are ignored gracefully.
func ReadSessionMetaDir(dir string) map[string]SessionMeta {
	out, err := ReadSessionMetaDirErr(dir)
	if err != nil || out == nil {
		return make(map[string]SessionMeta)
	}
	return out
}

// ReadSessionMetaDirErr reads all *.json session metadata files from dir,
// returning a map keyed by session name. Missing directories (ENOENT) return an
// empty map with nil error; permission or other directory-read errors are
// returned explicitly.
func ReadSessionMetaDirErr(dir string) (map[string]SessionMeta, error) {
	out := make(map[string]SessionMeta)
	if dir == "" {
		return out, nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) || errors.Is(err, fs.ErrNotExist) {
			return out, nil
		}
		return nil, fmt.Errorf("read session metadata dir %s: %w", dir, err)
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			if IsPermissionError(err) {
				return nil, fmt.Errorf("read session metadata %s: %w", entry.Name(), err)
			}
			continue
		}
		var meta SessionMeta
		if err := json.Unmarshal(data, &meta); err != nil {
			continue
		}
		key := strings.TrimSpace(meta.Session)
		if key == "" {
			key = strings.TrimSuffix(entry.Name(), ".json")
			meta.Session = key
		}
		out[key] = meta
	}
	return out, nil
}

// RexSessionInfo represents a single session returned by `rex ls --json`.
type RexSessionInfo struct {
	SessionID string `json:"session_id"`
	Label     string `json:"label"`
}

// FleetRunner abstracts Rex CLI calls for cross-host fleet discovery and send.
type FleetRunner interface {
	ListHosts() ([]string, error)
	ListSessions(host string) ([]RexSessionInfo, error)
	SessionView(host, session string) (rexViewResponse, error)
	BlockMethod(host, session, blockID, method string) ([]byte, error)
	CapturePane(host, session, blockLabel string) (string, error)
	FetchRemoteMeta(host string) (map[string]SessionMeta, error)
	SendToBlock(host, session, blockLabel, message string) error
}

// RemoteHostDiscovery holds session metadata and per-session unread Fleet Board
// counts fetched from a remote host in a single RPC.
type RemoteHostDiscovery struct {
	Meta   map[string]SessionMeta `json:"meta,omitempty"`
	Unread map[string]int         `json:"unread,omitempty"`
}

// RemoteDiscoveryProber is an optional interface implemented by FleetRunner
// implementations that can probe remote session metadata and unread Fleet Board
// counts in a single RPC.
type RemoteDiscoveryProber interface {
	ProbeRemoteHost(host string, sessions []RexSessionInfo) (RemoteHostDiscovery, error)
}

// RemoteBoardIngester is an optional interface implemented by FleetRunner
// implementations that can replicate a FleetBoardMessage to a remote host
// and return its persistence acknowledgement.
type RemoteBoardIngester interface {
	IngestRemoteBoardMessage(host, session string, msg FleetBoardMessage) (FleetBoardAck, error)
}

type rexFleetRunner struct {
	remoteClient *RexRemoteClient
}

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
	timeout := ResolveDurationConfig(nil, "", EnvRexTimeout, DefaultRexTimeout, false, nil)
	args = append(args, "--timeout", timeout.String(), "--autostart=false")
	return args
}

func (r *rexFleetRunner) ListHosts() ([]string, error) {
	timeout := ResolveDurationConfig(nil, "", EnvRexTimeout, DefaultRexTimeout, false, nil)
	cmd := exec.Command("rex", "--timeout", timeout.String(), "--autostart=false", "hosts", "list", "--json")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil, formatRexCmdErr(err, out)
	}
	return parseRexHostsList(out)
}

func parseRexHostsList(data []byte) ([]string, error) {
	var resp struct {
		Hosts []struct {
			Host struct {
				ID        string   `json:"id"`
				Label     string   `json:"label"`
				Endpoints []string `json:"endpoints"`
			} `json:"host"`
			From string `json:"from"`
			Held bool   `json:"held"`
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
		if label == "" || !hasNonEmptyEndpoint(entry.Host.Endpoints) {
			continue
		}
		if _, ok := seen[label]; ok {
			continue
		}
		seen[label] = struct{}{}
		labels = append(labels, label)
	}
	sort.Strings(labels)
	return labels, nil
}

func hasNonEmptyEndpoint(endpoints []string) bool {
	for _, ep := range endpoints {
		if strings.TrimSpace(ep) != "" {
			return true
		}
	}
	return false
}

func (r *rexFleetRunner) ListSessions(host string) ([]RexSessionInfo, error) {
	args := append(r.baseArgs(host), "ls", "--json")
	cmd := exec.Command("rex", args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil, formatRexCmdErr(err, out)
	}
	var resp struct {
		Sessions []RexSessionInfo `json:"sessions"`
	}
	if err := json.Unmarshal(out, &resp); err != nil {
		return nil, fmt.Errorf("parse rex ls: %w", err)
	}
	return resp.Sessions, nil
}

func (r *rexFleetRunner) SessionView(host, session string) (rexViewResponse, error) {
	args := append(r.baseArgs(host), "-s", session, "api", "call", "session.view", "{}")
	cmd := exec.Command("rex", args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return rexViewResponse{}, formatRexCmdErr(err, out)
	}
	var view rexViewResponse
	if err := json.Unmarshal(out, &view); err != nil {
		return rexViewResponse{}, fmt.Errorf("parse session.view: %w", err)
	}
	return view, nil
}

func (r *rexFleetRunner) BlockMethod(host, session, blockID, method string) ([]byte, error) {
	payload, err := json.Marshal(map[string]any{
		"block_id": blockID,
		"method":   method,
		"args":     map[string]any{},
	})
	if err != nil {
		return nil, err
	}
	args := append(r.baseArgs(host), "-s", session, "api", "call", "block.method", "-")
	cmd := exec.Command("rex", args...)
	cmd.Stdin = bytes.NewReader(payload)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil, formatRexCmdErr(err, out)
	}
	return out, nil
}

func (r *rexFleetRunner) CapturePane(host, session, blockLabel string) (string, error) {
	args := append(r.baseArgs(host), "capture", "-s", session, "-b", blockLabel, "--trim")
	cmd := exec.Command("rex", args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return "", formatRexCmdErr(err, out)
	}
	return string(out), nil
}

func (r *rexFleetRunner) FetchRemoteMeta(host string) (map[string]SessionMeta, error) {
	disc, err := r.ProbeRemoteHost(host, nil)
	if err != nil {
		return nil, err
	}
	return disc.Meta, nil
}

const remoteHostProbeScript = `for app in flightdeck bsq; do
state_root="${XDG_STATE_HOME:-$HOME/.local/state}/$app"
if [ -d "$state_root/sessions" ]; then
  for f in "$state_root/sessions"/*.json; do
    [ -f "$f" ] || continue
    printf '===FD_META:%s===\n' "$(basename "$f")"
    cat "$f"
    printf '\n'
  done
fi
if [ -d "$state_root/boards" ]; then
  for f in "$state_root/boards"/*.jsonl; do
    [ -f "$f" ] || continue
    printf '===FD_BOARD:%s===\n' "$(basename "$f")"
    cat "$f"
    printf '\n'
  done
  for d in "$state_root/boards"/*.cursors; do
    [ -d "$d" ] || continue
    bname="$(basename "$d")"
    for cf in "$d"/*.seq; do
      [ -f "$cf" ] || continue
      printf '===FD_CURSOR:%s:%s===\n' "$bname" "$(basename "$cf")"
      cat "$cf"
      printf '\n'
    done
  done
fi
done`

func (r *rexFleetRunner) ProbeRemoteHost(host string, sessions []RexSessionInfo) (RemoteHostDiscovery, error) {
	session := ""
	for _, s := range sessions {
		if label := strings.TrimSpace(s.Label); label != "" {
			session = label
			break
		}
	}
	res, err := r.remote().Run(context.Background(), host, RemoteRunRequest{
		Session: session,
		Command: remoteHostProbeScript,
	})
	if err != nil {
		return RemoteHostDiscovery{}, err
	}
	return parseRemoteHostDiscovery(res.Stdout), nil
}

func parseRemoteHostDiscovery(data []byte) RemoteHostDiscovery {
	disc := RemoteHostDiscovery{
		Meta:   make(map[string]SessionMeta),
		Unread: make(map[string]int),
	}
	boards := make(map[string][]FleetBoardMessage)
	cursors := make(map[string]map[string]int64)

	const (
		secNone = iota
		secMeta
		secBoard
		secCursor
	)
	sectionKind := secNone
	var sectionKey, sectionSub string
	var buf bytes.Buffer

	flush := func() {
		content := strings.TrimSpace(buf.String())
		buf.Reset()
		if content == "" {
			return
		}
		switch sectionKind {
		case secMeta:
			var meta SessionMeta
			if err := json.Unmarshal([]byte(content), &meta); err != nil {
				return
			}
			key := strings.TrimSpace(meta.Session)
			if key == "" {
				key = strings.TrimSuffix(sectionKey, ".json")
				meta.Session = key
			}
			if key != "" {
				disc.Meta[key] = meta
			}
		case secBoard:
			projKey := strings.TrimSuffix(sectionKey, ".jsonl")
			sc := bufio.NewScanner(strings.NewReader(content))
			sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
			for sc.Scan() {
				line := strings.TrimSpace(sc.Text())
				if line == "" {
					continue
				}
				var m FleetBoardMessage
				if err := json.Unmarshal([]byte(line), &m); err == nil {
					boards[projKey] = append(boards[projKey], m)
				}
			}
		case secCursor:
			projKey := strings.TrimSuffix(sectionKey, ".cursors")
			sessKey := strings.TrimSuffix(sectionSub, ".seq")
			if seq, err := strconv.ParseInt(content, 10, 64); err == nil && seq > 0 {
				if cursors[projKey] == nil {
					cursors[projKey] = make(map[string]int64)
				}
				cursors[projKey][sessKey] = seq
			}
		}
	}

	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "===FD_META:") && strings.HasSuffix(line, "===") {
			flush()
			sectionKind = secMeta
			sectionKey = strings.TrimSuffix(strings.TrimPrefix(line, "===FD_META:"), "===")
			sectionSub = ""
			continue
		}
		if strings.HasPrefix(line, "===FD_BOARD:") && strings.HasSuffix(line, "===") {
			flush()
			sectionKind = secBoard
			sectionKey = strings.TrimSuffix(strings.TrimPrefix(line, "===FD_BOARD:"), "===")
			sectionSub = ""
			continue
		}
		if strings.HasPrefix(line, "===FD_CURSOR:") && strings.HasSuffix(line, "===") {
			flush()
			sectionKind = secCursor
			rest := strings.TrimSuffix(strings.TrimPrefix(line, "===FD_CURSOR:"), "===")
			sectionKey, sectionSub, _ = strings.Cut(rest, ":")
			continue
		}
		if sectionKind != secNone {
			buf.WriteString(line)
			buf.WriteByte('\n')
		}
	}
	flush()

	for sessName, meta := range disc.Meta {
		if strings.TrimSpace(meta.Project) == "" {
			continue
		}
		projKey := SanitiseSessionName(meta.Project)
		sessKey := SanitiseSessionName(sessName)
		cursor := cursors[projKey][sessKey]
		unread := 0
		for _, m := range boards[projKey] {
			if m.Seq <= cursor {
				continue
			}
			if m.To == sessName || m.To == "@all" {
				unread++
			}
		}
		disc.Unread[sessName] = unread
	}
	return disc
}

func (r *rexFleetRunner) IngestRemoteBoardMessage(host, session string, msg FleetBoardMessage) (FleetBoardAck, error) {
	payload, err := json.Marshal(msg)
	if err != nil {
		return FleetBoardAck{}, fmt.Errorf("marshal fleet board message: %w", err)
	}
	res, err := r.remote().Run(context.Background(), host, RemoteRunRequest{
		Session: session,
		Command: `PATH="$HOME/.local/bin:$PATH" bsq fleet board --ingest-json -`,
		Stdin:   payload,
	})
	if err != nil {
		return FleetBoardAck{}, err
	}
	var ack FleetBoardAck
	if err := json.Unmarshal(bytes.TrimSpace(res.Stdout), &ack); err != nil {
		return FleetBoardAck{}, fmt.Errorf("parse remote fleet board ack: %w", err)
	}
	if ack.AckedSeq <= 0 {
		return FleetBoardAck{}, fmt.Errorf("invalid remote fleet board ack: seq=%d", ack.AckedSeq)
	}
	if msg.MsgID != "" && ack.MsgID != "" && ack.MsgID != msg.MsgID {
		return FleetBoardAck{}, fmt.Errorf("mismatched fleet board ack msg_id: got %q, want %q", ack.MsgID, msg.MsgID)
	}
	return ack, nil
}

func (r *rexFleetRunner) SendToBlock(host, session, blockLabel, message string) error {
	remote := r.remote()
	timeout := remote.cfg.Timeout
	if timeout <= 0 {
		timeout = ResolveDurationConfig(nil, "", EnvRexTimeout, DefaultRexTimeout, false, nil)
	}

	runRex := func(args []string) error {
		_, err := remote.runWithReconnect(context.Background(), timeout, func(attemptCtx context.Context) ([]byte, error) {
			rawOut, runErr := remote.runner.RunRex(attemptCtx, args)
			if runErr != nil {
				return rawOut, wrapRexRunnerErr(runErr, rawOut)
			}
			return rawOut, nil
		})
		return err
	}

	sendArgs := append(r.baseArgs(host), "send", "-s", session, "-b", blockLabel, "--", message)
	if err := runRex(sendArgs); err != nil {
		return err
	}

	keyArgs := append(r.baseArgs(host), "send-key", "-s", session, "-b", blockLabel, "enter")
	return runRex(keyArgs)
}

func formatRexCmdErr(err error, out []byte) error {
	msg := strings.TrimSpace(string(out))
	if msg != "" {
		return fmt.Errorf("%s", msg)
	}
	return err
}

// FleetSession describes one FlightDeck session discovered on a local or remote Rex host.
type FleetSession struct {
	Host                string     `json:"host"` // "local" or Rex host label
	Session             string     `json:"session"`
	ParentSession       string     `json:"parent_session,omitempty"`
	WindowID            string     `json:"window_id,omitempty"`
	WindowName          string     `json:"window_name,omitempty"`
	OrchestratorBlockID string     `json:"orchestrator_block_id,omitempty"`
	SessionID           string     `json:"session_id,omitempty"`
	Project             string     `json:"project,omitempty"`
	Role                string     `json:"role"` // "orchestrator" or "pm"
	Acorn               string     `json:"acorn,omitempty"`
	Backend             string     `json:"backend,omitempty"`
	Workspace           string     `json:"workspace,omitempty"`
	Repos               []string   `json:"repos,omitempty"`
	MaxParallelBuilders int        `json:"max_parallel_builders,omitempty"`
	State               string     `json:"state"` // approval_needed | error | stalled | working | bg-cmd | waiting | idle
	Stalled             bool       `json:"stalled,omitempty"`
	StalledWorkers      []string   `json:"stalled_workers,omitempty"`
	ActiveWorkers       int        `json:"active_workers"`
	WaitingWorkers      int        `json:"waiting_workers"`
	TotalWorkers        int        `json:"total_workers"`
	OpenPRs             int        `json:"open_prs"`                 // -1 if unknown
	TestsStatus         string     `json:"tests_status,omitempty"`   // PASS | FAIL | TIMEOUT | RUNNING | NONE
	TestsDetail         string     `json:"tests_detail,omitempty"`   // failing package/count hint (e.g. "pkg/foo (+1)")
	TestsLastRun        *time.Time `json:"tests_last_run,omitempty"` // timestamp of last test run, if known
	Escalation          string     `json:"escalation,omitempty"`
	LatestStatus        string     `json:"latest_status,omitempty"`
	UnreadMessages      int        `json:"unread_messages,omitempty"`
	WorktreeCount       int        `json:"worktree_count,omitempty"`
	LocalBranchCount    int        `json:"local_branch_count,omitempty"`
}

// UnreachableHost records a Rex host that failed to respond during discovery.
type UnreachableHost struct {
	Host  string `json:"host"`
	Error string `json:"error"`
}

// FleetReport aggregates discovered FlightDeck sessions across local and remote hosts.
type FleetReport struct {
	Project              string            `json:"project,omitempty"`
	GeneratedAt          time.Time         `json:"generated_at"`
	Sessions             []FleetSession    `json:"sessions"`
	UnreachableHosts     []UnreachableHost `json:"unreachable_hosts,omitempty"`
	Warnings             []string          `json:"warnings,omitempty"`
	LocalPermissionError string            `json:"local_permission_error,omitempty"`
	localErr             error
}

// LocalError returns an error when local fleet discovery was blocked by
// filesystem or socket permissions.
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

// DiscoverFleet scans the local Rex server and (unless LocalOnly) all configured
// remote Rex hosts for FlightDeck sessions, enriching each with metadata, live
// agent/escalation state, PR counts, and test status.
func DiscoverFleet(opts FleetOptions) FleetReport {
	runner := opts.Runner
	if runner == nil {
		runner = &rexFleetRunner{}
	}
	stateDir := opts.StateDir
	if stateDir == "" {
		stateDir = SessionMetaDir()
	}
	brainDir := opts.BrainDir
	if brainDir == "" {
		brainDir = dash.DefaultBrainDir()
	}
	claudeDir := opts.ClaudeDir
	if claudeDir == "" {
		claudeDir = dash.DefaultClaudeDir()
	}

	report := FleetReport{
		Project:     strings.TrimSpace(opts.Project),
		GeneratedAt: time.Now().UTC(),
	}

	hosts := []string{"local"}
	if !opts.LocalOnly {
		remoteHosts, err := runner.ListHosts()
		if err != nil {
			if IsPermissionError(err) {
				report.recordLocalError(err)
			} else {
				report.UnreachableHosts = append(report.UnreachableHosts, UnreachableHost{
					Host:  "hosts",
					Error: err.Error(),
				})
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
	concurrency := int(ResolveInt64Config(0, "", EnvFleetDiscoverConcurrency, DefaultFleetDiscoverConcurrency, nil))
	sem := make(chan struct{}, concurrency)
	var wg sync.WaitGroup
	for idx, host := range hosts {
		wg.Add(1)
		go func(i int, h string) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			sessions, warnings, err := discoverHostSessions(h, runner, stateDir, brainDir, claudeDir)
			if err != nil {
				if h == "local" && IsPermissionError(err) {
					results[i] = hostResult{localErr: err}
					return
				}
				results[i] = hostResult{
					unreachable: &UnreachableHost{Host: h, Error: err.Error()},
				}
				return
			}
			results[i] = hostResult{sessions: sessions, warnings: warnings}
		}(idx, host)
	}
	wg.Wait()

	for _, res := range results {
		if res.localErr != nil {
			report.recordLocalError(res.localErr)
		}
		if res.unreachable != nil {
			report.UnreachableHosts = append(report.UnreachableHosts, *res.unreachable)
		}
		if len(res.warnings) > 0 {
			report.Warnings = append(report.Warnings, res.warnings...)
		}
		for _, s := range res.sessions {
			if report.Project != "" && s.Project != report.Project {
				continue
			}
			report.Sessions = append(report.Sessions, s)
		}
	}
	if len(report.Warnings) > 1 {
		sort.Strings(report.Warnings)
	}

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

func isBSQSessionLabel(label string) bool {
	return IsManagedSessionName(label) || label == "builder"
}

func discoverHostSessions(host string, runner FleetRunner, stateDir, brainDir, claudeDir string) ([]FleetSession, []string, error) {
	rawSessions, err := runner.ListSessions(host)
	if err != nil {
		return nil, nil, err
	}

	var fdSessions []RexSessionInfo
	for _, s := range rawSessions {
		if isBSQSessionLabel(s.Label) {
			fdSessions = append(fdSessions, s)
		}
	}
	if len(fdSessions) == 0 {
		return nil, nil, nil
	}

	var metaMap map[string]SessionMeta
	var remoteUnread map[string]int
	var warnings []string
	if host == "local" {
		metaMap, err = ReadSessionMetaDirErr(stateDir)
		if err != nil {
			return nil, nil, err
		}
	} else if prober, ok := runner.(RemoteDiscoveryProber); ok {
		disc, err := prober.ProbeRemoteHost(host, fdSessions)
		if err != nil {
			warnings = append(warnings, fmt.Sprintf("host %s: remote metadata probe failed: %v", host, err))
			metaMap = map[string]SessionMeta{}
		} else {
			metaMap = disc.Meta
			remoteUnread = disc.Unread
		}
	} else {
		if m, err := runner.FetchRemoteMeta(host); err == nil {
			metaMap = m
		} else {
			warnings = append(warnings, fmt.Sprintf("host %s: remote metadata probe failed: %v", host, err))
			metaMap = map[string]SessionMeta{}
		}
	}

	out := make([]FleetSession, 0, len(fdSessions))
	for _, rs := range fdSessions {
		view, viewErr := runner.SessionView(host, rs.Label)
		if host == "local" && viewErr != nil && IsPermissionError(viewErr) {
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
				winID = view.Windows[0].WindowID
				winLabel = view.Windows[0].Label
			}
			for _, win := range view.Windows {
				for _, layer := range win.Layers {
					for _, blk := range layer.Blocks {
						if blk.Label != "" && blk.BlockID != "" {
							blocks[blk.Label] = blk.BlockID
						}
					}
				}
			}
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

// RexSession returns the Rex session label hosting this fleet member (ParentSession
// for multi-tab project workspaces, or Session for standalone workspaces).
func (s FleetSession) RexSession() string {
	if p := strings.TrimSpace(s.ParentSession); p != "" {
		return p
	}
	return s.Session
}

func discoverWindowSession(
	host string,
	rs RexSessionInfo,
	view rexViewResponse,
	winIdx int,
	metaMap map[string]SessionMeta,
	remoteUnread map[string]int,
	runner FleetRunner,
	brainDir, claudeDir string,
) (FleetSession, error) {
	win := view.Windows[winIdx]
	blocks := map[string]string{}
	for _, layer := range win.Layers {
		for _, blk := range layer.Blocks {
			if blk.Label != "" && blk.BlockID != "" {
				blocks[blk.Label] = blk.BlockID
			}
		}
	}
	hasPMBlocks := blocks["fleet"] != "" || blocks["issues"] != ""
	memberSession := resolveWindowMemberSession(rs.Label, win.WindowID, win.Label, hasPMBlocks, metaMap)
	parentSession := ""
	if memberSession != rs.Label {
		parentSession = rs.Label
	}
	prsTarget := blocks["prs"]
	fs, err := buildDiscoveredFleetSession(host, rs, memberSession, parentSession, win.WindowID, win.Label, blocks, metaMap, remoteUnread, runner, brainDir, claudeDir, prsTarget)
	if err != nil {
		return FleetSession{}, err
	}
	if parentSession != "" && fs.Project == "" {
		if proj, ok := TrimPMSessionPrefix(rs.Label); ok {
			fs.Project = proj
		}
	}
	if parentSession == "" && (fs.Role == "" || fs.Role == "orchestrator") && (hasPMBlocks || IsPMSessionName(rs.Label)) {
		fs.Role = "pm"
	}
	return fs, nil
}

func persistDiscoveredSessionMeta(host, stateDir string, metaMap map[string]SessionMeta, fs FleetSession) {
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
		_ = writeSessionMetaToDir(stateDir, meta)
	}
}

func resolveWindowMemberSession(rexSession, winID, winLabel string, hasPMBlocks bool, metaMap map[string]SessionMeta) string {
	for _, m := range metaMap {
		if m.ParentSession != rexSession {
			continue
		}
		if winID != "" && m.WindowID == winID {
			return m.Session
		}
		if winLabel != "" && m.WindowName == winLabel {
			return m.Session
		}
	}
	if winLabel == rexSession || hasPMBlocks {
		return rexSession
	}
	cand := winLabel
	if cand != "" && !IsManagedSessionName(cand) {
		cand = DefaultSessionPrefix + cand
	}
	if cand != "" {
		if m, ok := metaMap[cand]; ok && (m.ParentSession == "" || m.ParentSession == rexSession) {
			return cand
		}
		return cand
	}
	return rexSession
}

func buildDiscoveredFleetSession(
	host string,
	rs RexSessionInfo,
	memberSession, parentSession, winID, winLabel string,
	blocks map[string]string,
	metaMap map[string]SessionMeta,
	remoteUnread map[string]int,
	runner FleetRunner,
	brainDir, claudeDir, prsTarget string,
) (FleetSession, error) {
	fs := FleetSession{
		Host:                host,
		Session:             memberSession,
		ParentSession:       parentSession,
		WindowID:            winID,
		WindowName:          winLabel,
		OrchestratorBlockID: blocks["orchestrator"],
		SessionID:           rs.SessionID,
		Role:                "orchestrator",
		State:               "idle",
		OpenPRs:             -1,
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

	// Fallback metadata from program_resume_records on agents and fleet blocks.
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
			unread, err := ReadUnreadFleetMessages(fs.Project, fs.Session, false)
			if err != nil {
				if IsPermissionError(err) {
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
		if agentsID := blocks["agents"]; agentsID != "" {
			if raw, err := runner.BlockMethod(host, rs.Label, agentsID, "program_status"); err == nil {
				applyAgentsProgramStatus(&fs, raw)
			}
		} else if fleetID := blocks["fleet"]; fleetID != "" {
			if raw, err := runner.BlockMethod(host, rs.Label, fleetID, "program_status"); err == nil {
				applyAgentsProgramStatus(&fs, raw)
			}
		}
	}

	if host != "local" && (fs.State == "" || fs.State == "idle") {
		if orchID := blocks["orchestrator"]; orchID != "" {
			if raw, err := runner.BlockMethod(host, rs.Label, orchID, "program_status"); err == nil {
				applyOrchProgramStatus(&fs, raw)
			}
		}
	}

	if testsID := blocks["tests"]; testsID != "" {
		if raw, err := runner.BlockMethod(host, rs.Label, testsID, "program_status"); err == nil {
			if status, detail, lastRun := parseTestsProgramStatusInfo(raw); status != "" {
				fs.TestsStatus = status
				fs.TestsDetail = detail
				fs.TestsLastRun = lastRun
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
		fs.Acorn = ResolveAcorn("", fs.Workspace, func(string) string { return "" })
	}
	now := time.Now()
	since := now.Add(-60 * time.Minute)
	var snap dash.Snapshot
	if strings.EqualFold(backend, string(BackendClaude)) {
		// Claude transcripts only scope by workdir, so a Pure PM sharing a repo
		// with an orchestrator must not inherit sibling Claude workers.
		if !strings.EqualFold(fs.Role, "pm") {
			snap = dash.ScanClaude(dash.ClaudeScanOptions{
				ClaudeDir: claudeDir,
				Workdir:   fs.Workspace,
				Acorn:     fs.Acorn,
				Since:     since,
				Now:       now,
			})
		}
	} else {
		snap = dash.ScanBrain(dash.ScanOptions{
			BrainDir:      brainDir,
			Session:       fs.Session,
			Workdir:       fs.Workspace,
			Role:          fs.Role,
			Acorn:         fs.Acorn,
			StrictSession: strings.EqualFold(fs.Role, "pm"),
			Since:         since,
			Now:           now,
		})
	}

	fs.ActiveWorkers = snap.ActiveWorkers
	fs.WaitingWorkers = snap.WaitingWorkers
	fs.TotalWorkers = snap.TotalWorkers
	fs.LatestStatus = strings.TrimSpace(snap.LatestStatus)
	fs.State = deriveFleetSessionState(snap)
	if strings.TrimSpace(fs.Workspace) != "" {
		if wtCount, brCount, err := CountWorktreesAndBranches(fs.Workspace); err == nil {
			fs.WorktreeCount = wtCount
			fs.LocalBranchCount = brCount
		}
	}
	if snap.ActiveEscalation != nil {
		reason := strings.TrimSpace(snap.ActiveEscalation.Reason)
		agent := strings.TrimSpace(snap.ActiveEscalation.Agent)
		if agent != "" && reason != "" {
			fs.Escalation = agent + ": " + reason
		} else if reason != "" {
			fs.Escalation = reason
		} else {
			fs.Escalation = agent
		}
	}
}

func deriveFleetSessionState(snap dash.Snapshot) string {
	if snap.ActiveEscalation != nil {
		return "approval_needed"
	}
	hasError := false
	hasWorking := false
	hasBgCmd := false
	hasWaiting := snap.WaitingWorkers > 0
	for _, a := range snap.Agents {
		if a.State == dash.StateKilled {
			continue
		}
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
	if len(cmd) < 3 {
		return false
	}
	base := filepath.Base(strings.TrimSpace(cmd[0]))
	if !strings.Contains(base, "flightdeck") {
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
	if err := json.Unmarshal(raw, &resp); err != nil || len(resp.Records) == 0 {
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
	if len(rec.Env) > 0 {
		if role := strings.TrimSpace(rec.Env["BSQ_ROLE"]); role != "" && (fs.Role == "" || fs.Role == "orchestrator") {
			fs.Role = role
		}
		if proj := strings.TrimSpace(rec.Env["BSQ_PROJECT"]); proj != "" && fs.Project == "" {
			fs.Project = proj
		}
		if be := strings.TrimSpace(rec.Env["BSQ_BACKEND"]); be != "" && *backend == "" {
			*backend = be
		}
		if acorn := strings.TrimSpace(rec.Env["BSQ_ACORN"]); acorn != "" && fs.Acorn == "" {
			fs.Acorn = acorn
		}
	}
	if isFleetDashCommand(rec.Command) && (fs.Role == "" || fs.Role == "orchestrator") {
		fs.Role = "pm"
	}
	for i := 0; i < len(rec.Command); i++ {
		arg := rec.Command[i]
		if arg == "--project" && i+1 < len(rec.Command) {
			if fs.Project == "" {
				fs.Project = strings.TrimSpace(rec.Command[i+1])
			}
			i++
			continue
		}
		if strings.HasPrefix(arg, "--project=") && fs.Project == "" {
			fs.Project = strings.TrimSpace(strings.TrimPrefix(arg, "--project="))
			continue
		}
		if arg == "--backend" && i+1 < len(rec.Command) {
			if *backend == "" {
				*backend = strings.TrimSpace(rec.Command[i+1])
			}
			i++
			continue
		}
		if strings.HasPrefix(arg, "--backend=") && *backend == "" {
			*backend = strings.TrimSpace(strings.TrimPrefix(arg, "--backend="))
			continue
		}
		if arg == "--role" && i+1 < len(rec.Command) {
			if role := strings.TrimSpace(rec.Command[i+1]); role != "" && (fs.Role == "" || fs.Role == "orchestrator") {
				fs.Role = role
			}
			i++
			continue
		}
		if strings.HasPrefix(arg, "--role=") {
			if role := strings.TrimSpace(strings.TrimPrefix(arg, "--role=")); role != "" && (fs.Role == "" || fs.Role == "orchestrator") {
				fs.Role = role
			}
			continue
		}
		if arg == "--acorn" && i+1 < len(rec.Command) {
			if acorn := strings.TrimSpace(rec.Command[i+1]); acorn != "" && fs.Acorn == "" {
				fs.Acorn = acorn
			}
			i++
			continue
		}
		if strings.HasPrefix(arg, "--acorn=") && fs.Acorn == "" {
			fs.Acorn = strings.TrimSpace(strings.TrimPrefix(arg, "--acorn="))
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
)

func applyAgentsProgramStatus(fs *FleetSession, raw []byte) {
	var resp struct {
		Records []programStatusRecord `json:"records"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return
	}
	var rootState string
	var workerActive, workerWaiting, workerTotal int
	var gotCountsFromRoot bool
	for _, rec := range resp.Records {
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
					fs.ActiveWorkers = n
					gotCountsFromRoot = true
				}
			}
			if m := waitingCountRe.FindStringSubmatch(rec.Msg); len(m) == 2 {
				if n, err := strconv.Atoi(m[1]); err == nil {
					fs.WaitingWorkers = n
					gotCountsFromRoot = true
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
				workerName := strings.TrimPrefix(rec.ID, "cto/")
				if workerName != "" {
					fs.StalledWorkers = append(fs.StalledWorkers, workerName)
				}
			}
		}
	}
	if !gotCountsFromRoot && workerTotal > 0 {
		fs.ActiveWorkers = workerActive
		fs.WaitingWorkers = workerWaiting
		fs.TotalWorkers = workerTotal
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
	var resp struct {
		Records []programStatusRecord `json:"records"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return
	}
	for _, rec := range resp.Records {
		if rec.State == "blocked" {
			fs.State = "approval_needed"
			if fs.Escalation == "" {
				fs.Escalation = strings.TrimSpace(rec.Msg)
			}
			return
		}
		if rec.State == "stalled" {
			fs.Stalled = true
			fs.State = "stalled"
		} else if rec.State == "error" || rec.State == "working" {
			fs.State = rec.State
		}
	}
}

func parseTestsProgramStatus(raw []byte) string {
	status, _, _ := parseTestsProgramStatusInfo(raw)
	return status
}

func parseTestsProgramStatusInfo(raw []byte) (status, detail string, lastRun *time.Time) {
	var resp struct {
		Records []programStatusRecord `json:"records"`
	}
	if err := json.Unmarshal(raw, &resp); err != nil {
		return "", "", nil
	}
	for _, rec := range resp.Records {
		// Accept both "bsq-tests" and legacy "flightdeck-tests" so live sessions
		// running older binaries continue reporting test status during rollout.
		if rec.App != "bsq-tests" && rec.App != "flightdeck-tests" {
			continue
		}
		switch rec.State {
		case "done":
			status = "PASS"
		case "error":
			status = "FAIL"
		case "blocked":
			status = "TIMEOUT"
		case "working":
			status = "RUNNING"
		case "idle":
			status = "NONE"
		default:
			continue
		}

		for _, part := range strings.Split(rec.Title, ";") {
			k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
			if !ok {
				continue
			}
			k = strings.TrimSpace(k)
			v = strings.TrimSpace(v)
			switch k {
			case "at":
				if lastRun == nil {
					if parsed, err := time.Parse(time.RFC3339Nano, v); err == nil {
						t := parsed.UTC()
						lastRun = &t
					}
				}
			case "fail":
				if detail == "" {
					detail = v
				}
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
			detail = summariseFailingPackages(rec.Msg)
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
	Now                time.Time     // defaults to report.GeneratedAt or time.Now()
	StaleAfter         time.Duration // <=0 resolves via ResolveDurationConfig(nil, Workdir, EnvTestsStaleAfter, DefaultTestsStaleAfter, false, Getenv)
	ClockSkewTolerance time.Duration // <=0 resolves via ResolveDurationConfig(nil, Workdir, EnvClockSkewTolerance, DefaultClockSkewTolerance, true, Getenv)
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
		staleAfter = ResolveDurationConfig(nil, workdir, EnvTestsStaleAfter, DefaultTestsStaleAfter, false, getenv)
	}
	if clockSkewTolerance <= 0 {
		clockSkewTolerance = ResolveDurationConfig(nil, workdir, EnvClockSkewTolerance, DefaultClockSkewTolerance, true, getenv)
	}
	return now, staleAfter, clockSkewTolerance
}

func formatRelativeAge(now, then time.Time) string {
	d := now.Sub(then)
	if d < time.Minute {
		return "<1m ago"
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm ago", int(d/time.Minute))
	}
	if d < 24*time.Hour {
		return fmt.Sprintf("%dh ago", int(d/time.Hour))
	}
	return fmt.Sprintf("%dd ago", int(d/(24*time.Hour)))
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

// RenderFleetStatus renders a clean plain-text table for `flightdeck fleet status`.
func RenderFleetStatus(report FleetReport) string {
	return RenderFleetStatusWithOptions(report, FleetStatusRenderOptions{})
}

// RenderFleetStatusWithOptions renders a plain-text table for `flightdeck fleet status`
// with optional verbose test context and configurable staleness thresholds.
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
			if w := len([]rune(tests)); w > testsColW {
				testsColW = w
			}
		}
		testsTexts[i] = tests
	}

	rowFmt := fmt.Sprintf("%%-12s %%-18s %%-14s %%-12s %%-15s %%-8s %%-5s %%-10s %%-%ds %%s\n", testsColW)
	fmt.Fprintf(&b, rowFmt,
		"HOST", "SESSION", "PROJECT", "ROLE", "STATE", "AGENTS", "PRS", "GIT", "TESTS", "STATUS / ALERT")
	for i, s := range report.Sessions {
		proj := s.Project
		if proj == "" {
			proj = "-"
		}
		agents := formatAgentsSummary(s)
		prs := "-"
		if s.OpenPRs >= 0 {
			prs = strconv.Itoa(s.OpenPRs)
		}
		gitSummary := formatFleetGitSummary(s)
		stateText := s.State
		if (s.Stalled || s.State == "stalled") && s.State != "approval_needed" {
			stateText = "STALLED"
		}
		detail := formatStatusOrAlert(s)
		fmt.Fprintf(&b, rowFmt,
			truncateFleetCol(s.Host, 12),
			truncateFleetCol(s.Session, 18),
			truncateFleetCol(proj, 14),
			truncateFleetCol(s.Role, 12),
			truncateFleetCol(stateText, 15),
			agents,
			prs,
			gitSummary,
			testsTexts[i],
			detail,
		)
	}
	writeUnreachablePlain(&b, report.UnreachableHosts)
	writeWarningsPlain(&b, report.Warnings)
	if !opts.RateLimitResetAt.IsZero() {
		fmt.Fprintf(&b, "GitHub: %s\n", FormatRateLimitStatus(opts.RateLimitResetAt))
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
		sessionActive := s.ActiveWorkers + s.WaitingWorkers
		sessionTotal := s.TotalWorkers
		if sessionTotal < sessionActive {
			sessionTotal = sessionActive
		}
		sum.Total += sessionTotal
	}
	sum.Active = sum.Working + sum.Waiting
	return sum
}

// FleetDashRenderOptions configures RenderFleetDashWithOptions.
type FleetDashRenderOptions struct {
	Width              int
	Backend            Backend
	Quota              *dash.QuotaSnapshot
	Now                time.Time
	StaleAfter         time.Duration
	ClockSkewTolerance time.Duration
	Workdir            string
	Getenv             func(string) string
	RateLimitResetAt   time.Time
}

// RenderFleetDash renders a 1-row-per-session ANSI dashboard for `flightdeck fleet dash`.
func RenderFleetDash(report FleetReport, width int) string {
	return RenderFleetDashWithOptions(report, FleetDashRenderOptions{Width: width})
}

// RenderFleetDashWithOptions renders a 1-row-per-session ANSI dashboard with a consolidated
// worker summary header and optional agy quota/burn-rate lines.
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
		testsTexts[i] = txt
		testsStale[i] = stale
		if s.TestsStatus == "FAIL" || s.TestsStatus == "TIMEOUT" {
			if l := len([]rune(txt)); l > 7 && l > maxTestsLen {
				maxTestsLen = l
			}
		}
	}
	if width >= 110 && maxTestsLen > cols.tests {
		targetTests := minInt(maxTestsLen, 26)
		if avail := cols.status - 18; avail > 0 {
			if grow := minInt(targetTests-cols.tests, avail); grow > 0 {
				cols.tests += grow
				cols.status -= grow
			}
		}
	}
	var b strings.Builder
	projLabel := report.Project
	if projLabel == "" {
		projLabel = "all"
	}
	approvals := 0
	totalWT := 0
	totalBR := 0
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
	maxProj := width - len("FLEET    ()") - plainRightLen
	if maxProj >= 3 {
		projLabel = truncateFleetCol(projLabel, maxProj)
	}
	titleLine := fmt.Sprintf("\033[1mFLEET\033[0m  \033[36m%s\033[0m  \033[2m(%s)\033[0m", projLabel, headerRight)
	b.WriteString(dash.ClipVisible(titleLine, width) + "\n")

	summary := AggregateFleetWorkers(report)
	workersLine := formatFleetWorkersLine(summary, width)

	var quotaLines []string
	quotaMaxW := width
	var leftW, rightW int
	sideBySide := false
	if opts.Backend != BackendClaude && opts.Quota != nil {
		if width >= 96 {
			rightW = 46
			leftW = width - 3 - rightW
			quotaMaxW = rightW
			sideBySide = true
		}
		quotaLines = dash.RenderQuotaLinesCompact(opts.Quota, quotaMaxW)
	}

	if len(quotaLines) > 0 && sideBySide {
		for i, ql := range quotaLines {
			left := ""
			if i == 0 {
				left = workersLine
			}
			row := dash.PadVisible(left, leftW) + "\033[2m │ \033[0m" + dash.ClipVisible(ql, rightW)
			b.WriteString(dash.ClipVisible(row, width) + "\n")
		}
	} else {
		b.WriteString(dash.ClipVisible(workersLine, width) + "\n")
		for _, ql := range quotaLines {
			b.WriteString(dash.ClipVisible(ql, width) + "\n")
		}
	}

	b.WriteString("\033[2m" + strings.Repeat("─", minInt(width, 100)) + "\033[0m\n")

	if len(report.Sessions) == 0 {
		b.WriteString("\033[2m" + truncateFleetCol("No active BorderSquirrel sessions.", width) + "\033[0m\n")
	} else {
		rowFmt := fmt.Sprintf("%%-%ds %%-%ds %%-%ds %%-%ds %%-%ds %%-%ds %%-%ds %%s",
			cols.host, cols.session, cols.role, cols.state, cols.agents, cols.prs, cols.tests)
		headerRow := fmt.Sprintf("\033[2m"+rowFmt+"\033[0m",
			truncateFleetCol("HOST", cols.host),
			truncateFleetCol("SESSION", cols.session),
			truncateFleetCol("ROLE", cols.role),
			truncateFleetCol("STATE", cols.state),
			truncateFleetCol("AGENTS", cols.agents),
			truncateFleetCol("PRS", cols.prs),
			truncateFleetCol("TESTS", cols.tests),
			truncateFleetCol("STATUS / ALERT", cols.status),
		)
		b.WriteString(dash.ClipVisible(headerRow, width) + "\n")
		dataFmt := fmt.Sprintf("%%-%ds %%s %%s %%s %%-%ds %%-%ds %%s %%s",
			cols.host, cols.agents, cols.prs)
		for i, s := range report.Sessions {
			agents := truncateFleetCol(formatAgentsSummary(s), cols.agents)
			prs := "-"
			if s.OpenPRs >= 0 {
				prs = strconv.Itoa(s.OpenPRs)
			}
			prs = truncateFleetCol(prs, cols.prs)
			testsDisplay := testsTexts[i]
			extraTestAlert := ""
			if (s.TestsStatus == "FAIL" || s.TestsStatus == "TIMEOUT") &&
				testsDisplay != s.TestsStatus &&
				cols.tests <= 10 &&
				len([]rune(testsDisplay)) > cols.tests {
				if testsStale[i] {
					testsDisplay = s.TestsStatus + "*"
				} else {
					testsDisplay = s.TestsStatus
				}
				extraTestAlert = testsTexts[i]
			}
			effectiveState := s.State
			if (s.Stalled || s.State == "stalled") && s.State != "approval_needed" {
				effectiveState = "stalled"
			}
			stateCell := formatANSIState(effectiveState, cols.state)
			testsCell := formatANSITests(testsDisplay, s.TestsStatus, testsStale[i], cols.tests)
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
			sessionCell := dash.PadVisible(roles.FormatNameANSI(roleBadge, truncateFleetCol(s.Session, cols.session)), cols.session)
			roleCell := dash.PadVisible(roles.FormatBadgeANSI(roleBadge), cols.role)
			dataRow := fmt.Sprintf(dataFmt,
				truncateFleetCol(s.Host, cols.host),
				sessionCell,
				roleCell,
				stateCell,
				agents,
				prs,
				testsCell,
				detail,
			)
			b.WriteString(dash.ClipVisible(dataRow, width) + "\n")
		}
	}

	if names := sortedOfflineHostNames(report.UnreachableHosts); len(names) > 0 {
		offlineLine := truncateFleetCol(fmt.Sprintf("Offline (%d): %s", len(names), strings.Join(names, ", ")), width)
		b.WriteString("\n" + dash.ClipVisible("\033[2m"+offlineLine+"\033[0m", width) + "\n")
	}
	for _, w := range report.Warnings {
		warnLine := truncateFleetCol("Warning: "+w, width)
		b.WriteString(dash.ClipVisible("\033[33m"+warnLine+"\033[0m", width) + "\n")
	}
	if !opts.RateLimitResetAt.IsZero() {
		rlLine := truncateFleetCol("GitHub: "+FormatRateLimitStatus(opts.RateLimitResetAt), width)
		b.WriteString(dash.ClipVisible("\033[33m"+rlLine+"\033[0m", width) + "\n")
	}
	return b.String()
}

func formatFleetWorkersLine(summary FleetWorkerSummary, width int) string {
	workingColour := "\033[2m"
	if summary.Working > 0 {
		workingColour = "\033[32m"
	}
	waitingColour := "\033[2m"
	if summary.Waiting > 0 {
		waitingColour = "\033[33m"
	}
	if width < 60 {
		return fmt.Sprintf("\033[2mWorkers:\033[0m %s%dw\033[0m · %s%d wait\033[0m · \033[1m%d act\033[0m",
			workingColour, summary.Working,
			waitingColour, summary.Waiting,
			summary.Active,
		)
	}
	return fmt.Sprintf("\033[2mWorkers:\033[0m %s%d working\033[0m · %s%d waiting\033[0m · \033[1m%d active\033[0m",
		workingColour, summary.Working,
		waitingColour, summary.Waiting,
		summary.Active,
	)
}

type fleetCols struct {
	host    int
	session int
	role    int
	state   int
	agents  int
	prs     int
	tests   int
	status  int
}

func computeFleetCols(width int) fleetCols {
	if width <= 0 {
		width = 100
	}
	c := fleetCols{
		host:    11,
		session: 18,
		role:    12,
		state:   18,
		agents:  7,
		prs:     4,
		tests:   7,
	}
	const seps = 7
	const minStatus = 16
	fixed := func() int {
		return c.host + c.session + c.role + c.state + c.agents + c.prs + c.tests + seps
	}
	shrink := func(ptr *int, minVal int) {
		over := fixed() + minStatus - width
		if over <= 0 || *ptr <= minVal {
			return
		}
		cut := minInt(over, *ptr-minVal)
		*ptr -= cut
	}
	shrink(&c.host, 7)
	shrink(&c.state, 11)
	shrink(&c.session, 13)
	shrink(&c.tests, 5)
	shrink(&c.agents, 5)
	shrink(&c.prs, 3)
	shrink(&c.role, 8)

	c.status = width - fixed()
	if c.status < 4 {
		c.status = 4
	}
	return c
}

func writeUnreachablePlain(b *strings.Builder, hosts []UnreachableHost) {
	names := sortedOfflineHostNames(hosts)
	if len(names) == 0 {
		return
	}
	fmt.Fprintf(b, "\nOffline (%d): %s\n", len(names), strings.Join(names, ", "))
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
		if s.Escalation != "" {
			base = "▲ APPROVAL NEEDED: " + s.Escalation
		} else {
			base = "▲ APPROVAL NEEDED"
		}
	} else if s.Stalled || s.State == "stalled" {
		badge := "STALLED"
		if len(s.StalledWorkers) > 0 {
			badge = "STALLED (" + strings.Join(s.StalledWorkers, ", ") + ")"
		}
		if s.LatestStatus != "" {
			base = badge + " · " + singleLineSummary(s.LatestStatus, 50)
		} else {
			base = badge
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
	label := state
	var colour string
	switch state {
	case "approval_needed":
		label = "▲ APPROVAL NEEDED"
		colour = "\033[1;31m"
	case "stalled":
		label = "STALLED"
		colour = "\033[1;31m"
	case "error":
		colour = "\033[31m"
	case "working", "bg-cmd":
		colour = "\033[32m"
	case "waiting":
		colour = "\033[33m"
	default:
		colour = "\033[2m"
	}
	padded := padVisible(truncateFleetCol(label, width), width)
	return colour + padded + "\033[0m"
}

func formatANSITests(display, status string, stale bool, width int) string {
	padded := padVisible(truncateFleetCol(display, width), width)
	switch status {
	case "PASS":
		return "\033[32m" + padded + "\033[0m"
	case "FAIL":
		if stale {
			return "\033[2;31m" + padded + "\033[0m"
		}
		return "\033[31m" + padded + "\033[0m"
	case "TIMEOUT":
		if stale {
			return "\033[2;33m" + padded + "\033[0m"
		}
		return "\033[33m" + padded + "\033[0m"
	case "RUNNING":
		return "\033[36m" + padded + "\033[0m"
	default:
		return "\033[2m" + padded + "\033[0m"
	}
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
	s = strings.Join(strings.Fields(s), " ")
	return truncateFleetCol(s, max)
}

func minInt(a, b int) int {
	if a < b {
		return a
	}
	return b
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
	ForceWake    bool   // --wake: post to board AND force wake-up injection even if working or non-dispatch
	DisableWake  bool   // --no-wake: post to board only, never auto-wake
	Workdir      string // directory used for bsq.env lookup (defaults to target.Workspace for local targets, or ".")
	Runner       FleetRunner
	RemoteClient *RexRemoteClient // optional; used for remote board replication when Runner does not implement RemoteBoardIngester
	StateDir     string
	BoardDir     string
	Getenv       func(string) string
}

// FleetSend delivers a message to a live FlightDeck session, strictly enforcing
// that the target session belongs to opts.Project. By default (Direct == false)
// it appends to the shared project Fleet Board so the user's orchestrator prompt
// is never clobbered; when Direct is true it injects directly into the terminal.
// For board-backed [dispatch] messages to idle or waiting sessions, it also
// injects a lightweight wake-up prompt unless disabled via DisableWake or
// FLIGHTDECK_FLEET_AUTO_WAKE.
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
	if err := ValidateProjectName(project); err != nil {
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

	report := DiscoverFleet(FleetOptions{
		Project:   project,
		LocalOnly: opts.Host == "local",
		Runner:    runner,
		StateDir:  opts.StateDir,
	})
	if err := report.LocalError(); err != nil {
		return err
	}

	var matches []FleetSession
	for _, s := range report.Sessions {
		if s.Session != session {
			continue
		}
		if opts.Host != "" && s.Host != opts.Host {
			continue
		}
		matches = append(matches, s)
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

	getenv := opts.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	from := strings.TrimSpace(opts.From)
	if from == "" {
		from = ResolveSessionEnv(getenv)
	}
	if from == "" {
		from = "unknown"
	}

	boardDir := strings.TrimSpace(opts.BoardDir)
	if boardDir == "" {
		if strings.TrimSpace(opts.StateDir) != "" {
			boardDir = filepath.Join(opts.StateDir, "boards")
		} else {
			var err error
			boardDir, err = FleetBoardDir(getenv)
			if err != nil {
				return err
			}
		}
	}
	posted, _, err := ingestFleetMessageInDir(boardDir, FleetBoardMessage{
		MsgID:      generateFleetMsgID(),
		OriginHost: "local",
		TS:         time.Now().UTC().Format(time.RFC3339),
		Project:    project,
		From:       from,
		To:         target.Session,
		Text:       opts.Message,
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
		maxRetries := int(ResolveInt64Config(0, workdir, EnvBoardMaxRetries, DefaultBoardMaxRetries, getenv))
		if maxRetries < 0 {
			maxRetries = 0
		}
		var ingester RemoteBoardIngester
		if rbi, ok := runner.(RemoteBoardIngester); ok {
			ingester = rbi
		} else {
			ingester = &rexFleetRunner{remoteClient: opts.RemoteClient}
		}
		var ack FleetBoardAck
		var repErr error
		for attempt := 0; attempt <= maxRetries; attempt++ {
			ack, repErr = ingester.IngestRemoteBoardMessage(target.Host, rexSession, posted)
			if repErr == nil {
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
		if err := markFleetMessageAckedInDir(boardDir, project, posted.MsgID, ackedAt); err != nil {
			return err
		}
	}

	var wakeClaim fleetWakeClaimResult
	shouldWake := false
	if !opts.DisableWake {
		autoWake := opts.ForceWake || (ResolveBoolConfig(nil, workdir, EnvFleetAutoWake, DefaultFleetAutoWake, getenv) && IsHighSignalFleetMessage(opts.Message))
		if autoWake && isOrchestratorPromptReady(runner, target, rexSession, blockTarget) {
			debounceStateDir := strings.TrimSpace(opts.StateDir)
			if debounceStateDir == "" {
				debounceStateDir = StateRootDir(getenv)
			}
			claim, claimErr := tryClaimFleetWakeLocked(
				debounceStateDir,
				project,
				target.Session,
				posted.Seq,
				time.Now().UTC(),
				DefaultFleetWakeDebounce,
				DefaultFleetRewakeCooldown,
				opts.ForceWake,
			)
			if claimErr != nil {
				if IsPermissionError(claimErr) {
					return claimErr
				}
			} else if claim.Claimed {
				wakeClaim = claim
				shouldWake = true
			}
		}
	}

	if shouldWake {
		wakePrompt := FormatFleetWakePrompt(posted)
		if err := runner.SendToBlock(target.Host, rexSession, blockTarget, wakePrompt); err != nil {
			rollbackFleetWakeClaim(wakeClaim)
			return fmt.Errorf("posted #%d to Fleet Board, but wake failed: %w", posted.Seq, err)
		}
	}
	return nil
}

// resolveOrchestratorBlockTarget returns the exact Rex block ID for target's
// orchestrator pane. When target.OrchestratorBlockID is empty (e.g. legacy
// session metadata) and the Rex session has multiple "orchestrator" blocks across
// tabs, it inspects the live session view to match target's tab deterministically,
// falling back to "orchestrator" only when a single block exists or lookup fails.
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
		windowID    string
		label       string
		orchBlockID string
		hasPMBlocks bool
	}
	var candidates []orchWindow
	for _, win := range view.Windows {
		var orchID string
		var hasPM bool
		for _, layer := range win.Layers {
			for _, blk := range layer.Blocks {
				switch blk.Label {
				case "orchestrator":
					if orchID == "" && blk.BlockID != "" {
						orchID = blk.BlockID
					}
				case "fleet", "issues":
					hasPM = true
				}
			}
		}
		if orchID != "" {
			candidates = append(candidates, orchWindow{
				windowID:    win.WindowID,
				label:       win.Label,
				orchBlockID: orchID,
				hasPMBlocks: hasPM,
			})
		}
	}
	if len(candidates) == 0 {
		return "orchestrator"
	}
	if len(candidates) == 1 {
		return candidates[0].orchBlockID
	}

	// Multiple orchestrator blocks exist across tabs: match deterministically.
	if winID := strings.TrimSpace(target.WindowID); winID != "" {
		var matched []string
		for _, c := range candidates {
			if c.windowID == winID {
				matched = append(matched, c.orchBlockID)
			}
		}
		if len(matched) == 1 {
			return matched[0]
		}
	}
	if winName := strings.TrimSpace(target.WindowName); winName != "" {
		var matched []string
		for _, c := range candidates {
			if c.label == winName {
				matched = append(matched, c.orchBlockID)
			}
		}
		if len(matched) == 1 {
			return matched[0]
		}
	}
	if strings.TrimSpace(target.ParentSession) == "" {
		var matched []string
		for _, c := range candidates {
			if c.label == rexSession || c.label == target.Session {
				matched = append(matched, c.orchBlockID)
			}
		}
		if len(matched) == 1 {
			return matched[0]
		}
		matched = matched[:0]
		for _, c := range candidates {
			if c.hasPMBlocks {
				matched = append(matched, c.orchBlockID)
			}
		}
		if len(matched) == 1 {
			return matched[0]
		}
	} else {
		trimmed := TrimManagedSessionPrefix(target.Session)
		var matched []string
		for _, c := range candidates {
			if c.label == target.Session || (trimmed != "" && c.label == trimmed) {
				matched = append(matched, c.orchBlockID)
			}
		}
		if len(matched) == 1 {
			return matched[0]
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
	Events            <-chan RexEvent // optional direct event stream (used when EventHub is nil)
	ImmediateTrigger  <-chan struct{} // e.g. SIGWINCH
	Render            func(ctx context.Context) error
}

// RunFleetDash executes the fleet dashboard refresh loop, waking immediately on
// cross-host Rex events (via EventHub or Events) with a slow safety-net
// reconciliation interval and automatic polling fallback when streams are
// unavailable.
func RunFleetDash(ctx context.Context, opts FleetDashOptions) error {
	if opts.Render == nil {
		return nil
	}
	if opts.Once {
		return opts.Render(ctx)
	}

	pollInterval := opts.Interval
	if pollInterval <= 0 {
		pollInterval = DefaultFleetDashInterval
	}
	pollInterval = JitteredInterval(pollInterval, 0.15)
	reconcile := opts.ReconcileInterval
	if reconcile <= 0 {
		reconcile = dash.DefaultReconcileInterval
	}
	if pollInterval > reconcile {
		reconcile = pollInterval
	}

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
					if ev.Kind == RexEventStreamError {
						hostHealthy[ev.Host] = false
					} else {
						hostHealthy[ev.Host] = true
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
