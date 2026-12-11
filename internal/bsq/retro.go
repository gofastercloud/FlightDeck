package bsq

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/dash"
	"github.com/gofastercloud/bordersquirrel/internal/ledger"
	"github.com/gofastercloud/bordersquirrel/internal/lsp"
)

// RetroOptions configures swarm/team discovery and workspace scoping.
type RetroOptions struct {
	Workdir       string
	Last          int
	All           bool
	Session       string
	Role          string
	StrictSession bool
}

// RetroAgent captures post-run telemetry and role-adherence signals for one swarm member.
type RetroAgent struct {
	Name            string   `json:"name"`
	Role            string   `json:"role"`
	Model           string   `json:"model,omitempty"`
	WorkspaceMode   string   `json:"workspace_mode,omitempty"`
	AddedBy         string   `json:"added_by,omitempty"`
	Turns           int      `json:"turns"`
	Tools           int      `json:"tools"`
	InputTokens      int64    `json:"input_tokens"`
	CacheReadTokens  int64    `json:"cache_read_tokens"`
	OutputTokens     int64    `json:"output_tokens"`
	EstCostMicrosUSD int64    `json:"est_cost_micros_usd,omitempty"`
	PeakContext     int64    `json:"peak_context"`
	LastContext     int64    `json:"last_context"`
	CachePct        int      `json:"cache_pct"`
	Errors          int      `json:"errors"`
	Compactions     int      `json:"compactions"`
	BoardPosts      int      `json:"board_posts"`
	RepoEdits       int      `json:"repo_edits"`
	Flags           []string `json:"flags,omitempty"`
	InfoFlags       []string `json:"info_flags,omitempty"`
}

// RetroCriticSummary aggregates adversarial Critic verdict metrics for a retro report.
type RetroCriticSummary struct {
	Runs                int     `json:"runs"`
	PassCount           int     `json:"pass_count"`
	FailCount           int     `json:"fail_count"`
	FirstPassRatePct    float64 `json:"first_pass_rate_pct"`
	StaticViolations    int     `json:"static_violations"`
	OwnershipViolations int     `json:"ownership_violations"`
	RevertCheckFailures int     `json:"revert_check_failures"`
	TotalDurationMs     int64   `json:"total_duration_ms"`
}

// RetroMQSummary aggregates merge-queue telemetry for a retro report.
type RetroMQSummary struct {
	TotalItems   int `json:"total_items"`
	MergedCount  int `json:"merged_count"`
	EjectedCount int `json:"ejected_count"`
	QueuedCount  int `json:"queued_count"`
	ActiveBatch  int `json:"active_batch_size"`
	MaxBatchSize int `json:"max_batch_size"`
	BisectCount  int `json:"bisect_count"`
	FlakyRetries int `json:"flaky_retries"`
}

// RetroSwarm summarises one historical or active /swarm run.
type RetroSwarm struct {
	CoordConvID   string              `json:"coord_conv_id"`
	Title         string              `json:"title,omitempty"`
	UpdatedAt     time.Time           `json:"updated_at"`
	BoardHead     int                 `json:"board_head"`
	Agents           []RetroAgent        `json:"agents"`
	EstCostMicrosUSD int64               `json:"est_cost_micros_usd,omitempty"`
	CriticSummary    *RetroCriticSummary `json:"critic_summary,omitempty"`
	MQSummary     *RetroMQSummary     `json:"mq_summary,omitempty"`
	LSPSummary    *RetroLSPSummary    `json:"lsp_summary,omitempty"`
}

// RetroLSPSummary aggregates `bsq lsp` usage and estimated savings for a retro report.
type RetroLSPSummary struct {
	TotalCalls        int            `json:"total_calls"`
	Hits              int            `json:"hits"`
	DaemonCalls       int            `json:"daemon_calls"`
	EstToolCallsSaved int            `json:"est_tool_calls_saved"`
	EstTokensSaved    int            `json:"est_tokens_saved"`
	ByServer          map[string]int `json:"by_server,omitempty"`
}

// RetroReport is the structured JSON payload emitted by `flightdeck retro --json`.
type RetroReport struct {
	GeneratedAt time.Time    `json:"generated_at"`
	Backend     string       `json:"backend,omitempty"`
	Workdir     string       `json:"workdir,omitempty"`
	Swarms      []RetroSwarm `json:"swarms"`
}

type retroMembersFile struct {
	Title   string                      `json:"title"`
	Members map[string]retroMemberEntry `json:"members"`
}

type retroMemberEntry struct {
	ConversationID string `json:"conversation_id"`
	Role           string `json:"role"`
	Model          string `json:"model"`
	AppliedModel   string `json:"applied_model"`
	WorkspaceMode  string `json:"workspace_mode"`
	Workspace      string `json:"workspace"`
	AddedBy        string `json:"added_by"`
	Phase          string `json:"phase"`
	Killed         bool   `json:"killed"`
}

type retroBoardLine struct {
	Seq   int    `json:"seq"`
	Agent string `json:"agent"`
}

type retroTranscriptEntry struct {
	Type            string              `json:"type"`
	Status          string              `json:"status"`
	CreatedAt       string              `json:"created_at"`
	Model           string              `json:"model"`
	InputTokens     int64               `json:"input_tokens"`
	CacheReadTokens int64               `json:"cache_read_tokens"`
	OutputTokens    int64               `json:"output_tokens"`
	ToolCalls       []retroTranscriptTC `json:"tool_calls"`
}

type retroTranscriptTC struct {
	Name string            `json:"name"`
	Args map[string]string `json:"args"`
}

// CollectRetro discovers swarm runs under brainDir, orders them newest-first,
// and returns telemetry for at most last swarms across all workspaces.
func CollectRetro(brainDir string, last int) ([]RetroSwarm, error) {
	return CollectRetroWithOptions(brainDir, RetroOptions{Last: last, All: true})
}

// CollectRetroWithOptions discovers swarm runs under brainDir, optionally scoped
// to opts.Workdir (unless opts.All is true), orders them newest-first, and returns
// telemetry for at most opts.Last swarms.
func CollectRetroWithOptions(brainDir string, opts RetroOptions) ([]RetroSwarm, error) {
	if brainDir == "" {
		brainDir = dash.DefaultBrainDir()
	}
	last := opts.Last
	if last <= 0 {
		last = 1
	}
	if brainDir == "" {
		return nil, nil
	}

	normWorkdir := ""
	if !opts.All && strings.TrimSpace(opts.Workdir) != "" {
		normWorkdir = normaliseScopePath(opts.Workdir)
	}

	entries, err := os.ReadDir(brainDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}

	var swarms []RetroSwarm
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		coordID := entry.Name()
		if swarm, ok := collectOneSwarm(brainDir, coordID, normWorkdir, opts); ok {
			swarms = append(swarms, swarm)
		}
	}

	sort.Slice(swarms, func(i, j int) bool {
		if !swarms[i].UpdatedAt.Equal(swarms[j].UpdatedAt) {
			return swarms[i].UpdatedAt.After(swarms[j].UpdatedAt)
		}
		return swarms[i].CoordConvID < swarms[j].CoordConvID
	})

	if len(swarms) > last {
		swarms = swarms[:last]
	}
	attachRepoRetroTelemetry(swarms, opts.Workdir)
	return swarms, nil
}

func collectOneSwarm(brainDir, coordID, normWorkdir string, opts RetroOptions) (RetroSwarm, bool) {
	if !swarmMatchesRetroScope(brainDir, coordID, opts) {
		return RetroSwarm{}, false
	}
	swarmDir := filepath.Join(brainDir, coordID, ".system_generated", "swarm")
	membersPath := filepath.Join(swarmDir, "members.json")

	info, err := os.Stat(membersPath)
	if err != nil || info.IsDir() {
		return RetroSwarm{}, false
	}
	raw, err := os.ReadFile(membersPath)
	if err != nil {
		return RetroSwarm{}, false
	}

	var mf retroMembersFile
	if err := json.Unmarshal(raw, &mf); err != nil {
		return RetroSwarm{}, false
	}

	updatedAt := info.ModTime()
	boardHead, postCounts := parseRetroBoard(filepath.Join(swarmDir, "board.jsonl"))

	agents := make([]RetroAgent, 0, len(mf.Members)+1)
	hasCoord := false
	touchesWorkdir := normWorkdir == ""

	for name, m := range mf.Members {
		convID := m.ConversationID
		if convID == "" && (name == "coordinator" || strings.EqualFold(m.Role, "coordinator")) {
			convID = coordID
		}
		role, displayName := normaliseRetroRole(name, m.Role)
		if role == "chief" {
			hasCoord = true
		}
		if !touchesWorkdir && filepath.IsAbs(strings.TrimSpace(m.Workspace)) && pathTouchesWorkdir(m.Workspace, normWorkdir) {
			touchesWorkdir = true
		}

		agent, mtime, touched := buildRetroAgent(brainDir, convID, displayName, role, m, postCounts[name], normWorkdir)
		if touched {
			touchesWorkdir = true
		}
		if mtime.After(updatedAt) {
			updatedAt = mtime
		}
		agents = append(agents, agent)
	}

	if !hasCoord {
		tPath := filepath.Join(brainDir, coordID, ".system_generated", "logs", "transcript.jsonl")
		if _, err := os.Stat(tPath); err == nil {
			agent, mtime, touched := buildRetroAgent(brainDir, coordID, "Chief of Staff", "chief", retroMemberEntry{
				ConversationID: coordID,
				Role:           "coordinator",
			}, postCounts["coordinator"], normWorkdir)
			if touched {
				touchesWorkdir = true
			}
			if mtime.After(updatedAt) {
				updatedAt = mtime
			}
			agents = append(agents, agent)
		}
	}

	if !touchesWorkdir {
		return RetroSwarm{}, false
	}

	sort.Slice(agents, func(i, j int) bool {
		ri, rj := retroRoleRank(agents[i].Role), retroRoleRank(agents[j].Role)
		if ri != rj {
			return ri < rj
		}
		return strings.ToLower(agents[i].Name) < strings.ToLower(agents[j].Name)
	})

	return RetroSwarm{
		CoordConvID:      coordID,
		Title:            strings.TrimSpace(mf.Title),
		UpdatedAt:        updatedAt,
		BoardHead:        boardHead,
		Agents:           agents,
		EstCostMicrosUSD: sumRetroAgentsCostMicros(agents),
	}, true
}

func swarmMatchesRetroScope(brainDir, coordID string, opts RetroOptions) bool {
	if opts.Session == "" && opts.Role == "" && !opts.StrictSession {
		return true
	}
	trPath := filepath.Join(brainDir, coordID, ".system_generated", "logs", "transcript.jsonl")
	coordSession, coordRole := readRetroTranscriptSessionInfo(trPath)

	if opts.StrictSession || strings.EqualFold(opts.Role, "pm") {
		if opts.Session != "" {
			if coordSession != "" {
				if coordSession != opts.Session {
					return false
				}
				if opts.Role != "" && coordRole != "" && !strings.EqualFold(coordRole, opts.Role) {
					return false
				}
				return true
			}
			return opts.Role != "" && strings.EqualFold(coordRole, opts.Role)
		}
		if opts.Role != "" {
			return coordRole != "" && strings.EqualFold(coordRole, opts.Role)
		}
		return false
	}

	if opts.Session != "" && coordSession != "" && coordSession != opts.Session {
		return false
	}
	if opts.Role != "" && coordRole != "" && !strings.EqualFold(coordRole, opts.Role) {
		return false
	}
	return true
}

func readRetroTranscriptSessionInfo(path string) (string, string) {
	f, err := os.Open(path)
	if err != nil {
		return "", ""
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 16*1024), 4*1024*1024)
	var label, role string
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var e struct {
			Type    string `json:"type"`
			Content string `json:"content"`
		}
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			continue
		}
		if e.Type == "SYSTEM_MESSAGE" {
			if lbl, r := parseRetroSessionLabelAndRole(e.Content); lbl != "" || r != "" {
				if lbl != "" {
					label = lbl
				}
				if r != "" {
					role = r
				}
			}
		}
	}
	return label, role
}

func parseRetroSessionLabelAndRole(content string) (string, string) {
	markers := []struct {
		prefix string
		role   string
	}{
		{"BSQ_ROLE=orchestrator is ACTIVE (session: ", "orchestrator"},
		{"BSQ_ROLE=pm is ACTIVE (session: ", "pm"},
	}
	for _, m := range markers {
		idx := strings.Index(content, m.prefix)
		if idx < 0 {
			continue
		}
		rest := content[idx+len(m.prefix):]
		if end := strings.IndexAny(rest, ",)\r\n"); end >= 0 {
			rest = rest[:end]
		}
		if name := strings.TrimSpace(rest); name != "" {
			return name, m.role
		}
	}
	if strings.Contains(content, "BSQ_ROLE=pm") {
		return "", "pm"
	}
	if strings.Contains(content, "BSQ_ROLE=orchestrator") {
		return "", "orchestrator"
	}
	return "", ""
}

func buildRetroAgent(brainDir, convID, displayName, role string, m retroMemberEntry, posts int, normWorkdir string) (RetroAgent, time.Time, bool) {
	model := m.AppliedModel
	if model == "" {
		model = m.Model
	}

	agent := RetroAgent{
		Name:          displayName,
		Role:          role,
		Model:         model,
		WorkspaceMode: m.WorkspaceMode,
		AddedBy:       strings.TrimSpace(m.AddedBy),
		BoardPosts:    posts,
	}

	var mtime time.Time
	touched := false
	if convID != "" {
		tPath := filepath.Join(brainDir, convID, ".system_generated", "logs", "transcript.jsonl")
		if info, err := os.Stat(tPath); err == nil {
			mtime = info.ModTime()
		}
		touched = parseRetroTranscript(tPath, brainDir, convID, normWorkdir, &agent)
	}

	agent.CachePct = dash.CacheHitPct(agent.InputTokens, agent.CacheReadTokens)
	agent.EstCostMicrosUSD = EstimateCostMicrosUSD(agent.Model, agent.InputTokens, agent.CacheReadTokens, agent.OutputTokens)
	agent.Flags = computeRetroFlags(agent)
	agent.InfoFlags = computeRetroInfoFlags(agent)
	return agent, mtime, touched
}

func parseRetroBoard(path string) (int, map[string]int) {
	counts := map[string]int{}
	f, err := os.Open(path)
	if err != nil {
		return 0, counts
	}
	defer f.Close()

	head := 0
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var bl retroBoardLine
		if err := json.Unmarshal([]byte(line), &bl); err != nil {
			continue
		}
		if bl.Seq > head {
			head = bl.Seq
		}
		if bl.Agent != "" {
			counts[bl.Agent]++
		}
	}
	return head, counts
}

func parseRetroTranscript(path, brainDir, convID, normWorkdir string, agent *RetroAgent) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	var prevTurnCtx int64
	justCompacted := false
	touched := false

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var e retroTranscriptEntry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			continue
		}

		upperType := strings.ToUpper(e.Type)
		upperStatus := strings.ToUpper(e.Status)
		if strings.Contains(upperStatus, "ERROR") || strings.Contains(upperStatus, "FAIL") || strings.Contains(upperType, "ERROR") {
			agent.Errors++
		}

		if strings.Contains(upperType, "COMPACT") {
			agent.Compactions++
			justCompacted = true
			continue
		}

		if e.Type != "PLANNER_RESPONSE" {
			continue
		}

		agent.Turns++
		if agent.Model == "" && e.Model != "" {
			agent.Model = e.Model
		}
		agent.InputTokens += e.InputTokens
		agent.CacheReadTokens += e.CacheReadTokens
		agent.OutputTokens += e.OutputTokens

		turnCtx := e.InputTokens + e.CacheReadTokens
		if turnCtx > 0 {
			agent.LastContext = turnCtx
			if turnCtx > agent.PeakContext {
				agent.PeakContext = turnCtx
			}
			if !justCompacted && prevTurnCtx >= 50_000 && turnCtx*2 <= prevTurnCtx {
				agent.Compactions++
			}
			prevTurnCtx = turnCtx
		}
		justCompacted = false

		for _, tc := range e.ToolCalls {
			agent.Tools++
			target := extractAgyRetroToolPath(tc.Args)
			if normWorkdir != "" && !touched && target != "" && pathTouchesWorkdir(target, normWorkdir) {
				touched = true
			}
			if isAgyRetroWriteTool(tc.Name) {
				if target != "" && dash.IsRepoEditPath(target, brainDir, convID) {
					agent.RepoEdits++
				}
			}
		}
	}
	return touched
}

func isAgyRetroWriteTool(name string) bool {
	switch name {
	case "edit_file", "write_file", "write_to_file", "replace_file_content", "multi_replace_file_content", "delete_file":
		return true
	default:
		return false
	}
}

func extractAgyRetroToolPath(args map[string]string) string {
	for _, key := range []string{"Path", "path", "TargetFile", "AbsolutePath", "file_path"} {
		if target := unquoteJSONArg(args[key]); target != "" {
			return target
		}
	}
	return ""
}

func unquoteJSONArg(s string) string {
	s = strings.TrimSpace(s)
	if len(s) >= 2 && s[0] == '"' && s[len(s)-1] == '"' {
		var out string
		if err := json.Unmarshal([]byte(s), &out); err == nil {
			return out
		}
		return s[1 : len(s)-1]
	}
	return s
}

func normaliseRetroRole(name, rawRole string) (role, displayName string) {
	if name == "coordinator" || strings.EqualFold(rawRole, "coordinator") {
		return "chief", "Chief of Staff"
	}
	if isCTOName(name) || strings.EqualFold(rawRole, "cto") {
		return "cto", name
	}
	return "worker", name
}

func retroRoleRank(role string) int {
	switch role {
	case "chief":
		return 0
	case "cto":
		return 1
	default:
		return 2
	}
}

func computeRetroFlags(a RetroAgent) []string {
	var flags []string
	if a.Role == "chief" && a.RepoEdits > 0 {
		flags = append(flags, fmt.Sprintf("!edit(%d)", a.RepoEdits))
	}
	if a.Role == "worker" && strings.EqualFold(a.WorkspaceMode, "inherit") && a.RepoEdits > 0 {
		flags = append(flags, "inherit(rw)")
	}
	if a.PeakContext >= 250_000 {
		flags = append(flags, "ctx>=250k")
	} else if a.PeakContext >= 150_000 {
		flags = append(flags, "ctx>=150k")
	}
	return flags
}

func computeRetroInfoFlags(a RetroAgent) []string {
	if a.Role == "worker" && strings.EqualFold(a.WorkspaceMode, "inherit") && a.RepoEdits == 0 {
		return []string{"inherit(ro)"}
	}
	return nil
}

// RetroRenderOptions configures RenderRetroWithOptions.
type RetroRenderOptions struct {
	Verbose bool
}

// RenderRetro formats collected swarms as Markdown tables.
func RenderRetro(swarms []RetroSwarm) string {
	return RenderRetroWithOptions(swarms, RetroRenderOptions{})
}

// RenderRetroWithOptions formats collected swarms as Markdown tables with rendering options.
func RenderRetroWithOptions(swarms []RetroSwarm, opts RetroRenderOptions) string {
	if len(swarms) == 0 {
		return "No swarm runs found.\n"
	}

	var b strings.Builder
	for idx, s := range swarms {
		if idx > 0 {
			b.WriteByte('\n')
		}
		title := s.Title
		if title == "" {
			title = s.CoordConvID
		}
		shortID := s.CoordConvID
		if len(shortID) > 8 {
			shortID = shortID[:8]
		}
		fmt.Fprintf(&b, "## %s (%s)\n\n", title, shortID)
		b.WriteString("| Agent | Role | Model | Turns | Tools | Peak Ctx | Cache | Errors | Compactions | Posts | Flags |\n")
		b.WriteString("| --- | --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | --- |\n")

		for _, a := range s.Agents {
			model := a.Model
			if model == "" {
				model = "-"
			}
			displayFlags := a.Flags
			if opts.Verbose && len(a.InfoFlags) > 0 {
				displayFlags = append(append([]string(nil), a.Flags...), a.InfoFlags...)
			}
			flags := "-"
			if len(displayFlags) > 0 {
				flags = strings.Join(displayFlags, ", ")
			}
			fmt.Fprintf(&b, "| %s | %s | %s | %d | %d | %s | %d%% | %d | %d | %d | %s |\n",
				a.Name,
				a.Role,
				model,
				a.Turns,
				a.Tools,
				formatRetroTokens(a.PeakContext),
				a.CachePct,
				a.Errors,
				a.Compactions,
				a.BoardPosts,
				flags,
			)
		}

		renderPerCTOBreakdown(&b, s.Agents)
		if s.EstCostMicrosUSD > 0 {
			fmt.Fprintf(&b, "\nEstimated API-equivalent cost: %s\n", formatMicrosUSD(s.EstCostMicrosUSD))
		}
		renderCriticSummary(&b, s.CriticSummary)
		renderMQSummary(&b, s.MQSummary)
		renderLSPSummary(&b, s.LSPSummary)
	}
	return b.String()
}

func renderCriticSummary(b *strings.Builder, cs *RetroCriticSummary) {
	if cs == nil {
		return
	}
	b.WriteString("\n### Critic Summary\n\n")
	b.WriteString("| Runs | Pass | Fail | First-Pass Rate | Static Catches | Ownership Catches | Revert Failures | Duration |\n")
	b.WriteString("| ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |\n")
	fmt.Fprintf(b, "| %d | %d | %d | %.1f%% | %d | %d | %d | %dms |\n",
		cs.Runs,
		cs.PassCount,
		cs.FailCount,
		cs.FirstPassRatePct,
		cs.StaticViolations,
		cs.OwnershipViolations,
		cs.RevertCheckFailures,
		cs.TotalDurationMs,
	)
}

func renderMQSummary(b *strings.Builder, mq *RetroMQSummary) {
	if mq == nil {
		return
	}
	b.WriteString("\n### Merge Queue Summary\n\n")
	b.WriteString("| Total | Merged | Ejected | Queued | Active Batch | Max Batch | Bisects | Flaky Retries |\n")
	b.WriteString("| ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |\n")
	fmt.Fprintf(b, "| %d | %d | %d | %d | %d | %d | %d | %d |\n",
		mq.TotalItems,
		mq.MergedCount,
		mq.EjectedCount,
		mq.QueuedCount,
		mq.ActiveBatch,
		mq.MaxBatchSize,
		mq.BisectCount,
		mq.FlakyRetries,
	)
}

func renderLSPSummary(b *strings.Builder, ls *RetroLSPSummary) {
	if ls == nil || ls.TotalCalls == 0 {
		return
	}
	b.WriteString("\n### LSP Navigation Summary\n\n")
	b.WriteString("| Calls | Hits | Daemon Hits | Est. Tool Calls Saved | Est. Tokens Saved |\n")
	b.WriteString("| ---: | ---: | ---: | ---: | ---: |\n")
	fmt.Fprintf(b, "| %d | %d | %d | %d | %d |\n",
		ls.TotalCalls,
		ls.Hits,
		ls.DaemonCalls,
		ls.EstToolCallsSaved,
		ls.EstTokensSaved,
	)
}

func attachRepoRetroTelemetry(swarms []RetroSwarm, workdir string) {
	workdir = strings.TrimSpace(workdir)
	if workdir == "" || len(swarms) == 0 {
		return
	}
	cs := CollectCriticSummary(workdir)
	mq := CollectMQSummary(workdir)
	ls := CollectLSPSummary(workdir)
	ledgerCost := CollectLedgerUsageCostMicros(workdir)
	if cs == nil && mq == nil && ls == nil && ledgerCost == 0 {
		return
	}
	for i := range swarms {
		swarms[i].CriticSummary = cs
		swarms[i].MQSummary = mq
		swarms[i].LSPSummary = ls
		if swarms[i].EstCostMicrosUSD == 0 && ledgerCost > 0 {
			swarms[i].EstCostMicrosUSD = ledgerCost
		}
	}
}

// CollectLSPSummary aggregates `bsq lsp` telemetry under <workdir>/.bsq/lsp-telemetry.jsonl.
// It returns nil if no LSP invocations were recorded.
func CollectLSPSummary(workdir string) *RetroLSPSummary {
	workdir = strings.TrimSpace(workdir)
	if workdir == "" {
		return nil
	}
	sum, err := lsp.LoadTelemetry(workdir, nil)
	if err != nil || sum.TotalCalls == 0 {
		return nil
	}
	return &RetroLSPSummary{
		TotalCalls:        sum.TotalCalls,
		Hits:              sum.Hits,
		DaemonCalls:       sum.DaemonCalls,
		EstToolCallsSaved: sum.EstToolCallsSaved,
		EstTokensSaved:    sum.EstTokensSaved,
		ByServer:          sum.ByServer,
	}
}

// CollectCriticSummary aggregates Critic verdict receipts under
// <workdir>/.bsq/verdicts/*.json. It returns nil if no verdicts exist.
func CollectCriticSummary(workdir string) *RetroCriticSummary {
	workdir = strings.TrimSpace(workdir)
	if workdir == "" {
		return nil
	}
	verdictsDir := ResolveRepoStatePath(workdir, "verdicts")
	entries, err := os.ReadDir(verdictsDir)
	if err != nil {
		return nil
	}

	var sum RetroCriticSummary
	firstAttemptByTask := make(map[string]CriticVerdict)
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(verdictsDir, entry.Name()))
		if err != nil {
			continue
		}
		var v CriticVerdict
		if err := json.Unmarshal(raw, &v); err != nil {
			continue
		}
		if v.TaskID == "" || (v.Verdict != VerdictPass && v.Verdict != VerdictFail) {
			continue
		}
		sum.Runs++
		if v.Verdict == VerdictPass {
			sum.PassCount++
		} else {
			sum.FailCount++
		}
		sum.TotalDurationMs += v.DurationMs
		if v.AntiFalsification != nil {
			sum.StaticViolations += v.AntiFalsification.StaticViolations
			sum.OwnershipViolations += v.AntiFalsification.OwnershipViolations
			if (v.AntiFalsification.RevertCheckRan && !v.AntiFalsification.RevertCheckPassed) ||
				v.AntiFalsification.RevertCheckOutcome == RevertOutcomeFail {
				sum.RevertCheckFailures++
			}
		}
		prev, exists := firstAttemptByTask[v.TaskID]
		if !exists || (v.Attempt > 0 && (prev.Attempt == 0 || v.Attempt < prev.Attempt)) {
			firstAttemptByTask[v.TaskID] = v
		}
	}
	if sum.Runs == 0 {
		return nil
	}
	if len(firstAttemptByTask) > 0 {
		firstPasses := 0
		for _, v := range firstAttemptByTask {
			if v.Attempt <= 1 && v.Verdict == VerdictPass {
				firstPasses++
			}
		}
		sum.FirstPassRatePct = float64(firstPasses) * 100 / float64(len(firstAttemptByTask))
	}
	return &sum
}

// CollectMQSummary aggregates merge-queue telemetry from
// <workdir>/.bsq/mq/queue.json and <workdir>/.bsq/ledger.jsonl.
// It returns nil if no MQ artefacts exist.
func CollectMQSummary(workdir string) *RetroMQSummary {
	workdir = strings.TrimSpace(workdir)
	if workdir == "" {
		return nil
	}

	var sum RetroMQSummary
	hasArt := false

	if _, err := os.Stat(MQStorePath(workdir)); err == nil {
		if store, err := LoadMQStore(workdir); err == nil {
			hasArt = true
			mqSum := SummariseMQStore(store)
			sum.TotalItems = mqSum.Total
			sum.MergedCount = mqSum.Merged
			sum.EjectedCount = mqSum.Ejected
			sum.QueuedCount = mqSum.Queued
			sum.BisectCount = mqSum.Bisecting

			batchSizes := make(map[string]int)
			for _, item := range store.Items {
				if item.BatchID != "" {
					batchSizes[item.BatchID]++
				}
				if item.State == MQStateEjected && strings.Contains(strings.ToLower(item.EjectReason), "bisect") {
					sum.BisectCount++
				}
			}
			for _, sz := range batchSizes {
				if sz > sum.MaxBatchSize {
					sum.MaxBatchSize = sz
				}
			}
			if store.ActiveBatchID != "" {
				sum.ActiveBatch = batchSizes[store.ActiveBatchID]
			} else {
				sum.ActiveBatch = mqSum.BatchVerify
			}
			if sum.ActiveBatch > sum.MaxBatchSize {
				sum.MaxBatchSize = sum.ActiveBatch
			}
		}
	}

	ledgerPath := filepath.Join(ResolveLedgerDir(workdir), "ledger.jsonl")
	if f, err := os.Open(ledgerPath); err == nil {
		defer f.Close()
		scanner := bufio.NewScanner(f)
		scanner.Buffer(make([]byte, 0, 16*1024), 4*1024*1024)
		ledgerEnqueued := 0
		ledgerMerged := 0
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line == "" {
				continue
			}
			var ev struct {
				Type    string          `json:"type"`
				Payload json.RawMessage `json:"payload"`
			}
			if err := json.Unmarshal([]byte(line), &ev); err != nil {
				continue
			}
			lowerType := strings.ToLower(ev.Type)
			lowerPayload := strings.ToLower(string(ev.Payload))
			switch ev.Type {
			case "MQ_ENQUEUED":
				hasArt = true
				ledgerEnqueued++
			case "PR_MERGED":
				ledgerMerged++
			}
			if strings.Contains(lowerType, "bisect") || strings.Contains(lowerPayload, `"bisect"`) {
				hasArt = true
				sum.BisectCount++
			}
			if strings.Contains(lowerType, "flaky") || strings.Contains(lowerPayload, "flaky_retr") {
				hasArt = true
				sum.FlakyRetries++
			}
		}
		if sum.TotalItems == 0 && ledgerEnqueued > 0 {
			sum.TotalItems = ledgerEnqueued
		}
		if sum.MergedCount == 0 && ledgerMerged > 0 && hasArt {
			sum.MergedCount = ledgerMerged
		}
	}

	if !hasArt {
		return nil
	}
	return &sum
}

func renderPerCTOBreakdown(b *strings.Builder, agents []RetroAgent) {
	var ctos []RetroAgent
	for _, a := range agents {
		if a.Role == "cto" {
			ctos = append(ctos, a)
		}
	}
	if len(ctos) <= 1 {
		return
	}

	b.WriteString("\n### Per-CTO Breakdown\n\n")
	b.WriteString("| CTO | Builders | Turns | Tools | Tokens | Peak Ctx |\n")
	b.WriteString("| --- | ---: | ---: | ---: | ---: | ---: |\n")

	for _, c := range ctos {
		builders := 0
		turns := c.Turns
		tools := c.Tools
		tokens := c.InputTokens + c.CacheReadTokens + c.OutputTokens
		peakCtx := c.PeakContext
		for _, a := range agents {
			if a.AddedBy == c.Name && a.Name != c.Name {
				builders++
				turns += a.Turns
				tools += a.Tools
				tokens += a.InputTokens + a.CacheReadTokens + a.OutputTokens
				if a.PeakContext > peakCtx {
					peakCtx = a.PeakContext
				}
			}
		}
		fmt.Fprintf(b, "| %s | %d | %d | %d | %s | %s |\n",
			c.Name,
			builders,
			turns,
			tools,
			formatRetroTokens(tokens),
			formatRetroTokens(peakCtx),
		)
	}
}

func normaliseScopePath(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	if real, err := filepath.EvalSymlinks(p); err == nil {
		return filepath.Clean(real)
	}
	// Resolve symlinks on the longest existing ancestor so non-existent files
	// (e.g. deleted files or macOS /var -> /private/var paths) still match.
	cur := filepath.Clean(p)
	var tail []string
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
		if real, err := filepath.EvalSymlinks(cur); err == nil {
			parts := make([]string, 0, len(tail)+1)
			parts = append(parts, real)
			for i := len(tail) - 1; i >= 0; i-- {
				parts = append(parts, tail[i])
			}
			return filepath.Clean(filepath.Join(parts...))
		}
	}
	return filepath.Clean(p)
}

func pathTouchesWorkdir(candidate, normWorkdir string) bool {
	if normWorkdir == "" {
		return false
	}
	normCand := normaliseScopePath(candidate)
	if normCand == "" {
		return false
	}
	return normCand == normWorkdir || strings.HasPrefix(normCand, normWorkdir+string(filepath.Separator))
}

func formatRetroTokens(n int64) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	case n >= 1_000:
		return fmt.Sprintf("%dk", n/1_000)
	default:
		return fmt.Sprintf("%d", n)
	}
}

type claudeTeamConfig struct {
	Name          string               `json:"name"`
	LeadAgentID   string               `json:"leadAgentId"`
	LeadSessionID string               `json:"leadSessionId"`
	Members       []claudeTeamMember   `json:"members"`
}

type claudeTeamMember struct {
	AgentID   string `json:"agentId"`
	Name      string `json:"name"`
	AgentType string `json:"agentType"`
	Model     string `json:"model"`
	Cwd       string `json:"cwd"`
	SessionID string `json:"sessionId"`
}

type claudeInboxMessage struct {
	From      string `json:"from"`
	Text      string `json:"text"`
	Timestamp string `json:"timestamp"`
	Type      string `json:"type"`
}

type claudeRetroJournalEntry struct {
	Type              string                    `json:"type"`
	Subtype           string                    `json:"subtype"`
	Timestamp         string                    `json:"timestamp"`
	SessionID         string                    `json:"sessionId"`
	Cwd               string                    `json:"cwd"`
	AgentName         string                    `json:"agentName"`
	TeamName          string                    `json:"teamName"`
	IsAPIErrorMessage bool                      `json:"isApiErrorMessage"`
	Error             json.RawMessage           `json:"error"`
	Message           *claudeRetroMessage       `json:"message"`
}

type claudeRetroMessage struct {
	ID      string           `json:"id"`
	Model   string           `json:"model"`
	Content json.RawMessage  `json:"content"`
	Usage   *claudeRetroUsage `json:"usage"`
}

type claudeRetroUsage struct {
	InputTokens              int64 `json:"input_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
}

type claudeRetroContentBlock struct {
	Type  string          `json:"type"`
	ID    string          `json:"id"`
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input"`
}

type claudeRetroTool struct {
	id    string
	name  string
	input json.RawMessage
}

type claudeRetroTurn struct {
	msgID string
	model string
	usage claudeRetroUsage
	tools []claudeRetroTool
}

type claudeRetroTranscriptMeta struct {
	path       string
	projectDir string
	sessionID  string
	agentName  string
	teamName   string
	cwd        string
	modTime    time.Time
}

// CollectRetroClaude discovers Claude Code Agent Teams under claudeDir/teams,
// orders them newest-first, and returns telemetry for at most last teams across all workspaces.
func CollectRetroClaude(claudeDir string, last int) ([]RetroSwarm, error) {
	return CollectRetroClaudeWithOptions(claudeDir, RetroOptions{Last: last, All: true})
}

// CollectRetroClaudeWithOptions discovers Claude Code Agent Teams under claudeDir/teams,
// optionally scoped to opts.Workdir (unless opts.All is true), orders them newest-first,
// and returns telemetry for at most opts.Last teams.
func CollectRetroClaudeWithOptions(claudeDir string, opts RetroOptions) ([]RetroSwarm, error) {
	if claudeDir == "" {
		claudeDir = dash.DefaultClaudeDir()
	}
	last := opts.Last
	if last <= 0 {
		last = 1
	}
	if claudeDir == "" {
		return nil, nil
	}

	normWorkdir := ""
	if !opts.All && strings.TrimSpace(opts.Workdir) != "" {
		normWorkdir = normaliseScopePath(opts.Workdir)
	}

	teamsDir := filepath.Join(claudeDir, "teams")
	entries, err := os.ReadDir(teamsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}

	transcripts := indexClaudeTranscripts(claudeDir)

	var swarms []RetroSwarm
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		teamID := entry.Name()
		if swarm, ok := collectOneClaudeTeam(claudeDir, teamsDir, teamID, transcripts, normWorkdir); ok {
			swarms = append(swarms, swarm)
		}
	}

	sort.Slice(swarms, func(i, j int) bool {
		if !swarms[i].UpdatedAt.Equal(swarms[j].UpdatedAt) {
			return swarms[i].UpdatedAt.After(swarms[j].UpdatedAt)
		}
		return swarms[i].CoordConvID < swarms[j].CoordConvID
	})

	if len(swarms) > last {
		swarms = swarms[:last]
	}
	attachRepoRetroTelemetry(swarms, opts.Workdir)
	return swarms, nil
}

func collectOneClaudeTeam(claudeDir, teamsDir, teamID string, transcripts []claudeRetroTranscriptMeta, normWorkdir string) (RetroSwarm, bool) {
	teamDir := filepath.Join(teamsDir, teamID)
	configPath := filepath.Join(teamDir, "config.json")
	info, err := os.Stat(configPath)
	if err != nil || info.IsDir() {
		return RetroSwarm{}, false
	}
	raw, err := os.ReadFile(configPath)
	if err != nil {
		return RetroSwarm{}, false
	}
	var cfg claudeTeamConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return RetroSwarm{}, false
	}

	updatedAt := info.ModTime()
	boardHead, postCounts, inboxMod := parseClaudeInboxes(filepath.Join(teamDir, "inboxes"))
	if inboxMod.After(updatedAt) {
		updatedAt = inboxMod
	}

	// Match each member to a transcript and determine leadCwd first.
	usedPaths := map[string]bool{}
	matched := make([]*claudeRetroTranscriptMeta, len(cfg.Members))
	var leadCwd string
	for i, m := range cfg.Members {
		isLead := isClaudeTeamLead(m, cfg.LeadAgentID)
		meta := matchClaudeMemberTranscript(m, isLead, cfg.LeadSessionID, teamID, cfg.Name, transcripts, usedPaths)
		matched[i] = meta
		if meta != nil {
			usedPaths[meta.path] = true
			if meta.modTime.After(updatedAt) {
				updatedAt = meta.modTime
			}
		}
		if isLead && leadCwd == "" {
			if m.Cwd != "" {
				leadCwd = m.Cwd
			} else if meta != nil && meta.cwd != "" {
				leadCwd = meta.cwd
			}
		}
	}

	agents := make([]RetroAgent, 0, len(cfg.Members))
	touchesWorkdir := normWorkdir == ""
	for i, m := range cfg.Members {
		isLead := isClaudeTeamLead(m, cfg.LeadAgentID)
		role, displayName := normaliseClaudeRole(m, isLead)

		memberCwd := m.Cwd
		if memberCwd == "" && matched[i] != nil {
			memberCwd = matched[i].cwd
		}
		if !touchesWorkdir && memberCwd != "" && pathTouchesWorkdir(memberCwd, normWorkdir) {
			touchesWorkdir = true
		}
		wsMode := ""
		if role == "worker" && memberCwd != "" && leadCwd != "" {
			if filepath.Clean(memberCwd) == filepath.Clean(leadCwd) {
				wsMode = "inherit"
			} else {
				wsMode = "worktree"
			}
		}

		agent := RetroAgent{
			Name:          displayName,
			Role:          role,
			Model:         m.Model,
			WorkspaceMode: wsMode,
			BoardPosts:    postCounts[m.Name],
		}
		if matched[i] != nil {
			if parseClaudeRetroTranscript(matched[i].path, claudeDir, normWorkdir, &agent) {
				touchesWorkdir = true
			}
		}
		agent.CachePct = dash.CacheHitPct(agent.InputTokens, agent.CacheReadTokens)
		agent.EstCostMicrosUSD = EstimateCostMicrosUSD(agent.Model, agent.InputTokens, agent.CacheReadTokens, agent.OutputTokens)
		agent.Flags = computeRetroFlags(agent)
		agent.InfoFlags = computeRetroInfoFlags(agent)
		agents = append(agents, agent)
	}

	if !touchesWorkdir {
		return RetroSwarm{}, false
	}

	sort.Slice(agents, func(i, j int) bool {
		ri, rj := retroRoleRank(agents[i].Role), retroRoleRank(agents[j].Role)
		if ri != rj {
			return ri < rj
		}
		return strings.ToLower(agents[i].Name) < strings.ToLower(agents[j].Name)
	})

	coordID := strings.TrimSpace(cfg.LeadSessionID)
	if coordID == "" {
		coordID = teamID
	}
	title := strings.TrimSpace(cfg.Name)
	if title == "" {
		title = teamID
	}

	return RetroSwarm{
		CoordConvID:      coordID,
		Title:            title,
		UpdatedAt:        updatedAt,
		BoardHead:        boardHead,
		Agents:           agents,
		EstCostMicrosUSD: sumRetroAgentsCostMicros(agents),
	}, true
}

func isClaudeTeamLead(m claudeTeamMember, leadAgentID string) bool {
	if leadAgentID != "" && m.AgentID == leadAgentID {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(m.Name), "team-lead")
}

func normaliseClaudeRole(m claudeTeamMember, isLead bool) (role, displayName string) {
	if isLead {
		return "chief", "Chief of Staff"
	}
	if isCTOName(m.Name) || strings.EqualFold(m.AgentType, "cto") {
		return "cto", m.Name
	}
	return "worker", m.Name
}

func parseClaudeInboxes(inboxesDir string) (int, map[string]int, time.Time) {
	counts := map[string]int{}
	var maxMod time.Time
	entries, err := os.ReadDir(inboxesDir)
	if err != nil {
		return 0, counts, maxMod
	}

	type postKey struct {
		from, ts, text string
	}
	seen := map[postKey]bool{}
	total := 0

	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		p := filepath.Join(inboxesDir, e.Name())
		if info, err := e.Info(); err == nil && info.ModTime().After(maxMod) {
			maxMod = info.ModTime()
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			continue
		}
		var msgs []claudeInboxMessage
		if err := json.Unmarshal(raw, &msgs); err != nil {
			continue
		}
		for _, msg := range msgs {
			if isClaudeIdleNotification(msg) {
				continue
			}
			key := postKey{from: msg.From, ts: msg.Timestamp, text: msg.Text}
			if seen[key] {
				continue
			}
			seen[key] = true
			total++
			if msg.From != "" {
				counts[msg.From]++
			}
		}
	}
	return total, counts, maxMod
}

func isClaudeIdleNotification(msg claudeInboxMessage) bool {
	if strings.EqualFold(strings.TrimSpace(msg.Type), "idle_notification") {
		return true
	}
	trimmed := strings.TrimSpace(msg.Text)
	if strings.HasPrefix(trimmed, "{") {
		var payload struct {
			Type string `json:"type"`
		}
		if json.Unmarshal([]byte(trimmed), &payload) == nil && strings.EqualFold(payload.Type, "idle_notification") {
			return true
		}
	}
	return false
}

func indexClaudeTranscripts(claudeDir string) []claudeRetroTranscriptMeta {
	projectsDir := filepath.Join(claudeDir, "projects")
	projEntries, err := os.ReadDir(projectsDir)
	if err != nil {
		return nil
	}

	var metas []claudeRetroTranscriptMeta
	for _, pe := range projEntries {
		if !pe.IsDir() {
			continue
		}
		projPath := filepath.Join(projectsDir, pe.Name())
		files, err := os.ReadDir(projPath)
		if err != nil {
			continue
		}
		for _, fe := range files {
			if fe.IsDir() || !strings.HasSuffix(fe.Name(), ".jsonl") {
				continue
			}
			fullPath := filepath.Join(projPath, fe.Name())
			info, err := fe.Info()
			if err != nil {
				continue
			}
			meta := readClaudeTranscriptMeta(fullPath, pe.Name(), info.ModTime())
			metas = append(metas, meta)
		}
	}
	return metas
}

func readClaudeTranscriptMeta(path, projectDir string, modTime time.Time) claudeRetroTranscriptMeta {
	meta := claudeRetroTranscriptMeta{
		path:       path,
		projectDir: projectDir,
		sessionID:  strings.TrimSuffix(filepath.Base(path), ".jsonl"),
		modTime:    modTime,
	}
	f, err := os.Open(path)
	if err != nil {
		return meta
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var e claudeRetroJournalEntry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			continue
		}
		if e.SessionID != "" {
			meta.sessionID = e.SessionID
		}
		if e.Cwd != "" && meta.cwd == "" {
			meta.cwd = e.Cwd
		}
		if e.AgentName != "" && meta.agentName == "" {
			meta.agentName = e.AgentName
		}
		if e.TeamName != "" && meta.teamName == "" {
			meta.teamName = e.TeamName
		}
		if meta.sessionID != "" && meta.cwd != "" && meta.agentName != "" && meta.teamName != "" {
			break
		}
	}
	return meta
}

func matchClaudeMemberTranscript(
	m claudeTeamMember,
	isLead bool,
	leadSessionID, teamID, teamName string,
	transcripts []claudeRetroTranscriptMeta,
	usedPaths map[string]bool,
) *claudeRetroTranscriptMeta {
	targetSess := strings.TrimSpace(m.SessionID)
	if isLead && targetSess == "" {
		targetSess = strings.TrimSpace(leadSessionID)
	}
	encodedCwd := dash.EncodeClaudeProjectPath(m.Cwd)

	pickBest := func(matchFn func(t claudeRetroTranscriptMeta) bool) *claudeRetroTranscriptMeta {
		var fallback *claudeRetroTranscriptMeta
		for i := range transcripts {
			t := &transcripts[i]
			if usedPaths[t.path] || !matchFn(*t) {
				continue
			}
			if encodedCwd != "" && t.projectDir == encodedCwd {
				return t
			}
			if fallback == nil {
				fallback = t
			}
		}
		return fallback
	}

	if targetSess != "" {
		if hit := pickBest(func(t claudeRetroTranscriptMeta) bool {
			return t.sessionID == targetSess
		}); hit != nil {
			return hit
		}
	}

	if m.Name != "" {
		if hit := pickBest(func(t claudeRetroTranscriptMeta) bool {
			if t.agentName != m.Name {
				return false
			}
			if t.teamName != "" && teamName != "" && t.teamName != teamName && t.teamName != teamID {
				return false
			}
			return true
		}); hit != nil {
			return hit
		}
	}

	if m.Cwd != "" {
		cleanTarget := filepath.Clean(m.Cwd)
		var cwdMatches []*claudeRetroTranscriptMeta
		for i := range transcripts {
			t := &transcripts[i]
			if usedPaths[t.path] {
				continue
			}
			if t.cwd != "" && filepath.Clean(t.cwd) == cleanTarget {
				cwdMatches = append(cwdMatches, t)
			}
		}
		if len(cwdMatches) == 1 {
			return cwdMatches[0]
		}
	}

	return nil
}

func parseClaudeRetroTranscript(path, claudeDir, normWorkdir string, agent *RetroAgent) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()

	type timelineItem struct {
		isCompact bool
		turn      *claudeRetroTurn
	}

	var items []timelineItem
	turnByMsgID := map[string]*claudeRetroTurn{}
	seenToolIDs := map[string]bool{}
	touched := false

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var e claudeRetroJournalEntry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			continue
		}
		if normWorkdir != "" && !touched && e.Cwd != "" && pathTouchesWorkdir(e.Cwd, normWorkdir) {
			touched = true
		}

		if e.IsAPIErrorMessage || hasClaudeRawError(e.Error) || strings.EqualFold(e.Type, "error") {
			agent.Errors++
		}

		if strings.EqualFold(e.Subtype, "compact_boundary") || strings.Contains(strings.ToLower(e.Type), "compact") {
			items = append(items, timelineItem{isCompact: true})
			continue
		}

		if e.Type != "assistant" || e.Message == nil {
			continue
		}

		msg := e.Message
		var turn *claudeRetroTurn
		if msg.ID != "" {
			turn = turnByMsgID[msg.ID]
		}
		if turn == nil {
			turn = &claudeRetroTurn{msgID: msg.ID}
			items = append(items, timelineItem{turn: turn})
			if msg.ID != "" {
				turnByMsgID[msg.ID] = turn
			}
		}
		if msg.Model != "" {
			turn.model = msg.Model
		}
		if msg.Usage != nil {
			turn.usage = mergeClaudeRetroUsage(turn.usage, *msg.Usage)
		}

		for _, block := range extractClaudeRetroBlocks(msg.Content) {
			if block.Type != "tool_use" {
				continue
			}
			if block.ID != "" {
				if seenToolIDs[block.ID] {
					continue
				}
				seenToolIDs[block.ID] = true
			}
			turn.tools = append(turn.tools, claudeRetroTool{
				id:    block.ID,
				name:  block.Name,
				input: block.Input,
			})
		}
	}

	var prevTurnCtx int64
	justCompacted := false

	for _, item := range items {
		if item.isCompact {
			agent.Compactions++
			justCompacted = true
			continue
		}

		turn := item.turn
		agent.Turns++
		if agent.Model == "" && turn.model != "" {
			agent.Model = turn.model
		}

		uncachedIn := turn.usage.InputTokens + turn.usage.CacheCreationInputTokens
		turnCtx := uncachedIn + turn.usage.CacheReadInputTokens
		agent.InputTokens += uncachedIn
		agent.CacheReadTokens += turn.usage.CacheReadInputTokens
		agent.OutputTokens += turn.usage.OutputTokens

		if turnCtx > 0 {
			agent.LastContext = turnCtx
			if turnCtx > agent.PeakContext {
				agent.PeakContext = turnCtx
			}
			if !justCompacted && prevTurnCtx >= 50_000 && turnCtx*2 <= prevTurnCtx {
				agent.Compactions++
			}
			prevTurnCtx = turnCtx
		}
		justCompacted = false

		for _, tc := range turn.tools {
			agent.Tools++
			if isClaudeRetroEditTool(tc.name) {
				if target := extractClaudeRetroToolPath(tc.input); isClaudeRetroRepoEditPath(target, claudeDir) {
					agent.RepoEdits++
				}
			}
		}
	}
	return touched
}

func mergeClaudeRetroUsage(prev, next claudeRetroUsage) claudeRetroUsage {
	if next.InputTokens > prev.InputTokens {
		prev.InputTokens = next.InputTokens
	}
	if next.CacheCreationInputTokens > prev.CacheCreationInputTokens {
		prev.CacheCreationInputTokens = next.CacheCreationInputTokens
	}
	if next.CacheReadInputTokens > prev.CacheReadInputTokens {
		prev.CacheReadInputTokens = next.CacheReadInputTokens
	}
	if next.OutputTokens > prev.OutputTokens {
		prev.OutputTokens = next.OutputTokens
	}
	return prev
}

func hasClaudeRawError(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	return s != "" && s != "null" && s != `""` && s != "false"
}

func extractClaudeRetroBlocks(raw json.RawMessage) []claudeRetroContentBlock {
	trimmed := strings.TrimSpace(string(raw))
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return nil
	}
	var blocks []claudeRetroContentBlock
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return nil
	}
	return blocks
}

func isClaudeRetroEditTool(name string) bool {
	switch name {
	case "Edit", "Write", "MultiEdit", "NotebookEdit":
		return true
	default:
		return false
	}
}

func isClaudeRetroRepoEditPath(targetPath, claudeDir string) bool {
	if strings.TrimSpace(targetPath) == "" {
		return false
	}
	clean := filepath.Clean(targetPath)
	if claudeDir != "" {
		cleanClaude := filepath.Clean(claudeDir)
		if clean == cleanClaude || strings.HasPrefix(clean, cleanClaude+string(filepath.Separator)) {
			return false
		}
	}
	slashed := filepath.ToSlash(clean)
	if strings.HasSuffix(slashed, "/.claude") || strings.Contains(slashed, "/.claude/") {
		return false
	}
	return true
}

func extractClaudeRetroToolPath(raw json.RawMessage) string {
	var fields map[string]any
	if len(raw) == 0 || json.Unmarshal(raw, &fields) != nil {
		return ""
	}
	for _, key := range []string{"file_path", "notebook_path", "path"} {
		if v, ok := fields[key].(string); ok && v != "" {
			return v
		}
	}
	return ""
}

type modelTokenRates struct {
	inputMicrosPer1M  int64
	cachedMicrosPer1M int64
	outputMicrosPer1M int64
}

func lookupModelTokenRates(model string) (modelTokenRates, bool) {
	m := strings.ToLower(strings.TrimSpace(model))
	if m == "" {
		return modelTokenRates{}, false
	}
	switch {
	case strings.Contains(m, "opus"):
		return modelTokenRates{inputMicrosPer1M: 15_000_000, cachedMicrosPer1M: 1_500_000, outputMicrosPer1M: 75_000_000}, true
	case strings.Contains(m, "sonnet"):
		return modelTokenRates{inputMicrosPer1M: 3_000_000, cachedMicrosPer1M: 300_000, outputMicrosPer1M: 15_000_000}, true
	case strings.Contains(m, "haiku"):
		return modelTokenRates{inputMicrosPer1M: 800_000, cachedMicrosPer1M: 80_000, outputMicrosPer1M: 4_000_000}, true
	case strings.Contains(m, "neon"), strings.Contains(m, "gemini-2.5-pro"), strings.Contains(m, "gemini-3"):
		return modelTokenRates{inputMicrosPer1M: 1_250_000, cachedMicrosPer1M: 312_500, outputMicrosPer1M: 10_000_000}, true
	case strings.Contains(m, "hydrogen"), strings.Contains(m, "flash"):
		return modelTokenRates{inputMicrosPer1M: 300_000, cachedMicrosPer1M: 75_000, outputMicrosPer1M: 2_500_000}, true
	case strings.Contains(m, "gpt-4o"), strings.Contains(m, "gpt-5"):
		return modelTokenRates{inputMicrosPer1M: 2_500_000, cachedMicrosPer1M: 1_250_000, outputMicrosPer1M: 10_000_000}, true
	default:
		return modelTokenRates{}, false
	}
}

// EstimateCostMicrosUSD calculates an estimated API-equivalent cost in
// micro-USD (1 USD = 1,000,000 micros) for the given model and token counts.
// Returns 0 when the model is unrecognised or no positive token counts exist.
func EstimateCostMicrosUSD(model string, inputTokens, cachedTokens, outputTokens int64) int64 {
	rates, ok := lookupModelTokenRates(model)
	if !ok {
		return 0
	}
	var total int64
	if inputTokens > 0 {
		total += (inputTokens * rates.inputMicrosPer1M) / 1_000_000
	}
	if cachedTokens > 0 {
		total += (cachedTokens * rates.cachedMicrosPer1M) / 1_000_000
	}
	if outputTokens > 0 {
		total += (outputTokens * rates.outputMicrosPer1M) / 1_000_000
	}
	return total
}

// AggregateLedgerUsageCostMicros sums estimated API-equivalent costs from
// ledger envelopes carrying UsageAttribution.
func AggregateLedgerUsageCostMicros(events []ledger.Envelope) int64 {
	var total int64
	for _, ev := range events {
		if ev.Usage == nil {
			continue
		}
		if ev.Usage.EstCostMicrosUSD > 0 {
			total += ev.Usage.EstCostMicrosUSD
			continue
		}
		total += EstimateCostMicrosUSD(ev.Usage.Model, ev.Usage.InputTokens, ev.Usage.CachedTokens, ev.Usage.OutputTokens)
	}
	return total
}

// CollectLedgerUsageCostMicros reads .bsq/ledger.jsonl under workdir
// (when present) and aggregates recorded UsageAttribution costs.
func CollectLedgerUsageCostMicros(workdir string) int64 {
	workdir = strings.TrimSpace(workdir)
	if workdir == "" {
		return 0
	}
	ledgerPath := ResolveRepoStatePath(workdir, "ledger.jsonl")
	if _, err := os.Stat(ledgerPath); err != nil {
		return 0
	}
	store, _, err := ledger.Open(ledger.Options{
		Dir:                filepath.Dir(ledgerPath),
		Fsync:              ledger.FsyncNever,
		DisableAutoCompact: true,
	})
	if err != nil {
		return 0
	}
	defer store.Close()
	events, _, err := store.ReadAll()
	if err != nil {
		return 0
	}
	return AggregateLedgerUsageCostMicros(events)
}

func sumRetroAgentsCostMicros(agents []RetroAgent) int64 {
	var total int64
	for _, a := range agents {
		total += a.EstCostMicrosUSD
	}
	return total
}

func formatMicrosUSD(micros int64) string {
	if micros <= 0 {
		return "$0.00"
	}
	if micros < 10_000 {
		return "<$0.01"
	}
	return fmt.Sprintf("$%.2f", float64(micros)/1_000_000)
}
