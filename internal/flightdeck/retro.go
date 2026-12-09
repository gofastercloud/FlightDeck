package flightdeck

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/gofastercloud/FlightDeck/internal/dash"
)

// RetroAgent captures post-run telemetry and role-adherence signals for one swarm member.
type RetroAgent struct {
	Name            string
	Role            string
	Model           string
	WorkspaceMode   string
	Turns           int
	Tools           int
	InputTokens     int64
	CacheReadTokens int64
	OutputTokens    int64
	PeakContext     int64
	LastContext     int64
	CachePct        int
	Errors          int
	Compactions     int
	BoardPosts      int
	RepoEdits       int
	Flags           []string
}

// RetroSwarm summarises one historical or active /swarm run.
type RetroSwarm struct {
	CoordConvID string
	Title       string
	UpdatedAt   time.Time
	BoardHead   int
	Agents      []RetroAgent
}

type retroMembersFile struct {
	Title   string                      `json:"title"`
	Members map[string]retroMemberEntry `json:"members"`
}

type retroMemberEntry struct {
	ConversationID string `json:"conversation_id"`
	Role           string `json:"role"`
	Model          string `json:"model"`
	AppliedModel   string `json:"applied_model"`
	WorkspaceMode  string `json:"workspace_mode"`
	Phase          string `json:"phase"`
	Killed         bool   `json:"killed"`
}

type retroBoardLine struct {
	Seq   int    `json:"seq"`
	Agent string `json:"agent"`
}

type retroTranscriptEntry struct {
	Type            string              `json:"type"`
	Status          string              `json:"status"`
	Model           string              `json:"model"`
	InputTokens     int64               `json:"input_tokens"`
	CacheReadTokens int64               `json:"cache_read_tokens"`
	OutputTokens    int64               `json:"output_tokens"`
	ToolCalls       []retroTranscriptTC `json:"tool_calls"`
}

type retroTranscriptTC struct {
	Name string            `json:"name"`
	Args map[string]string `json:"args"`
}

// CollectRetro discovers swarm runs under brainDir, orders them newest-first,
// and returns telemetry for at most last swarms.
func CollectRetro(brainDir string, last int) ([]RetroSwarm, error) {
	if brainDir == "" {
		brainDir = dash.DefaultBrainDir()
	}
	if last <= 0 {
		last = 1
	}
	if brainDir == "" {
		return nil, nil
	}

	entries, err := os.ReadDir(brainDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}

	var swarms []RetroSwarm
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		coordID := entry.Name()
		if swarm, ok := collectOneSwarm(brainDir, coordID); ok {
			swarms = append(swarms, swarm)
		}
	}

	sort.Slice(swarms, func(i, j int) bool {
		if !swarms[i].UpdatedAt.Equal(swarms[j].UpdatedAt) {
			return swarms[i].UpdatedAt.After(swarms[j].UpdatedAt)
		}
		return swarms[i].CoordConvID < swarms[j].CoordConvID
	})

	if len(swarms) > last {
		swarms = swarms[:last]
	}
	return swarms, nil
}

func collectOneSwarm(brainDir, coordID string) (RetroSwarm, bool) {
	swarmDir := filepath.Join(brainDir, coordID, ".system_generated", "swarm")
	membersPath := filepath.Join(swarmDir, "members.json")

	info, err := os.Stat(membersPath)
	if err != nil || info.IsDir() {
		return RetroSwarm{}, false
	}
	raw, err := os.ReadFile(membersPath)
	if err != nil {
		return RetroSwarm{}, false
	}

	var mf retroMembersFile
	if err := json.Unmarshal(raw, &mf); err != nil {
		return RetroSwarm{}, false
	}

	updatedAt := info.ModTime()
	boardHead, postCounts := parseRetroBoard(filepath.Join(swarmDir, "board.jsonl"))

	agents := make([]RetroAgent, 0, len(mf.Members)+1)
	hasCoord := false

	for name, m := range mf.Members {
		convID := m.ConversationID
		if convID == "" && (name == "coordinator" || strings.EqualFold(m.Role, "coordinator")) {
			convID = coordID
		}
		role, displayName := normaliseRetroRole(name, m.Role)
		if role == "chief" {
			hasCoord = true
		}

		agent, mtime := buildRetroAgent(brainDir, convID, displayName, role, m, postCounts[name])
		if mtime.After(updatedAt) {
			updatedAt = mtime
		}
		agents = append(agents, agent)
	}

	if !hasCoord {
		tPath := filepath.Join(brainDir, coordID, ".system_generated", "logs", "transcript.jsonl")
		if _, err := os.Stat(tPath); err == nil {
			agent, mtime := buildRetroAgent(brainDir, coordID, "Chief of Staff", "chief", retroMemberEntry{
				ConversationID: coordID,
				Role:           "coordinator",
			}, postCounts["coordinator"])
			if mtime.After(updatedAt) {
				updatedAt = mtime
			}
			agents = append(agents, agent)
		}
	}

	sort.Slice(agents, func(i, j int) bool {
		ri, rj := retroRoleRank(agents[i].Role), retroRoleRank(agents[j].Role)
		if ri != rj {
			return ri < rj
		}
		return strings.ToLower(agents[i].Name) < strings.ToLower(agents[j].Name)
	})

	return RetroSwarm{
		CoordConvID: coordID,
		Title:       strings.TrimSpace(mf.Title),
		UpdatedAt:   updatedAt,
		BoardHead:   boardHead,
		Agents:      agents,
	}, true
}

func buildRetroAgent(brainDir, convID, displayName, role string, m retroMemberEntry, posts int) (RetroAgent, time.Time) {
	model := m.AppliedModel
	if model == "" {
		model = m.Model
	}

	agent := RetroAgent{
		Name:          displayName,
		Role:          role,
		Model:         model,
		WorkspaceMode: m.WorkspaceMode,
		BoardPosts:    posts,
	}

	var mtime time.Time
	if convID != "" {
		tPath := filepath.Join(brainDir, convID, ".system_generated", "logs", "transcript.jsonl")
		if info, err := os.Stat(tPath); err == nil {
			mtime = info.ModTime()
		}
		parseRetroTranscript(tPath, brainDir, convID, &agent)
	}

	agent.CachePct = dash.CacheHitPct(agent.InputTokens, agent.CacheReadTokens)
	agent.Flags = computeRetroFlags(agent)
	return agent, mtime
}

func parseRetroBoard(path string) (int, map[string]int) {
	counts := map[string]int{}
	f, err := os.Open(path)
	if err != nil {
		return 0, counts
	}
	defer f.Close()

	head := 0
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var bl retroBoardLine
		if err := json.Unmarshal([]byte(line), &bl); err != nil {
			continue
		}
		if bl.Seq > head {
			head = bl.Seq
		}
		if bl.Agent != "" {
			counts[bl.Agent]++
		}
	}
	return head, counts
}

func parseRetroTranscript(path, brainDir, convID string, agent *RetroAgent) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	var prevTurnCtx int64
	justCompacted := false

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var e retroTranscriptEntry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			continue
		}

		upperType := strings.ToUpper(e.Type)
		upperStatus := strings.ToUpper(e.Status)
		if strings.Contains(upperStatus, "ERROR") || strings.Contains(upperStatus, "FAIL") || strings.Contains(upperType, "ERROR") {
			agent.Errors++
		}

		if strings.Contains(upperType, "COMPACT") {
			agent.Compactions++
			justCompacted = true
			continue
		}

		if e.Type != "PLANNER_RESPONSE" {
			continue
		}

		agent.Turns++
		if agent.Model == "" && e.Model != "" {
			agent.Model = e.Model
		}
		agent.InputTokens += e.InputTokens
		agent.CacheReadTokens += e.CacheReadTokens
		agent.OutputTokens += e.OutputTokens

		turnCtx := e.InputTokens + e.CacheReadTokens
		if turnCtx > 0 {
			agent.LastContext = turnCtx
			if turnCtx > agent.PeakContext {
				agent.PeakContext = turnCtx
			}
			if !justCompacted && prevTurnCtx >= 50_000 && turnCtx*2 <= prevTurnCtx {
				agent.Compactions++
			}
			prevTurnCtx = turnCtx
		}
		justCompacted = false

		for _, tc := range e.ToolCalls {
			agent.Tools++
			if tc.Name == "edit_file" || tc.Name == "write_file" {
				target := unquoteJSONArg(tc.Args["Path"])
				if target == "" {
					target = unquoteJSONArg(tc.Args["path"])
				}
				if dash.IsRepoEditPath(target, brainDir, convID) {
					agent.RepoEdits++
				}
			}
		}
	}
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

func normaliseRetroRole(name, rawRole string) (role, displayName string) {
	if name == "coordinator" || strings.EqualFold(rawRole, "coordinator") {
		return "chief", "Chief of Staff"
	}
	lower := strings.ToLower(strings.TrimSpace(name))
	if lower == "cto" || strings.HasPrefix(lower, "cto-") || strings.HasPrefix(lower, "cto_") || strings.EqualFold(rawRole, "cto") {
		return "cto", name
	}
	return "worker", name
}

func retroRoleRank(role string) int {
	switch role {
	case "chief":
		return 0
	case "cto":
		return 1
	default:
		return 2
	}
}

func computeRetroFlags(a RetroAgent) []string {
	var flags []string
	if a.Role == "chief" && a.RepoEdits > 0 {
		flags = append(flags, fmt.Sprintf("!edit(%d)", a.RepoEdits))
	}
	if a.Role == "worker" && strings.EqualFold(a.WorkspaceMode, "inherit") {
		flags = append(flags, "inherit")
	}
	if a.PeakContext >= 250_000 {
		flags = append(flags, "ctx>=250k")
	} else if a.PeakContext >= 150_000 {
		flags = append(flags, "ctx>=150k")
	}
	return flags
}

// RenderRetro formats collected swarms as Markdown tables.
func RenderRetro(swarms []RetroSwarm) string {
	if len(swarms) == 0 {
		return "No swarm runs found.\n"
	}

	var b strings.Builder
	for idx, s := range swarms {
		if idx > 0 {
			b.WriteByte('\n')
		}
		title := s.Title
		if title == "" {
			title = s.CoordConvID
		}
		shortID := s.CoordConvID
		if len(shortID) > 8 {
			shortID = shortID[:8]
		}
		fmt.Fprintf(&b, "## %s (%s)\n\n", title, shortID)
		b.WriteString("| Agent | Role | Model | Turns | Tools | Peak Ctx | Cache | Errors | Compactions | Posts | Flags |\n")
		b.WriteString("| --- | --- | --- | ---: | ---: | ---: | ---: | ---: | ---: | ---: | --- |\n")

		for _, a := range s.Agents {
			model := a.Model
			if model == "" {
				model = "-"
			}
			flags := "-"
			if len(a.Flags) > 0 {
				flags = strings.Join(a.Flags, ", ")
			}
			fmt.Fprintf(&b, "| %s | %s | %s | %d | %d | %s | %d%% | %d | %d | %d | %s |\n",
				a.Name,
				a.Role,
				model,
				a.Turns,
				a.Tools,
				formatRetroTokens(a.PeakContext),
				a.CachePct,
				a.Errors,
				a.Compactions,
				a.BoardPosts,
				flags,
			)
		}
	}
	return b.String()
}

func formatRetroTokens(n int64) string {
	switch {
	case n >= 1_000_000:
		return fmt.Sprintf("%.1fM", float64(n)/1_000_000)
	case n >= 1_000:
		return fmt.Sprintf("%dk", n/1_000)
	default:
		return fmt.Sprintf("%d", n)
	}
}
