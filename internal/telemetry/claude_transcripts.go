package telemetry

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ClaudeUsage records raw token fields from a Claude Code assistant message.
type ClaudeUsage struct {
	InputTokens              int64 `json:"input_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
}

// UncachedInput returns uncached input tokens (input_tokens + cache_creation_input_tokens).
func (u ClaudeUsage) UncachedInput() int64 { return u.InputTokens + u.CacheCreationInputTokens }

// ClaudeContentBlock represents one element of a Claude message content array.
type ClaudeContentBlock struct {
	Type    string          `json:"type"`
	Text    string          `json:"text"`
	ID      string          `json:"id"`
	Name    string          `json:"name"`
	Input   json.RawMessage `json:"input"`
	IsError bool            `json:"is_error"`
}

// ClaudeTurnTool represents a tool_use block recorded on a Claude assistant turn.
type ClaudeTurnTool struct {
	ID    string
	Name  string
	Input json.RawMessage
	TS    time.Time
}

// ClaudeTurn represents a deduplicated Claude assistant message turn.
type ClaudeTurn struct {
	MessageID  string
	Model      string
	StopReason string
	Usage      ClaudeUsage
	Tools      []ClaudeTurnTool
	TS         time.Time
}

// ClaudeSession holds parsed turns and workspace/tool paths for one Claude JSONL file.
type ClaudeSession struct {
	Path      string
	SessionID string
	Turns     []ClaudeTurn
	Paths     []string
	LastModel string
	LastTS    time.Time
}

// ClaudeFlexTime unmarshals timestamps encoded as RFC3339/RFC3339Nano strings
// or Unix epoch milliseconds (numeric or numeric string).
type ClaudeFlexTime struct{ time.Time }

// UnmarshalJSON implements json.Unmarshaler.
func (t *ClaudeFlexTime) UnmarshalJSON(data []byte) error {
	t.Time = time.Time{}
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	if trimmed[0] == '"' {
		var s string
		if json.Unmarshal(data, &s) != nil {
			return nil
		}
		s = strings.TrimSpace(s)
		for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
			if parsed, err := time.Parse(layout, s); err == nil {
				t.Time = parsed
				return nil
			}
		}
		if ms, err := strconv.ParseFloat(s, 64); err == nil && ms > 0 {
			t.Time = time.UnixMilli(int64(ms))
		}
		return nil
	}
	var ms float64
	if json.Unmarshal(data, &ms) == nil && ms > 0 {
		t.Time = time.UnixMilli(int64(ms))
	}
	return nil
}

// ClaudeTeamMember represents a member entry in a Claude Agent Team config.json.
type ClaudeTeamMember struct {
	AgentID   string         `json:"agentId"`
	Name      string         `json:"name"`
	AgentType string         `json:"agentType"`
	Model     string         `json:"model"`
	JoinedAt  ClaudeFlexTime `json:"joinedAt"`
	Cwd       string         `json:"cwd"`
	SessionID string         `json:"sessionId"`
	IsActive  *bool          `json:"isActive"`
	Status    string         `json:"status"`
}

// ClaudeTeamConfig represents a parsed Claude Agent Team config.json.
type ClaudeTeamConfig struct {
	Name          string             `json:"name"`
	Description   string             `json:"description"`
	CreatedAt     ClaudeFlexTime     `json:"createdAt"`
	LeadAgentID   string             `json:"leadAgentId"`
	LeadSessionID string             `json:"leadSessionId"`
	Members       []ClaudeTeamMember `json:"members"`
}

type claudeJournalEntry struct {
	Type              string `json:"type"`
	SessionID         string `json:"sessionId"`
	Cwd               string `json:"cwd"`
	Timestamp         string `json:"timestamp"`
	IsAPIErrorMessage bool   `json:"isApiErrorMessage"`
	Message           *struct {
		ID         string          `json:"id"`
		Role       string          `json:"role"`
		Model      string          `json:"model"`
		StopReason string          `json:"stop_reason"`
		Content    json.RawMessage `json:"content"`
		Usage      *ClaudeUsage    `json:"usage"`
	} `json:"message"`
}

// EncodeClaudeProjectPath cleans cwd and encodes any character outside [a-zA-Z0-9-] as '-'.
func EncodeClaudeProjectPath(cwd string) string {
	if strings.TrimSpace(cwd) == "" {
		return ""
	}
	clean := filepath.Clean(cwd)
	var b strings.Builder
	b.Grow(len(clean))
	for i := 0; i < len(clean); i++ {
		c := clean[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' {
			b.WriteByte(c)
		} else {
			b.WriteByte('-')
		}
	}
	return b.String()
}

// DiscoverClaudeTranscripts finds Claude JSONL transcripts (including subagent
// transcripts) under <claudeDir>/projects/, optionally scoped to workdir and
// pre-filtered by info.ModTime() >= *since.
func DiscoverClaudeTranscripts(claudeDir, workdir string, since *time.Time) []string {
	projectsRoot := filepath.Join(claudeDir, "projects")
	var dirs []string
	if strings.TrimSpace(workdir) != "" {
		encoded := EncodeClaudeProjectPath(workdir)
		if encoded == "" {
			return nil
		}
		dirs = []string{filepath.Join(projectsRoot, encoded)}
	} else if entries, err := os.ReadDir(projectsRoot); err == nil {
		for _, e := range entries {
			if e.IsDir() {
				dirs = append(dirs, filepath.Join(projectsRoot, e.Name()))
			}
		}
	}
	var out []string
	scanDir := func(dir string) {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return
		}
		for _, e := range entries {
			if !e.IsDir() && strings.HasSuffix(e.Name(), ".jsonl") {
				if info, err := e.Info(); err == nil && InWindow(info.ModTime(), since) {
					out = append(out, filepath.Join(dir, e.Name()))
				}
			}
		}
	}
	for _, dir := range dirs {
		scanDir(dir)
		if entries, err := os.ReadDir(dir); err == nil {
			for _, e := range entries {
				if e.IsDir() {
					scanDir(filepath.Join(dir, e.Name(), "subagents"))
				}
			}
		}
	}
	sort.Strings(out)
	return out
}

// ParseClaudeTranscript parses an entire Claude JSONL transcript from byte 0.
func ParseClaudeTranscript(path string) (ClaudeSession, error) {
	sess, _, err := ParseClaudeTranscriptIncremental(path, 0, nil)
	return sess, err
}

// ParseClaudeTranscriptIncremental reads complete lines from path starting at
// offset, deduplicating streaming chunks by message.id and merging usage.
func ParseClaudeTranscriptIncremental(path string, offset int64, prev *ClaudeSession) (ClaudeSession, int64, error) {
	lines, newOffset, err := readTranscriptLines(path, offset)
	if err != nil && len(lines) == 0 {
		return ClaudeSession{}, offset, err
	}
	var sess ClaudeSession
	if prev != nil {
		sess = *prev
		sess.Turns = append([]ClaudeTurn(nil), prev.Turns...)
		sess.Paths = append([]string(nil), prev.Paths...)
	} else {
		sess.Path = filepath.Clean(path)
		sess.SessionID = strings.TrimSuffix(filepath.Base(path), ".jsonl")
	}

	turnIdxByMsgID := make(map[string]int, len(sess.Turns))
	for i, t := range sess.Turns {
		if t.MessageID != "" {
			turnIdxByMsgID[t.MessageID] = i
		}
	}
	seenPaths := stringSet(sess.Paths)

	for _, raw := range lines {
		var e claudeJournalEntry
		if json.Unmarshal(raw, &e) != nil {
			continue
		}
		if e.SessionID != "" && sess.SessionID == "" {
			sess.SessionID = e.SessionID
		}
		sess.Paths = appendUniqueString(sess.Paths, seenPaths, e.Cwd)
		if !isClaudeAssistantEntry(e) {
			continue
		}
		ts := parseAgyTime(e.Timestamp)
		if !ts.IsZero() && (sess.LastTS.IsZero() || ts.After(sess.LastTS)) {
			sess.LastTS = ts
		}
		msg := e.Message
		idx, ok := -1, false
		if msg.ID != "" {
			idx, ok = turnIdxByMsgID[msg.ID]
		}
		if !ok {
			sess.Turns = append(sess.Turns, ClaudeTurn{MessageID: msg.ID, TS: ts})
			idx = len(sess.Turns) - 1
			if msg.ID != "" {
				turnIdxByMsgID[msg.ID] = idx
			}
		} else if !ts.IsZero() && (sess.Turns[idx].TS.IsZero() || ts.After(sess.Turns[idx].TS)) {
			sess.Turns[idx].TS = ts
		}

		turn := &sess.Turns[idx]
		if msg.Model != "" {
			turn.Model, sess.LastModel = msg.Model, msg.Model
		}
		if msg.StopReason != "" {
			turn.StopReason = msg.StopReason
		}
		if msg.Usage != nil {
			turn.Usage = ClaudeUsage{
				InputTokens:              max(turn.Usage.InputTokens, msg.Usage.InputTokens),
				CacheCreationInputTokens: max(turn.Usage.CacheCreationInputTokens, msg.Usage.CacheCreationInputTokens),
				CacheReadInputTokens:     max(turn.Usage.CacheReadInputTokens, msg.Usage.CacheReadInputTokens),
				OutputTokens:             max(turn.Usage.OutputTokens, msg.Usage.OutputTokens),
			}
		}
		for _, block := range ExtractClaudeBlocks(msg.Content) {
			if block.Type == "tool_use" {
				sess.Paths = appendUniqueString(sess.Paths, seenPaths, extractClaudeToolPath(block.Input))
				turn.Tools = append(turn.Tools, ClaudeTurnTool{ID: block.ID, Name: block.Name, Input: block.Input, TS: ts})
			}
		}
	}
	return sess, newOffset, nil
}

func isClaudeAssistantEntry(e claudeJournalEntry) bool {
	return e.Type == "assistant" && !e.IsAPIErrorMessage && e.Message != nil && (e.Message.Role == "" || e.Message.Role == "assistant")
}

// LoadClaudeTeam reads <teamDir>/config.json and returns the parsed ClaudeTeamConfig.
func LoadClaudeTeam(teamDir string) (ClaudeTeamConfig, error) {
	raw, err := os.ReadFile(filepath.Join(teamDir, "config.json"))
	if err != nil {
		return ClaudeTeamConfig{}, err
	}
	var cfg ClaudeTeamConfig
	return cfg, json.Unmarshal(raw, &cfg)
}

// ReadLastClaudeAssistant extracts the most recent non-empty assistant text
// from a Claude JSONL transcript using ReadTailChunk, falling back to a full
// scan if the tail chunk contains no matching assistant text.
func ReadLastClaudeAssistant(path string) (string, time.Time, error) {
	var lastMsgID, lastText string
	var lastTS time.Time
	err := readTranscriptTailOrScan(path, func(line []byte) bool {
		var e claudeJournalEntry
		if json.Unmarshal(line, &e) != nil || !isClaudeAssistantEntry(e) {
			return false
		}
		text := extractClaudeAssistantText(e.Message.Content)
		if strings.TrimSpace(text) == "" {
			return false
		}
		if e.Message.ID != "" && e.Message.ID == lastMsgID {
			lastText += "\n\n" + text
		} else {
			lastMsgID, lastText = e.Message.ID, text
		}
		lastTS = parseAgyTime(e.Timestamp)
		return true
	})
	if err != nil {
		return "", time.Time{}, fmt.Errorf("read claude transcript %s: %w", path, err)
	}
	return lastText, lastTS, nil
}

// ExtractClaudeBlocks unmarshals a Claude message content JSON array into blocks.
func ExtractClaudeBlocks(raw json.RawMessage) []ClaudeContentBlock {
	if trimmed := strings.TrimSpace(string(raw)); len(trimmed) == 0 || trimmed[0] != '[' {
		return nil
	}
	var blocks []ClaudeContentBlock
	if json.Unmarshal(raw, &blocks) != nil {
		return nil
	}
	return blocks
}

func extractClaudeAssistantText(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if len(trimmed) == 0 {
		return ""
	}
	if trimmed[0] == '"' {
		var s string
		if json.Unmarshal(raw, &s) == nil && strings.TrimSpace(s) != "" {
			return s
		}
		return ""
	}
	var parts []string
	for _, b := range ExtractClaudeBlocks(raw) {
		if b.Type == "text" && strings.TrimSpace(b.Text) != "" {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "\n\n")
}

func extractClaudeToolPath(raw json.RawMessage) string {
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
