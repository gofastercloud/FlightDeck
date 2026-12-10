package dash

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// LastResponseOptions configures transcript-backed extraction of the most recent
// orchestrator (chief) assistant response.
type LastResponseOptions struct {
	Session   string
	Workdir   string
	Backend   string // "", "auto", "agy", or "claude"
	BrainDir  string // defaults to DefaultBrainDir()
	ClaudeDir string // defaults to DefaultClaudeDir()
}

// LastResponseResult holds the extracted verbatim assistant response and its source metadata.
type LastResponseResult struct {
	Text           string
	Backend        string
	ConversationID string
	TranscriptPath string
	// Timestamp is the transcript entry's own timestamp (falling back to the
	// transcript file's modification time only when the entry has none).
	Timestamp time.Time
}

type lastResponseCandidate struct {
	result       LastResponseResult
	lastActivity time.Time
	sessionMatch bool
}

// ExtractLastAssistantResponse discovers the most recently active chief
// conversation for the target Session/Workdir and extracts its most recent
// non-empty assistant response text verbatim.
func ExtractLastAssistantResponse(opts LastResponseOptions) (LastResponseResult, error) {
	backend := strings.ToLower(strings.TrimSpace(opts.Backend))
	switch backend {
	case "", "auto", "agy", "claude":
	default:
		return LastResponseResult{}, fmt.Errorf("unsupported backend %q (expected auto, agy, or claude)", opts.Backend)
	}

	if opts.BrainDir == "" {
		opts.BrainDir = DefaultBrainDir()
	}
	if opts.ClaudeDir == "" {
		opts.ClaudeDir = DefaultClaudeDir()
	}

	if backend == "agy" {
		cand, err := extractAgyLastResponse(opts)
		if err != nil {
			return LastResponseResult{}, err
		}
		return cand.result, nil
	}
	if backend == "claude" {
		cand, err := extractClaudeLastResponse(opts)
		if err != nil {
			return LastResponseResult{}, err
		}
		return cand.result, nil
	}

	// Auto mode: probe both agy and claude and pick the best match.
	agyCand, agyErr := extractAgyLastResponse(opts)
	claudeCand, claudeErr := extractClaudeLastResponse(opts)

	switch {
	case agyErr == nil && claudeErr == nil:
		if agyCand.sessionMatch && !claudeCand.sessionMatch {
			return agyCand.result, nil
		}
		if claudeCand.lastActivity.After(agyCand.lastActivity) {
			return claudeCand.result, nil
		}
		return agyCand.result, nil
	case agyErr == nil:
		return agyCand.result, nil
	case claudeErr == nil:
		return claudeCand.result, nil
	default:
		return LastResponseResult{}, fmt.Errorf("no orchestrator assistant response found (agy: %v; claude: %v)", agyErr, claudeErr)
	}
}

func findChiefAgent(snap Snapshot) (AgentSummary, bool) {
	for _, a := range snap.Agents {
		if a.Role == "chief" {
			return a, true
		}
	}
	return AgentSummary{}, false
}

func extractAgyLastResponse(opts LastResponseOptions) (lastResponseCandidate, error) {
	if opts.BrainDir == "" {
		return lastResponseCandidate{}, errors.New("agy brain directory is empty")
	}

	session := strings.TrimSpace(opts.Session)
	workdir := strings.TrimSpace(opts.Workdir)

	var chief AgentSummary
	var found bool
	var sessionMatched bool

	if session != "" {
		snap := ScanBrain(ScanOptions{
			BrainDir: opts.BrainDir,
			Session:  session,
			Workdir:  workdir,
		})
		chief, found = findChiefAgent(snap)
		if found {
			sessionMatched = true
		}
	}

	// Fall back to workdir-only matching when session matching yields no chief.
	if !found && (session == "" || workdir != "") {
		snap := ScanBrain(ScanOptions{
			BrainDir: opts.BrainDir,
			Workdir:  workdir,
		})
		chief, found = findChiefAgent(snap)
	}

	if !found {
		return lastResponseCandidate{}, errors.New("no matching agy chief conversation found")
	}

	trPath := resolveAgyTranscriptPath(opts.BrainDir, chief.ID)
	if trPath == "" {
		return lastResponseCandidate{}, fmt.Errorf("transcript not found for agy conversation %s", chief.ID)
	}

	text, entryTS, err := readLastAgyAssistantText(trPath)
	if err != nil {
		return lastResponseCandidate{}, err
	}
	if strings.TrimSpace(text) == "" {
		return lastResponseCandidate{}, fmt.Errorf("no non-empty assistant response in %s", trPath)
	}

	return lastResponseCandidate{
		result: LastResponseResult{
			Text:           text,
			Backend:        "agy",
			ConversationID: chief.ID,
			TranscriptPath: trPath,
			Timestamp:      transcriptTimestamp(entryTS, trPath),
		},
		lastActivity: chief.LastActivity,
		sessionMatch: sessionMatched,
	}, nil
}

func resolveAgyTranscriptPath(brainDir, convID string) string {
	logsDir := filepath.Join(brainDir, convID, ".system_generated", "logs")
	fullPath := filepath.Join(logsDir, "transcript_full.jsonl")
	if info, err := os.Stat(fullPath); err == nil && !info.IsDir() {
		return fullPath
	}
	compactPath := filepath.Join(logsDir, "transcript.jsonl")
	if info, err := os.Stat(compactPath); err == nil && !info.IsDir() {
		return compactPath
	}
	return ""
}

func readLastAgyAssistantText(path string) (string, time.Time, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("open agy transcript %s: %w", path, err)
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)

	var lastText string
	var lastTS time.Time
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var entry transcriptEntry
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			continue
		}
		if entry.Source == "MODEL" && entry.Type == "PLANNER_RESPONSE" && strings.TrimSpace(entry.Content) != "" {
			lastText = entry.Content
			lastTS = parseEntryTime(entry.CreatedAt)
		}
	}
	if err := scanner.Err(); err != nil {
		return "", time.Time{}, fmt.Errorf("read agy transcript %s: %w", path, err)
	}
	return lastText, lastTS, nil
}

func extractClaudeLastResponse(opts LastResponseOptions) (lastResponseCandidate, error) {
	if opts.ClaudeDir == "" {
		return lastResponseCandidate{}, errors.New("claude directory is empty")
	}

	workdir := strings.TrimSpace(opts.Workdir)
	snap := ScanClaude(ClaudeScanOptions{
		ClaudeDir: opts.ClaudeDir,
		Workdir:   workdir,
	})
	chief, found := findChiefAgent(snap)
	if !found && workdir != "" {
		// Fall back to scanning all Claude projects if workdir had no match.
		snap = ScanClaude(ClaudeScanOptions{
			ClaudeDir: opts.ClaudeDir,
		})
		chief, found = findChiefAgent(snap)
	}
	if !found {
		return lastResponseCandidate{}, errors.New("no matching claude chief conversation found")
	}

	trPath := findClaudeTranscriptPath(opts.ClaudeDir, workdir, chief.ID)
	if trPath == "" && workdir != "" {
		trPath = findClaudeTranscriptPath(opts.ClaudeDir, "", chief.ID)
	}
	if trPath == "" {
		return lastResponseCandidate{}, fmt.Errorf("transcript not found for claude session %s", chief.ID)
	}

	text, entryTS, err := readLastClaudeAssistantText(trPath)
	if err != nil {
		return lastResponseCandidate{}, err
	}
	if strings.TrimSpace(text) == "" {
		return lastResponseCandidate{}, fmt.Errorf("no non-empty assistant response in %s", trPath)
	}

	return lastResponseCandidate{
		result: LastResponseResult{
			Text:           text,
			Backend:        "claude",
			ConversationID: chief.ID,
			TranscriptPath: trPath,
			Timestamp:      transcriptTimestamp(entryTS, trPath),
		},
		lastActivity: chief.LastActivity,
	}, nil
}

func findClaudeTranscriptPath(claudeDir, workdir, sessionID string) string {
	paths := discoverClaudeTranscripts(claudeDir, workdir, time.Time{})
	for _, p := range paths {
		if strings.TrimSuffix(filepath.Base(p), ".jsonl") == sessionID {
			return p
		}
	}
	// Fallback: inspect sessionId inside each discovered transcript.
	for _, p := range paths {
		if claudeTranscriptSessionID(p) == sessionID {
			return p
		}
	}
	return ""
}

func claudeTranscriptSessionID(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var e claudeJournalEntry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			continue
		}
		if e.SessionID != "" {
			return e.SessionID
		}
	}
	return ""
}

func readLastClaudeAssistantText(path string) (string, time.Time, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("open claude transcript %s: %w", path, err)
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)

	var lastMsgID string
	var lastText string
	var lastTS time.Time
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var e claudeJournalEntry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			continue
		}
		if e.Type != "assistant" || e.IsAPIErrorMessage || e.Message == nil {
			continue
		}
		if e.Message.Role != "" && e.Message.Role != "assistant" {
			continue
		}
		text := extractClaudeAssistantText(e.Message.Content)
		if strings.TrimSpace(text) == "" {
			continue
		}
		if e.Message.ID != "" && e.Message.ID == lastMsgID {
			lastText += "\n\n" + text
		} else {
			lastMsgID = e.Message.ID
			lastText = text
		}
		lastTS = parseEntryTime(e.Timestamp)
	}
	if err := scanner.Err(); err != nil {
		return "", time.Time{}, fmt.Errorf("read claude transcript %s: %w", path, err)
	}
	return lastText, lastTS, nil
}

func extractClaudeAssistantText(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if len(trimmed) == 0 {
		return ""
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err == nil && strings.TrimSpace(s) != "" {
			return s
		}
		return ""
	}
	var parts []string
	for _, b := range extractClaudeContentBlocks(raw) {
		if b.Type == "text" && strings.TrimSpace(b.Text) != "" {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "\n\n")
}

func parseEntryTime(raw string) time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}
	}
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t.UTC()
	}
	return time.Time{}
}

// transcriptTimestamp prefers the transcript entry's real timestamp and falls
// back to the file modification time; it never uses the wall clock.
func transcriptTimestamp(entryTS time.Time, path string) time.Time {
	if !entryTS.IsZero() {
		return entryTS
	}
	if info, err := os.Stat(path); err == nil {
		return info.ModTime().UTC()
	}
	return time.Time{}
}

// ChatTurn is one user or assistant turn from a chief transcript.
type ChatTurn struct {
	Role           string // "user" or "assistant"
	Text           string
	Timestamp      time.Time
	ConversationID string
	Backend        string
	Index          int // zero-based transcript line index
}

// ExtractRecentChatTurns returns the last limit non-empty user and assistant
// turns (chronological order) from the chief conversation that
// ExtractLastAssistantResponse would select. Tool-only and system turns are
// skipped and timestamps come from the transcript entries themselves.
func ExtractRecentChatTurns(opts LastResponseOptions, limit int) ([]ChatTurn, error) {
	if limit <= 0 {
		limit = 20
	}
	res, err := ExtractLastAssistantResponse(opts)
	if err != nil {
		return nil, err
	}
	var turns []ChatTurn
	switch res.Backend {
	case "claude":
		turns, err = readClaudeChatTurns(res.TranscriptPath)
	default:
		turns, err = readAgyChatTurns(res.TranscriptPath)
	}
	if err != nil {
		return nil, err
	}
	fallback := transcriptTimestamp(time.Time{}, res.TranscriptPath)
	for i := range turns {
		turns[i].ConversationID = res.ConversationID
		turns[i].Backend = res.Backend
		if turns[i].Timestamp.IsZero() {
			turns[i].Timestamp = fallback
		}
	}
	if len(turns) > limit {
		turns = turns[len(turns)-limit:]
	}
	return turns, nil
}

func isSystemUserText(text string) bool {
	t := strings.TrimSpace(text)
	for _, p := range []string{"<SYSTEM_MESSAGE", "<system-reminder", "<command-", "<local-command", "<user-prompt-submit-hook", "Caveat: The messages below"} {
		if strings.HasPrefix(t, p) {
			return true
		}
	}
	return false
}

func readAgyChatTurns(path string) ([]ChatTurn, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open agy transcript %s: %w", path, err)
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	var turns []ChatTurn
	idx := -1
	for scanner.Scan() {
		idx++
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var e transcriptEntry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			continue
		}
		if strings.TrimSpace(e.Content) == "" {
			continue
		}
		var role string
		switch {
		case e.Type == "USER_INPUT":
			role = "user"
			if isSystemUserText(e.Content) {
				continue
			}
		case e.Source == "MODEL" && e.Type == "PLANNER_RESPONSE":
			role = "assistant"
		default:
			continue
		}
		turns = append(turns, ChatTurn{Role: role, Text: e.Content, Timestamp: parseEntryTime(e.CreatedAt), Index: idx})
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read agy transcript %s: %w", path, err)
	}
	return turns, nil
}

func readClaudeChatTurns(path string) ([]ChatTurn, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("open claude transcript %s: %w", path, err)
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	var turns []ChatTurn
	var lastMsgID string
	idx := -1
	for scanner.Scan() {
		idx++
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var e claudeJournalEntry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			continue
		}
		if e.IsAPIErrorMessage || e.Message == nil {
			continue
		}
		text := extractClaudeAssistantText(e.Message.Content)
		if strings.TrimSpace(text) == "" {
			continue
		}
		switch e.Type {
		case "assistant":
			if e.Message.Role != "" && e.Message.Role != "assistant" {
				continue
			}
			n := len(turns)
			if e.Message.ID != "" && e.Message.ID == lastMsgID && n > 0 && turns[n-1].Role == "assistant" {
				turns[n-1].Text += "\n\n" + text
				if ts := parseEntryTime(e.Timestamp); !ts.IsZero() {
					turns[n-1].Timestamp = ts
				}
				continue
			}
			lastMsgID = e.Message.ID
			turns = append(turns, ChatTurn{Role: "assistant", Text: text, Timestamp: parseEntryTime(e.Timestamp), Index: idx})
		case "user":
			if e.Message.Role != "" && e.Message.Role != "user" {
				continue
			}
			if isSystemUserText(text) {
				continue
			}
			lastMsgID = ""
			turns = append(turns, ChatTurn{Role: "user", Text: text, Timestamp: parseEntryTime(e.Timestamp), Index: idx})
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("read claude transcript %s: %w", path, err)
	}
	return turns, nil
}
