package flightdeck

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/dash"
)

// FleetRetroRunner abstracts remote `flightdeck retro` invocation over Rex.
type FleetRetroRunner interface {
	CollectRemoteRetro(host, session, workdir, backend string, last int) (RetroReport, error)
}

type remoteRetroRunner struct {
	client *RexRemoteClient
}

func (r *remoteRetroRunner) CollectRemoteRetro(host, session, workdir, backend string, last int) (RetroReport, error) {
	return collectRemoteRetroWithClient(r.client, host, session, workdir, backend, last)
}

func (r *rexFleetRunner) CollectRemoteRetro(host, session, workdir, backend string, last int) (RetroReport, error) {
	return collectRemoteRetroWithClient(nil, host, session, workdir, backend, last)
}

func collectRemoteRetroWithClient(client *RexRemoteClient, host, session, workdir, backend string, last int) (RetroReport, error) {
	if last <= 0 {
		last = int(ResolveInt64Config(0, workdir, EnvRetroLast, DefaultRetroLast, nil))
	}
	if client == nil {
		client = NewRexRemoteClient(RexRemoteOptions{
			Config: ResolveRexRemoteConfig(workdir, RexRemoteConfig{}, nil),
		})
	}

	ctx := context.Background()
	cmd := buildRemoteRetroCommand(workdir, backend, last, true)
	res, err := client.Run(ctx, host, RemoteRunRequest{
		Session: session,
		Command: cmd,
	})
	if err != nil && isUnsupportedJSONLFlagError(err) {
		fallbackCmd := buildRemoteRetroCommand(workdir, backend, last, false)
		res, err = client.Run(ctx, host, RemoteRunRequest{
			Session: session,
			Command: fallbackCmd,
		})
	}
	if err != nil {
		return RetroReport{}, fmt.Errorf("remote retro on %s: %w", host, err)
	}

	report, err := ParseRetroStream(bytes.NewReader(res.Stdout))
	if err != nil {
		return RetroReport{}, fmt.Errorf("parse remote retro from %s: %w", host, err)
	}
	return report, nil
}

func buildRemoteRetroCommand(workdir, backend string, last int, jsonl bool) string {
	formatFlag := "--json"
	if jsonl {
		formatFlag = "--jsonl"
	}
	cmdParts := []string{"flightdeck", "retro", "--last", strconv.Itoa(last), formatFlag}
	if strings.TrimSpace(workdir) != "" {
		cmdParts = append(cmdParts, "--cwd", shellQuotePosix(workdir))
	} else {
		cmdParts = append(cmdParts, "--all")
	}
	if strings.TrimSpace(backend) != "" {
		cmdParts = append(cmdParts, "--backend", shellQuotePosix(backend))
	}
	return strings.Join(cmdParts, " ")
}

func isUnsupportedJSONLFlagError(err error) bool {
	var cmdErr *RemoteCommandError
	if !errors.As(err, &cmdErr) {
		return false
	}
	lower := strings.ToLower(string(cmdErr.Stderr))
	return strings.Contains(lower, "jsonl") ||
		strings.Contains(lower, "unknown flag") ||
		strings.Contains(lower, "not defined") ||
		strings.Contains(lower, "unrecognized")
}

type retroStreamRecord struct {
	Type        string      `json:"type"`
	GeneratedAt time.Time   `json:"generated_at,omitempty"`
	Backend     string      `json:"backend,omitempty"`
	Workdir     string      `json:"workdir,omitempty"`
	Swarm       *RetroSwarm `json:"swarm,omitempty"`
}

// FormatRetroJSONL encodes report as streaming JSON Lines (one summary record
// followed by one record per swarm).
func FormatRetroJSONL(report RetroReport, w io.Writer) error {
	if w == nil {
		return errors.New("output writer is required")
	}
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(retroStreamRecord{
		Type:        "summary",
		GeneratedAt: report.GeneratedAt,
		Backend:     report.Backend,
		Workdir:     report.Workdir,
	}); err != nil {
		return fmt.Errorf("encode retro summary line: %w", err)
	}
	for i := range report.Swarms {
		sw := report.Swarms[i]
		if err := enc.Encode(retroStreamRecord{
			Type:  "swarm",
			Swarm: &sw,
		}); err != nil {
			return fmt.Errorf("encode retro swarm line %d: %w", i, err)
		}
	}
	return nil
}

// ParseRetroStream parses either a streaming JSONL retro payload or a
// backwards-compatible single-JSON RetroReport payload.
func ParseRetroStream(r io.Reader) (RetroReport, error) {
	if r == nil {
		return RetroReport{}, errors.New("input reader is required")
	}
	raw, err := io.ReadAll(r)
	if err != nil {
		return RetroReport{}, fmt.Errorf("read retro stream: %w", err)
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return RetroReport{}, errors.New("empty retro stream")
	}

	var lines []string
	scanner := bufio.NewScanner(bytes.NewReader(trimmed))
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line != "" {
			lines = append(lines, line)
		}
	}
	if err := scanner.Err(); err != nil {
		return RetroReport{}, fmt.Errorf("scan retro stream: %w", err)
	}

	// Single-line payload: distinguish a JSONL record from a legacy RetroReport.
	if len(lines) == 1 {
		var probe struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal([]byte(lines[0]), &probe); err == nil && (probe.Type == "summary" || probe.Type == "swarm") {
			return parseRetroJSONLLines(lines)
		}
		var report RetroReport
		if err := json.Unmarshal(trimmed, &report); err != nil {
			return RetroReport{}, err
		}
		return report, nil
	}

	// Multi-line payload: if line 0 is a complete JSON object, parse as JSONL;
	// otherwise treat it as a pretty-printed single RetroReport JSON object.
	if json.Valid([]byte(lines[0])) {
		return parseRetroJSONLLines(lines)
	}
	var report RetroReport
	if err := json.Unmarshal(trimmed, &report); err != nil {
		return RetroReport{}, err
	}
	return report, nil
}

func parseRetroJSONLLines(lines []string) (RetroReport, error) {
	report := RetroReport{
		Swarms: []RetroSwarm{},
	}
	for i, line := range lines {
		var rec retroStreamRecord
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			return RetroReport{}, fmt.Errorf("parse retro JSONL line %d: %w", i+1, err)
		}
		switch rec.Type {
		case "summary":
			if !rec.GeneratedAt.IsZero() {
				report.GeneratedAt = rec.GeneratedAt
			}
			if rec.Backend != "" {
				report.Backend = rec.Backend
			}
			if rec.Workdir != "" {
				report.Workdir = rec.Workdir
			}
		case "swarm":
			if rec.Swarm != nil {
				report.Swarms = append(report.Swarms, *rec.Swarm)
			}
		case "":
			// Tolerate bare RetroSwarm or RetroReport lines if emitted without type.
			var sw RetroSwarm
			if err := json.Unmarshal([]byte(line), &sw); err == nil && sw.CoordConvID != "" {
				report.Swarms = append(report.Swarms, sw)
				continue
			}
			var legacy RetroReport
			if err := json.Unmarshal([]byte(line), &legacy); err == nil && (len(legacy.Swarms) > 0 || !legacy.GeneratedAt.IsZero()) {
				return legacy, nil
			}
			return RetroReport{}, fmt.Errorf("parse retro JSONL line %d: missing record type", i+1)
		default:
			return RetroReport{}, fmt.Errorf("parse retro JSONL line %d: unknown record type %q", i+1, rec.Type)
		}
	}
	return report, nil
}

func shellQuotePosix(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
}

// isCTOName reports whether name matches ^cto(-\d+)?$ (case-insensitive).
func isCTOName(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	if lower == "cto" {
		return true
	}
	if !strings.HasPrefix(lower, "cto-") {
		return false
	}
	suffix := strings.TrimPrefix(lower, "cto-")
	if suffix == "" {
		return false
	}
	for i := 0; i < len(suffix); i++ {
		if suffix[i] < '0' || suffix[i] > '9' {
			return false
		}
	}
	return true
}

// FleetRetroOptions configures CollectFleetRetro.
type FleetRetroOptions struct {
	Project      string
	Last         int
	LocalOnly    bool
	Runner       FleetRunner
	RetroRunner  FleetRetroRunner
	RemoteClient *RexRemoteClient
	StateDir     string
	BrainDir     string
	ClaudeDir    string
}

// FleetRetroSession captures aggregated retro telemetry for one project session.
type FleetRetroSession struct {
	Host        string       `json:"host"`
	Session     string       `json:"session"`
	Role        string       `json:"role"`
	Backend     string       `json:"backend,omitempty"`
	Workspace   string       `json:"workspace,omitempty"`
	Swarms      []RetroSwarm `json:"swarms"`
	SwarmCount  int          `json:"swarm_count"`
	Tools       int          `json:"tools"`
	Errors      int          `json:"errors"`
	CachePct    int          `json:"cache_pct"`
	PeakCTOCtx  int64        `json:"peak_cto_ctx"`
	Compactions     int          `json:"compactions"`
	Flags           []string     `json:"flags,omitempty"`
	ReadOnlyInherit []string     `json:"read_only_inherit,omitempty"`
	Error           string       `json:"error,omitempty"`
}

// FleetBoardTelemetry summarises Fleet Board communication for a project.
type FleetBoardTelemetry struct {
	TotalMessages int `json:"total_messages"`
	PMDispatches  int `json:"pm_dispatches"`
	DoneCount     int `json:"done_count"`
	StatusCount   int `json:"status_count"`
	BlockedCount  int `json:"blocked_count"`
	UnreadForPM   int `json:"unread_for_pm"`
}

// FleetRetroRollup holds cross-project totals and averages across all sessions.
type FleetRetroRollup struct {
	TotalSessions    int      `json:"total_sessions"`
	TotalSwarms      int      `json:"total_swarms"`
	TotalTools       int      `json:"total_tools"`
	TotalErrors      int      `json:"total_errors"`
	TotalCompactions int      `json:"total_compactions"`
	CachePct         int      `json:"cache_pct"`
	PeakCTOContext   int64    `json:"peak_cto_context"`
	Flags            []string `json:"flags,omitempty"`
}

// FleetRetroReport is the cross-project retro payload for `flightdeck fleet retro`.
type FleetRetroReport struct {
	Project          string              `json:"project"`
	GeneratedAt      time.Time           `json:"generated_at"`
	Last             int                 `json:"last"`
	Sessions         []FleetRetroSession `json:"sessions"`
	Board            FleetBoardTelemetry `json:"board"`
	Rollup           FleetRetroRollup    `json:"rollup"`
	UnreachableHosts []UnreachableHost   `json:"unreachable_hosts,omitempty"`
}

// CollectFleetRetro discovers all sessions in opts.Project across local and
// reachable remote Rex hosts, collects workspace-scoped retro telemetry for
// each CoS session (keeping Pure PM rows isolated), aggregates Fleet Board
// communication counts, and computes cross-project rollups.
func CollectFleetRetro(opts FleetRetroOptions) (FleetRetroReport, error) {
	project := strings.TrimSpace(opts.Project)
	if project == "" {
		return FleetRetroReport{}, errors.New("project is required (pass --project, set FLIGHTDECK_PROJECT, or configure .flightdeck.env)")
	}
	if err := ValidateProjectName(project); err != nil {
		return FleetRetroReport{}, err
	}

	last := opts.Last
	if last <= 0 {
		last = int(ResolveInt64Config(0, "", EnvRetroLast, DefaultRetroLast, nil))
	}

	runner := opts.Runner
	if runner == nil {
		runner = &rexFleetRunner{}
	}
	retroRunner := opts.RetroRunner
	if retroRunner == nil {
		if opts.RemoteClient != nil {
			retroRunner = &remoteRetroRunner{client: opts.RemoteClient}
		} else if rr, ok := runner.(FleetRetroRunner); ok {
			retroRunner = rr
		} else {
			retroRunner = &rexFleetRunner{}
		}
	}

	brainDir := opts.BrainDir
	if brainDir == "" {
		brainDir = dash.DefaultBrainDir()
	}
	claudeDir := opts.ClaudeDir
	if claudeDir == "" {
		claudeDir = dash.DefaultClaudeDir()
	}

	fleetReport := DiscoverFleet(FleetOptions{
		Project:   project,
		LocalOnly: opts.LocalOnly,
		Runner:    runner,
		StateDir:  opts.StateDir,
		BrainDir:  brainDir,
		ClaudeDir: claudeDir,
	})

	report := FleetRetroReport{
		Project:          project,
		GeneratedAt:      time.Now().UTC(),
		Last:             last,
		Sessions:         make([]FleetRetroSession, 0, len(fleetReport.Sessions)),
		UnreachableHosts: fleetReport.UnreachableHosts,
	}

	var totalIn, totalCache int64
	rollupFlags := make(map[string]struct{})

	for _, fs := range fleetReport.Sessions {
		entry := FleetRetroSession{
			Host:      fs.Host,
			Session:   fs.Session,
			Role:      fs.Role,
			Backend:   fs.Backend,
			Workspace: fs.Workspace,
			Swarms:    []RetroSwarm{},
		}

		if strings.EqualFold(fs.Role, "pm") {
			// Pure PM runs no coding swarms; check role adherence strictly by
			// coordinator transcript session/role so sibling orchestrator swarms
			// sharing the Master workspace never trigger a false positive.
			if fs.TotalWorkers > 0 || fs.ActiveWorkers > 0 {
				entry.Flags = append(entry.Flags, "pm-spawned-workers")
			} else if !strings.EqualFold(fs.Backend, string(BackendClaude)) {
				if fs.Host == "local" {
					pmSwarms, err := CollectRetroWithOptions(brainDir, RetroOptions{
						Last:          last,
						All:           true,
						Session:       fs.Session,
						Role:          "pm",
						StrictSession: true,
					})
					if err == nil && hasPMWorkers(pmSwarms) {
						entry.Flags = append(entry.Flags, "pm-spawned-workers")
					}
				} else {
					remote, err := retroRunner.CollectRemoteRetro(fs.Host, fs.Session, "", fs.Backend, last)
					if err == nil && hasPMWorkers(remote.Swarms) {
						entry.Flags = append(entry.Flags, "pm-spawned-workers")
					}
				}
			}
		} else {
			var swarms []RetroSwarm
			var err error
			if fs.Host == "local" {
				if strings.TrimSpace(fs.Workspace) != "" {
					retroOpts := RetroOptions{
						Last:    last,
						Workdir: fs.Workspace,
						Session: fs.Session,
						Role:    fs.Role,
					}
					if strings.EqualFold(fs.Backend, string(BackendClaude)) {
						swarms, err = CollectRetroClaudeWithOptions(claudeDir, retroOpts)
					} else {
						swarms, err = CollectRetroWithOptions(brainDir, retroOpts)
					}
				}
			} else {
				var remote RetroReport
				remote, err = retroRunner.CollectRemoteRetro(fs.Host, fs.Session, fs.Workspace, fs.Backend, last)
				if err == nil {
					swarms = remote.Swarms
				}
			}
			if err != nil {
				entry.Error = err.Error()
			} else if len(swarms) > 0 {
				entry.Swarms = swarms
			}
		}

		var sessIn, sessCache int64
		sessFlags := make(map[string]struct{})
		roInherit := make(map[string]struct{})
		for _, fl := range entry.Flags {
			sessFlags[fl] = struct{}{}
		}
		for _, sw := range entry.Swarms {
			for _, ag := range sw.Agents {
				entry.Tools += ag.Tools
				entry.Errors += ag.Errors
				entry.Compactions += ag.Compactions
				sessIn += ag.InputTokens
				sessCache += ag.CacheReadTokens
				if strings.EqualFold(ag.Role, "cto") || isCTOName(ag.Name) {
					if ag.PeakContext > entry.PeakCTOCtx {
						entry.PeakCTOCtx = ag.PeakContext
					}
				}
				for _, fl := range ag.Flags {
					sessFlags[fl] = struct{}{}
				}
				if isReadOnlyInheritAgent(ag) && ag.Name != "" {
					roInherit[ag.Name] = struct{}{}
				}
			}
		}
		entry.SwarmCount = len(entry.Swarms)
		if sessIn+sessCache > 0 {
			entry.CachePct = int((sessCache * 100) / (sessIn + sessCache))
		}
		if len(sessFlags) > 0 {
			entry.Flags = make([]string, 0, len(sessFlags))
			for fl := range sessFlags {
				entry.Flags = append(entry.Flags, fl)
				rollupFlags[fl] = struct{}{}
			}
			sort.Strings(entry.Flags)
		}
		if len(roInherit) > 0 {
			entry.ReadOnlyInherit = make([]string, 0, len(roInherit))
			for name := range roInherit {
				entry.ReadOnlyInherit = append(entry.ReadOnlyInherit, name)
			}
			sort.Strings(entry.ReadOnlyInherit)
		}

		totalIn += sessIn
		totalCache += sessCache
		report.Rollup.TotalSwarms += entry.SwarmCount
		report.Rollup.TotalTools += entry.Tools
		report.Rollup.TotalErrors += entry.Errors
		report.Rollup.TotalCompactions += entry.Compactions
		if entry.PeakCTOCtx > report.Rollup.PeakCTOContext {
			report.Rollup.PeakCTOContext = entry.PeakCTOCtx
		}
		report.Sessions = append(report.Sessions, entry)
	}

	report.Rollup.TotalSessions = len(report.Sessions)
	if totalIn+totalCache > 0 {
		report.Rollup.CachePct = int((totalCache * 100) / (totalIn + totalCache))
	}
	if len(rollupFlags) > 0 {
		report.Rollup.Flags = make([]string, 0, len(rollupFlags))
		for fl := range rollupFlags {
			report.Rollup.Flags = append(report.Rollup.Flags, fl)
		}
		sort.Strings(report.Rollup.Flags)
	}

	report.Board = collectFleetBoardTelemetry(project)
	return report, nil
}

func collectFleetBoardTelemetry(project string) FleetBoardTelemetry {
	var bt FleetBoardTelemetry
	msgs, err := ReadFleetMessages(project, 0, "")
	if err == nil {
		bt.TotalMessages = len(msgs)
		pmName := "FD-PM-" + project
		for _, m := range msgs {
			if strings.EqualFold(m.From, pmName) {
				bt.PMDispatches++
			}
			lower := strings.ToLower(m.Text)
			if strings.Contains(lower, "[done]") {
				bt.DoneCount++
			}
			if strings.Contains(lower, "[status]") {
				bt.StatusCount++
			}
			if strings.Contains(lower, "[blocked]") || strings.Contains(lower, "[escalate]") {
				bt.BlockedCount++
			}
		}
	}
	if unread, err := ReadUnreadFleetMessages(project, "FD-PM-"+project, false); err == nil {
		bt.UnreadForPM = len(unread)
	}
	return bt
}

// FleetRetroRenderOptions configures RenderFleetRetroWithOptions.
type FleetRetroRenderOptions struct {
	Verbose bool
}

// RenderFleetRetro formats a FleetRetroReport as a concise Markdown executive summary.
func RenderFleetRetro(report FleetRetroReport) string {
	return RenderFleetRetroWithOptions(report, FleetRetroRenderOptions{})
}

// RenderFleetRetroWithOptions formats a FleetRetroReport as a concise Markdown executive summary.
func RenderFleetRetroWithOptions(report FleetRetroReport, opts FleetRetroRenderOptions) string {
	var b strings.Builder

	fmt.Fprintf(&b, "## FLEET RETRO — %s\n\n", report.Project)
	fmt.Fprintf(&b, "Generated: %s | Scope: last %d swarm(s)/session\n\n",
		report.GeneratedAt.UTC().Format("2006-01-02 15:04 UTC"),
		report.Last,
	)

	r := report.Rollup
	fmt.Fprintf(&b, "**Rollup:** %d sessions | %d swarms | %d tools | %d errors | %d%% cache | peak CTO ctx %s | %d compactions\n\n",
		r.TotalSessions,
		r.TotalSwarms,
		r.TotalTools,
		r.TotalErrors,
		r.CachePct,
		formatRetroTokens(r.PeakCTOContext),
		r.TotalCompactions,
	)

	b.WriteString("### Per-Session Summary\n\n")
	if len(report.Sessions) == 0 {
		b.WriteString("_No sessions discovered for this project._\n\n")
	} else {
		b.WriteString("| Session | Host | Role | Swarms | Tools | Errors | Cache % | Peak CTO ctx | Compactions | Flags |\n")
		b.WriteString("| --- | --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | --- |\n")
		for _, s := range report.Sessions {
			flagsStr := "-"
			if len(s.Flags) > 0 {
				flagsStr = strings.Join(s.Flags, ", ")
			}
			if s.Error != "" {
				if flagsStr == "-" {
					flagsStr = "error"
				} else {
					flagsStr += ", error"
				}
			}
			fmt.Fprintf(&b, "| %s | %s | %s | %d | %d | %d | %d%% | %s | %d | %s |\n",
				s.Session,
				s.Host,
				s.Role,
				s.SwarmCount,
				s.Tools,
				s.Errors,
				s.CachePct,
				formatRetroTokens(s.PeakCTOCtx),
				s.Compactions,
				flagsStr,
			)
		}
		b.WriteString("\n")
	}

	b.WriteString("### Fleet Board Telemetry\n\n")
	fmt.Fprintf(&b, "Total: %d msgs | PM dispatches: %d | [done]: %d | [status]: %d | [blocked]/[escalate]: %d | Unread (PM): %d\n",
		report.Board.TotalMessages,
		report.Board.PMDispatches,
		report.Board.DoneCount,
		report.Board.StatusCount,
		report.Board.BlockedCount,
		report.Board.UnreadForPM,
	)

	var anomalies []string
	for _, s := range report.Sessions {
		if len(s.Flags) > 0 {
			anomalies = append(anomalies, fmt.Sprintf("- `%s` (%s): %s", s.Session, s.Host, strings.Join(s.Flags, ", ")))
		}
		if s.Error != "" {
			anomalies = append(anomalies, fmt.Sprintf("- `%s` (%s): retro collection failed: %s", s.Session, s.Host, s.Error))
		}
	}
	if len(anomalies) > 0 {
		b.WriteString("\n### Notable Anomalies & Role-Adherence Flags\n\n")
		for _, a := range anomalies {
			b.WriteString(a + "\n")
		}
	}

	if opts.Verbose {
		var roLines []string
		for _, s := range report.Sessions {
			if len(s.ReadOnlyInherit) > 0 {
				roLines = append(roLines, fmt.Sprintf("- `%s` (%s): %s", s.Session, s.Host, strings.Join(s.ReadOnlyInherit, ", ")))
			}
		}
		if len(roLines) > 0 {
			b.WriteString("\n### Read-Only Inherited Workers (Informational)\n\n")
			for _, line := range roLines {
				b.WriteString(line + "\n")
			}
		}
	}

	if len(report.UnreachableHosts) > 0 {
		b.WriteString("\n### Unreachable Hosts\n\n")
		for _, h := range report.UnreachableHosts {
			fmt.Fprintf(&b, "- `%s`: %s\n", h.Host, h.Error)
		}
	}

	return b.String()
}

func isReadOnlyInheritAgent(ag RetroAgent) bool {
	if ag.Role == "worker" && strings.EqualFold(ag.WorkspaceMode, "inherit") && ag.RepoEdits == 0 {
		return true
	}
	for _, fl := range ag.InfoFlags {
		if fl == "inherit(ro)" {
			return true
		}
	}
	return false
}

func hasPMWorkers(swarms []RetroSwarm) bool {
	for _, sw := range swarms {
		for _, ag := range sw.Agents {
			if ag.Role != "chief" {
				return true
			}
		}
	}
	return false
}
