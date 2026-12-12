package dash

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/telemetry"
)

// SwarmMember represents a single entry in swarm/members.json.
type SwarmMember = telemetry.SwarmMemberMeta

// SwarmMembersFile represents the JSON structure of swarm/members.json.
type SwarmMembersFile = telemetry.SwarmMembersFile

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
type BoardPost = telemetry.BoardPost

// EscalationAlert represents an active, unresolved escalation post on the swarm
// board or Claude Agent Teams inbox feed.
type EscalationAlert = telemetry.EscalationAlert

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

var defaultTelemetryBoardCache = telemetry.NewTailCache()

// loadSwarmMeta reads swarm/members.json, swarm/plan.json, and swarm/board.jsonl
// under <brainDir>/<coordConvID>/.system_generated/swarm/.
// Missing or malformed files are ignored gracefully.
func loadSwarmMeta(brainDir, coordConvID string, maxPosts int) (SwarmMeta, bool) {
	tm, ok := telemetry.LoadSwarmMeta(brainDir, coordConvID, maxPosts, defaultTelemetryBoardCache)
	if !ok {
		return SwarmMeta{}, false
	}
	for i := range tm.BoardPosts {
		tm.BoardPosts[i].Summary = strings.Join(strings.Fields(tm.BoardPosts[i].Summary), " ")
	}
	for k, v := range tm.LastPostByAgent {
		tm.LastPostByAgent[k] = strings.Join(strings.Fields(v), " ")
	}
	meta := SwarmMeta{
		CoordConvID:      tm.CoordConvID,
		Title:            tm.Title,
		Goal:             tm.Goal,
		Tasks:            tm.Tasks,
		MembersByName:    tm.MembersByName,
		MembersByConvID:  tm.MembersByConvID,
		BoardHead:        tm.BoardHead,
		BoardPosts:       tm.BoardPosts,
		LastPostByAgent:  tm.LastPostByAgent,
		ActiveEscalation: tm.ActiveEscalation,
		LatestStatus:     tm.LatestStatus,
		MembersModTime:   tm.MembersModTime,
	}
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
	return telemetry.LoadSwarmBoard(path, maxPosts, nil)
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
		lines, newOffset, _ := telemetry.ReadCompleteLines(f, entry.offset)
		entry.offset = newOffset
		for _, raw := range lines {
			var bl boardLineJSON
			if err := json.Unmarshal(raw, &bl); err != nil {
				continue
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
		}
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

// DetectActiveEscalation delegates to telemetry.DetectActiveEscalation.
func DetectActiveEscalation(posts []BoardPost) *EscalationAlert {
	return telemetry.DetectActiveEscalation(posts)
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
