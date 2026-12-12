package telemetry

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// AgyToolCall represents a single tool invocation recorded on an Antigravity turn.
type AgyToolCall struct {
	Name string            `json:"name"`
	Args map[string]string `json:"args"`
}

// AgyTurn represents a single parsed entry from an Antigravity transcript.jsonl.
type AgyTurn struct {
	StepIndex       int
	Source          string
	Type            string
	Status          string
	CreatedAt       time.Time
	Model           string
	InputTokens     int64
	CacheReadTokens int64
	OutputTokens    int64
	Content         string
	ToolCalls       []AgyToolCall
	ToolPaths       []string
}

// AgySession holds parsed turns and extracted tool paths for one Antigravity transcript.
type AgySession struct {
	Path      string
	Turns     []AgyTurn
	ToolPaths []string
	LastModel string
	LastTS    time.Time
}

// SwarmMemberMeta represents a single entry in swarm/members.json.
type SwarmMemberMeta struct {
	Name           string `json:"-"`
	ConversationID string `json:"conversation_id"`
	Role           string `json:"role"`
	DesiredState   string `json:"desired_state"`
	AppliedModel   string `json:"applied_model"`
	Model          string `json:"model"`
	WorkspaceMode  string `json:"workspace_mode"`
	Workspace      string `json:"workspace"`
	AddedBy        string `json:"added_by"`
	Phase          string `json:"phase"`
	WakeMode       string `json:"wake_mode"`
	WaitSince      int    `json:"wait_since"`
	LastReadSeq    int    `json:"last_read_seq"`
	Killed         bool   `json:"killed"`
}

// SwarmMembersFile represents the JSON structure of swarm/members.json.
type SwarmMembersFile struct {
	Title   string                     `json:"title"`
	Members map[string]SwarmMemberMeta `json:"members"`
}

// BoardPost represents a single parsed post from swarm/board.jsonl.
type BoardPost struct {
	Seq      int
	Time     time.Time
	Agent    string
	Kind     string
	EventTag string
	Summary  string
	RawText  string
}

// EscalationAlert represents an active, unresolved escalation post on a swarm board.
type EscalationAlert struct {
	Seq    int
	Time   time.Time
	Agent  string
	Tag    string // "escalate" or "approval"
	Reason string
}

// SwarmMeta aggregates swarm/members.json, swarm/plan.json, and swarm/board.jsonl
// for a single coordinator conversation.
type SwarmMeta struct {
	CoordConvID      string
	Title            string
	Goal             string
	Tasks            map[string]string
	MembersByName    map[string]SwarmMemberMeta
	MembersByConvID  map[string]SwarmMemberMeta
	BoardHead        int
	BoardPosts       []BoardPost
	LastPostByAgent  map[string]string
	ActiveEscalation *EscalationAlert
	LatestStatus     string
	MembersModTime   time.Time
}

type agyTranscriptLine struct {
	StepIndex       int           `json:"step_index"`
	Source          string        `json:"source"`
	Type            string        `json:"type"`
	Status          string        `json:"status"`
	CreatedAt       string        `json:"created_at"`
	Model           string        `json:"model"`
	InputTokens     int64         `json:"input_tokens"`
	CacheReadTokens int64         `json:"cache_read_tokens"`
	OutputTokens    int64         `json:"output_tokens"`
	Content         string        `json:"content"`
	ToolCalls       []AgyToolCall `json:"tool_calls"`
}

type swarmPlanFile struct {
	Goal struct {
		Title string `json:"title"`
		Line  string `json:"line"`
	} `json:"goal"`
	Tasks map[string]string `json:"tasks"`
}

type boardLineJSON struct {
	Seq   int    `json:"seq"`
	Agent string `json:"agent"`
	Text  string `json:"text"`
	Time  string `json:"time"`
	Kind  string `json:"kind"`
}

// LoadSwarmMeta reads swarm/members.json, swarm/plan.json, and swarm/board.jsonl
// under <brainDir>/<coordConvID>/.system_generated/swarm/.
func LoadSwarmMeta(brainDir, coordConvID string, maxPosts int, cache *TailCache) (SwarmMeta, bool) {
	if maxPosts <= 0 {
		maxPosts = 3
	}
	swarmDir := filepath.Join(brainDir, coordConvID, ".system_generated", "swarm")
	membersPath := filepath.Join(swarmDir, "members.json")

	info, err := os.Stat(membersPath)
	if err != nil || info.IsDir() {
		return SwarmMeta{}, false
	}
	rawMembers, err := os.ReadFile(membersPath)
	if err != nil {
		return SwarmMeta{}, false
	}

	var mf SwarmMembersFile
	if err := json.Unmarshal(rawMembers, &mf); err != nil {
		return SwarmMeta{}, false
	}
	if len(mf.Members) == 0 && mf.Title == "" {
		return SwarmMeta{}, false
	}

	meta := SwarmMeta{
		CoordConvID:     coordConvID,
		Title:           strings.TrimSpace(mf.Title),
		Tasks:           make(map[string]string),
		MembersByName:   make(map[string]SwarmMemberMeta, len(mf.Members)),
		MembersByConvID: make(map[string]SwarmMemberMeta, len(mf.Members)),
		MembersModTime:  info.ModTime(),
	}
	for name, m := range mf.Members {
		m.Name = name
		meta.MembersByName[name] = m
		if m.ConversationID != "" {
			meta.MembersByConvID[m.ConversationID] = m
		}
	}

	if rawPlan, err := os.ReadFile(filepath.Join(swarmDir, "plan.json")); err == nil {
		var plan swarmPlanFile
		if json.Unmarshal(rawPlan, &plan) == nil {
			if line := strings.TrimSpace(plan.Goal.Line); line != "" {
				meta.Goal = line
			} else if title := strings.TrimSpace(plan.Goal.Title); title != "" {
				meta.Goal = title
			}
			for k, v := range plan.Tasks {
				meta.Tasks[k] = v
			}
		}
	}

	meta.BoardHead, meta.BoardPosts, meta.LastPostByAgent, meta.ActiveEscalation, meta.LatestStatus =
		LoadSwarmBoard(filepath.Join(swarmDir, "board.jsonl"), maxPosts, cache)
	return meta, true
}

// LoadSwarmBoard parses swarm/board.jsonl (incrementally when cache is provided)
// and returns the board head seq, up to maxPosts newest-first posts, last post
// summary per agent, active unresolved escalation, and latest [status] body.
func LoadSwarmBoard(path string, maxPosts int, cache *TailCache) (int, []BoardPost, map[string]string, *EscalationAlert, string) {
	if maxPosts <= 0 {
		maxPosts = 3
	}
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return 0, nil, nil, nil, ""
	}
	inode := FileInode(info)
	size := info.Size()

	var offset int64
	if cur, ok := cache.Cursor(path); ok && cur.Inode == inode && size >= cur.ByteOffset {
		offset = cur.ByteOffset
		if size == offset {
			// No new bytes since last read; still fall through only if we have no posts,
			// otherwise read from 0 when TailCache only holds cursors.
			offset = 0
		}
	}

	// Read from byte 0 (or tail when caller manages posts); since TailCache is
	// cursor-only, we read complete lines from 0 and update the TailCursor to
	// record the exact validated byte offset and inode.
	_ = offset
	f, err := os.Open(path)
	if err != nil {
		return 0, nil, nil, nil, ""
	}
	lines, newOffset, readErr := ReadCompleteLines(f, 0)
	_ = f.Close()
	if readErr != nil && len(lines) == 0 {
		return 0, nil, nil, nil, ""
	}
	cache.SetCursor(path, TailCursor{
		Inode:      inode,
		ByteOffset: newOffset,
		Mtime:      info.ModTime(),
	})

	var head int
	posts := make([]BoardPost, 0, len(lines))
	for _, raw := range lines {
		var bl boardLineJSON
		if err := json.Unmarshal(raw, &bl); err != nil {
			continue
		}
		if bl.Seq > head {
			head = bl.Seq
		}
		summary := firstLineSummary(bl.Text)
		eventTag, _, _ := parseBoardEventTag(summary)
		posts = append(posts, BoardPost{
			Seq:      bl.Seq,
			Time:     parseBoardTime(bl.Time),
			Agent:    strings.TrimSpace(bl.Agent),
			Kind:     strings.TrimSpace(bl.Kind),
			EventTag: eventTag,
			Summary:  summary,
			RawText:  bl.Text,
		})
	}

	sort.Slice(posts, func(i, j int) bool {
		return posts[i].Seq > posts[j].Seq
	})

	lastPostByAgent := make(map[string]string)
	var latestStatus string
	statusSettled := false
	for _, p := range posts {
		if p.Agent != "" && p.Summary != "" {
			if _, exists := lastPostByAgent[p.Agent]; !exists {
				lastPostByAgent[p.Agent] = p.Summary
			}
		}
		if !statusSettled {
			if tag, _, ok := parseEscalationTag(p.RawText); ok && tag == "done" {
				latestStatus = ""
				statusSettled = true
			} else if statusBody, ok := parseStatusPost(p.RawText); ok {
				latestStatus = statusBody
				statusSettled = true
			}
		}
	}

	activeEsc := DetectActiveEscalation(posts)
	if len(posts) > maxPosts {
		posts = posts[:maxPosts]
	}
	return head, posts, lastPostByAgent, activeEsc, latestStatus
}

// DetectActiveEscalation scans posts in chronological order (Seq ascending,
// breaking ties by Time ascending) and returns the latest unresolved
// [escalate] or [approval] alert. Any later [resolved], [approved], or [done]
// post clears the active alert.
func DetectActiveEscalation(posts []BoardPost) *EscalationAlert {
	if len(posts) == 0 {
		return nil
	}
	ordered := make([]BoardPost, len(posts))
	copy(ordered, posts)
	sort.SliceStable(ordered, func(i, j int) bool {
		if ordered[i].Seq != ordered[j].Seq {
			return ordered[i].Seq < ordered[j].Seq
		}
		return ordered[i].Time.Before(ordered[j].Time)
	})

	var active *EscalationAlert
	for _, p := range ordered {
		tag, reason, ok := parseEscalationTag(p.Summary)
		if !ok {
			continue
		}
		switch tag {
		case "escalate", "approval":
			active = &EscalationAlert{
				Seq:    p.Seq,
				Time:   p.Time,
				Agent:  p.Agent,
				Tag:    tag,
				Reason: reason,
			}
		case "resolved", "approved", "done":
			active = nil
		}
	}
	return active
}

// ParseAgyTranscript parses an entire Antigravity transcript.jsonl from byte 0.
func ParseAgyTranscript(path string) (AgySession, error) {
	sess, _, err := ParseAgyTranscriptIncremental(path, 0, nil)
	return sess, err
}

// ParseAgyTranscriptIncremental reads complete lines from path starting at
// offset and appends parsed turns and tool paths onto prev (when non-nil).
func ParseAgyTranscriptIncremental(path string, offset int64, prev *AgySession) (AgySession, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return AgySession{}, offset, err
	}
	defer f.Close()

	lines, newOffset, err := ReadCompleteLines(f, offset)
	if err != nil && len(lines) == 0 {
		return AgySession{}, offset, err
	}

	var sess AgySession
	if prev != nil {
		sess = *prev
		sess.Turns = append([]AgyTurn(nil), prev.Turns...)
		sess.ToolPaths = append([]string(nil), prev.ToolPaths...)
	} else {
		sess.Path = filepath.Clean(path)
	}

	seenPaths := make(map[string]struct{}, len(sess.ToolPaths))
	for _, p := range sess.ToolPaths {
		seenPaths[p] = struct{}{}
	}

	for _, raw := range lines {
		var e agyTranscriptLine
		if err := json.Unmarshal(raw, &e); err != nil {
			continue
		}
		ts := parseAgyTime(e.CreatedAt)
		if !ts.IsZero() && (sess.LastTS.IsZero() || ts.After(sess.LastTS)) {
			sess.LastTS = ts
		}
		if m := strings.TrimSpace(e.Model); m != "" {
			sess.LastModel = m
		}
		toolPaths := ExtractToolPaths(e.ToolCalls)
		for _, tp := range toolPaths {
			if _, ok := seenPaths[tp]; !ok {
				seenPaths[tp] = struct{}{}
				sess.ToolPaths = append(sess.ToolPaths, tp)
			}
		}
		sess.Turns = append(sess.Turns, AgyTurn{
			StepIndex:       e.StepIndex,
			Source:          e.Source,
			Type:            e.Type,
			Status:          e.Status,
			CreatedAt:       ts,
			Model:           strings.TrimSpace(e.Model),
			InputTokens:     e.InputTokens,
			CacheReadTokens: e.CacheReadTokens,
			OutputTokens:    e.OutputTokens,
			Content:         e.Content,
			ToolCalls:       e.ToolCalls,
			ToolPaths:       toolPaths,
		})
	}
	return sess, newOffset, nil
}

// ReadLastAgyAssistant extracts the most recent non-empty PLANNER_RESPONSE
// assistant message from path using ReadTailChunk, falling back to a full scan
// if the tail chunk contains no matching entry.
func ReadLastAgyAssistant(path string) (string, time.Time, error) {
	chunk, err := ReadTailChunk(path, defaultTailChunkBytes)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("read agy transcript tail %s: %w", path, err)
	}
	if text, ts, ok := scanLastAgyAssistantBytes(chunk); ok {
		return text, ts, nil
	}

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
		var e agyTranscriptLine
		if json.Unmarshal(bytes.TrimSpace(scanner.Bytes()), &e) != nil {
			continue
		}
		if e.Source == "MODEL" && e.Type == "PLANNER_RESPONSE" && strings.TrimSpace(e.Content) != "" {
			lastText = e.Content
			lastTS = parseAgyTime(e.CreatedAt)
		}
	}
	if err := scanner.Err(); err != nil {
		return "", time.Time{}, fmt.Errorf("read agy transcript %s: %w", path, err)
	}
	return lastText, lastTS, nil
}

func scanLastAgyAssistantBytes(data []byte) (string, time.Time, bool) {
	if len(data) == 0 {
		return "", time.Time{}, false
	}
	var lastText string
	var lastTS time.Time
	found := false
	for _, rawLine := range bytes.Split(data, []byte{'\n'}) {
		line := bytes.TrimSpace(rawLine)
		if len(line) == 0 {
			continue
		}
		var e agyTranscriptLine
		if json.Unmarshal(line, &e) != nil {
			continue
		}
		if e.Source == "MODEL" && e.Type == "PLANNER_RESPONSE" && strings.TrimSpace(e.Content) != "" {
			lastText = e.Content
			lastTS = parseAgyTime(e.CreatedAt)
			found = true
		}
	}
	return lastText, lastTS, found
}

// ExtractToolPaths extracts deduplicated file/directory paths referenced by toolCalls.
func ExtractToolPaths(toolCalls []AgyToolCall) []string {
	if len(toolCalls) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(toolCalls))
	var out []string
	for _, tc := range toolCalls {
		target := extractAgyToolPath(tc.Args)
		if target == "" {
			continue
		}
		if _, ok := seen[target]; ok {
			continue
		}
		seen[target] = struct{}{}
		out = append(out, target)
	}
	return out
}

// ExtractRepoEdits returns deduplicated repository file paths modified by write
// tool calls, excluding brain/claude metadata and temp/scratch paths.
func ExtractRepoEdits(toolCalls []AgyToolCall, brainDir, convID, workdir string) []string {
	if len(toolCalls) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(toolCalls))
	var out []string
	for _, tc := range toolCalls {
		if !isAgyWriteTool(tc.Name) {
			continue
		}
		target := extractAgyToolPath(tc.Args)
		if target == "" || !IsRepoEditPathInWorkdir(target, brainDir, convID, workdir) {
			continue
		}
		if _, ok := seen[target]; ok {
			continue
		}
		seen[target] = struct{}{}
		out = append(out, target)
	}
	return out
}

func isAgyWriteTool(name string) bool {
	switch name {
	case "edit_file", "write_file", "write_to_file", "replace_file_content", "multi_replace_file_content", "delete_file":
		return true
	default:
		return false
	}
}

func extractAgyToolPath(args map[string]string) string {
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

func parseAgyTime(raw string) time.Time {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}
	}
	if t, err := time.Parse(time.RFC3339Nano, raw); err == nil {
		return t.UTC()
	}
	return time.Time{}
}

func stripLeadingMentions(s string) string {
	s = strings.TrimSpace(s)
	for s != "" {
		s = strings.TrimLeft(s, "*_ \t\r\n")
		if strings.HasPrefix(s, "@") {
			idx := strings.IndexAny(s, " \t\r\n")
			if idx < 0 {
				return ""
			}
			s = strings.TrimSpace(s[idx+1:])
			continue
		}
		break
	}
	return s
}

func parseBoardEventTag(summary string) (tag string, detail string, ok bool) {
	s := stripLeadingMentions(summary)
	if s == "" {
		return "", "", false
	}
	lower := strings.ToLower(s)
	for _, candidate := range []string{"critic:pass", "critic:fail", "mq:batch", "mq:ejected"} {
		prefix := "[" + candidate + "]"
		if strings.HasPrefix(lower, prefix) {
			rest := strings.TrimLeft(s[len(prefix):], " \t\r\n:-—*_")
			return candidate, strings.Join(strings.Fields(rest), " "), true
		}
	}
	return "", "", false
}

func parseStatusPost(text string) (string, bool) {
	s := stripLeadingMentions(text)
	const tag = "[status]"
	if len(s) < len(tag) || !strings.EqualFold(s[:len(tag)], tag) {
		return "", false
	}
	body := cleanStatusBody(s[len(tag):])
	if body == "" {
		return tag, true
	}
	return body, true
}

func cleanStatusBody(raw string) string {
	body := strings.TrimLeft(raw, " \t:-—")
	body = strings.ReplaceAll(body, "\r\n", "\n")
	lines := strings.Split(body, "\n")
	var kept []string
	for _, rawLine := range lines {
		line := strings.TrimSpace(rawLine)
		if strings.HasPrefix(line, "```") {
			rest := strings.TrimPrefix(line, "```")
			lower := strings.ToLower(rest)
			if strings.HasPrefix(lower, "yaml") {
				rest = rest[4:]
			} else if strings.HasPrefix(lower, "yml") {
				rest = rest[3:]
			}
			line = strings.TrimSpace(rest)
		}
		if strings.HasSuffix(line, "```") {
			line = strings.TrimSpace(strings.TrimSuffix(line, "```"))
		}
		if line != "" {
			kept = append(kept, line)
		}
	}
	return strings.Join(strings.Fields(strings.Join(kept, " ")), " ")
}

func parseEscalationTag(summary string) (tag string, reason string, ok bool) {
	s := stripLeadingMentions(summary)
	if s == "" {
		return "", "", false
	}
	lower := strings.ToLower(s)
	switch {
	case strings.HasPrefix(lower, "[escalate]"):
		return "escalate", cleanEscalationReason(s[len("[escalate]"):]), true
	case strings.HasPrefix(lower, "[approval]"):
		return "approval", cleanEscalationReason(s[len("[approval]"):]), true
	case strings.HasPrefix(lower, "[resolved]"):
		return "resolved", "", true
	case strings.HasPrefix(lower, "[approved]"):
		return "approved", "", true
	case strings.HasPrefix(lower, "[done]"):
		return "done", "", true
	default:
		return "", "", false
	}
}

func cleanEscalationReason(rest string) string {
	cleaned := strings.TrimLeft(rest, " \t\r\n:-—*_")
	cleaned = strings.Join(strings.Fields(cleaned), " ")
	if cleaned == "" {
		return "Approval required"
	}
	return cleaned
}

func parseBoardTime(s string) time.Time {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}
	}
	if t, err := time.ParseInLocation("2006-01-02 15:04:05", s, time.Local); err == nil {
		return t
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t
	}
	return time.Time{}
}

func firstLineSummary(text string) string {
	for _, line := range strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed != "" {
			return trimmed
		}
	}
	return ""
}
