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

	"github.com/gofastercloud/bordersquirrel/internal/ledger"
	"github.com/gofastercloud/bordersquirrel/internal/telemetry"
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
	Name             string   `json:"name"`
	Role             string   `json:"role"`
	Model            string   `json:"model,omitempty"`
	WorkspaceMode    string   `json:"workspace_mode,omitempty"`
	AddedBy          string   `json:"added_by,omitempty"`
	Turns            int      `json:"turns"`
	Tools            int      `json:"tools"`
	InputTokens      int64    `json:"input_tokens"`
	CacheReadTokens  int64    `json:"cache_read_tokens"`
	OutputTokens     int64    `json:"output_tokens"`
	EstCostMicrosUSD int64    `json:"est_cost_micros_usd,omitempty"`
	PeakContext      int64    `json:"peak_context"`
	LastContext      int64    `json:"last_context"`
	CachePct         int      `json:"cache_pct"`
	Errors           int      `json:"errors"`
	Compactions      int      `json:"compactions"`
	BoardPosts       int      `json:"board_posts"`
	RepoEdits        int      `json:"repo_edits"`
	Flags            []string `json:"flags,omitempty"`
	InfoFlags        []string `json:"info_flags,omitempty"`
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
	CoordConvID      string              `json:"coord_conv_id"`
	Title            string              `json:"title,omitempty"`
	UpdatedAt        time.Time           `json:"updated_at"`
	BoardHead        int                 `json:"board_head"`
	Agents           []RetroAgent        `json:"agents"`
	EstCostMicrosUSD int64               `json:"est_cost_micros_usd,omitempty"`
	CriticSummary    *RetroCriticSummary `json:"critic_summary,omitempty"`
	MQSummary        *RetroMQSummary     `json:"mq_summary,omitempty"`
	LSPSummary       *RetroLSPSummary    `json:"lsp_summary,omitempty"`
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
		brainDir = telemetry.DefaultBrainDir()
	}
	if brainDir == "" {
		return nil, nil
	}
	entries, err := os.ReadDir(brainDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}

	norm := telemetry.NewPathNormaliser()
	normWorkdir := resolveRetroNormWorkdir(opts, norm)

	var swarms []RetroSwarm
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		if swarm, ok := collectOneSwarm(brainDir, entry.Name(), normWorkdir, norm, opts); ok {
			swarms = append(swarms, swarm)
		}
	}
	return finaliseRetroSwarms(swarms, opts.Last, opts.Workdir), nil
}

func resolveRetroNormWorkdir(opts RetroOptions, norm *telemetry.PathNormaliser) string {
	if opts.All || strings.TrimSpace(opts.Workdir) == "" {
		return ""
	}
	return norm.Normalise(opts.Workdir)
}

func finaliseRetroSwarms(swarms []RetroSwarm, last int, workdir string) []RetroSwarm {
	if last <= 0 {
		last = 1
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
	attachRepoRetroTelemetry(swarms, workdir)
	return swarms
}

func collectOneSwarm(brainDir, coordID, normWorkdir string, norm *telemetry.PathNormaliser, opts RetroOptions) (RetroSwarm, bool) {
	if !swarmMatchesRetroScope(brainDir, coordID, opts) {
		return RetroSwarm{}, false
	}
	meta, ok := telemetry.LoadSwarmMeta(brainDir, coordID, 1_000_000, nil)
	if !ok {
		return RetroSwarm{}, false
	}

	postCounts := make(map[string]int, len(meta.BoardPosts))
	for _, p := range meta.BoardPosts {
		if p.Agent != "" {
			postCounts[p.Agent]++
		}
	}

	updatedAt := meta.MembersModTime
	agents := make([]RetroAgent, 0, len(meta.MembersByName)+1)
	hasCoord := false
	touchesWorkdir := normWorkdir == ""
	var normWorkdirs []string
	if normWorkdir != "" {
		normWorkdirs = []string{normWorkdir}
	}

	for name, m := range meta.MembersByName {
		convID := m.ConversationID
		if convID == "" && (name == "coordinator" || strings.EqualFold(m.Role, "coordinator")) {
			convID = coordID
		}
		role, displayName := normaliseRetroRole(name, m.Role)
		if role == "chief" {
			hasCoord = true
		}
		if !touchesWorkdir && filepath.IsAbs(strings.TrimSpace(m.Workspace)) &&
			telemetry.NormPathTouchesAny(norm.Normalise(m.Workspace), normWorkdirs) {
			touchesWorkdir = true
		}

		agent, mtime, touched := buildRetroAgent(brainDir, convID, displayName, role, m, postCounts[name], opts.Workdir, normWorkdirs, norm)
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
			agent, mtime, touched := buildRetroAgent(brainDir, coordID, "Chief of Staff", "chief", telemetry.SwarmMemberMeta{
				ConversationID: coordID,
				Role:           "coordinator",
			}, postCounts["coordinator"], opts.Workdir, normWorkdirs, norm)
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

	sortRetroAgents(agents)
	return RetroSwarm{
		CoordConvID:      coordID,
		Title:            meta.Title,
		UpdatedAt:        updatedAt,
		BoardHead:        meta.BoardHead,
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
	sess, err := telemetry.ParseAgyTranscript(path)
	if err != nil {
		return "", ""
	}
	var label, role string
	for _, t := range sess.Turns {
		if t.Type != "SYSTEM_MESSAGE" {
			continue
		}
		if lbl, r := parseRetroSessionLabelAndRole(t.Content); lbl != "" || r != "" {
			if lbl != "" {
				label = lbl
			}
			if r != "" {
				role = r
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

func buildRetroAgent(
	brainDir, convID, displayName, role string,
	m telemetry.SwarmMemberMeta,
	posts int,
	workdir string,
	normWorkdirs []string,
	norm *telemetry.PathNormaliser,
) (RetroAgent, time.Time, bool) {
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
		touched = parseRetroTranscript(tPath, brainDir, convID, workdir, normWorkdirs, norm, &agent)
	}

	finaliseRetroAgent(&agent)
	return agent, mtime, touched
}

func parseRetroTranscript(
	path, brainDir, convID, workdir string,
	normWorkdirs []string,
	norm *telemetry.PathNormaliser,
	agent *RetroAgent,
) bool {
	sess, err := telemetry.ParseAgyTranscript(path)
	if err != nil {
		return false
	}

	var prevTurnCtx int64
	justCompacted := false
	touched := false

	for _, t := range sess.Turns {
		upperType := strings.ToUpper(t.Type)
		upperStatus := strings.ToUpper(t.Status)
		if strings.Contains(upperStatus, "ERROR") || strings.Contains(upperStatus, "FAIL") || strings.Contains(upperType, "ERROR") {
			agent.Errors++
		}
		if strings.Contains(upperType, "COMPACT") {
			agent.Compactions++
			justCompacted = true
			continue
		}
		if t.Type != "PLANNER_RESPONSE" {
			continue
		}

		agent.Turns++
		if agent.Model == "" && t.Model != "" {
			agent.Model = t.Model
		}
		agent.InputTokens += t.InputTokens
		agent.CacheReadTokens += t.CacheReadTokens
		agent.OutputTokens += t.OutputTokens
		applyRetroTurnContext(agent, t.InputTokens+t.CacheReadTokens, &prevTurnCtx, &justCompacted)

		agent.Tools += len(t.ToolCalls)
		if len(normWorkdirs) > 0 && !touched {
			for _, tp := range t.ToolPaths {
				if telemetry.NormPathTouchesAny(norm.Normalise(tp), normWorkdirs) {
					touched = true
					break
				}
			}
		}
		agent.RepoEdits += len(telemetry.ExtractRepoEdits(t.ToolCalls, brainDir, convID, workdir))
	}
	return touched
}

func applyRetroTurnContext(agent *RetroAgent, turnCtx int64, prevTurnCtx *int64, justCompacted *bool) {
	if turnCtx > 0 {
		agent.LastContext = turnCtx
		if turnCtx > agent.PeakContext {
			agent.PeakContext = turnCtx
		}
		if !*justCompacted && *prevTurnCtx >= 50_000 && turnCtx*2 <= *prevTurnCtx {
			agent.Compactions++
		}
		*prevTurnCtx = turnCtx
	}
	*justCompacted = false
}

func finaliseRetroAgent(agent *RetroAgent) {
	agent.CachePct = int(telemetry.CacheHitPct(agent.InputTokens, agent.CacheReadTokens))
	agent.EstCostMicrosUSD = telemetry.EstimateCostMicrosUSD(agent.Model, agent.InputTokens, agent.CacheReadTokens, agent.OutputTokens)
	agent.Flags = computeRetroFlags(*agent)
	agent.InfoFlags = computeRetroInfoFlags(*agent)
}

func sortRetroAgents(agents []RetroAgent) {
	sort.Slice(agents, func(i, j int) bool {
		ri, rj := retroRoleRank(agents[i].Role), retroRoleRank(agents[j].Role)
		if ri != rj {
			return ri < rj
		}
		return strings.ToLower(agents[i].Name) < strings.ToLower(agents[j].Name)
	})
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
				a.Name, a.Role, model, a.Turns, a.Tools,
				formatRetroTokens(a.PeakContext), a.CachePct, a.Errors, a.Compactions, a.BoardPosts, flags,
			)
		}

		renderPerCTOBreakdown(&b, s.Agents)
		if s.EstCostMicrosUSD > 0 {
			fmt.Fprintf(&b, "\nEstimated API-equivalent cost: %s\n", telemetry.FormatMicrosUSD(s.EstCostMicrosUSD))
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
		cs.Runs, cs.PassCount, cs.FailCount, cs.FirstPassRatePct,
		cs.StaticViolations, cs.OwnershipViolations, cs.RevertCheckFailures, cs.TotalDurationMs,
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
		mq.TotalItems, mq.MergedCount, mq.EjectedCount, mq.QueuedCount,
		mq.ActiveBatch, mq.MaxBatchSize, mq.BisectCount, mq.FlakyRetries,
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
		ls.TotalCalls, ls.Hits, ls.DaemonCalls, ls.EstToolCallsSaved, ls.EstTokensSaved,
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
	sum, err := telemetry.LoadLSPTelemetry(workdir, nil)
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
	receipts, err := telemetry.LoadVerdictReceipts(workdir)
	if err != nil || len(receipts) == 0 {
		return nil
	}

	var sum RetroCriticSummary
	firstAttemptByTask := make(map[string]telemetry.VerdictReceipt, len(receipts))
	for _, v := range receipts {
		sum.Runs++
		if v.Verdict == string(VerdictPass) {
			sum.PassCount++
		} else {
			sum.FailCount++
		}
		sum.TotalDurationMs += v.DurationMs
		if v.AntiFalsification != nil {
			sum.StaticViolations += v.AntiFalsification.StaticViolations
			sum.OwnershipViolations += v.AntiFalsification.OwnershipViolations
			if (v.AntiFalsification.RevertCheckRan && !v.AntiFalsification.RevertCheckPassed) ||
				v.AntiFalsification.RevertCheckOutcome == string(RevertOutcomeFail) {
				sum.RevertCheckFailures++
			}
		}
		prev, exists := firstAttemptByTask[v.TaskID]
		if !exists || (v.Attempt > 0 && (prev.Attempt == 0 || v.Attempt < prev.Attempt)) {
			firstAttemptByTask[v.TaskID] = v
		}
	}
	if len(firstAttemptByTask) > 0 {
		firstPasses := 0
		for _, v := range firstAttemptByTask {
			if v.Attempt <= 1 && v.Verdict == string(VerdictPass) {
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

	if snap, err := telemetry.LoadMQQueue(workdir); err == nil && snap != nil {
		hasArt = true
		sum.TotalItems = len(snap.Items)
		batchSizes := make(map[string]int)
		batchVerify := 0
		for _, item := range snap.Items {
			if item.BatchID != "" {
				batchSizes[item.BatchID]++
			}
			switch MQState(item.State) {
			case MQStateMerged:
				sum.MergedCount++
			case MQStateEjected:
				sum.EjectedCount++
				if strings.Contains(strings.ToLower(item.EjectReason), "bisect") {
					sum.BisectCount++
				}
			case MQStateQueued:
				sum.QueuedCount++
			case MQStateBisecting:
				sum.BisectCount++
			case MQStateBatchVerify:
				batchVerify++
			}
		}
		for _, sz := range batchSizes {
			if sz > sum.MaxBatchSize {
				sum.MaxBatchSize = sz
			}
		}
		if snap.ActiveBatchID != "" {
			sum.ActiveBatch = batchSizes[snap.ActiveBatchID]
		} else {
			sum.ActiveBatch = batchVerify
		}
		if sum.ActiveBatch > sum.MaxBatchSize {
			sum.MaxBatchSize = sum.ActiveBatch
		}
	}

	ledgerPath := filepath.Join(ResolveLedgerDir(workdir), "ledger.jsonl")
	if f, err := os.Open(ledgerPath); err == nil {
		defer f.Close()
		scanner := bufio.NewScanner(f)
		scanner.Buffer(make([]byte, 0, 16*1024), 4*1024*1024)
		ledgerEnqueued, ledgerMerged := 0, 0
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line == "" {
				continue
			}
			var ev struct {
				Type    string          `json:"type"`
				Payload json.RawMessage `json:"payload"`
			}
			if json.Unmarshal([]byte(line), &ev) != nil {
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
			c.Name, builders, turns, tools, formatRetroTokens(tokens), formatRetroTokens(peakCtx),
		)
	}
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

type claudeInboxMessage struct {
	From      string `json:"from"`
	Text      string `json:"text"`
	Timestamp string `json:"timestamp"`
	Type      string `json:"type"`
}

type claudeRetroJournalEntry struct {
	Type              string          `json:"type"`
	Subtype           string          `json:"subtype"`
	Timestamp         string          `json:"timestamp"`
	SessionID         string          `json:"sessionId"`
	Cwd               string          `json:"cwd"`
	AgentName         string          `json:"agentName"`
	TeamName          string          `json:"teamName"`
	IsAPIErrorMessage bool            `json:"isApiErrorMessage"`
	Error             json.RawMessage `json:"error"`
	Message           *struct {
		ID      string                 `json:"id"`
		Model   string                 `json:"model"`
		Content json.RawMessage        `json:"content"`
		Usage   *telemetry.ClaudeUsage `json:"usage"`
	} `json:"message"`
}

type claudeRetroTurn struct {
	msgID string
	model string
	usage telemetry.ClaudeUsage
	tools []telemetry.ClaudeTurnTool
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
		claudeDir = telemetry.DefaultClaudeDir()
	}
	if claudeDir == "" {
		return nil, nil
	}

	teamsDir := filepath.Join(claudeDir, "teams")
	entries, err := os.ReadDir(teamsDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}

	norm := telemetry.NewPathNormaliser()
	normWorkdir := resolveRetroNormWorkdir(opts, norm)
	transcripts := indexClaudeTranscripts(claudeDir)

	var swarms []RetroSwarm
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		if swarm, ok := collectOneClaudeTeam(claudeDir, teamsDir, entry.Name(), transcripts, opts.Workdir, normWorkdir, norm); ok {
			swarms = append(swarms, swarm)
		}
	}
	return finaliseRetroSwarms(swarms, opts.Last, opts.Workdir), nil
}

func collectOneClaudeTeam(
	claudeDir, teamsDir, teamID string,
	transcripts []claudeRetroTranscriptMeta,
	workdir, normWorkdir string,
	norm *telemetry.PathNormaliser,
) (RetroSwarm, bool) {
	teamDir := filepath.Join(teamsDir, teamID)
	configPath := filepath.Join(teamDir, "config.json")
	info, err := os.Stat(configPath)
	if err != nil || info.IsDir() {
		return RetroSwarm{}, false
	}
	cfg, err := telemetry.LoadClaudeTeam(teamDir)
	if err != nil {
		return RetroSwarm{}, false
	}

	updatedAt := info.ModTime()
	boardHead, postCounts, inboxMod := parseClaudeInboxes(filepath.Join(teamDir, "inboxes"))
	if inboxMod.After(updatedAt) {
		updatedAt = inboxMod
	}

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
	var normWorkdirs []string
	if normWorkdir != "" {
		normWorkdirs = []string{normWorkdir}
	}

	for i, m := range cfg.Members {
		isLead := isClaudeTeamLead(m, cfg.LeadAgentID)
		role, displayName := normaliseClaudeRole(m, isLead)

		memberCwd := m.Cwd
		if memberCwd == "" && matched[i] != nil {
			memberCwd = matched[i].cwd
		}
		if !touchesWorkdir && memberCwd != "" && telemetry.NormPathTouchesAny(norm.Normalise(memberCwd), normWorkdirs) {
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
			if parseClaudeRetroTranscript(matched[i].path, claudeDir, workdir, normWorkdirs, norm, &agent) {
				touchesWorkdir = true
			}
		}
		finaliseRetroAgent(&agent)
		agents = append(agents, agent)
	}

	if !touchesWorkdir {
		return RetroSwarm{}, false
	}

	sortRetroAgents(agents)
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

func isClaudeTeamLead(m telemetry.ClaudeTeamMember, leadAgentID string) bool {
	if leadAgentID != "" && m.AgentID == leadAgentID {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(m.Name), "team-lead")
}

func normaliseClaudeRole(m telemetry.ClaudeTeamMember, isLead bool) (role, displayName string) {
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
		if info, err := e.Info(); err == nil && info.ModTime().After(maxMod) {
			maxMod = info.ModTime()
		}
		raw, err := os.ReadFile(filepath.Join(inboxesDir, e.Name()))
		if err != nil {
			continue
		}
		var msgs []claudeInboxMessage
		if json.Unmarshal(raw, &msgs) != nil {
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
	paths := telemetry.DiscoverClaudeTranscripts(claudeDir, "", nil)
	metas := make([]claudeRetroTranscriptMeta, 0, len(paths))
	for _, fullPath := range paths {
		info, err := os.Stat(fullPath)
		if err != nil {
			continue
		}
		projDir := filepath.Base(filepath.Dir(fullPath))
		if projDir == "subagents" {
			projDir = filepath.Base(filepath.Dir(filepath.Dir(filepath.Dir(fullPath))))
		}
		metas = append(metas, readClaudeTranscriptMeta(fullPath, projDir, info.ModTime()))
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
		if json.Unmarshal([]byte(line), &e) != nil {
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
	m telemetry.ClaudeTeamMember,
	isLead bool,
	leadSessionID, teamID, teamName string,
	transcripts []claudeRetroTranscriptMeta,
	usedPaths map[string]bool,
) *claudeRetroTranscriptMeta {
	targetSess := strings.TrimSpace(m.SessionID)
	if isLead && targetSess == "" {
		targetSess = strings.TrimSpace(leadSessionID)
	}
	encodedCwd := telemetry.EncodeClaudeProjectPath(m.Cwd)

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
			if !usedPaths[t.path] && t.cwd != "" && filepath.Clean(t.cwd) == cleanTarget {
				cwdMatches = append(cwdMatches, t)
			}
		}
		if len(cwdMatches) == 1 {
			return cwdMatches[0]
		}
	}
	return nil
}

func parseClaudeRetroTranscript(
	path, claudeDir, workdir string,
	normWorkdirs []string,
	norm *telemetry.PathNormaliser,
	agent *RetroAgent,
) bool {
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
		if json.Unmarshal([]byte(line), &e) != nil {
			continue
		}
		if len(normWorkdirs) > 0 && !touched && e.Cwd != "" && telemetry.NormPathTouchesAny(norm.Normalise(e.Cwd), normWorkdirs) {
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
			turn.usage = maxClaudeUsage(turn.usage, *msg.Usage)
		}
		for _, block := range telemetry.ExtractClaudeBlocks(msg.Content) {
			if block.Type != "tool_use" {
				continue
			}
			if block.ID != "" {
				if seenToolIDs[block.ID] {
					continue
				}
				seenToolIDs[block.ID] = true
			}
			turn.tools = append(turn.tools, telemetry.ClaudeTurnTool{
				ID:    block.ID,
				Name:  block.Name,
				Input: block.Input,
			})
		}
	}

	var prevTurnCtx int64
	justCompacted := false
	cleanClaude := filepath.Clean(claudeDir)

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
		uncachedIn := turn.usage.UncachedInput()
		agent.InputTokens += uncachedIn
		agent.CacheReadTokens += turn.usage.CacheReadInputTokens
		agent.OutputTokens += turn.usage.OutputTokens
		applyRetroTurnContext(agent, uncachedIn+turn.usage.CacheReadInputTokens, &prevTurnCtx, &justCompacted)

		for _, tc := range turn.tools {
			agent.Tools++
			if !isClaudeRetroEditTool(tc.Name) {
				continue
			}
			target := extractClaudeRetroToolPath(tc.Input)
			if target == "" {
				continue
			}
			if claudeDir != "" {
				cleanTarget := filepath.Clean(target)
				if cleanTarget == cleanClaude || strings.HasPrefix(cleanTarget, cleanClaude+string(filepath.Separator)) {
					continue
				}
			}
			if telemetry.IsRepoEditPathInWorkdir(target, "", "", workdir) {
				agent.RepoEdits++
			}
		}
	}
	return touched
}

func maxClaudeUsage(prev, next telemetry.ClaudeUsage) telemetry.ClaudeUsage {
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

func isClaudeRetroEditTool(name string) bool {
	switch name {
	case "Edit", "Write", "MultiEdit", "NotebookEdit":
		return true
	default:
		return false
	}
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

// EstimateCostMicrosUSD calculates an estimated API-equivalent cost in
// micro-USD (1 USD = 1,000,000 micros) for the given model and token counts.
// Returns 0 when the model is unrecognised or no positive token counts exist.
func EstimateCostMicrosUSD(model string, inputTokens, cachedTokens, outputTokens int64) int64 {
	return telemetry.EstimateCostMicrosUSD(model, inputTokens, cachedTokens, outputTokens)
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
		total += telemetry.EstimateCostMicrosUSD(ev.Usage.Model, ev.Usage.InputTokens, ev.Usage.CachedTokens, ev.Usage.OutputTokens)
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

// Compatibility aliases/helpers for internal/bsq/stats*.go until stats is rewired onto telemetry.
type retroMembersFile = telemetry.SwarmMembersFile

type retroTranscriptEntry struct {
	Type            string                  `json:"type"`
	Status          string                  `json:"status"`
	CreatedAt       string                  `json:"created_at"`
	Model           string                  `json:"model"`
	InputTokens     int64                   `json:"input_tokens"`
	CacheReadTokens int64                   `json:"cache_read_tokens"`
	OutputTokens    int64                   `json:"output_tokens"`
	ToolCalls       []telemetry.AgyToolCall `json:"tool_calls"`
}

func normaliseScopePath(p string) string { return telemetry.NormaliseScopePath(p) }

func extractAgyRetroToolPath(args map[string]string) string {
	paths := telemetry.ExtractToolPaths([]telemetry.AgyToolCall{{Args: args}})
	if len(paths) > 0 {
		return paths[0]
	}
	return ""
}

func mergeClaudeRetroUsage(prev, next telemetry.ClaudeUsage) telemetry.ClaudeUsage {
	return maxClaudeUsage(prev, next)
}

func extractClaudeRetroBlocks(raw json.RawMessage) []telemetry.ClaudeContentBlock {
	return telemetry.ExtractClaudeBlocks(raw)
}
