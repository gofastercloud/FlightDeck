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
	"time"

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

func pathTouchesAnyWorkdir(candidate string, normWorkdirs []string) bool {
	if strings.TrimSpace(candidate) == "" {
		return false
	}
	for _, nw := range normWorkdirs {
		if pathTouchesWorkdir(candidate, nw) {
			return true
		}
	}
	return false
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
	normWorkdirs := normaliseWorkdirList(workdirs)
	if len(normWorkdirs) == 0 {
		return ledger.UsageAttribution{}
	}

	var total ledger.UsageAttribution
	if strings.TrimSpace(brainDir) != "" {
		agy := collectAgyTranscriptUsage(brainDir, normWorkdirs, since, ledgerSessionsWithUsage)
		total.InputTokens += agy.InputTokens
		total.CachedTokens += agy.CachedTokens
		total.OutputTokens += agy.OutputTokens
		total.EstCostMicrosUSD += agy.EstCostMicrosUSD
	}
	if strings.TrimSpace(claudeDir) != "" {
		cl := collectClaudeTranscriptUsage(claudeDir, normWorkdirs, since, ledgerSessionsWithUsage)
		total.InputTokens += cl.InputTokens
		total.CachedTokens += cl.CachedTokens
		total.OutputTokens += cl.OutputTokens
		total.EstCostMicrosUSD += cl.EstCostMicrosUSD
	}
	return total
}

type agyParsedUsage struct {
	usage   ledger.UsageAttribution
	touched bool
}

func collectAgyTranscriptUsage(
	brainDir string,
	normWorkdirs []string,
	since *time.Time,
	ledgerSessionsWithUsage map[string]bool,
) ledger.UsageAttribution {
	entries, err := os.ReadDir(brainDir)
	if err != nil {
		return ledger.UsageAttribution{}
	}

	var total ledger.UsageAttribution
	seenConvs := make(map[string]struct{})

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
			if !swarmTouched && filepath.IsAbs(strings.TrimSpace(m.Workspace)) && pathTouchesAnyWorkdir(m.Workspace, normWorkdirs) {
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
		for _, m := range members {
			if _, already := seenConvs[m.convID]; already {
				continue
			}
			if ledgerSessionsWithUsage[m.convID] {
				seenConvs[m.convID] = struct{}{}
				continue
			}
			tPath := filepath.Join(brainDir, m.convID, ".system_generated", "logs", "transcript.jsonl")
			parsed := parseAgyTranscriptUsage(tPath, m.defaultModel, normWorkdirs, since)
			if parsed.touched {
				swarmTouched = true
			}
			swarmUsage.InputTokens += parsed.usage.InputTokens
			swarmUsage.CachedTokens += parsed.usage.CachedTokens
			swarmUsage.OutputTokens += parsed.usage.OutputTokens
			swarmUsage.EstCostMicrosUSD += parsed.usage.EstCostMicrosUSD
		}

		if swarmTouched {
			for _, m := range members {
				seenConvs[m.convID] = struct{}{}
			}
			total.InputTokens += swarmUsage.InputTokens
			total.CachedTokens += swarmUsage.CachedTokens
			total.OutputTokens += swarmUsage.OutputTokens
			total.EstCostMicrosUSD += swarmUsage.EstCostMicrosUSD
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
		parsed := parseAgyTranscriptUsage(tPath, "", normWorkdirs, since)
		if !parsed.touched {
			continue
		}
		total.InputTokens += parsed.usage.InputTokens
		total.CachedTokens += parsed.usage.CachedTokens
		total.OutputTokens += parsed.usage.OutputTokens
		total.EstCostMicrosUSD += parsed.usage.EstCostMicrosUSD
	}

	return total
}

func parseAgyTranscriptUsage(path, defaultModel string, normWorkdirs []string, since *time.Time) agyParsedUsage {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return agyParsedUsage{}
	}
	// Fast mtime pre-filter so scanning 1,000+ brain dirs stays <3s.
	if since != nil && !since.IsZero() && info.ModTime().Before(*since) {
		return agyParsedUsage{}
	}

	f, err := os.Open(path)
	if err != nil {
		return agyParsedUsage{}
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	var out agyParsedUsage
	model := defaultModel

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
		if model == "" && strings.TrimSpace(e.Model) != "" {
			model = strings.TrimSpace(e.Model)
		}

		for _, tc := range e.ToolCalls {
			if !out.touched {
				target := extractAgyRetroToolPath(tc.Args)
				if target != "" && pathTouchesAnyWorkdir(target, normWorkdirs) {
					out.touched = true
				}
			}
		}

		ts, _ := time.Parse(time.RFC3339Nano, e.CreatedAt)
		if !inStatsWindow(ts, since) {
			continue
		}

		turnModel := strings.TrimSpace(e.Model)
		if turnModel == "" {
			turnModel = model
		}
		out.usage.InputTokens += e.InputTokens
		out.usage.CachedTokens += e.CacheReadTokens
		out.usage.OutputTokens += e.OutputTokens
		out.usage.EstCostMicrosUSD += EstimateCostMicrosUSD(turnModel, e.InputTokens, e.CacheReadTokens, e.OutputTokens)
	}

	return out
}

func collectClaudeTranscriptUsage(
	claudeDir string,
	normWorkdirs []string,
	since *time.Time,
	ledgerSessionsWithUsage map[string]bool,
) ledger.UsageAttribution {
	projectsDir := filepath.Join(claudeDir, "projects")
	projEntries, err := os.ReadDir(projectsDir)
	if err != nil {
		return ledger.UsageAttribution{}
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
		u := parseClaudeTranscriptUsage(p, normWorkdirs, since)
		total.InputTokens += u.InputTokens
		total.CachedTokens += u.CachedTokens
		total.OutputTokens += u.OutputTokens
		total.EstCostMicrosUSD += u.EstCostMicrosUSD
	}
	return total
}

func parseClaudeTranscriptUsage(path string, normWorkdirs []string, since *time.Time) ledger.UsageAttribution {
	f, err := os.Open(path)
	if err != nil {
		return ledger.UsageAttribution{}
	}
	defer f.Close()

	type claudeTimedTurn struct {
		turn claudeRetroTurn
		ts   time.Time
	}

	var turns []*claudeTimedTurn
	turnByMsgID := map[string]*claudeTimedTurn{}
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
		if !touched && e.Cwd != "" && pathTouchesAnyWorkdir(e.Cwd, normWorkdirs) {
			touched = true
		}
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
		if !touched {
			for _, block := range extractClaudeRetroBlocks(msg.Content) {
				if block.Type != "tool_use" {
					continue
				}
				if target := extractClaudeRetroToolPath(block.Input); target != "" && pathTouchesAnyWorkdir(target, normWorkdirs) {
					touched = true
					break
				}
			}
		}
	}

	if !touched {
		return ledger.UsageAttribution{}
	}

	var out ledger.UsageAttribution
	for _, tt := range turns {
		if !inStatsWindow(tt.ts, since) {
			continue
		}
		uncachedIn := tt.turn.usage.InputTokens + tt.turn.usage.CacheCreationInputTokens
		cached := tt.turn.usage.CacheReadInputTokens
		output := tt.turn.usage.OutputTokens
		out.InputTokens += uncachedIn
		out.CachedTokens += cached
		out.OutputTokens += output
		out.EstCostMicrosUSD += EstimateCostMicrosUSD(tt.turn.model, uncachedIn, cached, output)
	}
	return out
}
