package telemetry

import (
	"bufio"
	"bytes"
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
func (u ClaudeUsage) UncachedInput() int64 {
	return u.InputTokens + u.CacheCreationInputTokens
}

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
type ClaudeFlexTime struct {
	time.Time
}

// UnmarshalJSON implements json.Unmarshaler.
func (t *ClaudeFlexTime) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		t.Time = time.Time{}
		return nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(data, &s); err != nil {
			return nil
		}
		s = strings.TrimSpace(s)
		if s == "" {
			t.Time = time.Time{}
			return nil
		}
		if parsed, err := time.Parse(time.RFC3339Nano, s); err == nil {
			t.Time = parsed
			return nil
		}
		if parsed, err := time.Parse(time.RFC3339, s); err == nil {
			t.Time = parsed
			return nil
		}
		if ms, err := strconv.ParseFloat(s, 64); err == nil && ms > 0 {
			t.Time = time.UnixMilli(int64(ms))
			return nil
		}
		t.Time = time.Time{}
		return nil
	}
	var ms float64
	if err := json.Unmarshal(data, &ms); err == nil && ms > 0 {
		t.Time = time.UnixMilli(int64(ms))
		return nil
	}
	t.Time = time.Time{}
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
	Type              string          `json:"type"`
	SessionID         string          `json:"sessionId"`
	Cwd               string          `json:"cwd"`
	Timestamp         string          `json:"timestamp"`
	IsAPIErrorMessage bool            `json:"isApiErrorMessage"`
	Message           *claudeMessage  `json:"message"`
}

type claudeMessage struct {
	ID         string          `json:"id"`
	Role       string          `json:"role"`
	Model      string          `json:"model"`
	StopReason string          `json:"stop_reason"`
	Content    json.RawMessage `json:"content"`
	Usage      *ClaudeUsage    `json:"usage"`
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
	} else {
		entries, err := os.ReadDir(projectsRoot)
		if err != nil {
			return nil
		}
		for _, e := range entries {
			if e.IsDir() {
				dirs = append(dirs, filepath.Join(projectsRoot, e.Name()))
			}
		}
	}

	var out []string
	for _, dir := range dirs {
		entries, err := os.ReadDir(dir)
		if err != nil {
			continue
		}
		for _, e := range entries {
			full := filepath.Join(dir, e.Name())
			if !e.IsDir() && strings.HasSuffix(e.Name(), ".jsonl") {
				if info, err := e.Info(); err == nil && (since == nil || since.IsZero() || !info.ModTime().Before(*since)) {
					out = append(out, full)
				}
				continue
			}
			if e.IsDir() {
				subDir := filepath.Join(full, "subagents")
				subEntries, err := os.ReadDir(subDir)
				if err != nil {
					continue
				}
				for _, se := range subEntries {
					if !se.IsDir() && strings.HasSuffix(se.Name(), ".jsonl") {
						if info, err := se.Info(); err == nil && (since == nil || since.IsZero() || !info.ModTime().Before(*since)) {
							out = append(out, filepath.Join(subDir, se.Name()))
						}
					}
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
	f, err := os.Open(path)
	if err != nil {
		return ClaudeSession{}, offset, err
	}
	defer f.Close()

	lines, newOffset, err := ReadCompleteLines(f, offset)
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
	seenPaths := make(map[string]struct{}, len(sess.Paths))
	for _, p := range sess.Paths {
		seenPaths[p] = struct{}{}
	}
	addPath := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" {
			return
		}
		if _, ok := seenPaths[p]; ok {
			return
		}
		seenPaths[p] = struct{}{}
		sess.Paths = append(sess.Paths, p)
	}

	for _, raw := range lines {
		var e claudeJournalEntry
		if json.Unmarshal(raw, &e) != nil {
			continue
		}
		if e.SessionID != "" && sess.SessionID == "" {
			sess.SessionID = e.SessionID
		}
		addPath(e.Cwd)
		if e.Type != "assistant" || e.IsAPIErrorMessage || e.Message == nil {
			continue
		}
		if e.Message.Role != "" && e.Message.Role != "assistant" {
			continue
		}

		ts := parseAgyTime(e.Timestamp)
		if !ts.IsZero() && (sess.LastTS.IsZero() || ts.After(sess.LastTS)) {
			sess.LastTS = ts
		}
		msg := e.Message
		idx := -1
		if msg.ID != "" {
			if existing, ok := turnIdxByMsgID[msg.ID]; ok {
				idx = existing
			}
		}
		if idx < 0 {
			sess.Turns = append(sess.Turns, ClaudeTurn{
				MessageID: msg.ID,
				TS:        ts,
			})
			idx = len(sess.Turns) - 1
			if msg.ID != "" {
				turnIdxByMsgID[msg.ID] = idx
			}
		} else if !ts.IsZero() && (sess.Turns[idx].TS.IsZero() || ts.After(sess.Turns[idx].TS)) {
			sess.Turns[idx].TS = ts
		}

		turn := &sess.Turns[idx]
		if msg.Model != "" {
			turn.Model = msg.Model
			sess.LastModel = msg.Model
		}
		if msg.StopReason != "" {
			turn.StopReason = msg.StopReason
		}
		if msg.Usage != nil {
			turn.Usage = mergeClaudeUsage(turn.Usage, *msg.Usage)
		}
		for _, block := range ExtractClaudeBlocks(msg.Content) {
			if block.Type != "tool_use" {
				continue
			}
			addPath(extractClaudeToolPath(block.Input))
			turn.Tools = append(turn.Tools, ClaudeTurnTool{
				ID:    block.ID,
				Name:  block.Name,
				Input: block.Input,
				TS:    ts,
			})
		}
	}
	return sess, newOffset, nil
}

// LoadClaudeTeam reads <teamDir>/config.json and returns the parsed ClaudeTeamConfig.
func LoadClaudeTeam(teamDir string) (ClaudeTeamConfig, error) {
	raw, err := os.ReadFile(filepath.Join(teamDir, "config.json"))
	if err != nil {
		return ClaudeTeamConfig{}, err
	}
	var cfg ClaudeTeamConfig
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return ClaudeTeamConfig{}, err
	}
	return cfg, nil
}

// LoadClaudeTeams discovers all valid team configs under <claudeDir>/teams/.
func LoadClaudeTeams(claudeDir string) []ClaudeTeamConfig {
	teamsRoot := filepath.Join(claudeDir, "teams")
	entries, err := os.ReadDir(teamsRoot)
	if err != nil {
		return nil
	}
	var out []ClaudeTeamConfig
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		cfg, err := LoadClaudeTeam(filepath.Join(teamsRoot, e.Name()))
		if err != nil {
			continue
		}
		out = append(out, cfg)
	}
	return out
}

// ReadLastClaudeAssistant extracts the most recent non-empty assistant text
// from a Claude JSONL transcript using ReadTailChunk, falling back to a full
// scan if the tail chunk contains no matching assistant text.
func ReadLastClaudeAssistant(path string) (string, time.Time, error) {
	chunk, err := ReadTailChunk(path, defaultTailChunkBytes)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("read claude transcript tail %s: %w", path, err)
	}
	if text, ts, ok := scanLastClaudeAssistantBytes(chunk); ok {
		return text, ts, nil
	}

	f, err := os.Open(path)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("open claude transcript %s: %w", path, err)
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	var lastMsgID, lastText string
	var lastTS time.Time
	for scanner.Scan() {
		line := bytes.TrimSpace(scanner.Bytes())
		if len(line) == 0 {
			continue
		}
		var e claudeJournalEntry
		if json.Unmarshal(line, &e) != nil {
			continue
		}
		applyClaudeAssistantLine(e, &lastMsgID, &lastText, &lastTS)
	}
	if err := scanner.Err(); err != nil {
		return "", time.Time{}, fmt.Errorf("read claude transcript %s: %w", path, err)
	}
	return lastText, lastTS, nil
}

func scanLastClaudeAssistantBytes(data []byte) (string, time.Time, bool) {
	if len(data) == 0 {
		return "", time.Time{}, false
	}
	var lastMsgID, lastText string
	var lastTS time.Time
	for _, rawLine := range bytes.Split(data, []byte{'\n'}) {
		line := bytes.TrimSpace(rawLine)
		if len(line) == 0 {
			continue
		}
		var e claudeJournalEntry
		if json.Unmarshal(line, &e) != nil {
			continue
		}
		applyClaudeAssistantLine(e, &lastMsgID, &lastText, &lastTS)
	}
	if strings.TrimSpace(lastText) == "" {
		return "", time.Time{}, false
	}
	return lastText, lastTS, true
}

func applyClaudeAssistantLine(e claudeJournalEntry, lastMsgID, lastText *string, lastTS *time.Time) {
	if e.Type != "assistant" || e.IsAPIErrorMessage || e.Message == nil {
		return
	}
	if e.Message.Role != "" && e.Message.Role != "assistant" {
		return
	}
	text := extractClaudeAssistantText(e.Message.Content)
	if strings.TrimSpace(text) == "" {
		return
	}
	if e.Message.ID != "" && e.Message.ID == *lastMsgID {
		*lastText += "\n\n" + text
	} else {
		*lastMsgID = e.Message.ID
		*lastText = text
	}
	*lastTS = parseAgyTime(e.Timestamp)
}

// ExtractClaudeBlocks unmarshals a Claude message content JSON array into blocks.
func ExtractClaudeBlocks(raw json.RawMessage) []ClaudeContentBlock {
	trimmed := strings.TrimSpace(string(raw))
	if len(trimmed) == 0 || trimmed[0] != '[' {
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
		if err := json.Unmarshal(raw, &s); err == nil && strings.TrimSpace(s) != "" {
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

func mergeClaudeUsage(prev, next ClaudeUsage) ClaudeUsage {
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
