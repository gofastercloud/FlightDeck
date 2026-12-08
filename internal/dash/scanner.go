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

// AgentState represents the derived live state of a conversation/worker.
type AgentState string

const (
	StateWorking AgentState = "working"
	StateWaiting AgentState = "waiting"
	StateIdle    AgentState = "idle"
	StateError   AgentState = "error"
)

// AgentSummary captures live metrics for one Antigravity conversation (Chief of Staff or worker).
type AgentSummary struct {
	ID              string
	Name            string
	Role            string // "chief" or "worker"
	Model           string
	State           AgentState
	Turns           int
	ToolCalls       int
	InputTokens     int64
	CacheReadTokens int64
	OutputTokens    int64
	LastAction      string
	LastActivity    time.Time
	FirstActivity   time.Time
}

// EventEntry is a single recent tool or swarm lifecycle event for the feed.
type EventEntry struct {
	Time    time.Time
	Agent   string
	Summary string
}

// Snapshot is the aggregated view across all active/recent conversations.
type Snapshot struct {
	GeneratedAt     time.Time
	SwarmTitle      string
	Agents          []AgentSummary
	ActiveWorkers   int
	TotalWorkers    int
	TotalInput      int64
	TotalCacheRead  int64
	TotalOutput     int64
	TotalToolCalls  int
	ActivityBuckets []int // newest bucket last
	RecentEvents    []EventEntry
	Quota           *QuotaSnapshot
}

type transcriptEntry struct {
	StepIndex       int            `json:"step_index"`
	Source          string         `json:"source"`
	Type            string         `json:"type"`
	Status          string         `json:"status"`
	CreatedAt       string         `json:"created_at"`
	Model           string         `json:"model"`
	InputTokens     int64          `json:"input_tokens"`
	CacheReadTokens int64          `json:"cache_read_tokens"`
	OutputTokens    int64          `json:"output_tokens"`
	Content         string         `json:"content"`
	ToolCalls       []transcriptTC `json:"tool_calls"`
}

type transcriptTC struct {
	Name string            `json:"name"`
	Args map[string]string `json:"args"`
}

// ScanOptions controls how brain transcripts are discovered and windowed.
type ScanOptions struct {
	BrainDir    string
	Since       time.Time     // ignore conversations with no activity since this time
	Now         time.Time     // reference clock (defaults to time.Now())
	Buckets     int           // activity sparkline bucket count (default 20)
	BucketWidth time.Duration // duration per bucket (default 30s)
	MaxEvents   int           // max recent events to keep (default 6)
}

// DefaultBrainDir returns ~/.gemini/antigravity-cli/brain when present,
// falling back to ~/.gemini/antigravity/brain.
func DefaultBrainDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return defaultBrainDir(home)
}

func defaultBrainDir(home string) string {
	cliDir := filepath.Join(home, ".gemini", "antigravity-cli", "brain")
	if info, err := os.Stat(cliDir); err == nil && info.IsDir() {
		return cliDir
	}
	return filepath.Join(home, ".gemini", "antigravity", "brain")
}

// ScanBrain reads recent transcript.jsonl files under opts.BrainDir and produces a Snapshot.
func ScanBrain(opts ScanOptions) Snapshot {
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	buckets := opts.Buckets
	if buckets <= 0 {
		buckets = 20
	}
	bucketWidth := opts.BucketWidth
	if bucketWidth <= 0 {
		bucketWidth = 30 * time.Second
	}
	maxEvents := opts.MaxEvents
	if maxEvents <= 0 {
		maxEvents = 6
	}

	snap := Snapshot{
		GeneratedAt:     now,
		ActivityBuckets: make([]int, buckets),
	}

	if opts.BrainDir == "" {
		return snap
	}

	entries, err := os.ReadDir(opts.BrainDir)
	if err != nil {
		return snap
	}

	// Track swarm metadata discovered from coordinator tool calls.
	swarmNames := map[string]string{} // brief/id hints -> roster name
	killedNames := map[string]bool{}
	var allEvents []EventEntry

	type parsedConv struct {
		summary     AgentSummary
		isSwarmCoord bool
		firstUser   string
	}
	var convs []parsedConv

	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		convID := e.Name()
		trPath := filepath.Join(opts.BrainDir, convID, ".system_generated", "logs", "transcript.jsonl")
		info, err := os.Stat(trPath)
		if err != nil || info.IsDir() {
			continue
		}
		if !opts.Since.IsZero() && info.ModTime().Before(opts.Since) {
			continue
		}

		pc, title, added, killed, evs, ok := parseTranscript(trPath, convID, now, opts.Since, snap.ActivityBuckets, bucketWidth)
		if !ok {
			continue
		}
		if title != "" {
			snap.SwarmTitle = title
		}
		for k, v := range added {
			swarmNames[k] = v
		}
		for k := range killed {
			killedNames[k] = true
		}
		allEvents = append(allEvents, evs...)
		convs = append(convs, parsedConv{
			summary:      pc.summary,
			isSwarmCoord: pc.isSwarmCoord,
			firstUser:    pc.firstUser,
		})
	}

	// Assign roles & friendly names.
	// If any conversation invoked swarm or invoke_subagent, mark it as Chief of Staff;
	// otherwise mark the oldest/primary active conversation with Orchestrator/Neon as Chief.
	chiefIdx := -1
	for i, c := range convs {
		if c.isSwarmCoord {
			chiefIdx = i
			break
		}
	}
	if chiefIdx < 0 {
		for i, c := range convs {
			if strings.Contains(strings.ToLower(c.summary.Model), "orchestrator") ||
				strings.Contains(strings.ToLower(c.summary.Model), "neon") {
				chiefIdx = i
				break
			}
		}
	}
	if chiefIdx < 0 && len(convs) > 0 {
		chiefIdx = 0
	}

	workerNum := 0
	for i := range convs {
		a := convs[i].summary
		if i == chiefIdx {
			a.Role = "chief"
			a.Name = "Chief of Staff"
		} else {
			a.Role = "worker"
			workerNum++
			a.Name = inferWorkerName(convs[i].firstUser, swarmNames, workerNum, a.ID)
			if killedNames[a.Name] && a.State != StateWorking {
				a.State = StateIdle
			}
		}
		snap.Agents = append(snap.Agents, a)
		snap.TotalInput += a.InputTokens
		snap.TotalCacheRead += a.CacheReadTokens
		snap.TotalOutput += a.OutputTokens
		snap.TotalToolCalls += a.ToolCalls
		if a.Role == "worker" {
			snap.TotalWorkers++
			if a.State == StateWorking || a.State == StateWaiting {
				snap.ActiveWorkers++
			}
		}
	}

	// Sort: Chief of Staff first, then working workers, then most recently active.
	sort.Slice(snap.Agents, func(i, j int) bool {
		if snap.Agents[i].Role != snap.Agents[j].Role {
			return snap.Agents[i].Role == "chief"
		}
		if snap.Agents[i].State != snap.Agents[j].State {
			return stateRank(snap.Agents[i].State) < stateRank(snap.Agents[j].State)
		}
		return snap.Agents[i].LastActivity.After(snap.Agents[j].LastActivity)
	})

	// Map event agent IDs to friendly names.
	idToName := make(map[string]string, len(snap.Agents))
	for _, a := range snap.Agents {
		idToName[a.ID] = a.Name
	}
	for i := range allEvents {
		if n, ok := idToName[allEvents[i].Agent]; ok {
			allEvents[i].Agent = n
		}
	}
	sort.Slice(allEvents, func(i, j int) bool {
		return allEvents[i].Time.After(allEvents[j].Time)
	})
	if len(allEvents) > maxEvents {
		allEvents = allEvents[:maxEvents]
	}
	snap.RecentEvents = allEvents

	return snap
}

func stateRank(s AgentState) int {
	switch s {
	case StateWorking:
		return 0
	case StateError:
		return 1
	case StateWaiting:
		return 2
	default:
		return 3
	}
}

func inferWorkerName(firstUser string, swarmNames map[string]string, idx int, convID string) string {
	lower := strings.ToLower(firstUser)
	for name, briefHint := range swarmNames {
		if name != "" && (strings.Contains(lower, strings.ToLower(name)) ||
			(briefHint != "" && strings.Contains(lower, strings.ToLower(briefHint)))) {
			return name
		}
	}
	if len(convID) >= 6 {
		return "worker-" + convID[:6]
	}
	return "worker"
}

type parsedResult struct {
	summary      AgentSummary
	isSwarmCoord bool
	firstUser    string
}

func parseTranscript(
	path, convID string,
	now, since time.Time,
	buckets []int,
	bucketWidth time.Duration,
) (parsedResult, string, map[string]string, map[string]bool, []EventEntry, bool) {
	f, err := os.Open(path)
	if err != nil {
		return parsedResult{}, "", nil, nil, nil, false
	}
	defer f.Close()

	res := parsedResult{
		summary: AgentSummary{
			ID:    convID,
			State: StateIdle,
		},
	}
	var swarmTitle string
	added := map[string]string{}
	killed := map[string]bool{}
	var events []EventEntry

	var lastType, lastStatus string
	var lastHadTools bool

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	totalSpan := time.Duration(len(buckets)) * bucketWidth
	windowStart := now.Add(-totalSpan)

	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var e transcriptEntry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			continue
		}

		ts, _ := time.Parse(time.RFC3339, e.CreatedAt)
		if !ts.IsZero() {
			if res.summary.FirstActivity.IsZero() || ts.Before(res.summary.FirstActivity) {
				res.summary.FirstActivity = ts
			}
			if ts.After(res.summary.LastActivity) {
				res.summary.LastActivity = ts
			}
		}

		if e.Type == "USER_INPUT" && res.firstUser == "" {
			res.firstUser = e.Content
		}

		if e.Type == "PLANNER_RESPONSE" {
			res.summary.Turns++
			if e.Model != "" {
				res.summary.Model = e.Model
			}
			res.summary.InputTokens += e.InputTokens
			res.summary.CacheReadTokens += e.CacheReadTokens
			res.summary.OutputTokens += e.OutputTokens

			if !ts.IsZero() && !ts.Before(windowStart) && !ts.After(now) {
				idx := int(ts.Sub(windowStart) / bucketWidth)
				if idx >= 0 && idx < len(buckets) {
					buckets[idx] += 1 + len(e.ToolCalls)
				}
			}

			for _, tc := range e.ToolCalls {
				res.summary.ToolCalls++
				desc := summariseToolCall(tc)
				res.summary.LastAction = desc
				if !ts.IsZero() {
					events = append(events, EventEntry{
						Time:    ts,
						Agent:   convID,
						Summary: desc,
					})
				}

				if tc.Name == "swarm" {
					res.isSwarmCoord = true
					action := unquote(tc.Args["action"])
					switch action {
					case "title":
						if t := unquote(tc.Args["title"]); t != "" {
							swarmTitle = t
						}
					case "add":
						name := unquote(tc.Args["name"])
						brief := unquote(tc.Args["brief"])
						if len(brief) > 40 {
							brief = brief[:40]
						}
						if name != "" {
							added[name] = brief
						}
					case "kill":
						if name := unquote(tc.Args["name"]); name != "" {
							killed[name] = true
						}
					}
				} else if tc.Name == "invoke_subagent" {
					res.isSwarmCoord = true
					role := unquote(tc.Args["Role"])
					prompt := unquote(tc.Args["Prompt"])
					if len(prompt) > 40 {
						prompt = prompt[:40]
					}
					if role != "" {
						added[role] = prompt
					}
				}
			}
			lastHadTools = len(e.ToolCalls) > 0
		}

		lastType = e.Type
		lastStatus = strings.ToUpper(e.Status)
	}

	if res.summary.LastActivity.IsZero() {
		if info, err := os.Stat(path); err == nil {
			res.summary.LastActivity = info.ModTime()
		}
	}
	if !since.IsZero() && res.summary.LastActivity.Before(since) {
		return parsedResult{}, "", nil, nil, nil, false
	}

	// Derive live state from the latest transcript step + recency.
	age := now.Sub(res.summary.LastActivity)
	switch {
	case strings.Contains(lastStatus, "ERROR") || strings.Contains(lastStatus, "FAIL"):
		res.summary.State = StateError
	case lastStatus == "RUNNING" || lastStatus == "PENDING" || lastStatus == "IN_PROGRESS":
		res.summary.State = StateWorking
	case lastType == "USER_INPUT" && age < 2*time.Minute:
		res.summary.State = StateWorking
	case lastType == "PLANNER_RESPONSE" && lastHadTools && age < 90*time.Second:
		// A planner response that emitted tool calls is actively awaiting tool completion.
		res.summary.State = StateWorking
	case lastType == "PLANNER_RESPONSE" && !lastHadTools && age < 15*time.Minute:
		res.summary.State = StateWaiting
	default:
		res.summary.State = StateIdle
	}

	return res, swarmTitle, added, killed, events, true
}

func summariseToolCall(tc transcriptTC) string {
	switch tc.Name {
	case "run_command":
		if s := unquote(tc.Args["toolSummary"]); s != "" {
			return "cmd: " + s
		}
		if c := unquote(tc.Args["CommandLine"]); c != "" {
			return "cmd: " + truncate(c, 28)
		}
	case "edit_file", "write_file", "read_file":
		if p := unquote(tc.Args["Path"]); p != "" {
			return tc.Name + ": " + filepath.Base(p)
		}
	case "swarm":
		act := unquote(tc.Args["action"])
		name := unquote(tc.Args["name"])
		if name != "" {
			return "swarm " + act + " " + name
		}
		return "swarm " + act
	case "invoke_subagent":
		if r := unquote(tc.Args["Role"]); r != "" {
			return "subagent: " + r
		}
	}
	return tc.Name
}

func unquote(s string) string {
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

func truncate(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	if max <= 1 {
		return string(r[:max])
	}
	return string(r[:max-1]) + "…"
}
