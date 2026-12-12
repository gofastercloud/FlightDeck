package report

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"github.com/gofastercloud/bordersquirrel/internal/gate"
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
	norm := telemetry.NewPathNormaliser()
	normWorkdirs := resolveRetroNormWorkdirs(opts, norm)
	return collectRetroDir(brainDir, opts, func(name string) (RetroSwarm, bool) {
		return collectOneSwarm(brainDir, name, normWorkdirs, norm, opts)
	})
}

func collectRetroDir(dir string, opts RetroOptions, fn func(name string) (RetroSwarm, bool)) ([]RetroSwarm, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if dir == "" || os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var swarms []RetroSwarm
	for _, entry := range entries {
		if entry.IsDir() {
			if swarm, ok := fn(entry.Name()); ok {
				swarms = append(swarms, swarm)
			}
		}
	}
	last := max(opts.Last, 1)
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

func resolveRetroNormWorkdirs(opts RetroOptions, norm *telemetry.PathNormaliser) []string {
	if opts.All || strings.TrimSpace(opts.Workdir) == "" {
		return nil
	}
	return []string{norm.Normalise(opts.Workdir)}
}

func collectOneSwarm(brainDir, coordID string, normWorkdirs []string, norm *telemetry.PathNormaliser, opts RetroOptions) (RetroSwarm, bool) {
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
	hasCoord, touchesWorkdir := false, len(normWorkdirs) == 0

	addMember := func(convID, displayName, role string, m telemetry.SwarmMemberMeta, posts int) {
		model := m.AppliedModel
		if model == "" {
			model = m.Model
		}
		agent := RetroAgent{
			Name: displayName, Role: role, Model: model,
			WorkspaceMode: m.WorkspaceMode, AddedBy: strings.TrimSpace(m.AddedBy), BoardPosts: posts,
		}
		if convID != "" {
			tPath := filepath.Join(brainDir, convID, ".system_generated", "logs", "transcript.jsonl")
			if info, err := os.Stat(tPath); err == nil && info.ModTime().After(updatedAt) {
				updatedAt = info.ModTime()
			}
			if parseRetroTranscript(tPath, brainDir, convID, opts.Workdir, normWorkdirs, norm, &agent) {
				touchesWorkdir = true
			}
		}
		finaliseRetroAgent(&agent)
		agents = append(agents, agent)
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
		addMember(convID, displayName, role, m, postCounts[name])
	}
	if !hasCoord {
		if _, err := os.Stat(filepath.Join(brainDir, coordID, ".system_generated", "logs", "transcript.jsonl")); err == nil {
			addMember(coordID, "Chief of Staff", "chief", telemetry.SwarmMemberMeta{ConversationID: coordID, Role: "coordinator"}, postCounts["coordinator"])
		}
	}
	if !touchesWorkdir {
		return RetroSwarm{}, false
	}
	return buildRetroSwarm(coordID, meta.Title, updatedAt, meta.BoardHead, agents), true
}

func buildRetroSwarm(coordID, title string, updatedAt time.Time, boardHead int, agents []RetroAgent) RetroSwarm {
	rank := func(r string) int {
		if r == "chief" {
			return 0
		}
		if r == "cto" {
			return 1
		}
		return 2
	}
	sort.Slice(agents, func(i, j int) bool {
		if ri, rj := rank(agents[i].Role), rank(agents[j].Role); ri != rj {
			return ri < rj
		}
		return strings.ToLower(agents[i].Name) < strings.ToLower(agents[j].Name)
	})
	var cost int64
	for _, a := range agents {
		cost += a.EstCostMicrosUSD
	}
	return RetroSwarm{
		CoordConvID: coordID, Title: title, UpdatedAt: updatedAt,
		BoardHead: boardHead, Agents: agents, EstCostMicrosUSD: cost,
	}
}

func swarmMatchesRetroScope(brainDir, coordID string, opts RetroOptions) bool {
	if opts.Session == "" && opts.Role == "" && !opts.StrictSession {
		return true
	}
	coordSession, coordRole := readRetroTranscriptSessionInfo(filepath.Join(brainDir, coordID, ".system_generated", "logs", "transcript.jsonl"))
	if opts.StrictSession || strings.EqualFold(opts.Role, "pm") {
		if opts.Session != "" && coordSession != "" {
			return coordSession == opts.Session && (opts.Role == "" || coordRole == "" || strings.EqualFold(coordRole, opts.Role))
		}
		return opts.Role != "" && coordRole != "" && strings.EqualFold(coordRole, opts.Role)
	}
	return (opts.Session == "" || coordSession == "" || coordSession == opts.Session) &&
		(opts.Role == "" || coordRole == "" || strings.EqualFold(coordRole, opts.Role))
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
		for _, m := range []struct{ prefix, role string }{
			{"BSQ_ROLE=orchestrator is ACTIVE (session: ", "orchestrator"},
			{"BSQ_ROLE=pm is ACTIVE (session: ", "pm"},
		} {
			if idx := strings.Index(t.Content, m.prefix); idx >= 0 {
				rest := t.Content[idx+len(m.prefix):]
				if end := strings.IndexAny(rest, ",)\r\n"); end >= 0 {
					rest = rest[:end]
				}
				if name := strings.TrimSpace(rest); name != "" {
					label, role = name, m.role
					break
				}
			}
		}
		if role == "" {
			if strings.Contains(t.Content, "BSQ_ROLE=pm") {
				role = "pm"
			} else if strings.Contains(t.Content, "BSQ_ROLE=orchestrator") {
				role = "orchestrator"
			}
		}
	}
	return label, role
}

func parseRetroTranscript(path, brainDir, convID, workdir string, normWorkdirs []string, norm *telemetry.PathNormaliser, agent *RetroAgent) bool {
	sess, err := telemetry.ParseAgyTranscript(path)
	if err != nil {
		return false
	}
	var prevTurnCtx int64
	justCompacted, touched := false, false
	for _, t := range sess.Turns {
		upperType, upperStatus := strings.ToUpper(t.Type), strings.ToUpper(t.Status)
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
		agent.PeakContext = max(agent.PeakContext, turnCtx)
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
	if agent.Role == "chief" && agent.RepoEdits > 0 {
		agent.Flags = append(agent.Flags, fmt.Sprintf("!edit(%d)", agent.RepoEdits))
	}
	if agent.Role == "worker" && strings.EqualFold(agent.WorkspaceMode, "inherit") {
		if agent.RepoEdits > 0 {
			agent.Flags = append(agent.Flags, "inherit(rw)")
		} else {
			agent.InfoFlags = []string{"inherit(ro)"}
		}
	}
	if agent.PeakContext >= 250_000 {
		agent.Flags = append(agent.Flags, "ctx>=250k")
	} else if agent.PeakContext >= 150_000 {
		agent.Flags = append(agent.Flags, "ctx>=150k")
	}
}

func normaliseRetroRole(name, rawRole string) (string, string) {
	if name == "coordinator" || strings.EqualFold(rawRole, "coordinator") {
		return "chief", "Chief of Staff"
	}
	if bsq.IsCTOName(name) || strings.EqualFold(rawRole, "cto") {
		return "cto", name
	}
	return "worker", name
}

// RetroRenderOptions configures RenderRetroWithOptions.
type RetroRenderOptions struct{ Verbose bool }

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
		fmt.Fprintf(&b, "## %s (%s)\n\n| Agent | Role | Model | Turns | Tools | Peak Ctx | Cache | Errors | Compactions | Posts | Flags |\n| --- | --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | --- |\n", title, shortID)
		for _, a := range s.Agents {
			model := a.Model
			if model == "" {
				model = "-"
			}
			df := a.Flags
			if opts.Verbose && len(a.InfoFlags) > 0 {
				df = append(append([]string(nil), a.Flags...), a.InfoFlags...)
			}
			flags := "-"
			if len(df) > 0 {
				flags = strings.Join(df, ", ")
			}
			fmt.Fprintf(&b, "| %s | %s | %s | %d | %d | %s | %d%% | %d | %d | %d | %s |\n",
				a.Name, a.Role, model, a.Turns, a.Tools,
				formatRetroTokens(a.PeakContext), a.CachePct, a.Errors, a.Compactions, a.BoardPosts, flags)
		}
		renderPerCTOBreakdown(&b, s.Agents)
		if s.EstCostMicrosUSD > 0 {
			fmt.Fprintf(&b, "\nEstimated API-equivalent cost: %s\n", telemetry.FormatMicrosUSD(s.EstCostMicrosUSD))
		}
		if cs := s.CriticSummary; cs != nil {
			writeRetroSingleRowTable(&b, "Critic Summary",
				"| Runs | Pass | Fail | First-Pass Rate | Static Catches | Ownership Catches | Revert Failures | Duration |\n| ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |",
				fmt.Sprintf("| %d | %d | %d | %.1f%% | %d | %d | %d | %dms |",
					cs.Runs, cs.PassCount, cs.FailCount, cs.FirstPassRatePct,
					cs.StaticViolations, cs.OwnershipViolations, cs.RevertCheckFailures, cs.TotalDurationMs))
		}
		if mq := s.MQSummary; mq != nil {
			writeRetroSingleRowTable(&b, "Merge Queue Summary",
				"| Total | Merged | Ejected | Queued | Active Batch | Max Batch | Bisects | Flaky Retries |\n| ---: | ---: | ---: | ---: | ---: | ---: | ---: | ---: |",
				fmt.Sprintf("| %d | %d | %d | %d | %d | %d | %d | %d |",
					mq.TotalItems, mq.MergedCount, mq.EjectedCount, mq.QueuedCount,
					mq.ActiveBatch, mq.MaxBatchSize, mq.BisectCount, mq.FlakyRetries))
		}
		if ls := s.LSPSummary; ls != nil && ls.TotalCalls > 0 {
			writeRetroSingleRowTable(&b, "LSP Navigation Summary",
				"| Calls | Hits | Daemon Hits | Est. Tool Calls Saved | Est. Tokens Saved |\n| ---: | ---: | ---: | ---: | ---: |",
				fmt.Sprintf("| %d | %d | %d | %d | %d |",
					ls.TotalCalls, ls.Hits, ls.DaemonCalls, ls.EstToolCallsSaved, ls.EstTokensSaved))
		}
	}
	return b.String()
}

func writeRetroSingleRowTable(b *strings.Builder, heading, header, row string) {
	fmt.Fprintf(b, "\n### %s\n\n%s\n%s\n", heading, header, row)
}

func attachRepoRetroTelemetry(swarms []RetroSwarm, workdir string) {
	workdir = strings.TrimSpace(workdir)
	if workdir == "" || len(swarms) == 0 {
		return
	}
	cs, mq, ls, ledgerCost := CollectCriticSummary(workdir), CollectMQSummary(workdir), CollectLSPSummary(workdir), CollectLedgerUsageCostMicros(workdir)
	if cs == nil && mq == nil && ls == nil && ledgerCost == 0 {
		return
	}
	for i := range swarms {
		swarms[i].CriticSummary, swarms[i].MQSummary, swarms[i].LSPSummary = cs, mq, ls
		if swarms[i].EstCostMicrosUSD == 0 && ledgerCost > 0 {
			swarms[i].EstCostMicrosUSD = ledgerCost
		}
	}
}

// CollectLSPSummary aggregates `bsq lsp` telemetry under <workdir>/.bsq/lsp-telemetry.jsonl.
// It returns nil if no LSP invocations were recorded.
func CollectLSPSummary(workdir string) *RetroLSPSummary {
	sum, err := telemetry.LoadLSPTelemetry(strings.TrimSpace(workdir), nil)
	if strings.TrimSpace(workdir) == "" || err != nil || sum.TotalCalls == 0 {
		return nil
	}
	return &RetroLSPSummary{
		TotalCalls: sum.TotalCalls, Hits: sum.Hits, DaemonCalls: sum.DaemonCalls,
		EstToolCallsSaved: sum.EstToolCallsSaved, EstTokensSaved: sum.EstTokensSaved, ByServer: sum.ByServer,
	}
}

// CollectCriticSummary aggregates Critic verdict receipts under
// <workdir>/.bsq/verdicts/*.json. It returns nil if no verdicts exist.
func CollectCriticSummary(workdir string) *RetroCriticSummary {
	receipts, err := telemetry.LoadVerdictReceipts(strings.TrimSpace(workdir))
	if strings.TrimSpace(workdir) == "" || err != nil || len(receipts) == 0 {
		return nil
	}
	var sum RetroCriticSummary
	firstByTask := make(map[string]telemetry.VerdictReceipt, len(receipts))
	for _, v := range receipts {
		sum.Runs++
		if v.Verdict == string(gate.VerdictPass) {
			sum.PassCount++
		} else {
			sum.FailCount++
		}
		sum.TotalDurationMs += v.DurationMs
		if af := v.AntiFalsification; af != nil {
			sum.StaticViolations += af.StaticViolations
			sum.OwnershipViolations += af.OwnershipViolations
			if (af.RevertCheckRan && !af.RevertCheckPassed) || af.RevertCheckOutcome == string(gate.RevertOutcomeFail) {
				sum.RevertCheckFailures++
			}
		}
		if prev, ok := firstByTask[v.TaskID]; !ok || (v.Attempt > 0 && (prev.Attempt == 0 || v.Attempt < prev.Attempt)) {
			firstByTask[v.TaskID] = v
		}
	}
	firstPasses := 0
	for _, v := range firstByTask {
		if v.Attempt <= 1 && v.Verdict == string(gate.VerdictPass) {
			firstPasses++
		}
	}
	sum.FirstPassRatePct = float64(firstPasses) * 100 / float64(len(firstByTask))
	return &sum
}

func readLedgerDir(stateDir string) ([]ledger.Envelope, error) {
	if _, err := os.Stat(filepath.Join(stateDir, "ledger.jsonl")); err != nil {
		return nil, nil
	}
	store, _, err := ledger.Open(ledger.Options{
		Dir: stateDir, Fsync: ledger.FsyncNever, DisableAutoCompact: true,
	})
	if err != nil {
		return nil, err
	}
	defer store.Close()
	events, _, err := store.ReadAll()
	return events, err
}

func openLedgerEvents(workdir string) []ledger.Envelope {
	workdir = strings.TrimSpace(workdir)
	if workdir == "" {
		return nil
	}
	events, _ := readLedgerDir(filepath.Dir(bsq.ResolveRepoStatePath(workdir, "ledger.jsonl")))
	return events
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
		batchSizes, batchVerify := make(map[string]int), 0
		for _, item := range snap.Items {
			if item.BatchID != "" {
				batchSizes[item.BatchID]++
			}
			switch gate.MQState(item.State) {
			case gate.MQStateMerged:
				sum.MergedCount++
			case gate.MQStateEjected:
				sum.EjectedCount++
				if strings.Contains(strings.ToLower(item.EjectReason), "bisect") {
					sum.BisectCount++
				}
			case gate.MQStateQueued:
				sum.QueuedCount++
			case gate.MQStateBisecting:
				sum.BisectCount++
			case gate.MQStateBatchVerify:
				batchVerify++
			}
		}
		for _, sz := range batchSizes {
			sum.MaxBatchSize = max(sum.MaxBatchSize, sz)
		}
		sum.ActiveBatch = batchVerify
		if snap.ActiveBatchID != "" {
			sum.ActiveBatch = batchSizes[snap.ActiveBatchID]
		}
		sum.MaxBatchSize = max(sum.MaxBatchSize, sum.ActiveBatch)
	}
	ledgerEnqueued, ledgerMerged := 0, 0
	for _, ev := range openLedgerEvents(workdir) {
		lowerType, lowerPayload := strings.ToLower(string(ev.Type)), strings.ToLower(string(ev.Payload))
		if ev.Type == "MQ_ENQUEUED" {
			hasArt = true
			ledgerEnqueued++
		} else if ev.Type == "PR_MERGED" {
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
	b.WriteString("\n### Per-CTO Breakdown\n\n| CTO | Builders | Turns | Tools | Tokens | Peak Ctx |\n| --- | ---: | ---: | ---: | ---: | ---: |\n")
	for _, c := range ctos {
		builders, turns, tools, tokens, peakCtx := 0, c.Turns, c.Tools, c.InputTokens+c.CacheReadTokens+c.OutputTokens, c.PeakContext
		for _, a := range agents {
			if a.AddedBy == c.Name && a.Name != c.Name {
				builders++
				turns += a.Turns
				tools += a.Tools
				tokens += a.InputTokens + a.CacheReadTokens + a.OutputTokens
				peakCtx = max(peakCtx, a.PeakContext)
			}
		}
		fmt.Fprintf(b, "| %s | %d | %d | %d | %s | %s |\n",
			c.Name, builders, turns, tools, formatRetroTokens(tokens), formatRetroTokens(peakCtx))
	}
}

func formatRetroTokens(n int64) string {
	if n >= 1_000_000 {
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	}
	if n >= 1_000 {
		return fmt.Sprintf("%dk", n/1_000)
	}
	return fmt.Sprintf("%d", n)
}

type claudeRetroJournalEntry struct {
	Type              string          `json:"type"`
	Subtype           string          `json:"subtype"`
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

type claudeRetroTranscriptMeta struct {
	path, projectDir, sessionID, agentName, teamName, cwd string
	modTime                                               time.Time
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
	norm := telemetry.NewPathNormaliser()
	normWorkdirs := resolveRetroNormWorkdirs(opts, norm)
	var transcripts []claudeRetroTranscriptMeta
	return collectRetroDir(filepath.Join(claudeDir, "teams"), opts, func(name string) (RetroSwarm, bool) {
		if transcripts == nil {
			transcripts = indexClaudeTranscripts(claudeDir)
		}
		return collectOneClaudeTeam(claudeDir, filepath.Join(claudeDir, "teams"), name, transcripts, opts.Workdir, normWorkdirs, norm)
	})
}

func collectOneClaudeTeam(
	claudeDir, teamsDir, teamID string, transcripts []claudeRetroTranscriptMeta,
	workdir string, normWorkdirs []string, norm *telemetry.PathNormaliser,
) (RetroSwarm, bool) {
	teamDir := filepath.Join(teamsDir, teamID)
	info, err := os.Stat(filepath.Join(teamDir, "config.json"))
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
	usedPaths, matched := map[string]bool{}, make([]*claudeRetroTranscriptMeta, len(cfg.Members))
	var leadCwd string
	isLeadMember := func(m telemetry.ClaudeTeamMember) bool {
		return (cfg.LeadAgentID != "" && m.AgentID == cfg.LeadAgentID) || strings.EqualFold(strings.TrimSpace(m.Name), "team-lead")
	}
	for i, m := range cfg.Members {
		isLead := isLeadMember(m)
		meta := matchClaudeMemberTranscript(m, isLead, cfg.LeadSessionID, teamID, cfg.Name, transcripts, usedPaths)
		matched[i] = meta
		if meta != nil {
			usedPaths[meta.path] = true
			if meta.modTime.After(updatedAt) {
				updatedAt = meta.modTime
			}
		}
		if isLead && leadCwd == "" {
			if leadCwd = m.Cwd; leadCwd == "" && meta != nil {
				leadCwd = meta.cwd
			}
		}
	}
	agents, touchesWorkdir := make([]RetroAgent, 0, len(cfg.Members)), len(normWorkdirs) == 0
	for i, m := range cfg.Members {
		role, displayName := normaliseClaudeRole(m, isLeadMember(m))
		memberCwd := m.Cwd
		if memberCwd == "" && matched[i] != nil {
			memberCwd = matched[i].cwd
		}
		if !touchesWorkdir && memberCwd != "" && telemetry.NormPathTouchesAny(norm.Normalise(memberCwd), normWorkdirs) {
			touchesWorkdir = true
		}
		wsMode := ""
		if role == "worker" && memberCwd != "" && leadCwd != "" {
			if wsMode = "worktree"; filepath.Clean(memberCwd) == filepath.Clean(leadCwd) {
				wsMode = "inherit"
			}
		}
		agent := RetroAgent{Name: displayName, Role: role, Model: m.Model, WorkspaceMode: wsMode, BoardPosts: postCounts[m.Name]}
		if matched[i] != nil && parseClaudeRetroTranscript(matched[i].path, claudeDir, workdir, normWorkdirs, norm, &agent) {
			touchesWorkdir = true
		}
		finaliseRetroAgent(&agent)
		agents = append(agents, agent)
	}
	if !touchesWorkdir {
		return RetroSwarm{}, false
	}
	coordID, title := strings.TrimSpace(cfg.LeadSessionID), strings.TrimSpace(cfg.Name)
	if coordID == "" {
		coordID = teamID
	}
	if title == "" {
		title = teamID
	}
	return buildRetroSwarm(coordID, title, updatedAt, boardHead, agents), true
}

func normaliseClaudeRole(m telemetry.ClaudeTeamMember, isLead bool) (string, string) {
	if isLead {
		return "chief", "Chief of Staff"
	}
	if bsq.IsCTOName(m.Name) || strings.EqualFold(m.AgentType, "cto") {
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
	type postKey struct{ from, ts, text string }
	seen, total := map[postKey]bool{}, 0
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		if info, err := e.Info(); err == nil && info.ModTime().After(maxMod) {
			maxMod = info.ModTime()
		}
		var msgs []struct{ From, Text, Timestamp, Type string }
		if raw, err := os.ReadFile(filepath.Join(inboxesDir, e.Name())); err != nil || json.Unmarshal(raw, &msgs) != nil {
			continue
		}
		for _, msg := range msgs {
			if strings.EqualFold(strings.TrimSpace(msg.Type), "idle_notification") {
				continue
			}
			if trimmed := strings.TrimSpace(msg.Text); strings.HasPrefix(trimmed, "{") {
				var p struct{ Type string }
				if json.Unmarshal([]byte(trimmed), &p) == nil && strings.EqualFold(p.Type, "idle_notification") {
					continue
				}
			}
			if key := (postKey{msg.From, msg.Timestamp, msg.Text}); !seen[key] {
				seen[key] = true
				total++
				if msg.From != "" {
					counts[msg.From]++
				}
			}
		}
	}
	return total, counts, maxMod
}

func scanJSONLLines(path string, fn func(line string) bool) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		if line := strings.TrimSpace(sc.Text()); line != "" && !fn(line) {
			return
		}
	}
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
		meta := claudeRetroTranscriptMeta{
			path: fullPath, projectDir: projDir,
			sessionID: strings.TrimSuffix(filepath.Base(fullPath), ".jsonl"), modTime: info.ModTime(),
		}
		scanJSONLLines(fullPath, func(line string) bool {
			var e claudeRetroJournalEntry
			if json.Unmarshal([]byte(line), &e) != nil {
				return true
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
			return meta.sessionID == "" || meta.cwd == "" || meta.agentName == "" || meta.teamName == ""
		})
		metas = append(metas, meta)
	}
	return metas
}

func matchClaudeMemberTranscript(
	m telemetry.ClaudeTeamMember, isLead bool, leadSessionID, teamID, teamName string,
	transcripts []claudeRetroTranscriptMeta, usedPaths map[string]bool,
) *claudeRetroTranscriptMeta {
	targetSess := strings.TrimSpace(m.SessionID)
	if isLead && targetSess == "" {
		targetSess = strings.TrimSpace(leadSessionID)
	}
	encodedCwd := telemetry.EncodeClaudeProjectPath(m.Cwd)
	pickBest := func(matchFn func(t claudeRetroTranscriptMeta) bool) *claudeRetroTranscriptMeta {
		var fallback *claudeRetroTranscriptMeta
		for i := range transcripts {
			if t := &transcripts[i]; !usedPaths[t.path] && matchFn(*t) {
				if encodedCwd != "" && t.projectDir == encodedCwd {
					return t
				}
				if fallback == nil {
					fallback = t
				}
			}
		}
		return fallback
	}
	if targetSess != "" {
		if hit := pickBest(func(t claudeRetroTranscriptMeta) bool { return t.sessionID == targetSess }); hit != nil {
			return hit
		}
	}
	if m.Name != "" {
		if hit := pickBest(func(t claudeRetroTranscriptMeta) bool {
			return t.agentName == m.Name && (t.teamName == "" || teamName == "" || t.teamName == teamName || t.teamName == teamID)
		}); hit != nil {
			return hit
		}
	}
	if m.Cwd != "" {
		cleanTarget := filepath.Clean(m.Cwd)
		var cwdMatches []*claudeRetroTranscriptMeta
		for i := range transcripts {
			if t := &transcripts[i]; !usedPaths[t.path] && t.cwd != "" && filepath.Clean(t.cwd) == cleanTarget {
				cwdMatches = append(cwdMatches, t)
			}
		}
		if len(cwdMatches) == 1 {
			return cwdMatches[0]
		}
	}
	return nil
}

func parseClaudeRetroTranscript(path, claudeDir, workdir string, normWorkdirs []string, norm *telemetry.PathNormaliser, agent *RetroAgent) bool {
	type claudeTurn struct {
		model string
		usage telemetry.ClaudeUsage
		tools []telemetry.ClaudeTurnTool
	}
	var turns []*claudeTurn
	var compactBefore []int
	turnByMsgID, seenToolIDs, touched := map[string]*claudeTurn{}, map[string]bool{}, false

	scanJSONLLines(path, func(line string) bool {
		var e claudeRetroJournalEntry
		if json.Unmarshal([]byte(line), &e) != nil {
			return true
		}
		if len(normWorkdirs) > 0 && !touched && e.Cwd != "" && telemetry.NormPathTouchesAny(norm.Normalise(e.Cwd), normWorkdirs) {
			touched = true
		}
		rawErr := strings.TrimSpace(string(e.Error))
		if e.IsAPIErrorMessage || (rawErr != "" && rawErr != "null" && rawErr != `""` && rawErr != "false") || strings.EqualFold(e.Type, "error") {
			agent.Errors++
		}
		if strings.EqualFold(e.Subtype, "compact_boundary") || strings.Contains(strings.ToLower(e.Type), "compact") {
			compactBefore = append(compactBefore, len(turns))
			return true
		}
		if e.Type != "assistant" || e.Message == nil {
			return true
		}
		msg := e.Message
		turn := turnByMsgID[msg.ID]
		if msg.ID == "" || turn == nil {
			turn = &claudeTurn{}
			turns = append(turns, turn)
			if msg.ID != "" {
				turnByMsgID[msg.ID] = turn
			}
		}
		if msg.Model != "" {
			turn.model = msg.Model
		}
		if u := msg.Usage; u != nil {
			turn.usage.InputTokens = max(turn.usage.InputTokens, u.InputTokens)
			turn.usage.CacheCreationInputTokens = max(turn.usage.CacheCreationInputTokens, u.CacheCreationInputTokens)
			turn.usage.CacheReadInputTokens = max(turn.usage.CacheReadInputTokens, u.CacheReadInputTokens)
			turn.usage.OutputTokens = max(turn.usage.OutputTokens, u.OutputTokens)
		}
		for _, block := range telemetry.ExtractClaudeBlocks(msg.Content) {
			if block.Type == "tool_use" && (block.ID == "" || !seenToolIDs[block.ID]) {
				if block.ID != "" {
					seenToolIDs[block.ID] = true
				}
				turn.tools = append(turn.tools, telemetry.ClaudeTurnTool{ID: block.ID, Name: block.Name, Input: block.Input})
			}
		}
		return true
	})

	var prevTurnCtx int64
	justCompacted, ci, cleanClaude := false, 0, filepath.Clean(claudeDir)
	for i, turn := range turns {
		for ci < len(compactBefore) && compactBefore[ci] <= i {
			agent.Compactions++
			justCompacted = true
			ci++
		}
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
			if tc.Name != "Edit" && tc.Name != "Write" && tc.Name != "MultiEdit" && tc.Name != "NotebookEdit" {
				continue
			}
			var fields map[string]any
			if len(tc.Input) == 0 || json.Unmarshal(tc.Input, &fields) != nil {
				continue
			}
			for _, k := range []string{"file_path", "notebook_path", "path"} {
				if target, ok := fields[k].(string); ok && target != "" {
					if claudeDir != "" {
						if clean := filepath.Clean(target); clean == cleanClaude || strings.HasPrefix(clean, cleanClaude+string(filepath.Separator)) {
							break
						}
					}
					if telemetry.IsRepoEditPathInWorkdir(target, "", "", workdir) {
						agent.RepoEdits++
					}
					break
				}
			}
		}
	}
	agent.Compactions += len(compactBefore) - ci
	return touched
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
		} else {
			total += telemetry.EstimateCostMicrosUSD(ev.Usage.Model, ev.Usage.InputTokens, ev.Usage.CachedTokens, ev.Usage.OutputTokens)
		}
	}
	return total
}

// CollectLedgerUsageCostMicros reads .bsq/ledger.jsonl under workdir
// (when present) and aggregates recorded UsageAttribution costs.
func CollectLedgerUsageCostMicros(workdir string) int64 {
	return AggregateLedgerUsageCostMicros(openLedgerEvents(workdir))
}
