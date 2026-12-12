package dash

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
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

// BoardTailCache aliases telemetry.TailCache for swarm/board.jsonl incremental tailing.
type BoardTailCache = telemetry.TailCache

// NewBoardTailCache creates an empty BoardTailCache.
func NewBoardTailCache() *BoardTailCache {
	return telemetry.NewTailCache()
}

var defaultBoardTailCache = NewBoardTailCache()

func loadSwarmBoard(path string, maxPosts int) (int, []BoardPost, map[string]string, *EscalationAlert, string) {
	return telemetry.LoadSwarmBoard(path, maxPosts, nil)
}

func loadSwarmBoardWithCache(path string, maxPosts int, cache *BoardTailCache) (int, []BoardPost, map[string]string, *EscalationAlert, string) {
	return telemetry.LoadSwarmBoard(path, maxPosts, cache)
}

func stripBoardMentions(text string) string {
	s := strings.TrimSpace(text)
	for s != "" {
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

func parseStatusPost(text string) (string, bool) {
	s := stripBoardMentions(text)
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
	body := strings.ReplaceAll(strings.TrimLeft(raw, " \t:-—"), "\r\n", "\n")
	var kept []string
	for _, rawLine := range strings.Split(body, "\n") {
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
	s := stripBoardMentions(summary)
	lower := strings.ToLower(s)
	for _, prefix := range []string{"[escalate]", "[approval]", "[resolved]", "[approved]", "[done]"} {
		if !strings.HasPrefix(lower, prefix) {
			continue
		}
		tag = strings.Trim(prefix, "[]")
		if tag == "escalate" || tag == "approval" {
			reason = strings.Join(strings.Fields(strings.TrimLeft(s[len(prefix):], " \t\r\n:-—*_")), " ")
			if reason == "" {
				reason = "Approval required"
			}
		}
		return tag, reason, true
	}
	return "", "", false
}

func firstLineSummary(text string) string {
	for _, rawLine := range strings.Split(text, "\n") {
		if fields := strings.Fields(rawLine); len(fields) > 0 {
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
