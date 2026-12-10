package dash

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// SwarmMember represents a single entry in swarm/members.json.
type SwarmMember struct {
	Name           string `json:"-"`
	ConversationID string `json:"conversation_id"`
	Role           string `json:"role"`
	DesiredState   string `json:"desired_state"`
	AppliedModel   string `json:"applied_model"`
	Model          string `json:"model"`
	WorkspaceMode  string `json:"workspace_mode"`
	Workspace      string `json:"workspace"`
	Phase          string `json:"phase"`
	WakeMode       string `json:"wake_mode"`
	WaitSince      int    `json:"wait_since"`
	LastReadSeq    int    `json:"last_read_seq"`
	Killed         bool   `json:"killed"`
}

// SwarmMembersFile represents the JSON structure of swarm/members.json.
type SwarmMembersFile struct {
	Title   string                 `json:"title"`
	Members map[string]SwarmMember `json:"members"`
}

// SwarmGoal represents the goal block in swarm/plan.json.
type SwarmGoal struct {
	Title string `json:"title"`
	Line  string `json:"line"`
}

// SwarmThread represents a thread entry in swarm/plan.json.
type SwarmThread struct {
	ID    string   `json:"id"`
	Title string   `json:"title"`
	Goal  string   `json:"goal"`
	Tasks []string `json:"tasks"`
}

// SwarmPlan represents the JSON structure of swarm/plan.json.
type SwarmPlan struct {
	Goal    SwarmGoal         `json:"goal"`
	Tasks   map[string]string `json:"tasks"`
	Threads []SwarmThread     `json:"threads"`
}

// BoardPost represents a single parsed post from swarm/board.jsonl.
type BoardPost struct {
	Seq      int
	Time     time.Time
	Agent    string
	Kind     string
	EventTag string // e.g. "critic:pass", "critic:fail", "mq:batch", "mq:ejected"
	Summary  string
}

// EscalationAlert represents an active, unresolved escalation post on the swarm
// board or Claude Agent Teams inbox feed.
type EscalationAlert struct {
	Seq    int
	Time   time.Time
	Agent  string
	Tag    string // "escalate" or "approval"
	Reason string // cleaned single-line summary without leading @mention or tag
}

// SwarmMeta aggregates swarm/members.json, swarm/plan.json, and swarm/board.jsonl
// for a single coordinator conversation.
type SwarmMeta struct {
	CoordConvID      string
	Title            string
	Goal             string
	Tasks            map[string]string
	MembersByName    map[string]SwarmMember
	MembersByConvID  map[string]SwarmMember
	BoardHead        int
	BoardPosts       []BoardPost
	BoardEvents      []EventEntry
	LastPostByAgent  map[string]string
	ActiveEscalation *EscalationAlert
	LatestStatus     string
	MembersModTime   time.Time
}

// SubagentMeta represents a parsed subagents/<subID>.json metadata file.
type SubagentMeta struct {
	ConversationID string
	TypeName       string
	Role           string
	State          string
}

type boardLineJSON struct {
	Seq   int    `json:"seq"`
	Agent string `json:"agent"`
	Text  string `json:"text"`
	Time  string `json:"time"`
	Kind  string `json:"kind"`
}

type subagentFileJSON struct {
	ConversationID     string `json:"conversationId"`
	SubagentDescriptor struct {
		TypeName string `json:"typeName"`
		Role     string `json:"role"`
	} `json:"subagentDescriptor"`
	State string `json:"state"`
}

// loadSwarmMeta reads swarm/members.json, swarm/plan.json, and swarm/board.jsonl
// under <brainDir>/<coordConvID>/.system_generated/swarm/.
// Missing or malformed files are ignored gracefully.
func loadSwarmMeta(brainDir, coordConvID string, maxPosts int) (SwarmMeta, bool) {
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
		MembersByName:   make(map[string]SwarmMember, len(mf.Members)),
		MembersByConvID: make(map[string]SwarmMember, len(mf.Members)),
		MembersModTime:  info.ModTime(),
	}

	for name, m := range mf.Members {
		m.Name = name
		meta.MembersByName[name] = m
		if m.ConversationID != "" {
			meta.MembersByConvID[m.ConversationID] = m
		}
	}

	if plan, ok := loadSwarmPlan(filepath.Join(swarmDir, "plan.json")); ok {
		if line := strings.TrimSpace(plan.Goal.Line); line != "" {
			meta.Goal = line
		} else if title := strings.TrimSpace(plan.Goal.Title); title != "" {
			meta.Goal = title
		}
		for k, v := range plan.Tasks {
			meta.Tasks[k] = v
		}
	}

	meta.BoardHead, meta.BoardPosts, meta.LastPostByAgent, meta.ActiveEscalation, meta.LatestStatus = loadSwarmBoardWithCache(filepath.Join(swarmDir, "board.jsonl"), maxPosts, defaultBoardTailCache)
	for _, p := range meta.BoardPosts {
		if p.EventTag != "" {
			meta.BoardEvents = append(meta.BoardEvents, EventEntry{
				Time:    p.Time,
				Agent:   p.Agent,
				Summary: p.Summary,
			})
		}
	}
	return meta, true
}

func loadSwarmPlan(path string) (SwarmPlan, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return SwarmPlan{}, false
	}
	var plan SwarmPlan
	if err := json.Unmarshal(raw, &plan); err != nil {
		return SwarmPlan{}, false
	}
	return plan, true
}

// BoardTailCache caches incremental byte-offset cursors and parsed posts for swarm/board.jsonl.
type BoardTailCache struct {
	mu      sync.Mutex
	entries map[string]*boardTailEntry
}

type boardTailEntry struct {
	inode        uint64
	offset       int64
	head         int
	posts        []BoardPost
	rawTextBySeq map[int]string
}

// NewBoardTailCache creates an empty BoardTailCache.
func NewBoardTailCache() *BoardTailCache {
	return &BoardTailCache{
		entries: make(map[string]*boardTailEntry),
	}
}

var defaultBoardTailCache = NewBoardTailCache()

func loadSwarmBoard(path string, maxPosts int) (int, []BoardPost, map[string]string, *EscalationAlert, string) {
	return loadSwarmBoardWithCache(path, maxPosts, nil)
}

func loadSwarmBoardWithCache(path string, maxPosts int, cache *BoardTailCache) (int, []BoardPost, map[string]string, *EscalationAlert, string) {
	if maxPosts <= 0 {
		maxPosts = 3
	}
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return 0, nil, nil, nil, ""
	}
	inode := fileInode(info)
	size := info.Size()

	var entry *boardTailEntry
	cleanPath := filepath.Clean(path)
	if cache != nil {
		cache.mu.Lock()
		defer cache.mu.Unlock()
		if cached, ok := cache.entries[cleanPath]; ok {
			if cached.inode == inode && size >= cached.offset {
				entry = cached
			} else {
				delete(cache.entries, cleanPath)
			}
		}
	}
	if entry == nil {
		entry = &boardTailEntry{
			inode:        inode,
			rawTextBySeq: make(map[int]string),
		}
	}

	if size > entry.offset {
		f, err := os.Open(path)
		if err != nil {
			return 0, nil, nil, nil, ""
		}
		if entry.offset > 0 {
			if _, err := f.Seek(entry.offset, 0); err != nil {
				_ = f.Close()
				return 0, nil, nil, nil, ""
			}
		}
		entry.offset = readCompleteLines(f, entry.offset, func(line string) {
			var bl boardLineJSON
			if err := json.Unmarshal([]byte(line), &bl); err != nil {
				return
			}
			if bl.Seq > entry.head {
				entry.head = bl.Seq
			}
			entry.rawTextBySeq[bl.Seq] = bl.Text
			summary := firstLineSummary(bl.Text)
			eventTag, _, _ := parseBoardEventTag(summary)
			entry.posts = append(entry.posts, BoardPost{
				Seq:      bl.Seq,
				Time:     parseBoardTime(bl.Time),
				Agent:    strings.TrimSpace(bl.Agent),
				Kind:     strings.TrimSpace(bl.Kind),
				EventTag: eventTag,
				Summary:  summary,
			})
		})
		_ = f.Close()
	}

	if cache != nil {
		cache.entries[cleanPath] = entry
	}

	posts := make([]BoardPost, len(entry.posts))
	copy(posts, entry.posts)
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
			if tag, _, ok := parseEscalationTag(entry.rawTextBySeq[p.Seq]); ok && tag == "done" {
				latestStatus = ""
				statusSettled = true
			} else if statusBody, ok := parseStatusPost(entry.rawTextBySeq[p.Seq]); ok {
				latestStatus = statusBody
				statusSettled = true
			}
		}
	}
	activeEsc := DetectActiveEscalation(posts)
	if len(posts) > maxPosts {
		posts = posts[:maxPosts]
	}
	return entry.head, posts, lastPostByAgent, activeEsc, latestStatus
}

// parseBoardEventTag recognises structured Critic & Merge Queue board tags
// ([critic:pass], [critic:fail], [mq:batch], [mq:ejected]) after optional @mentions.
func parseBoardEventTag(summary string) (tag string, detail string, ok bool) {
	s := strings.TrimSpace(summary)
	for s != "" {
		s = strings.TrimLeft(s, "*_ \t\r\n")
		if strings.HasPrefix(s, "@") {
			idx := strings.IndexAny(s, " \t\r\n")
			if idx < 0 {
				return "", "", false
			}
			s = strings.TrimSpace(s[idx+1:])
			continue
		}
		break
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
	s := strings.TrimSpace(text)
	for s != "" {
		s = strings.TrimLeft(s, "*_ \t\r\n")
		if strings.HasPrefix(s, "@") {
			idx := strings.IndexAny(s, " \t\r\n")
			if idx < 0 {
				return "", false
			}
			s = strings.TrimSpace(s[idx+1:])
			continue
		}
		break
	}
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

// DetectActiveEscalation scans posts in chronological order (by Seq ascending,
// breaking ties by Time ascending) and returns the latest unresolved
// [escalate] or [approval] alert. Any later post starting with [resolved],
// [approved], or [done] (after optional leading @mentions) clears the active alert.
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

func parseEscalationTag(summary string) (tag string, reason string, ok bool) {
	s := strings.TrimSpace(summary)
	for s != "" {
		s = strings.TrimLeft(s, "*_ \t\r\n")
		if strings.HasPrefix(s, "@") {
			idx := strings.IndexAny(s, " \t\r\n")
			if idx < 0 {
				return "", "", false
			}
			s = strings.TrimSpace(s[idx+1:])
			continue
		}
		break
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
	for _, rawLine := range strings.Split(text, "\n") {
		fields := strings.Fields(rawLine)
		if len(fields) > 0 {
			return strings.Join(fields, " ")
		}
	}
	return ""
}

// loadSubagents reads <brainDir>/<convID>/.system_generated/subagents/*.json.
// Missing or malformed files are ignored gracefully.
func loadSubagents(brainDir, convID string) []SubagentMeta {
	dir := filepath.Join(brainDir, convID, ".system_generated", "subagents")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []SubagentMeta
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		var sf subagentFileJSON
		if err := json.Unmarshal(raw, &sf); err != nil {
			continue
		}
		if sf.ConversationID == "" {
			continue
		}
		out = append(out, SubagentMeta{
			ConversationID: sf.ConversationID,
			TypeName:       sf.SubagentDescriptor.TypeName,
			Role:           sf.SubagentDescriptor.Role,
			State:          sf.State,
		})
	}
	return out
}

func isSwarmMemberKilled(m SwarmMember) bool {
	return m.Killed ||
		strings.EqualFold(m.Phase, "KILLED") ||
		strings.EqualFold(m.DesiredState, "KILLED")
}

func deriveSwarmWorkerState(m SwarmMember, transcriptState AgentState, hasTranscript bool) AgentState {
	if isSwarmMemberKilled(m) {
		return StateKilled
	}
	if hasTranscript && transcriptState == StateBgCmd {
		return StateBgCmd
	}
	phase := strings.ToUpper(strings.TrimSpace(m.Phase))
	wake := strings.ToLower(strings.TrimSpace(m.WakeMode))

	switch {
	case phase == "WAITING" || (wake != "" && wake != "working"):
		return StateWaiting
	case phase == "STOPPED":
		return StateIdle
	case phase == "RUNNING":
		if hasTranscript && transcriptState == StateError {
			return StateError
		}
		return StateWorking
	default:
		if hasTranscript {
			return transcriptState
		}
		return StateIdle
	}
}

func subagentWorkerName(role string) string {
	role = strings.TrimSpace(role)
	if role == "" {
		return ""
	}
	const prefix = "Swarm Worker ("
	if strings.HasPrefix(role, prefix) && strings.HasSuffix(role, ")") && len(role) > len(prefix)+1 {
		return strings.TrimSpace(role[len(prefix) : len(role)-1])
	}
	return role
}

// IsWorkerConversation reports whether convID is registered as a non-coordinator
// swarm worker or subagent under brainDir.
func IsWorkerConversation(brainDir, convID string) bool {
	if brainDir == "" || convID == "" {
		return false
	}
	entries, err := os.ReadDir(brainDir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		dir := e.Name()
		if sw, ok := loadSwarmMeta(brainDir, dir, 0); ok {
			if m, found := sw.MembersByConvID[convID]; found {
				if m.Name != "coordinator" && !strings.EqualFold(m.Role, "coordinator") {
					return true
				}
			}
		}
		for _, sub := range loadSubagents(brainDir, dir) {
			if sub.ConversationID == convID {
				return true
			}
		}
	}
	return false
}
