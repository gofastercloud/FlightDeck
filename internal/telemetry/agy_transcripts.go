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
	if json.Unmarshal(rawMembers, &mf) != nil || (len(mf.Members) == 0 && mf.Title == "") {
		return SwarmMeta{}, false
	}
	meta := SwarmMeta{
		CoordConvID: coordConvID, Title: strings.TrimSpace(mf.Title), Tasks: make(map[string]string),
		MembersByName:   make(map[string]SwarmMemberMeta, len(mf.Members)),
		MembersByConvID: make(map[string]SwarmMemberMeta, len(mf.Members)), MembersModTime: info.ModTime(),
	}
	for name, m := range mf.Members {
		m.Name = name
		meta.MembersByName[name] = m
		if m.ConversationID != "" {
			meta.MembersByConvID[m.ConversationID] = m
		}
	}
	if rawPlan, err := os.ReadFile(filepath.Join(swarmDir, "plan.json")); err == nil {
		var plan struct {
			Goal  struct{ Title, Line string } `json:"goal"`
			Tasks map[string]string            `json:"tasks"`
		}
		if json.Unmarshal(rawPlan, &plan) == nil {
			if meta.Goal = strings.TrimSpace(plan.Goal.Line); meta.Goal == "" {
				meta.Goal = strings.TrimSpace(plan.Goal.Title)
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

// LoadSwarmBoard parses swarm/board.jsonl (updating cache cursor when provided)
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
	lines, newOffset, err := readTranscriptLines(path, 0)
	if err != nil && len(lines) == 0 {
		return 0, nil, nil, nil, ""
	}
	cache.SetCursor(path, TailCursor{Inode: FileInode(info), ByteOffset: newOffset, Mtime: info.ModTime()})

	var head int
	posts := make([]BoardPost, 0, len(lines))
	for _, raw := range lines {
		var bl struct {
			Seq                     int
			Agent, Text, Time, Kind string
		}
		if json.Unmarshal(raw, &bl) != nil {
			continue
		}
		head = max(head, bl.Seq)
		summary := firstLineSummary(bl.Text)
		eventTag, _, _ := parseBoardEventTag(summary)
		posts = append(posts, BoardPost{
			Seq: bl.Seq, Time: parseBoardTime(bl.Time), Agent: strings.TrimSpace(bl.Agent),
			Kind: strings.TrimSpace(bl.Kind), EventTag: eventTag, Summary: summary, RawText: bl.Text,
		})
	}
	sort.Slice(posts, func(i, j int) bool { return posts[i].Seq > posts[j].Seq })

	lastPostByAgent, latestStatus, statusSettled := make(map[string]string), "", false
	for _, p := range posts {
		if p.Agent != "" && p.Summary != "" && lastPostByAgent[p.Agent] == "" {
			lastPostByAgent[p.Agent] = p.Summary
		}
		if !statusSettled {
			if tag, _, ok := parseEscalationTag(p.RawText); ok && tag == "done" {
				latestStatus, statusSettled = "", true
			} else if body, ok := parseStatusPost(p.RawText); ok {
				latestStatus, statusSettled = body, true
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
	ordered := append([]BoardPost(nil), posts...)
	sort.SliceStable(ordered, func(i, j int) bool {
		if ordered[i].Seq != ordered[j].Seq {
			return ordered[i].Seq < ordered[j].Seq
		}
		return ordered[i].Time.Before(ordered[j].Time)
	})
	var active *EscalationAlert
	for _, p := range ordered {
		switch tag, reason, ok := parseEscalationTag(p.Summary); {
		case !ok:
		case tag == "escalate" || tag == "approval":
			active = &EscalationAlert{Seq: p.Seq, Time: p.Time, Agent: p.Agent, Tag: tag, Reason: reason}
		case tag == "resolved" || tag == "approved" || tag == "done":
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
	lines, newOffset, err := readTranscriptLines(path, offset)
	if err != nil && len(lines) == 0 {
		return AgySession{}, offset, err
	}
	sess := AgySession{Path: filepath.Clean(path)}
	if prev != nil {
		sess = *prev
		sess.Turns = append([]AgyTurn(nil), prev.Turns...)
		sess.ToolPaths = append([]string(nil), prev.ToolPaths...)
	}
	seenPaths := stringSet(sess.ToolPaths)
	for _, raw := range lines {
		var e agyTranscriptLine
		if json.Unmarshal(raw, &e) != nil {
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
			sess.ToolPaths = appendUniqueString(sess.ToolPaths, seenPaths, tp)
		}
		sess.Turns = append(sess.Turns, AgyTurn{
			StepIndex: e.StepIndex, Source: e.Source, Type: e.Type, Status: e.Status, CreatedAt: ts,
			Model: strings.TrimSpace(e.Model), InputTokens: e.InputTokens, CacheReadTokens: e.CacheReadTokens,
			OutputTokens: e.OutputTokens, Content: e.Content, ToolCalls: e.ToolCalls, ToolPaths: toolPaths,
		})
	}
	return sess, newOffset, nil
}

// ReadLastAgyAssistant extracts the most recent non-empty PLANNER_RESPONSE
// assistant message from path using ReadTailChunk, falling back to a full scan
// if the tail chunk contains no matching entry.
func ReadLastAgyAssistant(path string) (string, time.Time, error) {
	var lastText string
	var lastTS time.Time
	err := readTranscriptTailOrScan(path, func(line []byte) bool {
		var e agyTranscriptLine
		if json.Unmarshal(line, &e) != nil || e.Source != "MODEL" || e.Type != "PLANNER_RESPONSE" || strings.TrimSpace(e.Content) == "" {
			return false
		}
		lastText, lastTS = e.Content, parseAgyTime(e.CreatedAt)
		return true
	})
	if err != nil {
		return "", time.Time{}, fmt.Errorf("read agy transcript %s: %w", path, err)
	}
	return lastText, lastTS, nil
}

func readTranscriptLines(path string, offset int64) ([][]byte, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, offset, err
	}
	defer f.Close()
	return ReadCompleteLines(f, offset)
}

func readTranscriptTailOrScan(path string, feed func([]byte) bool) error {
	chunk, err := ReadTailChunk(path, defaultTailChunkBytes)
	if err != nil {
		return err
	}
	found := false
	for _, rawLine := range bytes.Split(chunk, []byte{'\n'}) {
		if line := bytes.TrimSpace(rawLine); len(line) > 0 && feed(line) {
			found = true
		}
	}
	if found {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for scanner.Scan() {
		if line := bytes.TrimSpace(scanner.Bytes()); len(line) > 0 {
			feed(line)
		}
	}
	return scanner.Err()
}

// ExtractToolPaths extracts deduplicated file/directory paths referenced by toolCalls.
func ExtractToolPaths(toolCalls []AgyToolCall) []string {
	if len(toolCalls) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(toolCalls))
	var out []string
	for _, tc := range toolCalls {
		out = appendUniqueString(out, seen, extractAgyToolPath(tc.Args))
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
		if isAgyWriteTool(tc.Name) {
			if target := extractAgyToolPath(tc.Args); target != "" && IsRepoEditPathInWorkdir(target, brainDir, convID, workdir) {
				out = appendUniqueString(out, seen, target)
			}
		}
	}
	return out
}

func stringSet(items []string) map[string]struct{} {
	seen := make(map[string]struct{}, len(items))
	for _, item := range items {
		seen[item] = struct{}{}
	}
	return seen
}

func appendUniqueString(dst []string, seen map[string]struct{}, s string) []string {
	if s = strings.TrimSpace(s); s == "" {
		return dst
	}
	if _, ok := seen[s]; ok {
		return dst
	}
	seen[s] = struct{}{}
	return append(dst, s)
}

func isAgyWriteTool(name string) bool {
	switch name {
	case "edit_file", "write_file", "write_to_file", "replace_file_content", "multi_replace_file_content", "delete_file":
		return true
	}
	return false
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
		if json.Unmarshal([]byte(s), &out) == nil {
			return out
		}
		return s[1 : len(s)-1]
	}
	return s
}

func parseAgyTime(raw string) time.Time {
	if t, err := time.Parse(time.RFC3339Nano, strings.TrimSpace(raw)); err == nil {
		return t.UTC()
	}
	return time.Time{}
}

func stripLeadingMentions(s string) string {
	for s = strings.TrimSpace(s); s != ""; {
		s = strings.TrimLeft(s, "*_ \t\r\n")
		if !strings.HasPrefix(s, "@") {
			break
		}
		idx := strings.IndexAny(s, " \t\r\n")
		if idx < 0 {
			return ""
		}
		s = strings.TrimSpace(s[idx+1:])
	}
	return s
}

func matchBracketTag(s string, tags ...string) (tag, rest string, ok bool) {
	s = stripLeadingMentions(s)
	lower := strings.ToLower(s)
	for _, candidate := range tags {
		if prefix := "[" + candidate + "]"; strings.HasPrefix(lower, prefix) {
			return candidate, s[len(prefix):], true
		}
	}
	return "", "", false
}

func parseBoardEventTag(summary string) (string, string, bool) {
	tag, rest, ok := matchBracketTag(summary, "critic:pass", "critic:fail", "mq:batch", "mq:ejected")
	if !ok {
		return "", "", false
	}
	return tag, strings.Join(strings.Fields(strings.TrimLeft(rest, " \t\r\n:-—*_")), " "), true
}

func parseStatusPost(text string) (string, bool) {
	_, rest, ok := matchBracketTag(text, "status")
	if !ok {
		return "", false
	}
	body := strings.ReplaceAll(strings.TrimLeft(rest, " \t:-—"), "\r\n", "\n")
	var kept []string
	for _, rawLine := range strings.Split(body, "\n") {
		line := strings.TrimSpace(rawLine)
		if strings.HasPrefix(line, "```") {
			r := strings.TrimPrefix(line, "```")
			if low := strings.ToLower(r); strings.HasPrefix(low, "yaml") {
				r = r[4:]
			} else if strings.HasPrefix(low, "yml") {
				r = r[3:]
			}
			line = strings.TrimSpace(r)
		}
		if line = strings.TrimSpace(strings.TrimSuffix(line, "```")); line != "" {
			kept = append(kept, line)
		}
	}
	if joined := strings.Join(strings.Fields(strings.Join(kept, " ")), " "); joined != "" {
		return joined, true
	}
	return "[status]", true
}

func parseEscalationTag(summary string) (string, string, bool) {
	tag, rest, ok := matchBracketTag(summary, "escalate", "approval", "resolved", "approved", "done")
	if !ok {
		return "", "", false
	}
	var reason string
	if tag == "escalate" || tag == "approval" {
		if reason = strings.Join(strings.Fields(strings.TrimLeft(rest, " \t\r\n:-—*_")), " "); reason == "" {
			reason = "Approval required"
		}
	}
	return tag, reason, true
}

func parseBoardTime(s string) time.Time {
	s = strings.TrimSpace(s)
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
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			return trimmed
		}
	}
	return ""
}
