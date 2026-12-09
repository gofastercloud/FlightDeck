package dash

import (
	"bufio"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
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
	Seq     int
	Time    time.Time
	Agent   string
	Kind    string
	Summary string
}

// SwarmMeta aggregates swarm/members.json, swarm/plan.json, and swarm/board.jsonl
// for a single coordinator conversation.
type SwarmMeta struct {
	CoordConvID     string
	Title           string
	Goal            string
	Tasks           map[string]string
	MembersByName   map[string]SwarmMember
	MembersByConvID map[string]SwarmMember
	BoardHead       int
	BoardPosts      []BoardPost
	LastPostByAgent map[string]string
	MembersModTime  time.Time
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

	meta.BoardHead, meta.BoardPosts, meta.LastPostByAgent = loadSwarmBoard(filepath.Join(swarmDir, "board.jsonl"), maxPosts)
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

func loadSwarmBoard(path string, maxPosts int) (int, []BoardPost, map[string]string) {
	if maxPosts <= 0 {
		maxPosts = 3
	}
	f, err := os.Open(path)
	if err != nil {
		return 0, nil, nil
	}
	defer f.Close()

	var head int
	var posts []BoardPost

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 16*1024), 1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var bl boardLineJSON
		if err := json.Unmarshal([]byte(line), &bl); err != nil {
			continue
		}
		if bl.Seq > head {
			head = bl.Seq
		}
		posts = append(posts, BoardPost{
			Seq:     bl.Seq,
			Time:    parseBoardTime(bl.Time),
			Agent:   strings.TrimSpace(bl.Agent),
			Kind:    strings.TrimSpace(bl.Kind),
			Summary: firstLineSummary(bl.Text),
		})
	}

	sort.Slice(posts, func(i, j int) bool {
		return posts[i].Seq > posts[j].Seq
	})
	lastPostByAgent := make(map[string]string)
	for _, p := range posts {
		if p.Agent != "" && p.Summary != "" {
			if _, exists := lastPostByAgent[p.Agent]; !exists {
				lastPostByAgent[p.Agent] = p.Summary
			}
		}
	}
	if len(posts) > maxPosts {
		posts = posts[:maxPosts]
	}
	return head, posts, lastPostByAgent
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
