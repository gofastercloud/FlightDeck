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

	"github.com/gofastercloud/bordersquirrel/internal/telemetry"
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

	switch backend {
	case "agy":
		cand, err := extractAgyLastResponse(opts)
		return cand.result, err
	case "claude":
		cand, err := extractClaudeLastResponse(opts)
		return cand.result, err
	}

	agyCand, agyErr := extractAgyLastResponse(opts)
	claudeCand, claudeErr := extractClaudeLastResponse(opts)
	switch {
	case agyErr == nil && claudeErr == nil:
		if (agyCand.sessionMatch && !claudeCand.sessionMatch) || !claudeCand.lastActivity.After(agyCand.lastActivity) {
			return agyCand.result, nil
		}
		return claudeCand.result, nil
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
	session, workdir := strings.TrimSpace(opts.Session), strings.TrimSpace(opts.Workdir)
	var chief AgentSummary
	var found, sessionMatched bool

	if session != "" {
		if chief, found = findChiefAgent(ScanBrain(ScanOptions{BrainDir: opts.BrainDir, Session: session, Workdir: workdir})); found {
			sessionMatched = true
		}
	}
	if !found && (session == "" || workdir != "") {
		chief, found = findChiefAgent(ScanBrain(ScanOptions{BrainDir: opts.BrainDir, Workdir: workdir}))
	}
	if !found {
		return lastResponseCandidate{}, errors.New("no matching agy chief conversation found")
	}
	trPath := resolveAgyTranscriptPath(opts.BrainDir, chief.ID)
	if trPath == "" {
		return lastResponseCandidate{}, fmt.Errorf("transcript not found for agy conversation %s", chief.ID)
	}
	return buildLastResponseCandidate("agy", chief, trPath, sessionMatched, telemetry.ReadLastAgyAssistant)
}

func buildLastResponseCandidate(backend string, chief AgentSummary, trPath string, sessionMatch bool, readFn func(string) (string, time.Time, error)) (lastResponseCandidate, error) {
	text, entryTS, err := readFn(trPath)
	if err != nil {
		return lastResponseCandidate{}, err
	}
	if strings.TrimSpace(text) == "" {
		return lastResponseCandidate{}, fmt.Errorf("no non-empty assistant response in %s", trPath)
	}
	return lastResponseCandidate{
		result: LastResponseResult{
			Text: text, Backend: backend, ConversationID: chief.ID,
			TranscriptPath: trPath, Timestamp: transcriptTimestamp(entryTS, trPath),
		},
		lastActivity: chief.LastActivity,
		sessionMatch: sessionMatch,
	}, nil
}

func resolveAgyTranscriptPath(brainDir, convID string) string {
	logsDir := filepath.Join(brainDir, convID, ".system_generated", "logs")
	for _, name := range []string{"transcript_full.jsonl", "transcript.jsonl"} {
		p := filepath.Join(logsDir, name)
		if info, err := os.Stat(p); err == nil && !info.IsDir() {
			return p
		}
	}
	return ""
}

func extractClaudeLastResponse(opts LastResponseOptions) (lastResponseCandidate, error) {
	if opts.ClaudeDir == "" {
		return lastResponseCandidate{}, errors.New("claude directory is empty")
	}
	workdir := strings.TrimSpace(opts.Workdir)
	chief, found := findChiefAgent(ScanClaude(ClaudeScanOptions{ClaudeDir: opts.ClaudeDir, Workdir: workdir}))
	if !found && workdir != "" {
		chief, found = findChiefAgent(ScanClaude(ClaudeScanOptions{ClaudeDir: opts.ClaudeDir}))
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
	return buildLastResponseCandidate("claude", chief, trPath, false, telemetry.ReadLastClaudeAssistant)
}

func findClaudeTranscriptPath(claudeDir, workdir, sessionID string) string {
	paths := discoverClaudeTranscripts(claudeDir, workdir, time.Time{})
	for _, p := range paths {
		if strings.TrimSuffix(filepath.Base(p), ".jsonl") == sessionID {
			return p
		}
	}
	for _, p := range paths {
		if claudeTranscriptSessionID(p) == sessionID {
			return p
		}
	}
	return ""
}

func scanClaudeLines(path string, maxBuf int, fn func(idx int, e claudeJournalEntry) bool) error {
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open claude transcript %s: %w", path, err)
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), maxBuf)
	for idx := 0; scanner.Scan(); idx++ {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var e claudeJournalEntry
		if json.Unmarshal([]byte(line), &e) == nil && !fn(idx, e) {
			return nil
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("read claude transcript %s: %w", path, err)
	}
	return nil
}

func claudeTranscriptSessionID(path string) string {
	var sid string
	_ = scanClaudeLines(path, 4*1024*1024, func(_ int, e claudeJournalEntry) bool {
		if e.SessionID != "" {
			sid = e.SessionID
			return false
		}
		return true
	})
	return sid
}

func extractClaudeAssistantText(raw json.RawMessage) string {
	return extractClaudeText(raw, false)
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
	sess, err := telemetry.ParseAgyTranscript(path)
	if err != nil {
		return nil, fmt.Errorf("open agy transcript %s: %w", path, err)
	}
	var turns []ChatTurn
	for idx, e := range sess.Turns {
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
		turns = append(turns, ChatTurn{Role: role, Text: e.Content, Timestamp: e.CreatedAt, Index: idx})
	}
	return turns, nil
}

func readClaudeChatTurns(path string) ([]ChatTurn, error) {
	var turns []ChatTurn
	var lastMsgID string
	err := scanClaudeLines(path, 16*1024*1024, func(idx int, e claudeJournalEntry) bool {
		if e.IsAPIErrorMessage || e.Message == nil {
			return true
		}
		text := extractClaudeAssistantText(e.Message.Content)
		if strings.TrimSpace(text) == "" {
			return true
		}
		ts, _ := time.Parse(time.RFC3339Nano, strings.TrimSpace(e.Timestamp))
		ts = ts.UTC()
		switch e.Type {
		case "assistant":
			if e.Message.Role != "" && e.Message.Role != "assistant" {
				return true
			}
			if n := len(turns); e.Message.ID != "" && e.Message.ID == lastMsgID && n > 0 && turns[n-1].Role == "assistant" {
				turns[n-1].Text += "\n\n" + text
				if !ts.IsZero() {
					turns[n-1].Timestamp = ts
				}
				return true
			}
			lastMsgID = e.Message.ID
			turns = append(turns, ChatTurn{Role: "assistant", Text: text, Timestamp: ts, Index: idx})
		case "user":
			if (e.Message.Role != "" && e.Message.Role != "user") || isSystemUserText(text) {
				return true
			}
			lastMsgID = ""
			turns = append(turns, ChatTurn{Role: "user", Text: text, Timestamp: ts, Index: idx})
		}
		return true
	})
	return turns, err
}
