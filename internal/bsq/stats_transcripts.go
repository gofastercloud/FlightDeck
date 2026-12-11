package bsq

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/dash"
	"github.com/gofastercloud/bordersquirrel/internal/ledger"
)

// collectGitWorktreePaths returns normalized paths of all git worktrees
// associated with workdir (excluding workdir itself). Returns nil if workdir is
// not a git repository or git is unavailable.
func collectGitWorktreePaths(workdir string) []string {
	wd := strings.TrimSpace(workdir)
	if wd == "" {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, "git", "-C", wd, "worktree", "list", "--porcelain")
	out, err := cmd.Output()
	if err != nil {
		return nil
	}

	mainNorm := normaliseScopePath(wd)
	seen := map[string]struct{}{mainNorm: {}}
	var extra []string
	for _, line := range bytes.Split(out, []byte{'\n'}) {
		s := strings.TrimSpace(string(line))
		if !strings.HasPrefix(s, "worktree ") {
			continue
		}
		wtPath := strings.TrimSpace(strings.TrimPrefix(s, "worktree "))
		if wtPath == "" {
			continue
		}
		norm := normaliseScopePath(wtPath)
		if norm == "" {
			continue
		}
		if _, ok := seen[norm]; ok {
			continue
		}
		seen[norm] = struct{}{}
		extra = append(extra, wtPath)
	}
	return extra
}

type scopePathNormaliser struct {
	mu    sync.Mutex
	cache map[string]string
}

func newScopePathNormaliser() *scopePathNormaliser {
	return &scopePathNormaliser{cache: make(map[string]string)}
}

func (n *scopePathNormaliser) normalise(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if n != nil {
		n.mu.Lock()
		if v, ok := n.cache[p]; ok {
			n.mu.Unlock()
			return v
		}
		n.mu.Unlock()
	}
	v := normaliseScopePath(p)
	if n != nil {
		n.mu.Lock()
		n.cache[p] = v
		n.mu.Unlock()
	}
	return v
}

func normPathTouchesAnyWorkdir(normPath string, normWorkdirs []string) bool {
	if normPath == "" {
		return false
	}
	for _, nw := range normWorkdirs {
		if normPath == nw || strings.HasPrefix(normPath, nw+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

// normaliseAndCompactTranscriptPath resolves symlinks once at parse/cache-write
// time and collapses regular file paths to their parent directory so cached
// Paths stay compact and warm lookups are pure-string prefix checks.
func normaliseAndCompactTranscriptPath(raw string, norm *scopePathNormaliser) string {
	np := norm.normalise(raw)
	if np == "" {
		return ""
	}
	if st, err := os.Stat(np); err == nil && !st.IsDir() {
		return filepath.Dir(np)
	}
	return np
}

func pathTouchesAnyWorkdir(candidate string, normWorkdirs []string) bool {
	if strings.TrimSpace(candidate) == "" {
		return false
	}
	return normPathTouchesAnyWorkdir(normaliseScopePath(candidate), normWorkdirs)
}

func normaliseWorkdirList(workdirs []string) []string {
	seen := make(map[string]struct{}, len(workdirs))
	var out []string
	for _, wd := range workdirs {
		norm := normaliseScopePath(wd)
		if norm == "" {
			continue
		}
		if _, ok := seen[norm]; ok {
			continue
		}
		seen[norm] = struct{}{}
		out = append(out, norm)
	}
	return out
}

// collectTranscriptUsage aggregates time-windowed token usage and estimated cost
// from agy (~/.gemini/antigravity-cli/brain) and claude (~/.claude/projects)
// transcripts that touch any of workdirs, skipping sessions already recorded in
// ledgerSessionsWithUsage.
func collectTranscriptUsage(
	brainDir string,
	claudeDir string,
	workdirs []string,
	since *time.Time,
	ledgerSessionsWithUsage map[string]bool,
) ledger.UsageAttribution {
	usage, _ := collectTranscriptUsageWithAlerts(brainDir, claudeDir, workdirs, since, ledgerSessionsWithUsage, dash.DefaultCacheHitMinPct)
	return usage
}

func collectTranscriptUsageWithAlerts(
	brainDir string,
	claudeDir string,
	workdirs []string,
	since *time.Time,
	ledgerSessionsWithUsage map[string]bool,
	minCachePct float64,
) (ledger.UsageAttribution, *dash.CacheRegressionAlert) {
	return collectTranscriptUsageWithCache(brainDir, claudeDir, workdirs, since, ledgerSessionsWithUsage, minCachePct, nil)
}

func collectTranscriptUsageWithCache(
	brainDir string,
	claudeDir string,
	workdirs []string,
	since *time.Time,
	ledgerSessionsWithUsage map[string]bool,
	minCachePct float64,
	cache *statsTranscriptCache,
) (ledger.UsageAttribution, *dash.CacheRegressionAlert) {
	normWorkdirs := normaliseWorkdirList(workdirs)
	if len(normWorkdirs) == 0 {
		return ledger.UsageAttribution{}, nil
	}

	var total ledger.UsageAttribution
	var worstAlert *dash.CacheRegressionAlert
	if strings.TrimSpace(brainDir) != "" {
		agy, agyAlert := collectAgyTranscriptUsageWithCache(brainDir, normWorkdirs, since, ledgerSessionsWithUsage, minCachePct, cache)
		total.InputTokens += agy.InputTokens
		total.CachedTokens += agy.CachedTokens
		total.OutputTokens += agy.OutputTokens
		total.EstCostMicrosUSD += agy.EstCostMicrosUSD
		worstAlert = pickWorstCacheAlert(worstAlert, agyAlert)
	}
	if strings.TrimSpace(claudeDir) != "" {
		cl, clAlert := collectClaudeTranscriptUsageWithCache(claudeDir, normWorkdirs, since, ledgerSessionsWithUsage, minCachePct, cache)
		total.InputTokens += cl.InputTokens
		total.CachedTokens += cl.CachedTokens
		total.OutputTokens += cl.OutputTokens
		total.EstCostMicrosUSD += cl.EstCostMicrosUSD
		worstAlert = pickWorstCacheAlert(worstAlert, clAlert)
	}
	if cache != nil {
		cache.pruneMissingAndSave()
	}
	return total, worstAlert
}

func pickWorstCacheAlert(a, b *dash.CacheRegressionAlert) *dash.CacheRegressionAlert {
	if a == nil {
		return b
	}
	if b == nil {
		return a
	}
	if b.DropPct > a.DropPct {
		return b
	}
	return a
}

type agyParsedUsage struct {
	usage   ledger.UsageAttribution
	alert   *dash.CacheRegressionAlert
	touched bool
}

func collectAgyTranscriptUsage(
	brainDir string,
	normWorkdirs []string,
	since *time.Time,
	ledgerSessionsWithUsage map[string]bool,
	minCachePct float64,
) (ledger.UsageAttribution, *dash.CacheRegressionAlert) {
	return collectAgyTranscriptUsageWithCache(brainDir, normWorkdirs, since, ledgerSessionsWithUsage, minCachePct, nil)
}

func collectAgyTranscriptUsageWithCache(
	brainDir string,
	normWorkdirs []string,
	since *time.Time,
	ledgerSessionsWithUsage map[string]bool,
	minCachePct float64,
	cache *statsTranscriptCache,
) (ledger.UsageAttribution, *dash.CacheRegressionAlert) {
	entries, err := os.ReadDir(brainDir)
	if err != nil {
		return ledger.UsageAttribution{}, nil
	}

	var total ledger.UsageAttribution
	var worstAlert *dash.CacheRegressionAlert
	seenConvs := make(map[string]struct{})
	norm := newScopePathNormaliser()

	// Pass 1: Swarm runs via members.json. If any member workspace or tool call
	// touches normWorkdirs, attribute all in-window member turns to this repo.
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		coordID := entry.Name()
		membersPath := filepath.Join(brainDir, coordID, ".system_generated", "swarm", "members.json")
		raw, err := os.ReadFile(membersPath)
		if err != nil {
			continue
		}
		var mf retroMembersFile
		if err := json.Unmarshal(raw, &mf); err != nil {
			continue
		}

		swarmTouched := false
		type memberRef struct {
			convID       string
			defaultModel string
		}
		var members []memberRef
		hasCoord := false
		memberSeen := make(map[string]struct{})

		for name, m := range mf.Members {
			convID := strings.TrimSpace(m.ConversationID)
			if convID == "" && (name == "coordinator" || strings.EqualFold(m.Role, "coordinator")) {
				convID = coordID
			}
			if convID == coordID {
				hasCoord = true
			}
			if !swarmTouched && filepath.IsAbs(strings.TrimSpace(m.Workspace)) && normPathTouchesAnyWorkdir(norm.normalise(m.Workspace), normWorkdirs) {
				swarmTouched = true
			}
			if convID != "" {
				if _, ok := memberSeen[convID]; !ok {
					memberSeen[convID] = struct{}{}
					model := strings.TrimSpace(m.AppliedModel)
					if model == "" {
						model = strings.TrimSpace(m.Model)
					}
					members = append(members, memberRef{convID: convID, defaultModel: model})
				}
			}
		}
		if !hasCoord {
			if _, ok := memberSeen[coordID]; !ok {
				memberSeen[coordID] = struct{}{}
				members = append(members, memberRef{convID: coordID})
			}
		}

		var swarmUsage ledger.UsageAttribution
		var swarmAlert *dash.CacheRegressionAlert
		for _, m := range members {
			if _, already := seenConvs[m.convID]; already {
				continue
			}
			if ledgerSessionsWithUsage[m.convID] {
				seenConvs[m.convID] = struct{}{}
				continue
			}
			tPath := filepath.Join(brainDir, m.convID, ".system_generated", "logs", "transcript.jsonl")
			parsed := parseAgyTranscriptUsage(tPath, m.defaultModel, m.convID, normWorkdirs, since, minCachePct, cache, norm)
			if parsed.touched {
				swarmTouched = true
			}
			swarmUsage.InputTokens += parsed.usage.InputTokens
			swarmUsage.CachedTokens += parsed.usage.CachedTokens
			swarmUsage.OutputTokens += parsed.usage.OutputTokens
			swarmUsage.EstCostMicrosUSD += parsed.usage.EstCostMicrosUSD
			swarmAlert = pickWorstCacheAlert(swarmAlert, parsed.alert)
		}

		if swarmTouched {
			for _, m := range members {
				seenConvs[m.convID] = struct{}{}
			}
			total.InputTokens += swarmUsage.InputTokens
			total.CachedTokens += swarmUsage.CachedTokens
			total.OutputTokens += swarmUsage.OutputTokens
			total.EstCostMicrosUSD += swarmUsage.EstCostMicrosUSD
			worstAlert = pickWorstCacheAlert(worstAlert, swarmAlert)
		}
	}

	// Pass 2: Standalone agy sessions not already attributed via a swarm.
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		convID := entry.Name()
		if _, ok := seenConvs[convID]; ok {
			continue
		}
		if ledgerSessionsWithUsage[convID] {
			continue
		}
		tPath := filepath.Join(brainDir, convID, ".system_generated", "logs", "transcript.jsonl")
		parsed := parseAgyTranscriptUsage(tPath, "", convID, normWorkdirs, since, minCachePct, cache, norm)
		if !parsed.touched {
			continue
		}
		total.InputTokens += parsed.usage.InputTokens
		total.CachedTokens += parsed.usage.CachedTokens
		total.OutputTokens += parsed.usage.OutputTokens
		total.EstCostMicrosUSD += parsed.usage.EstCostMicrosUSD
		worstAlert = pickWorstCacheAlert(worstAlert, parsed.alert)
	}

	return total, worstAlert
}

func parseAgyTranscriptUsage(path, defaultModel, agentLabel string, normWorkdirs []string, since *time.Time, minCachePct float64, cache *statsTranscriptCache, norm *scopePathNormaliser) agyParsedUsage {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return agyParsedUsage{}
	}
	// Fast mtime pre-filter so scanning 1,000+ brain dirs stays <3s.
	if since != nil && !since.IsZero() && info.ModTime().Before(*since) {
		return agyParsedUsage{}
	}

	canonPath := filepath.Clean(path)
	mtimeNs := info.ModTime().UnixNano()
	size := info.Size()

	entry, hit := cache.get(canonPath, transcriptKindAgy, mtimeNs, size)
	if !hit {
		var ok bool
		entry, ok = parseAgyTranscriptFile(canonPath, mtimeNs, size, cache, norm)
		if !ok {
			return agyParsedUsage{}
		}
		cache.put(canonPath, entry)
	}

	var out agyParsedUsage
	for _, p := range entry.Paths {
		if normPathTouchesAnyWorkdir(p, normWorkdirs) {
			out.touched = true
			break
		}
	}

	var samples []dash.TurnCacheSample
	model := defaultModel
	for _, t := range entry.Turns {
		if model == "" && t.Model != "" {
			model = t.Model
		}
		var ts time.Time
		if t.TSUnixNano != 0 {
			ts = time.Unix(0, t.TSUnixNano).UTC()
		}
		if !inStatsWindow(ts, since) {
			continue
		}
		turnModel := t.Model
		if turnModel == "" {
			turnModel = model
		}
		out.usage.InputTokens += t.InputTokens
		out.usage.CachedTokens += t.CachedTokens
		out.usage.OutputTokens += t.OutputTokens
		out.usage.EstCostMicrosUSD += EstimateCostMicrosUSD(turnModel, t.InputTokens, t.CachedTokens, t.OutputTokens)
		samples = append(samples, dash.TurnCacheSample{
			Agent:           agentLabel,
			InputTokens:     t.InputTokens,
			CacheReadTokens: t.CachedTokens,
		})
	}

	out.alert = dash.DetectCacheRegression(samples, agentLabel, minCachePct)
	return out
}

func parseAgyTranscriptFile(canonPath string, mtimeNs, size int64, cache *statsTranscriptCache, norm *scopePathNormaliser) (cachedTranscriptEntry, bool) {
	cache.notifyParse(canonPath)
	f, err := os.Open(canonPath)
	if err != nil {
		return cachedTranscriptEntry{}, false
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	entry := cachedTranscriptEntry{
		Path:      canonPath,
		Kind:      transcriptKindAgy,
		MtimeNano: mtimeNs,
		Size:      size,
	}
	rawSeen := make(map[string]struct{})
	pathSeen := make(map[string]struct{})

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var e retroTranscriptEntry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			continue
		}
		if e.Type != "PLANNER_RESPONSE" {
			continue
		}

		for _, tc := range e.ToolCalls {
			target := extractAgyRetroToolPath(tc.Args)
			if target == "" {
				continue
			}
			if _, ok := rawSeen[target]; ok {
				continue
			}
			rawSeen[target] = struct{}{}
			normTarget := normaliseAndCompactTranscriptPath(target, norm)
			if normTarget != "" {
				if _, ok := pathSeen[normTarget]; !ok {
					pathSeen[normTarget] = struct{}{}
					entry.Paths = append(entry.Paths, normTarget)
				}
			}
		}

		var tsNs int64
		if ts, err := time.Parse(time.RFC3339Nano, e.CreatedAt); err == nil && !ts.IsZero() {
			tsNs = ts.UnixNano()
		}
		entry.Turns = append(entry.Turns, cachedTranscriptTurn{
			TSUnixNano:   tsNs,
			Model:        strings.TrimSpace(e.Model),
			InputTokens:  e.InputTokens,
			CachedTokens: e.CacheReadTokens,
			OutputTokens: e.OutputTokens,
		})
	}
	return entry, true
}

func collectClaudeTranscriptUsage(
	claudeDir string,
	normWorkdirs []string,
	since *time.Time,
	ledgerSessionsWithUsage map[string]bool,
	minCachePct float64,
) (ledger.UsageAttribution, *dash.CacheRegressionAlert) {
	return collectClaudeTranscriptUsageWithCache(claudeDir, normWorkdirs, since, ledgerSessionsWithUsage, minCachePct, nil)
}

func collectClaudeTranscriptUsageWithCache(
	claudeDir string,
	normWorkdirs []string,
	since *time.Time,
	ledgerSessionsWithUsage map[string]bool,
	minCachePct float64,
	cache *statsTranscriptCache,
) (ledger.UsageAttribution, *dash.CacheRegressionAlert) {
	projectsDir := filepath.Join(claudeDir, "projects")
	projEntries, err := os.ReadDir(projectsDir)
	if err != nil {
		return ledger.UsageAttribution{}, nil
	}

	var jsonlPaths []string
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
			if !fe.IsDir() && strings.HasSuffix(fe.Name(), ".jsonl") {
				jsonlPaths = append(jsonlPaths, filepath.Join(projPath, fe.Name()))
				continue
			}
			if fe.IsDir() {
				subDir := filepath.Join(projPath, fe.Name(), "subagents")
				subFiles, err := os.ReadDir(subDir)
				if err != nil {
					continue
				}
				for _, sf := range subFiles {
					if !sf.IsDir() && strings.HasSuffix(sf.Name(), ".jsonl") {
						jsonlPaths = append(jsonlPaths, filepath.Join(subDir, sf.Name()))
					}
				}
			}
		}
	}

	var total ledger.UsageAttribution
	var worstAlert *dash.CacheRegressionAlert
	norm := newScopePathNormaliser()
	for _, p := range jsonlPaths {
		sessionID := strings.TrimSuffix(filepath.Base(p), ".jsonl")
		if ledgerSessionsWithUsage[sessionID] {
			continue
		}
		info, err := os.Stat(p)
		if err != nil || info.IsDir() {
			continue
		}
		if since != nil && !since.IsZero() && info.ModTime().Before(*since) {
			continue
		}
		u, alert := parseClaudeTranscriptUsage(p, info, sessionID, normWorkdirs, since, minCachePct, cache, norm)
		total.InputTokens += u.InputTokens
		total.CachedTokens += u.CachedTokens
		total.OutputTokens += u.OutputTokens
		total.EstCostMicrosUSD += u.EstCostMicrosUSD
		worstAlert = pickWorstCacheAlert(worstAlert, alert)
	}
	return total, worstAlert
}

func parseClaudeTranscriptUsage(path string, info os.FileInfo, sessionID string, normWorkdirs []string, since *time.Time, minCachePct float64, cache *statsTranscriptCache, norm *scopePathNormaliser) (ledger.UsageAttribution, *dash.CacheRegressionAlert) {
	canonPath := filepath.Clean(path)
	var mtimeNs, size int64
	if info != nil {
		mtimeNs = info.ModTime().UnixNano()
		size = info.Size()
	} else if st, err := os.Stat(canonPath); err == nil {
		mtimeNs = st.ModTime().UnixNano()
		size = st.Size()
	}

	entry, hit := cache.get(canonPath, transcriptKindClaude, mtimeNs, size)
	if !hit {
		var ok bool
		entry, ok = parseClaudeTranscriptFile(canonPath, mtimeNs, size, cache, norm)
		if !ok {
			return ledger.UsageAttribution{}, nil
		}
		cache.put(canonPath, entry)
	}

	touched := false
	for _, p := range entry.Paths {
		if normPathTouchesAnyWorkdir(p, normWorkdirs) {
			touched = true
			break
		}
	}
	if !touched {
		return ledger.UsageAttribution{}, nil
	}

	var out ledger.UsageAttribution
	var samples []dash.TurnCacheSample
	for _, t := range entry.Turns {
		var ts time.Time
		if t.TSUnixNano != 0 {
			ts = time.Unix(0, t.TSUnixNano).UTC()
		}
		if !inStatsWindow(ts, since) {
			continue
		}
		out.InputTokens += t.InputTokens
		out.CachedTokens += t.CachedTokens
		out.OutputTokens += t.OutputTokens
		out.EstCostMicrosUSD += EstimateCostMicrosUSD(t.Model, t.InputTokens, t.CachedTokens, t.OutputTokens)
		samples = append(samples, dash.TurnCacheSample{
			Agent:           sessionID,
			InputTokens:     t.InputTokens,
			CacheReadTokens: t.CachedTokens,
		})
	}
	return out, dash.DetectCacheRegression(samples, sessionID, minCachePct)
}

func parseClaudeTranscriptFile(canonPath string, mtimeNs, size int64, cache *statsTranscriptCache, norm *scopePathNormaliser) (cachedTranscriptEntry, bool) {
	cache.notifyParse(canonPath)
	f, err := os.Open(canonPath)
	if err != nil {
		return cachedTranscriptEntry{}, false
	}
	defer f.Close()

	type claudeTimedTurn struct {
		turn claudeRetroTurn
		ts   time.Time
	}

	var turns []*claudeTimedTurn
	turnByMsgID := map[string]*claudeTimedTurn{}
	rawSeen := make(map[string]struct{})
	pathSeen := make(map[string]struct{})
	var paths []string
	addPath := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" {
			return
		}
		if _, ok := rawSeen[p]; ok {
			return
		}
		rawSeen[p] = struct{}{}
		np := normaliseAndCompactTranscriptPath(p, norm)
		if np == "" {
			return
		}
		if _, ok := pathSeen[np]; !ok {
			pathSeen[np] = struct{}{}
			paths = append(paths, np)
		}
	}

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
		addPath(e.Cwd)
		if e.Type != "assistant" || e.Message == nil {
			continue
		}

		ts, _ := time.Parse(time.RFC3339Nano, e.Timestamp)
		msg := e.Message
		var tt *claudeTimedTurn
		if msg.ID != "" {
			tt = turnByMsgID[msg.ID]
		}
		if tt == nil {
			tt = &claudeTimedTurn{
				turn: claudeRetroTurn{msgID: msg.ID},
				ts:   ts,
			}
			turns = append(turns, tt)
			if msg.ID != "" {
				turnByMsgID[msg.ID] = tt
			}
		} else if !ts.IsZero() && (tt.ts.IsZero() || ts.After(tt.ts)) {
			tt.ts = ts
		}
		if msg.Model != "" {
			tt.turn.model = msg.Model
		}
		if msg.Usage != nil {
			tt.turn.usage = mergeClaudeRetroUsage(tt.turn.usage, *msg.Usage)
		}
		for _, block := range extractClaudeRetroBlocks(msg.Content) {
			if block.Type != "tool_use" {
				continue
			}
			addPath(extractClaudeRetroToolPath(block.Input))
		}
	}

	cachedTurns := make([]cachedTranscriptTurn, 0, len(turns))
	for _, tt := range turns {
		var tsNs int64
		if !tt.ts.IsZero() {
			tsNs = tt.ts.UnixNano()
		}
		cachedTurns = append(cachedTurns, cachedTranscriptTurn{
			TSUnixNano:   tsNs,
			Model:        tt.turn.model,
			InputTokens:  tt.turn.usage.InputTokens + tt.turn.usage.CacheCreationInputTokens,
			CachedTokens: tt.turn.usage.CacheReadInputTokens,
			OutputTokens: tt.turn.usage.OutputTokens,
		})
	}

	return cachedTranscriptEntry{
		Path:      canonPath,
		Kind:      transcriptKindClaude,
		MtimeNano: mtimeNs,
		Size:      size,
		Paths:     paths,
		Turns:     cachedTurns,
	}, true
}
