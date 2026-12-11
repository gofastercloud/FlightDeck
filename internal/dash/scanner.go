package dash

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// AgentState represents the derived live state of a conversation/worker.
type AgentState string

const (
	StateWorking AgentState = "working"
	StateBgCmd   AgentState = "bg-cmd"
	StateWaiting AgentState = "waiting"
	StateIdle    AgentState = "idle"
	StateKilled  AgentState = "killed"
	StateError   AgentState = "error"
	StateSuspect AgentState = "suspect"
	StateStalled AgentState = "stalled"
	StateBackoff AgentState = "backoff"
	StateBlocked AgentState = "blocked"
)

// AgentSummary captures live metrics for one Antigravity conversation (Chief of Staff or worker).
type AgentSummary struct {
	ID                string
	Name              string
	Role              string // "chief" or "worker"
	Acorn             string `json:"acorn,omitempty"`
	Model             string
	WorkspaceMode     string
	Task              string
	UnreadBoard       int
	State             AgentState
	Turns             int
	ToolCalls         int
	RepoEdits         int
	InputTokens       int64
	LastInputTokens   int64
	LastContextTokens int64
	MaxContextTokens  int64
	CacheReadTokens   int64
	OutputTokens      int64
	TurnCacheSamples  []TurnCacheSample     `json:"-"`
	CacheRegression   *CacheRegressionAlert `json:"cache_regression,omitempty"`
	LastAction        string
	LastBoardPost     string
	BgCmdDesc         string
	BgCmdSince        time.Time
	LastActivity      time.Time
	FirstActivity     time.Time
	TranscriptPath    string
	ByteOffset        int64
	LastGrowthAt      time.Time
	WatchdogState     WatchdogState
	ActivityBuckets   []int
}

// EventEntry is a single recent tool or swarm lifecycle event for the feed.
type EventEntry struct {
	Time    time.Time
	Agent   string
	Summary string
}

// CriticStats summarises repo-local .bsq/verdicts/*.json telemetry.
type CriticStats struct {
	Total        int    `json:"total"`
	Passed       int    `json:"passed"`
	Failed       int    `json:"failed"`
	LatestTaskID string `json:"latest_task_id,omitempty"`
	LatestResult string `json:"latest_result,omitempty"`
}

// MergeQueueItem summarises a single PR entry in .bsq/mq/queue.json.
type MergeQueueItem struct {
	PRNumber    int    `json:"pr_number"`
	TaskID      string `json:"task_id,omitempty"`
	Branch      string `json:"branch,omitempty"`
	State       string `json:"state"`
	BatchID     string `json:"batch_id,omitempty"`
	EjectReason string `json:"eject_reason,omitempty"`
}

// MergeQueueSummary summarises repo-local .bsq/mq/queue.json telemetry.
type MergeQueueSummary struct {
	BaseBranch    string           `json:"base_branch,omitempty"`
	Paused        bool             `json:"paused"`
	ActiveBatchID string           `json:"active_batch_id,omitempty"`
	Total         int              `json:"total"`
	Queued        int              `json:"queued"`
	Verifying     int              `json:"verifying"`
	Merged        int              `json:"merged"`
	Ejected       int              `json:"ejected"`
	Items         []MergeQueueItem `json:"items,omitempty"`
}

// Snapshot is the aggregated view across all active/recent conversations.
type Snapshot struct {
	GeneratedAt          time.Time
	SwarmTitle           string
	SwarmGoal            string
	BoardHead            int
	BoardPosts           []BoardPost
	ActiveEscalation     *EscalationAlert
	LatestStatus         string
	Agents               []AgentSummary
	ActiveWorkers        int
	WaitingWorkers       int
	StalledWorkers       int
	TotalWorkers         int
	ExternalSessions     int
	ExternalActive       int
	TotalInput           int64
	TotalCacheRead       int64
	TotalOutput          int64
	TotalToolCalls       int
	ActivityBuckets      []int // newest bucket last
	RecentEvents         []EventEntry
	Quota                *QuotaSnapshot
	CriticStats          *CriticStats
	MergeQueue           *MergeQueueSummary
	Watchdog             *WatchdogSummary
	CacheRegressionAlert *CacheRegressionAlert
	WorktreeCount        int
	LocalBranchCount     int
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
	BrainDir       string
	Session        string
	Workdir        string
	Role           string        // optional role filter (e.g. "pm", "orchestrator")
	Acorn          string        // optional explicit Acorn cartridge name
	StrictSession  bool          // when true and Session != "", never fall back to Workdir matching
	Since          time.Time     // ignore conversations with no activity since this time
	Now            time.Time     // reference clock (defaults to time.Now())
	Buckets        int           // activity sparkline bucket count (default 20)
	BucketWidth    time.Duration // duration per bucket (default 30s)
	MaxEvents      int           // max recent events to keep (default 6)
	MaxBoardPosts  int           // max swarm board posts to keep (default 3)
	TailCache      *TailCache    // optional incremental transcript cache
	StallAfter     time.Duration // optional watchdog stall threshold override
	WorkingUserTTL time.Duration // optional TTL for working state after USER_INPUT (default 2m)
	WorkingToolTTL time.Duration // optional TTL for working state after tool call (default 90s)
	WaitingTTL     time.Duration // optional TTL for waiting state after PLANNER_RESPONSE (default 15m)
	Getenv         func(string) string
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

type parsedConv struct {
	summary        AgentSummary
	isSwarmCoord   bool
	firstUser      string
	sessionLabel   string
	sessionRole    string
	touchesWorkdir bool
	swarmTitle     string
	added          map[string]string
	killed         map[string]bool
	events         []EventEntry
	buckets        []int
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
	maxBoardPosts := opts.MaxBoardPosts
	if maxBoardPosts <= 0 {
		maxBoardPosts = 3
	}

	snap := Snapshot{
		GeneratedAt:     now,
		ActivityBuckets: make([]int, buckets),
		CriticStats:     loadCriticStats(opts.Workdir),
		MergeQueue:      loadMergeQueueSummary(opts.Workdir),
	}

	if opts.BrainDir == "" {
		return snap
	}

	entries, err := os.ReadDir(opts.BrainDir)
	if err != nil {
		return snap
	}

	var swarms []SwarmMeta
	subagentsByOwner := map[string][]SubagentMeta{}
	subagentByConvID := map[string]SubagentMeta{}
	parsedByID := map[string]parsedConv{}
	var parsedOrder []string

	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		convID := e.Name()

		if sm, ok := loadSwarmMeta(opts.BrainDir, convID, maxBoardPosts); ok {
			swarms = append(swarms, sm)
		}
		if subs := loadSubagents(opts.BrainDir, convID); len(subs) > 0 {
			subagentsByOwner[convID] = subs
			for _, sub := range subs {
				subagentByConvID[sub.ConversationID] = sub
			}
		}

		trPath := filepath.Join(opts.BrainDir, convID, ".system_generated", "logs", "transcript.jsonl")
		info, err := os.Stat(trPath)
		if err != nil || info.IsDir() {
			continue
		}
		if !opts.Since.IsZero() && info.ModTime().Before(opts.Since) {
			continue
		}

		convBuckets := make([]int, buckets)
		thresholds := resolveStateThresholds(opts.WorkingUserTTL, opts.WorkingToolTTL, opts.WaitingTTL)
		pc, title, added, killed, evs, ok := parseTranscriptWithCache(trPath, opts.BrainDir, convID, opts.Workdir, now, opts.Since, convBuckets, bucketWidth, opts.TailCache, thresholds)
		if !ok {
			continue
		}
		pc.summary.ActivityBuckets = convBuckets
		parsedByID[convID] = parsedConv{
			summary:        pc.summary,
			isSwarmCoord:   pc.isSwarmCoord,
			firstUser:      pc.firstUser,
			sessionLabel:   pc.sessionLabel,
			sessionRole:    pc.sessionRole,
			touchesWorkdir: pc.touchesWorkdir,
			swarmTitle:     title,
			added:          added,
			killed:         killed,
			events:         evs,
			buckets:        convBuckets,
		}
		parsedOrder = append(parsedOrder, convID)
	}

	var allEvents []EventEntry

	sessionCache := make(map[string]sessionInfo)
	if primary, ok := pickPrimarySwarm(swarms, parsedByID, sessionCache, opts); ok {
		allEvents = populateSwarmSnapshot(&snap, primary, parsedByID, parsedOrder, subagentsByOwner)
	} else {
		foreignConvIDs := collectForeignSwarmConvs(swarms, parsedByID, subagentsByOwner, sessionCache, opts)
		allEvents = populateFallbackSnapshot(&snap, parsedByID, parsedOrder, subagentByConvID, foreignConvIDs, opts)
	}

	// Sort: Chief of Staff first, then CTO, then workers by state and recency.
	applySessionAcorn(snap.Agents, resolveDashAcorn(opts.Acorn, opts.Workdir, opts.Getenv))
	sort.Slice(snap.Agents, func(i, j int) bool {
		if snap.Agents[i].Role != snap.Agents[j].Role {
			return roleRank(snap.Agents[i].Role) < roleRank(snap.Agents[j].Role)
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

type sessionInfo struct {
	label string
	role  string
}

func resolveSwarmSessionInfo(
	sw SwarmMeta,
	brainDir string,
	parsedByID map[string]parsedConv,
	cache map[string]sessionInfo,
) (coordSession, coordRole string) {
	if pc, ok := parsedByID[sw.CoordConvID]; ok {
		return pc.sessionLabel, pc.sessionRole
	}
	if sw.CoordConvID == "" || brainDir == "" {
		return "", ""
	}
	if cached, ok := cache[sw.CoordConvID]; ok {
		return cached.label, cached.role
	}
	trPath := filepath.Join(brainDir, sw.CoordConvID, ".system_generated", "logs", "transcript.jsonl")
	lbl, role := readTranscriptSessionInfo(trPath)
	cache[sw.CoordConvID] = sessionInfo{label: lbl, role: role}
	return lbl, role
}

func swarmMatchesScope(
	sw SwarmMeta,
	brainDir string,
	parsedByID map[string]parsedConv,
	cache map[string]sessionInfo,
	session, role string,
) (foreign bool, sessionMatch bool) {
	coordSession, coordRole := resolveSwarmSessionInfo(sw, brainDir, parsedByID, cache)
	if session != "" && coordSession != "" && coordSession != session {
		return true, false
	}
	if role != "" && coordRole != "" && !strings.EqualFold(coordRole, role) {
		return true, false
	}
	if session != "" || role != "" {
		for _, m := range sw.MembersByName {
			if mpc, ok := parsedByID[m.ConversationID]; ok {
				if session != "" && mpc.sessionLabel != "" && mpc.sessionLabel != session {
					return true, false
				}
				if role != "" && mpc.sessionRole != "" && !strings.EqualFold(mpc.sessionRole, role) {
					return true, false
				}
			}
		}
	}
	return false, session != "" && coordSession == session
}

func collectForeignSwarmConvs(
	swarms []SwarmMeta,
	parsedByID map[string]parsedConv,
	subagentsByOwner map[string][]SubagentMeta,
	cache map[string]sessionInfo,
	opts ScanOptions,
) map[string]bool {
	foreign := make(map[string]bool)
	if opts.Session == "" && opts.Role == "" {
		return foreign
	}
	for _, sw := range swarms {
		isForeign, _ := swarmMatchesScope(sw, opts.BrainDir, parsedByID, cache, opts.Session, opts.Role)
		if !isForeign {
			continue
		}
		if sw.CoordConvID != "" {
			foreign[sw.CoordConvID] = true
		}
		for _, m := range sw.MembersByName {
			if m.ConversationID != "" {
				foreign[m.ConversationID] = true
			}
		}
		for _, sub := range subagentsByOwner[sw.CoordConvID] {
			if sub.ConversationID != "" {
				foreign[sub.ConversationID] = true
			}
		}
	}
	return foreign
}

func pickPrimarySwarm(
	swarms []SwarmMeta,
	parsedByID map[string]parsedConv,
	cache map[string]sessionInfo,
	opts ScanOptions,
) (SwarmMeta, bool) {
	var best SwarmMeta
	var bestSessionMatch bool
	var bestActivity time.Time
	var bestActiveWorkers int
	found := false

	session := opts.Session
	workdir := opts.Workdir
	since := opts.Since
	strictSession := opts.StrictSession || strings.EqualFold(opts.Role, "pm")

	scoped := session != "" || workdir != "" || opts.Role != ""
	var cleanWorkdir string
	if workdir != "" {
		cleanWorkdir = filepath.Clean(workdir)
	}

	for _, sw := range swarms {
		sessionMatch := false
		if scoped {
			foreign, sm := swarmMatchesScope(sw, opts.BrainDir, parsedByID, cache, session, opts.Role)
			if foreign {
				continue
			}
			sessionMatch = sm
			if strictSession && session != "" && !sessionMatch {
				continue
			}
			workdirMatch := false
			if !sessionMatch && cleanWorkdir != "" {
				if coordPC, hasCoord := parsedByID[sw.CoordConvID]; hasCoord && coordPC.touchesWorkdir {
					workdirMatch = true
				}
				if !workdirMatch {
					for _, m := range sw.MembersByName {
						if pathTouchesWorkdir(m.Workspace, cleanWorkdir) {
							workdirMatch = true
							break
						}
						if mpc, ok := parsedByID[m.ConversationID]; ok && mpc.touchesWorkdir {
							workdirMatch = true
							break
						}
					}
				}
			}
			if !sessionMatch && !workdirMatch {
				continue
			}
		}

		overlaps := false
		var maxAct time.Time
		for _, m := range sw.MembersByName {
			if pc, ok := parsedByID[m.ConversationID]; ok {
				overlaps = true
				if pc.summary.LastActivity.After(maxAct) {
					maxAct = pc.summary.LastActivity
				}
			}
		}
		recentMeta := since.IsZero() || !sw.MembersModTime.Before(since)
		if !overlaps && !recentMeta {
			continue
		}
		if maxAct.IsZero() {
			maxAct = sw.MembersModTime
		}

		activeWorkers := 0
		for name, m := range sw.MembersByName {
			if name == "coordinator" || strings.EqualFold(m.Role, "coordinator") {
				continue
			}
			if !isSwarmMemberKilled(m) {
				activeWorkers++
			}
		}

		better := !found ||
			(sessionMatch && !bestSessionMatch) ||
			(sessionMatch == bestSessionMatch && maxAct.After(bestActivity)) ||
			(sessionMatch == bestSessionMatch && maxAct.Equal(bestActivity) && activeWorkers > bestActiveWorkers) ||
			(sessionMatch == bestSessionMatch && maxAct.Equal(bestActivity) && activeWorkers == bestActiveWorkers && sw.MembersModTime.After(best.MembersModTime)) ||
			(sessionMatch == bestSessionMatch && maxAct.Equal(bestActivity) && activeWorkers == bestActiveWorkers && sw.MembersModTime.Equal(best.MembersModTime) && sw.CoordConvID < best.CoordConvID)

		if better {
			best = sw
			bestSessionMatch = sessionMatch
			bestActivity = maxAct
			bestActiveWorkers = activeWorkers
			found = true
		}
	}

	return best, found
}

func populateSwarmSnapshot(
	snap *Snapshot,
	primary SwarmMeta,
	parsedByID map[string]parsedConv,
	parsedOrder []string,
	subagentsByOwner map[string][]SubagentMeta,
) []EventEntry {
	snap.SwarmTitle = primary.Title
	if snap.SwarmTitle == "" {
		if pc, ok := parsedByID[primary.CoordConvID]; ok && pc.swarmTitle != "" {
			snap.SwarmTitle = pc.swarmTitle
		}
	}
	snap.SwarmGoal = primary.Goal
	snap.BoardHead = primary.BoardHead
	snap.BoardPosts = primary.BoardPosts
	snap.ActiveEscalation = primary.ActiveEscalation
	snap.LatestStatus = primary.LatestStatus

	memberNames := make([]string, 0, len(primary.MembersByName))
	for name := range primary.MembersByName {
		memberNames = append(memberNames, name)
	}
	sort.Strings(memberNames)

	var allEvents []EventEntry
	allEvents = append(allEvents, primary.BoardEvents...)
	seenConvIDs := make(map[string]bool, len(memberNames))

	for _, name := range memberNames {
		m := primary.MembersByName[name]
		isCoord := name == "coordinator" || strings.EqualFold(m.Role, "coordinator")
		pc, hasTranscript := parsedByID[m.ConversationID]
		if !hasTranscript && isSwarmMemberKilled(m) {
			continue
		}

		var a AgentSummary
		if hasTranscript {
			a = pc.summary
			addBuckets(snap.ActivityBuckets, pc.buckets)
			allEvents = append(allEvents, pc.events...)
		} else {
			a = AgentSummary{
				ID: m.ConversationID,
			}
		}

		a.WorkspaceMode = m.WorkspaceMode
		a.Task = primary.Tasks[name]
		if a.Model == "" {
			if m.AppliedModel != "" {
				a.Model = m.AppliedModel
			} else {
				a.Model = m.Model
			}
		}

		if isCoord {
			a.Role = "chief"
			a.Name = "Chief of Staff"
			if isSwarmMemberKilled(m) {
				a.State = StateKilled
			} else if !hasTranscript {
				if strings.EqualFold(m.Phase, "STOPPED") {
					a.State = StateIdle
				} else {
					a.State = StateWaiting
				}
			}
		} else {
			if isCTOName(name) {
				a.Role = "cto"
			} else {
				a.Role = "worker"
			}
			a.Name = name
			a.State = deriveSwarmWorkerState(m, a.State, hasTranscript)
			a.LastBoardPost = primary.LastPostByAgent[name]
			if !isSwarmMemberKilled(m) && primary.BoardHead > m.LastReadSeq {
				a.UnreadBoard = primary.BoardHead - m.LastReadSeq
			}
		}

		if m.ConversationID != "" {
			seenConvIDs[m.ConversationID] = true
		}
		recordAgent(snap, a)
	}

	for _, sub := range subagentsByOwner[primary.CoordConvID] {
		if sub.ConversationID == "" || seenConvIDs[sub.ConversationID] {
			continue
		}
		pc, ok := parsedByID[sub.ConversationID]
		if !ok {
			continue
		}
		seenConvIDs[sub.ConversationID] = true
		addBuckets(snap.ActivityBuckets, pc.buckets)
		allEvents = append(allEvents, pc.events...)

		a := pc.summary
		a.Role = "worker"
		if n := subagentWorkerName(sub.Role); n != "" {
			a.Name = n
		} else {
			a.Name = inferWorkerName(pc.firstUser, nil, snap.TotalWorkers+1, a.ID)
		}
		if strings.EqualFold(sub.State, "SUBAGENT_STATE_KILLED") && a.State != StateWorking {
			a.State = StateKilled
		}
		recordAgent(snap, a)
	}

	for _, convID := range parsedOrder {
		if seenConvIDs[convID] {
			continue
		}
		pc := parsedByID[convID]
		snap.ExternalSessions++
		if pc.summary.State == StateWorking || pc.summary.State == StateWaiting || pc.summary.State == StateBgCmd {
			snap.ExternalActive++
		}
	}

	return allEvents
}

func populateFallbackSnapshot(
	snap *Snapshot,
	parsedByID map[string]parsedConv,
	parsedOrder []string,
	subagentByConvID map[string]SubagentMeta,
	foreignConvIDs map[string]bool,
	opts ScanOptions,
) []EventEntry {
	swarmNames := map[string]string{}
	killedNames := map[string]bool{}
	var allEvents []EventEntry

	session := opts.Session
	workdir := opts.Workdir
	role := opts.Role
	strictSession := opts.StrictSession || strings.EqualFold(role, "pm")

	scoped := session != "" || workdir != "" || role != ""
	filteredOrder := make([]string, 0, len(parsedOrder))
	for _, convID := range parsedOrder {
		pc := parsedByID[convID]
		if scoped {
			matched := false
			switch {
			case foreignConvIDs[convID]:
				matched = false
			case role != "" && pc.sessionRole != "" && !strings.EqualFold(pc.sessionRole, role):
				matched = false
			case pc.sessionLabel != "":
				matched = session != "" && pc.sessionLabel == session
			case workdir != "" && !(strictSession && session != ""):
				matched = pc.touchesWorkdir
			}
			if !matched {
				snap.ExternalSessions++
				if pc.summary.State == StateWorking || pc.summary.State == StateWaiting || pc.summary.State == StateBgCmd {
					snap.ExternalActive++
				}
				continue
			}
		}
		filteredOrder = append(filteredOrder, convID)
	}

	for _, convID := range filteredOrder {
		pc := parsedByID[convID]
		if pc.swarmTitle != "" {
			snap.SwarmTitle = pc.swarmTitle
		}
		for k, v := range pc.added {
			swarmNames[k] = v
		}
		for k := range pc.killed {
			killedNames[k] = true
		}
		addBuckets(snap.ActivityBuckets, pc.buckets)
		allEvents = append(allEvents, pc.events...)
	}

	chiefIdx := -1
	for i, convID := range filteredOrder {
		if parsedByID[convID].isSwarmCoord {
			chiefIdx = i
			break
		}
	}
	if chiefIdx < 0 {
		for i, convID := range filteredOrder {
			m := strings.ToLower(parsedByID[convID].summary.Model)
			if strings.Contains(m, "orchestrator") || strings.Contains(m, "neon") {
				chiefIdx = i
				break
			}
		}
	}
	if chiefIdx < 0 && len(filteredOrder) > 0 {
		chiefIdx = 0
	}

	workerNum := 0
	for i, convID := range filteredOrder {
		pc := parsedByID[convID]
		a := pc.summary
		if i == chiefIdx {
			a.Role = "chief"
			a.Name = "Chief of Staff"
		} else {
			workerNum++
			a.Name = inferWorkerName(pc.firstUser, swarmNames, workerNum, a.ID)
			if isCTOName(a.Name) {
				a.Role = "cto"
			} else {
				a.Role = "worker"
			}
			if sub, ok := subagentByConvID[a.ID]; ok {
				if strings.HasPrefix(a.Name, "worker") {
					if n := subagentWorkerName(sub.Role); n != "" {
						a.Name = n
					}
				}
				if strings.EqualFold(sub.State, "SUBAGENT_STATE_KILLED") && a.State != StateWorking {
					a.State = StateKilled
				}
			}
			if killedNames[a.Name] && a.State != StateWorking {
				a.State = StateIdle
			}
		}
		recordAgent(snap, a)
	}

	return allEvents
}

func recordAgent(snap *Snapshot, a AgentSummary) {
	if a.State != StateKilled {
		if alert := DetectCacheRegression(a.TurnCacheSamples, a.Name, ResolveCacheHitMinPct(os.Getenv)); alert != nil {
			a.CacheRegression = alert
			if snap.CacheRegressionAlert == nil || alert.DropPct > snap.CacheRegressionAlert.DropPct {
				snap.CacheRegressionAlert = alert
			}
		}
	}
	snap.Agents = append(snap.Agents, a)
	snap.TotalInput += a.InputTokens
	snap.TotalCacheRead += a.CacheReadTokens
	snap.TotalOutput += a.OutputTokens
	snap.TotalToolCalls += a.ToolCalls
	if a.Role == "worker" || a.Role == "cto" {
		snap.TotalWorkers++
		switch a.State {
		case StateWorking, StateBgCmd:
			snap.ActiveWorkers++
		case StateWaiting:
			snap.WaitingWorkers++
		case StateStalled:
			snap.StalledWorkers++
		}
	}
}

// isCTOName reports whether name matches ^cto(-\d+)?$ (case-insensitive).
func isCTOName(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	if lower == "cto" {
		return true
	}
	if !strings.HasPrefix(lower, "cto-") {
		return false
	}
	suffix := strings.TrimPrefix(lower, "cto-")
	if suffix == "" {
		return false
	}
	for i := 0; i < len(suffix); i++ {
		if suffix[i] < '0' || suffix[i] > '9' {
			return false
		}
	}
	return true
}

func roleRank(role string) int {
	switch role {
	case "chief":
		return 0
	case "cto":
		return 1
	default:
		return 2
	}
}

func addBuckets(dst, src []int) {
	for i := 0; i < len(dst) && i < len(src); i++ {
		dst[i] += src[i]
	}
}

func stateRank(s AgentState) int {
	switch s {
	case StateWorking:
		return 0
	case StateBgCmd:
		return 1
	case StateStalled:
		return 2
	case StateError:
		return 3
	case StateWaiting:
		return 4
	case StateIdle:
		return 5
	case StateKilled:
		return 6
	default:
		return 7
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
	summary        AgentSummary
	isSwarmCoord   bool
	firstUser      string
	sessionLabel   string
	sessionRole    string
	touchesWorkdir bool
}

// IsRepoEditPath reports whether targetPath refers to a repository/workspace file
// rather than an artefact, temp/scratch file, or brain/claude metadata file.
func IsRepoEditPath(targetPath, brainDir, convID string) bool {
	return IsRepoEditPathInWorkdir(targetPath, brainDir, convID, "")
}

// IsRepoEditPathInWorkdir reports whether targetPath is a repository edit for
// workdir (when known) and outside brain, claude, and temp/scratch directories.
func IsRepoEditPathInWorkdir(targetPath, brainDir, convID, workdir string) bool {
	if strings.TrimSpace(targetPath) == "" {
		return false
	}
	clean := filepath.Clean(targetPath)
	if brainDir != "" && convID != "" {
		convBrainDir := filepath.Clean(filepath.Join(brainDir, convID))
		if clean == convBrainDir || strings.HasPrefix(clean, convBrainDir+string(filepath.Separator)) {
			return false
		}
	}
	if convID != "" {
		slashed := filepath.ToSlash(clean)
		needle := "/brain/" + convID
		if strings.HasSuffix(slashed, needle) || strings.Contains(slashed, needle+"/") {
			return false
		}
	}
	if isMetadataEditPath(clean) {
		return false
	}
	if strings.TrimSpace(workdir) != "" {
		return isPathWithinDir(clean, workdir)
	}
	return !isScratchTempPath(clean)
}

func isMetadataEditPath(clean string) bool {
	slashed := filepath.ToSlash(clean)
	if strings.Contains(slashed, "/.gemini/antigravity-cli/brain/") || strings.HasSuffix(slashed, "/.gemini/antigravity-cli/brain") {
		return true
	}
	if strings.HasSuffix(slashed, "/.claude") || strings.Contains(slashed, "/.claude/") {
		return true
	}
	return false
}

func isScratchTempPath(clean string) bool {
	slashed := filepath.ToSlash(clean)
	for _, prefix := range []string{"/tmp", "/private/tmp", "/var/folders", "/private/var/folders"} {
		if slashed == prefix || strings.HasPrefix(slashed, prefix+"/") {
			return true
		}
	}
	return false
}

func resolvePathForMatch(p string) string {
	clean := filepath.Clean(p)
	if resolved, err := filepath.EvalSymlinks(clean); err == nil {
		return resolved
	}
	dir := filepath.Dir(clean)
	base := filepath.Base(clean)
	if dir != clean {
		if resolvedDir, err := filepath.EvalSymlinks(dir); err == nil {
			return filepath.Join(resolvedDir, base)
		}
	}
	return clean
}

func isPathWithinDir(targetPath, dir string) bool {
	if strings.TrimSpace(dir) == "" || strings.TrimSpace(targetPath) == "" {
		return false
	}
	cleanTarget := resolvePathForMatch(targetPath)
	cleanDir := resolvePathForMatch(dir)
	if cleanTarget == cleanDir {
		return true
	}
	if cleanDir == string(filepath.Separator) {
		return strings.HasPrefix(cleanTarget, cleanDir)
	}
	return strings.HasPrefix(cleanTarget, cleanDir+string(filepath.Separator))
}

type bgTask struct {
	id    string
	desc  string
	since time.Time
}

func parseTranscript(
	path, brainDir, convID, workdir string,
	now, since time.Time,
	buckets []int,
	bucketWidth time.Duration,
) (parsedResult, string, map[string]string, map[string]bool, []EventEntry, bool) {
	return parseTranscriptWithCache(path, brainDir, convID, workdir, now, since, buckets, bucketWidth, nil, defaultStateThresholds())
}

func parseTranscriptWithCache(
	path, brainDir, convID, workdir string,
	now, since time.Time,
	buckets []int,
	bucketWidth time.Duration,
	cache *TailCache,
	thresholds stateThresholds,
) (parsedResult, string, map[string]string, map[string]bool, []EventEntry, bool) {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return parsedResult{}, "", nil, nil, nil, false
	}
	inode := fileInode(info)
	size := info.Size()
	mtime := info.ModTime()

	var cleanWorkdir string
	if workdir != "" {
		cleanWorkdir = filepath.Clean(workdir)
	}

	var entry *brainTailEntry
	var startOffset int64
	var hadPrevious bool

	if cache != nil {
		entry, startOffset, hadPrevious = cache.lookupBrain(path, inode, size)
		if entry != nil && startOffset == size {
			// Zero-read cache hit: recompute time-windowed buckets and state against current now.
			cache.touchCursorMtime(path, mtime)
			return finaliseBrainEntry(entry, path, mtime, now, since, buckets, bucketWidth, thresholds)
		}
	}

	if entry == nil {
		entry = newBrainTailEntry(convID)
		startOffset = 0
	}

	f, err := os.Open(path)
	if err != nil {
		return parsedResult{}, "", nil, nil, nil, false
	}
	defer f.Close()

	if startOffset > 0 {
		if _, err := f.Seek(startOffset, io.SeekStart); err != nil {
			// Fall back to full re-parse if seek fails.
			if _, err2 := f.Seek(0, io.SeekStart); err2 != nil {
				return parsedResult{}, "", nil, nil, nil, false
			}
			entry = newBrainTailEntry(convID)
			startOffset = 0
		}
	}

	newOffset := readCompleteLines(f, startOffset, func(line string) {
		var e transcriptEntry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			return
		}

		ts, _ := time.Parse(time.RFC3339, e.CreatedAt)
		if !ts.IsZero() {
			if entry.res.summary.FirstActivity.IsZero() || ts.Before(entry.res.summary.FirstActivity) {
				entry.res.summary.FirstActivity = ts
			}
			if ts.After(entry.res.summary.LastActivity) {
				entry.res.summary.LastActivity = ts
			}
		}

		if e.Type == "USER_INPUT" && entry.res.firstUser == "" {
			entry.res.firstUser = e.Content
		}

		if e.Type == "SYSTEM_MESSAGE" {
			if lbl, role := parseSessionLabelAndRole(e.Content); lbl != "" {
				entry.res.sessionLabel = lbl
				entry.res.sessionRole = role
			}
			for id := range entry.openBgTasks {
				if strings.Contains(e.Content, id) {
					delete(entry.openBgTasks, id)
				}
			}
		}

		if e.Type == "GENERIC" {
			if taskID, desc, ok := parseBgTaskGeneric(e.Content); ok {
				if _, exists := entry.openBgTasks[taskID]; !exists {
					entry.bgTaskOrder = append(entry.bgTaskOrder, taskID)
				}
				entry.openBgTasks[taskID] = bgTask{
					id:    taskID,
					desc:  desc,
					since: ts,
				}
			}
		}

		if e.Type == "PLANNER_RESPONSE" {
			entry.res.summary.Turns++
			if e.Model != "" {
				entry.res.summary.Model = e.Model
			}
			entry.res.summary.InputTokens += e.InputTokens
			if e.InputTokens > 0 {
				entry.res.summary.LastInputTokens = e.InputTokens
			}
			turnCtx := e.InputTokens + e.CacheReadTokens
			if turnCtx > 0 {
				entry.res.summary.LastContextTokens = turnCtx
				if turnCtx > entry.res.summary.MaxContextTokens {
					entry.res.summary.MaxContextTokens = turnCtx
				}
			}
			entry.res.summary.CacheReadTokens += e.CacheReadTokens
			entry.res.summary.OutputTokens += e.OutputTokens
			entry.res.summary.TurnCacheSamples = AppendTurnCacheSample(entry.res.summary.TurnCacheSamples, TurnCacheSample{
				InputTokens:     e.InputTokens,
				CacheReadTokens: e.CacheReadTokens,
			})

			if !ts.IsZero() {
				entry.bucketHits = append(entry.bucketHits, bucketHit{
					ts:     ts,
					weight: 1 + len(e.ToolCalls),
				})
			}

			for _, tc := range e.ToolCalls {
				entry.res.summary.ToolCalls++
				if cleanWorkdir != "" && !entry.res.touchesWorkdir {
					for _, key := range []string{"Path", "path", "Cwd", "cwd"} {
						if pathTouchesWorkdir(tc.Args[key], cleanWorkdir) {
							entry.res.touchesWorkdir = true
							break
						}
					}
				}
				if tc.Name == "edit_file" || tc.Name == "write_file" {
					target := unquote(tc.Args["Path"])
					if target == "" {
						target = unquote(tc.Args["path"])
					}
					if IsRepoEditPathInWorkdir(target, brainDir, convID, workdir) {
						entry.res.summary.RepoEdits++
					}
				}
				desc := summariseToolCall(tc)
				if tc.Name != "swarm_wait" {
					entry.res.summary.LastAction = desc
				}
				if !ts.IsZero() {
					entry.events = append(entry.events, EventEntry{
						Time:    ts,
						Agent:   convID,
						Summary: desc,
					})
				}

				if tc.Name == "swarm" {
					entry.res.isSwarmCoord = true
					action := unquote(tc.Args["action"])
					switch action {
					case "title":
						if t := unquote(tc.Args["title"]); t != "" {
							entry.swarmTitle = t
						}
					case "add":
						name := unquote(tc.Args["name"])
						brief := unquote(tc.Args["brief"])
						if len(brief) > 40 {
							brief = brief[:40]
						}
						if name != "" {
							entry.added[name] = brief
						}
					case "kill":
						if name := unquote(tc.Args["name"]); name != "" {
							entry.killed[name] = true
						}
					}
				} else if tc.Name == "manage_task" {
					action := unquote(tc.Args["Action"])
					if action == "" {
						action = unquote(tc.Args["action"])
					}
					taskID := unquote(tc.Args["TaskId"])
					if taskID == "" {
						taskID = unquote(tc.Args["task_id"])
					}
					if strings.EqualFold(action, "kill") && taskID != "" {
						delete(entry.openBgTasks, taskID)
					}
				} else if tc.Name == "invoke_subagent" {
					entry.res.isSwarmCoord = true
					role := unquote(tc.Args["Role"])
					prompt := unquote(tc.Args["Prompt"])
					if len(prompt) > 40 {
						prompt = prompt[:40]
					}
					if role != "" {
						entry.added[role] = prompt
					}
				}
			}
			entry.lastHadTools = len(e.ToolCalls) > 0
		}

		entry.lastType = e.Type
		entry.lastStatus = strings.ToUpper(e.Status)
	})

	lastGrowthAt := entry.cursor.LastGrowthAt
	if newOffset > startOffset {
		if hadPrevious {
			lastGrowthAt = now
		} else if !mtime.IsZero() {
			lastGrowthAt = mtime
		} else {
			lastGrowthAt = now
		}
	} else if lastGrowthAt.IsZero() {
		if !mtime.IsZero() {
			lastGrowthAt = mtime
		} else {
			lastGrowthAt = now
		}
	}

	entry.cursor = TailCursor{
		Path:         path,
		Inode:        inode,
		ByteOffset:   newOffset,
		LastGrowthAt: lastGrowthAt,
		Mtime:        mtime,
	}

	if cache != nil {
		cache.storeBrain(path, entry)
	}

	return finaliseBrainEntry(entry, path, mtime, now, since, buckets, bucketWidth, thresholds)
}

func finaliseBrainEntry(
	entry *brainTailEntry,
	path string,
	mtime time.Time,
	now, since time.Time,
	buckets []int,
	bucketWidth time.Duration,
	thresholds stateThresholds,
) (parsedResult, string, map[string]string, map[string]bool, []EventEntry, bool) {
	res := entry.res
	if res.summary.LastActivity.IsZero() {
		res.summary.LastActivity = mtime
	}
	if !since.IsZero() && res.summary.LastActivity.Before(since) {
		return parsedResult{}, "", nil, nil, nil, false
	}

	if len(buckets) > 0 && bucketWidth > 0 {
		totalSpan := time.Duration(len(buckets)) * bucketWidth
		windowStart := now.Add(-totalSpan)
		for _, h := range entry.bucketHits {
			if !h.ts.Before(windowStart) && !h.ts.After(now) {
				idx := int(h.ts.Sub(windowStart) / bucketWidth)
				if idx >= 0 && idx < len(buckets) {
					buckets[idx] += h.weight
				}
			}
		}
	}

	// Derive live state from the latest transcript step + recency.
	age := now.Sub(res.summary.LastActivity)
	switch {
	case strings.Contains(entry.lastStatus, "ERROR") || strings.Contains(entry.lastStatus, "FAIL"):
		res.summary.State = StateError
	case entry.lastStatus == "RUNNING" || entry.lastStatus == "PENDING" || entry.lastStatus == "IN_PROGRESS":
		res.summary.State = StateWorking
	case entry.lastType == "USER_INPUT" && age < thresholds.workingUserTTL:
		res.summary.State = StateWorking
	case entry.lastType == "PLANNER_RESPONSE" && entry.lastHadTools && age < thresholds.workingToolTTL:
		// A planner response that emitted tool calls is actively awaiting tool completion.
		res.summary.State = StateWorking
	case entry.lastType == "PLANNER_RESPONSE" && !entry.lastHadTools && age < thresholds.waitingTTL:
		res.summary.State = StateWaiting
	default:
		res.summary.State = StateIdle
	}

	if len(entry.openBgTasks) > 0 {
		for i := len(entry.bgTaskOrder) - 1; i >= 0; i-- {
			if bt, ok := entry.openBgTasks[entry.bgTaskOrder[i]]; ok {
				res.summary.BgCmdDesc = bt.desc
				res.summary.BgCmdSince = bt.since
				break
			}
		}
		if res.summary.State == StateWaiting || res.summary.State == StateIdle ||
			(res.summary.State == StateWorking && age >= thresholds.workingToolTTL) {
			res.summary.State = StateBgCmd
		}
	}

	res.summary.TranscriptPath = path
	res.summary.ByteOffset = entry.cursor.ByteOffset
	res.summary.LastGrowthAt = entry.cursor.LastGrowthAt

	addedCopy := make(map[string]string, len(entry.added))
	for k, v := range entry.added {
		addedCopy[k] = v
	}
	killedCopy := make(map[string]bool, len(entry.killed))
	for k, v := range entry.killed {
		killedCopy[k] = v
	}
	eventsCopy := make([]EventEntry, len(entry.events))
	copy(eventsCopy, entry.events)

	return res, entry.swarmTitle, addedCopy, killedCopy, eventsCopy, true
}

func parseSessionLabel(content string) string {
	lbl, _ := parseSessionLabelAndRole(content)
	return lbl
}

func parseSessionLabelAndRole(content string) (string, string) {
	markers := []struct {
		prefix string
		role   string
	}{
		{"BSQ_ROLE=orchestrator is ACTIVE (session: ", "orchestrator"},
		{"BSQ_ROLE=pm is ACTIVE (session: ", "pm"},
	}
	for _, m := range markers {
		idx := strings.Index(content, m.prefix)
		if idx < 0 {
			continue
		}
		rest := content[idx+len(m.prefix):]
		if end := strings.IndexAny(rest, ",)\r\n"); end >= 0 {
			rest = rest[:end]
		}
		if name := strings.TrimSpace(rest); name != "" {
			return name, m.role
		}
	}
	return "", ""
}

func readTranscriptSessionInfo(path string) (string, string) {
	f, err := os.Open(path)
	if err != nil {
		return "", ""
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 16*1024), 4*1024*1024)
	var label, role string
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var e struct {
			Type    string `json:"type"`
			Content string `json:"content"`
		}
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			continue
		}
		if e.Type == "SYSTEM_MESSAGE" {
			if lbl, r := parseSessionLabelAndRole(e.Content); lbl != "" {
				label, role = lbl, r
			}
		}
	}
	return label, role
}

func pathTouchesWorkdir(rawPath, cleanWorkdir string) bool {
	if cleanWorkdir == "" {
		return false
	}
	p := unquote(rawPath)
	if strings.TrimSpace(p) == "" {
		return false
	}
	cleanPath := filepath.Clean(p)
	if cleanPath == cleanWorkdir {
		return true
	}
	if cleanWorkdir == string(filepath.Separator) {
		return strings.HasPrefix(cleanPath, cleanWorkdir)
	}
	return strings.HasPrefix(cleanPath, cleanWorkdir+string(filepath.Separator))
}

func parseBgTaskGeneric(content string) (string, string, bool) {
	const idMarker = "Tool is running as a background task with task id: "
	const descMarker = "Task Description: "

	idIdx := strings.Index(content, idMarker)
	if idIdx < 0 {
		return "", "", false
	}
	idRest := content[idIdx+len(idMarker):]
	if nl := strings.IndexAny(idRest, "\r\n"); nl >= 0 {
		idRest = idRest[:nl]
	}
	taskID := strings.TrimSpace(idRest)
	if taskID == "" {
		return "", "", false
	}

	descIdx := strings.Index(content, descMarker)
	if descIdx < 0 {
		return "", "", false
	}
	descRest := content[descIdx+len(descMarker):]
	if nl := strings.IndexAny(descRest, "\r\n"); nl >= 0 {
		descRest = descRest[:nl]
	}
	desc := strings.TrimSpace(descRest)
	if strings.HasPrefix(desc, "Timer:") || strings.HasPrefix(desc, "Cron:") {
		return "", "", false
	}
	return taskID, desc, true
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

// TotalTokens returns total tokens across uncached input, cached input, and output.
func TotalTokens(inputTokens, cacheReadTokens, outputTokens int64) int64 {
	return inputTokens + cacheReadTokens + outputTokens
}

// CacheHitPct returns the percentage of input tokens served from cache.
func CacheHitPct(inputTokens, cacheReadTokens int64) int {
	totalIn := inputTokens + cacheReadTokens
	if totalIn <= 0 {
		return 0
	}
	return int((cacheReadTokens * 100) / totalIn)
}

const (
	// EnvWatchdogStallAfter configures the stall threshold before watchdog probes a flat transcript.
	EnvWatchdogStallAfter = "BSQ_WATCHDOG_STALL_AFTER"
	// DefaultWatchdogStallAfter is the default watchdog stall threshold.
	DefaultWatchdogStallAfter = 5 * time.Minute

	// EnvWatchdogActiveProcs configures the comma-separated allowlist of build/test child process names
	// that exempt a pane from watchdog stall escalation.
	EnvWatchdogActiveProcs = "BSQ_WATCHDOG_ACTIVE_PROCS"
	// DefaultWatchdogActiveProcs is the default comma-separated list of active build/test process names.
	DefaultWatchdogActiveProcs = "go,compile,link,gcc,clang,rustc,cargo,pytest,node,tsc,make,ninja"

	// DefaultWorkingUserTTL is the default recency window for StateWorking after a user turn.
	DefaultWorkingUserTTL = 2 * time.Minute
	// DefaultWorkingToolTTL is the default recency window for StateWorking after a tool-emitting turn.
	DefaultWorkingToolTTL = 90 * time.Second
	// DefaultWaitingTTL is the default recency window for StateWaiting after a non-tool planner turn.
	DefaultWaitingTTL = 15 * time.Minute
)

type stateThresholds struct {
	workingUserTTL time.Duration
	workingToolTTL time.Duration
	waitingTTL     time.Duration
}

func defaultStateThresholds() stateThresholds {
	return stateThresholds{
		workingUserTTL: DefaultWorkingUserTTL,
		workingToolTTL: DefaultWorkingToolTTL,
		waitingTTL:     DefaultWaitingTTL,
	}
}

func resolveStateThresholds(userTTL, toolTTL, waitingTTL time.Duration) stateThresholds {
	th := defaultStateThresholds()
	if userTTL > 0 {
		th.workingUserTTL = userTTL
	}
	if toolTTL > 0 {
		th.workingToolTTL = toolTTL
	}
	if waitingTTL > 0 {
		th.waitingTTL = waitingTTL
	}
	return th
}

func resolveDashGetenv(getenv func(string) string) func(string) string {
	if getenv != nil {
		return getenv
	}
	return os.Getenv
}

func readDashEnvFileKey(envPath, key string) string {
	if strings.TrimSpace(key) == "" {
		return ""
	}
	data, err := os.ReadFile(envPath)
	if err != nil {
		return ""
	}
	for _, rawLine := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "export ") || strings.HasPrefix(line, "export\t") {
			line = strings.TrimSpace(strings.TrimPrefix(line, "export"))
		}
		eqIdx := strings.IndexByte(line, '=')
		if eqIdx <= 0 {
			continue
		}
		if strings.TrimSpace(line[:eqIdx]) != key {
			continue
		}
		val := strings.TrimSpace(line[eqIdx+1:])
		if len(val) >= 2 && ((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
			val = val[1 : len(val)-1]
		}
		return strings.TrimSpace(val)
	}
	return ""
}

func resolveDashDualCandidates(workdir, key string, getenv func(string) string, match func(string) bool) {
	get := resolveDashGetenv(getenv)
	key = strings.TrimSpace(key)
	if key != "" && match(get(key)) {
		return
	}
	if strings.TrimSpace(workdir) == "" {
		return
	}
	for _, filename := range []string{"bsq.env", ".bsq.env"} {
		path := filepath.Join(workdir, filename)
		if key != "" && match(readDashEnvFileKey(path, key)) {
			return
		}
	}
}

// ResolveWatchdogStallAfter resolves the watchdog stall threshold:
// explicit (> 0) -> BSQ_* env -> bsq.env -> .bsq.env -> DefaultWatchdogStallAfter.
func ResolveWatchdogStallAfter(explicit time.Duration, workdir string, getenv func(string) string) time.Duration {
	if explicit > 0 {
		return explicit
	}
	out := DefaultWatchdogStallAfter
	resolveDashDualCandidates(workdir, EnvWatchdogStallAfter, getenv, func(raw string) bool {
		if d, err := time.ParseDuration(strings.TrimSpace(raw)); err == nil && d > 0 {
			out = d
			return true
		}
		return false
	})
	return out
}

// ResolveWatchdogActiveProcs resolves the watchdog active-process allowlist:
// explicit (non-empty) -> BSQ_* env -> bsq.env -> .bsq.env -> DefaultWatchdogActiveProcs.
func ResolveWatchdogActiveProcs(explicit []string, workdir string, getenv func(string) string) []string {
	if len(explicit) > 0 {
		if parsed := ParseActiveProcNames(strings.Join(explicit, ",")); len(parsed) > 0 {
			return parsed
		}
	}
	var out []string
	resolveDashDualCandidates(workdir, EnvWatchdogActiveProcs, getenv, func(raw string) bool {
		if parsed := ParseActiveProcNames(raw); len(parsed) > 0 {
			out = parsed
			return true
		}
		return false
	})
	if len(out) > 0 {
		return out
	}
	return ParseActiveProcNames(DefaultWatchdogActiveProcs)
}

// TailCursor tracks the incremental byte offset and file identity for a JSONL transcript.
type TailCursor struct {
	Path         string
	Inode        uint64
	ByteOffset   int64
	LastGrowthAt time.Time
	Mtime        time.Time
}

type bucketHit struct {
	ts     time.Time
	weight int
}

type brainTailEntry struct {
	cursor       TailCursor
	res          parsedResult
	swarmTitle   string
	added        map[string]string
	killed       map[string]bool
	events       []EventEntry
	openBgTasks  map[string]bgTask
	bgTaskOrder  []string
	lastType     string
	lastStatus   string
	lastHadTools bool
	bucketHits   []bucketHit
}

func newBrainTailEntry(convID string) *brainTailEntry {
	return &brainTailEntry{
		res: parsedResult{
			summary: AgentSummary{
				ID:    convID,
				State: StateIdle,
			},
		},
		added:       map[string]string{},
		killed:      map[string]bool{},
		openBgTasks: map[string]bgTask{},
	}
}

// TailCache stores thread-safe incremental transcript cursors and parsed state
// for both Antigravity and Claude Code JSONL transcripts.
type TailCache struct {
	mu      sync.Mutex
	brains  map[string]*brainTailEntry
	claude  map[string]*claudeTailEntry
	cursors map[string]TailCursor
}

// NewTailCache constructs an empty thread-safe TailCache.
func NewTailCache() *TailCache {
	return &TailCache{
		brains:  map[string]*brainTailEntry{},
		claude:  map[string]*claudeTailEntry{},
		cursors: map[string]TailCursor{},
	}
}

// Cursor returns the cached TailCursor for path if present.
func (c *TailCache) Cursor(path string) (TailCursor, bool) {
	if c == nil {
		return TailCursor{}, false
	}
	key := filepath.Clean(path)
	c.mu.Lock()
	defer c.mu.Unlock()
	cur, ok := c.cursors[key]
	return cur, ok
}

// SnapshotCursors returns a copy of all cached TailCursors keyed by cleaned path.
func (c *TailCache) SnapshotCursors() map[string]TailCursor {
	if c == nil {
		return map[string]TailCursor{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make(map[string]TailCursor, len(c.cursors))
	for k, v := range c.cursors {
		out[k] = v
	}
	return out
}

// Reset clears all cached cursors and parsed transcript state.
func (c *TailCache) Reset() {
	if c == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.brains = map[string]*brainTailEntry{}
	c.claude = map[string]*claudeTailEntry{}
	c.cursors = map[string]TailCursor{}
}

func (c *TailCache) touchCursorMtime(path string, mtime time.Time) {
	key := filepath.Clean(path)
	c.mu.Lock()
	defer c.mu.Unlock()
	if cur, ok := c.cursors[key]; ok {
		cur.Mtime = mtime
		c.cursors[key] = cur
	}
	if b, ok := c.brains[key]; ok {
		b.cursor.Mtime = mtime
	}
	if cl, ok := c.claude[key]; ok {
		cl.cursor.Mtime = mtime
	}
}

func (c *TailCache) lookupBrain(path string, inode uint64, size int64) (*brainTailEntry, int64, bool) {
	key := filepath.Clean(path)
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.brains[key]
	if !ok {
		return nil, 0, false
	}
	if entry.cursor.Inode != inode || size < entry.cursor.ByteOffset {
		delete(c.brains, key)
		delete(c.cursors, key)
		return nil, 0, true
	}
	return entry, entry.cursor.ByteOffset, true
}

func (c *TailCache) storeBrain(path string, entry *brainTailEntry) {
	key := filepath.Clean(path)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.brains[key] = entry
	c.cursors[key] = entry.cursor
}

func (c *TailCache) lookupClaude(path string, inode uint64, size int64) (*claudeTailEntry, int64, bool) {
	key := filepath.Clean(path)
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := c.claude[key]
	if !ok {
		return nil, 0, false
	}
	if entry.cursor.Inode != inode || size < entry.cursor.ByteOffset {
		delete(c.claude, key)
		delete(c.cursors, key)
		return nil, 0, true
	}
	return entry, entry.cursor.ByteOffset, true
}

func (c *TailCache) storeClaude(path string, entry *claudeTailEntry) {
	key := filepath.Clean(path)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.claude[key] = entry
	c.cursors[key] = entry.cursor
}

func fileInode(info os.FileInfo) uint64 {
	if info == nil {
		return 0
	}
	if st, ok := info.Sys().(*syscall.Stat_t); ok && st != nil {
		return uint64(st.Ino)
	}
	return 0
}

// readCompleteLines reads newline-terminated lines from r starting at startOffset,
// invoking fn for each trimmed non-empty line, and returns the exact byte offset
// immediately after the last complete '\n' (never advancing past a partial trailing line).
func readCompleteLines(r io.Reader, startOffset int64, fn func(line string)) int64 {
	reader := bufio.NewReaderSize(r, 64*1024)
	offset := startOffset
	for {
		lineBytes, err := reader.ReadBytes('\n')
		if len(lineBytes) > 0 && lineBytes[len(lineBytes)-1] == '\n' {
			offset += int64(len(lineBytes))
			trimmed := strings.TrimSpace(string(lineBytes))
			if trimmed != "" {
				fn(trimmed)
			}
		}
		if err != nil {
			break
		}
	}
	return offset
}

// ProcessInfo describes a single OS process discovered by the child-tree inspector.
type ProcessInfo struct {
	PID     int
	PPID    int
	State   string
	Comm    string
	Cmdline string
}

// ParseActiveProcNames parses a comma-separated list of process names into a
// deduplicated, lowercased slice.
func ParseActiveProcNames(csv string) []string {
	var out []string
	seen := map[string]bool{}
	for _, part := range strings.Split(csv, ",") {
		name := strings.ToLower(strings.TrimSpace(part))
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out
}

// HasActiveBuildDescendant returns true and the matching descendant ProcessInfo if
// rootPID has any non-zombie, non-stopped descendant matching allowlist (defaulting
// to DefaultWatchdogActiveProcs when allowlist is empty).
func HasActiveBuildDescendant(rootPID int, allowlist []string) (bool, ProcessInfo, error) {
	if rootPID <= 0 {
		return false, ProcessInfo{}, nil
	}
	if len(allowlist) == 0 {
		allowlist = ParseActiveProcNames(DefaultWatchdogActiveProcs)
	}
	allowSet := make(map[string]bool, len(allowlist))
	for _, name := range allowlist {
		n := strings.ToLower(strings.TrimSpace(name))
		if n != "" {
			allowSet[n] = true
		}
	}
	if len(allowSet) == 0 {
		return false, ProcessInfo{}, nil
	}

	descendants, err := ListDescendants(rootPID)
	if err != nil {
		return false, ProcessInfo{}, err
	}
	for _, p := range descendants {
		if isZombieOrStoppedState(p.State) {
			continue
		}
		if processMatchesAllowlist(p, allowSet) {
			return true, p, nil
		}
	}
	return false, ProcessInfo{}, nil
}

func isZombieOrStoppedState(state string) bool {
	upper := strings.ToUpper(strings.TrimSpace(state))
	return strings.HasPrefix(upper, "Z") || strings.HasPrefix(upper, "T")
}

func processMatchesAllowlist(p ProcessInfo, allowSet map[string]bool) bool {
	if comm := strings.TrimSpace(p.Comm); comm != "" {
		base := strings.ToLower(filepath.Base(comm))
		if allowSet[base] {
			return true
		}
	}
	if cmdline := strings.TrimSpace(p.Cmdline); cmdline != "" {
		if fields := strings.Fields(cmdline); len(fields) > 0 {
			base := strings.ToLower(filepath.Base(fields[0]))
			if allowSet[base] {
				return true
			}
		}
	}
	return false
}

// parseLinuxProcStat parses a single /proc/<pid>/stat line, handling comm values
// containing spaces or nested parentheses via strings.LastIndexByte(raw, ')').
func parseLinuxProcStat(raw string) (ProcessInfo, error) {
	openIdx := strings.IndexByte(raw, '(')
	closeIdx := strings.LastIndexByte(raw, ')')
	if openIdx <= 0 || closeIdx <= openIdx {
		return ProcessInfo{}, io.ErrUnexpectedEOF
	}
	pid, err := strconv.Atoi(strings.TrimSpace(raw[:openIdx]))
	if err != nil {
		return ProcessInfo{}, err
	}
	comm := raw[openIdx+1 : closeIdx]
	rest := strings.Fields(raw[closeIdx+1:])
	if len(rest) < 2 {
		return ProcessInfo{}, io.ErrUnexpectedEOF
	}
	ppid, err := strconv.Atoi(rest[1])
	if err != nil {
		return ProcessInfo{}, err
	}
	return ProcessInfo{
		PID:   pid,
		PPID:  ppid,
		State: rest[0],
		Comm:  comm,
	}, nil
}

// parseDarwinPSOutput parses `ps -eo pid=,ppid=,stat=,comm=` output, preserving
// spaces in the trailing comm column.
func parseDarwinPSOutput(raw string) []ProcessInfo {
	var out []ProcessInfo
	for _, rawLine := range strings.Split(raw, "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		pidStr, rest, ok := nextWhitespaceField(line)
		if !ok {
			continue
		}
		ppidStr, rest, ok := nextWhitespaceField(rest)
		if !ok {
			continue
		}
		stateStr, comm, ok := nextWhitespaceField(rest)
		if !ok {
			continue
		}
		pid, err := strconv.Atoi(pidStr)
		if err != nil {
			continue
		}
		ppid, err := strconv.Atoi(ppidStr)
		if err != nil {
			continue
		}
		out = append(out, ProcessInfo{
			PID:   pid,
			PPID:  ppid,
			State: stateStr,
			Comm:  strings.TrimSpace(comm),
		})
	}
	return out
}

func nextWhitespaceField(s string) (field, rest string, ok bool) {
	s = strings.TrimLeft(s, " \t")
	if s == "" {
		return "", "", false
	}
	idx := strings.IndexAny(s, " \t")
	if idx < 0 {
		return s, "", true
	}
	return s[:idx], strings.TrimLeft(s[idx:], " \t"), true
}

// findDescendantsFromList returns all transitive children of rootPID via BFS,
// excluding rootPID itself and guarding against PPID cycles.
func findDescendantsFromList(rootPID int, all []ProcessInfo) []ProcessInfo {
	if rootPID <= 0 || len(all) == 0 {
		return nil
	}
	childrenByPPID := make(map[int][]ProcessInfo, len(all))
	for _, p := range all {
		childrenByPPID[p.PPID] = append(childrenByPPID[p.PPID], p)
	}

	var descendants []ProcessInfo
	queue := []int{rootPID}
	visited := map[int]bool{rootPID: true}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, child := range childrenByPPID[cur] {
			if visited[child.PID] {
				continue
			}
			visited[child.PID] = true
			descendants = append(descendants, child)
			queue = append(queue, child.PID)
		}
	}
	return descendants
}

type criticVerdictFile struct {
	TaskID    string    `json:"task_id"`
	Verdict   string    `json:"verdict"`
	Attempt   int       `json:"attempt"`
	CreatedAt time.Time `json:"created_at"`
}

func loadCriticStats(workdir string) *CriticStats {
	if strings.TrimSpace(workdir) == "" {
		return nil
	}
	verdictsDir := filepath.Join(workdir, ".bsq", "verdicts")
	entries, err := os.ReadDir(verdictsDir)
	if err != nil {
		return nil
	}

	var stats CriticStats
	var latestTS time.Time
	var latestName string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(verdictsDir, e.Name()))
		if err != nil {
			continue
		}
		var vf criticVerdictFile
		if err := json.Unmarshal(raw, &vf); err != nil {
			continue
		}
		verdict := strings.ToUpper(strings.TrimSpace(vf.Verdict))
		if verdict != "PASS" && verdict != "FAIL" {
			continue
		}
		stats.Total++
		if verdict == "PASS" {
			stats.Passed++
		} else {
			stats.Failed++
		}
		if stats.Total == 1 || (!vf.CreatedAt.IsZero() && vf.CreatedAt.After(latestTS)) || (vf.CreatedAt.IsZero() && latestTS.IsZero() && e.Name() > latestName) {
			latestTS = vf.CreatedAt
			latestName = e.Name()
			stats.LatestTaskID = vf.TaskID
			stats.LatestResult = verdict
		}
	}
	if stats.Total == 0 {
		return nil
	}
	return &stats
}

type mqStoreFile struct {
	BaseBranch    string           `json:"base_branch"`
	Paused        bool             `json:"paused"`
	ActiveBatchID string           `json:"active_batch_id"`
	Items         []MergeQueueItem `json:"items"`
}

func loadMergeQueueSummary(workdir string) *MergeQueueSummary {
	if strings.TrimSpace(workdir) == "" {
		return nil
	}
	queuePath := filepath.Join(workdir, ".bsq", "mq", "queue.json")
	raw, err := os.ReadFile(queuePath)
	if err != nil {
		return nil
	}
	var store mqStoreFile
	if err := json.Unmarshal(raw, &store); err != nil {
		return nil
	}
	summary := &MergeQueueSummary{
		BaseBranch:    store.BaseBranch,
		Paused:        store.Paused,
		ActiveBatchID: store.ActiveBatchID,
		Total:         len(store.Items),
		Items:         store.Items,
	}
	for _, it := range store.Items {
		switch strings.ToUpper(strings.TrimSpace(it.State)) {
		case "QUEUED", "PRECHECK":
			summary.Queued++
		case "BATCH_VERIFY", "BISECTING", "LANDING":
			summary.Verifying++
		case "MERGED":
			summary.Merged++
		case "EJECTED":
			summary.Ejected++
		}
	}
	return summary
}

func applySessionAcorn(agents []AgentSummary, acorn string) {
	acorn = strings.TrimSpace(acorn)
	if acorn == "" {
		return
	}
	for i := range agents {
		if agents[i].Role == "chief" && strings.TrimSpace(agents[i].Acorn) == "" {
			agents[i].Acorn = acorn
		}
	}
}

func resolveDashAcorn(explicit, workdir string, getenv func(string) string) string {
	if v := strings.TrimSpace(explicit); v != "" {
		return v
	}
	if getenv != nil {
		if v := strings.TrimSpace(getenv("BSQ_ACORN")); v != "" {
			return v
		}
	}
	if strings.TrimSpace(workdir) != "" {
		return readDashRepoEnvAcorn(workdir)
	}
	return ""
}

func readDashRepoEnvAcorn(workdir string) string {
	for _, name := range []string{"bsq.env", ".bsq.env"} {
		data, err := os.ReadFile(filepath.Join(workdir, name))
		if err != nil {
			continue
		}
		for _, rawLine := range strings.Split(string(data), "\n") {
			line := strings.TrimSpace(rawLine)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			line = strings.TrimPrefix(line, "export ")
			k, v, ok := strings.Cut(line, "=")
			if !ok || strings.TrimSpace(k) != "BSQ_ACORN" {
				continue
			}
			v = strings.TrimSpace(v)
			v = strings.Trim(v, `"'`)
			if v != "" {
				return v
			}
		}
	}
	return ""
}
