package dash

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/telemetry"
)

const (
	// EnvCacheHitMinPct configures the minimum per-turn cache-hit percentage
	// before a cache-hit regression alert is raised.
	EnvCacheHitMinPct = telemetry.EnvCacheHitMinPct

	// DefaultCacheHitMinPct is the default minimum cache-hit percentage threshold.
	DefaultCacheHitMinPct = telemetry.DefaultCacheHitMinPct
)

// TurnCacheSample records uncached and cached input tokens for a single turn.
type TurnCacheSample = telemetry.TurnCacheSample

// CacheRegressionAlert describes a detected drop in per-turn prompt cache hit rate.
type CacheRegressionAlert = telemetry.CacheRegressionAlert

// ResolveCacheHitMinPct delegates to telemetry.ResolveCacheHitMinPct.
func ResolveCacheHitMinPct(getenv func(string) string) float64 {
	return telemetry.ResolveCacheHitMinPct(getenv)
}

// AppendTurnCacheSample delegates to telemetry.AppendTurnCacheSample.
func AppendTurnCacheSample(samples []TurnCacheSample, s TurnCacheSample) []TurnCacheSample {
	return telemetry.AppendTurnCacheSample(samples, s)
}

// DetectCacheRegression delegates to telemetry.DetectCacheRegression.
func DetectCacheRegression(turns []TurnCacheSample, agent string, minPct float64) *CacheRegressionAlert {
	return telemetry.DetectCacheRegression(turns, agent, minPct)
}

// PickWorstCacheAlert delegates to telemetry.PickWorstCacheAlert.
func PickWorstCacheAlert(a, b *CacheRegressionAlert) *CacheRegressionAlert {
	return telemetry.PickWorstCacheAlert(a, b)
}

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
type MergeQueueItem = telemetry.MQQueueItem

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

type transcriptTC = telemetry.AgyToolCall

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
	return telemetry.DefaultBrainDir()
}

func defaultBrainDir(home string) string {
	return telemetry.DefaultBrainDirFromHome(home)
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
	buckets, bucketWidth := opts.Buckets, opts.BucketWidth
	if buckets <= 0 {
		buckets = 20
	}
	if bucketWidth <= 0 {
		bucketWidth = 30 * time.Second
	}
	maxEvents, maxBoardPosts := opts.MaxEvents, opts.MaxBoardPosts
	if maxEvents <= 0 {
		maxEvents = 6
	}
	if maxBoardPosts <= 0 {
		maxBoardPosts = 3
	}

	snap := Snapshot{
		GeneratedAt:     now,
		ActivityBuckets: make([]int, buckets),
		CriticStats:     loadCriticStats(opts.Workdir),
		MergeQueue:      loadMergeQueueSummary(opts.Workdir),
	}
	entries, err := os.ReadDir(opts.BrainDir)
	if opts.BrainDir == "" || err != nil {
		return snap
	}

	var swarms []SwarmMeta
	subagentsByOwner := map[string][]SubagentMeta{}
	subagentByConvID := map[string]SubagentMeta{}
	parsedByID := map[string]parsedConv{}
	var parsedOrder []string
	thresholds := resolveStateThresholds(opts.WorkingUserTTL, opts.WorkingToolTTL, opts.WaitingTTL)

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
		if err != nil || info.IsDir() || (!opts.Since.IsZero() && info.ModTime().Before(opts.Since)) {
			continue
		}
		convBuckets := make([]int, buckets)
		pc, title, added, killed, evs, ok := parseTranscriptWithCache(trPath, opts.BrainDir, convID, opts.Workdir, now, opts.Since, convBuckets, bucketWidth, opts.TailCache, thresholds)
		if !ok {
			continue
		}
		pc.summary.ActivityBuckets = convBuckets
		parsedByID[convID] = parsedConv{
			summary: pc.summary, isSwarmCoord: pc.isSwarmCoord, firstUser: pc.firstUser,
			sessionLabel: pc.sessionLabel, sessionRole: pc.sessionRole, touchesWorkdir: pc.touchesWorkdir,
			swarmTitle: title, added: added, killed: killed, events: evs, buckets: convBuckets,
		}
		parsedOrder = append(parsedOrder, convID)
	}

	sessionCache := make(map[string]sessionInfo)
	var allEvents []EventEntry
	if primary, ok := pickPrimarySwarm(swarms, parsedByID, sessionCache, opts); ok {
		allEvents = populateSwarmSnapshot(&snap, primary, parsedByID, parsedOrder, subagentsByOwner)
	} else {
		foreignConvIDs := collectForeignSwarmConvs(swarms, parsedByID, subagentsByOwner, sessionCache, opts)
		allEvents = populateFallbackSnapshot(&snap, parsedByID, parsedOrder, subagentByConvID, foreignConvIDs, opts)
	}

	applySessionAcorn(snap.Agents, resolveDashAcorn(opts.Acorn, opts.Workdir, opts.Getenv))
	sortSnapshotAgents(snap.Agents)
	snap.RecentEvents = finaliseSnapshotEvents(allEvents, snap.Agents, maxEvents)
	return snap
}

func sortSnapshotAgents(agents []AgentSummary) {
	sort.Slice(agents, func(i, j int) bool {
		if agents[i].Role != agents[j].Role {
			return roleRank(agents[i].Role) < roleRank(agents[j].Role)
		}
		if agents[i].State != agents[j].State {
			return stateRank(agents[i].State) < stateRank(agents[j].State)
		}
		if !agents[i].LastActivity.Equal(agents[j].LastActivity) {
			return agents[i].LastActivity.After(agents[j].LastActivity)
		}
		return agents[i].Name < agents[j].Name
	})
}

func finaliseSnapshotEvents(allEvents []EventEntry, agents []AgentSummary, maxEvents int) []EventEntry {
	idToName := make(map[string]string, len(agents))
	for _, a := range agents {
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
	return allEvents
}

type sessionInfo struct {
	label string
	role  string
}

func resolveSwarmSessionInfo(sw SwarmMeta, brainDir string, parsedByID map[string]parsedConv, cache map[string]sessionInfo) (string, string) {
	if pc, ok := parsedByID[sw.CoordConvID]; ok {
		return pc.sessionLabel, pc.sessionRole
	}
	if sw.CoordConvID == "" || brainDir == "" {
		return "", ""
	}
	if cached, ok := cache[sw.CoordConvID]; ok {
		return cached.label, cached.role
	}
	lbl, role := readTranscriptSessionInfo(filepath.Join(brainDir, sw.CoordConvID, ".system_generated", "logs", "transcript.jsonl"))
	cache[sw.CoordConvID] = sessionInfo{label: lbl, role: role}
	return lbl, role
}

func labelRoleMismatch(lbl, r, session, role string) bool {
	return (session != "" && lbl != "" && lbl != session) ||
		(role != "" && r != "" && !strings.EqualFold(r, role))
}

func swarmMatchesScope(sw SwarmMeta, brainDir string, parsedByID map[string]parsedConv, cache map[string]sessionInfo, session, role string) (foreign, sessionMatch bool) {
	coordSession, coordRole := resolveSwarmSessionInfo(sw, brainDir, parsedByID, cache)
	if labelRoleMismatch(coordSession, coordRole, session, role) {
		return true, false
	}
	if session != "" || role != "" {
		for _, m := range sw.MembersByName {
			if mpc, ok := parsedByID[m.ConversationID]; ok && labelRoleMismatch(mpc.sessionLabel, mpc.sessionRole, session, role) {
				return true, false
			}
		}
	}
	return false, session != "" && coordSession == session
}

func collectForeignSwarmConvs(swarms []SwarmMeta, parsedByID map[string]parsedConv, subagentsByOwner map[string][]SubagentMeta, cache map[string]sessionInfo, opts ScanOptions) map[string]bool {
	foreign := make(map[string]bool)
	if opts.Session == "" && opts.Role == "" {
		return foreign
	}
	for _, sw := range swarms {
		if isForeign, _ := swarmMatchesScope(sw, opts.BrainDir, parsedByID, cache, opts.Session, opts.Role); !isForeign {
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

func swarmTouchesWorkdir(sw SwarmMeta, parsedByID map[string]parsedConv, cleanWorkdir string) bool {
	if cleanWorkdir == "" {
		return false
	}
	if coordPC, ok := parsedByID[sw.CoordConvID]; ok && coordPC.touchesWorkdir {
		return true
	}
	for _, m := range sw.MembersByName {
		if pathTouchesWorkdir(m.Workspace, cleanWorkdir) {
			return true
		}
		if mpc, ok := parsedByID[m.ConversationID]; ok && mpc.touchesWorkdir {
			return true
		}
	}
	return false
}

func pickPrimarySwarm(swarms []SwarmMeta, parsedByID map[string]parsedConv, cache map[string]sessionInfo, opts ScanOptions) (SwarmMeta, bool) {
	var best SwarmMeta
	var bestSessionMatch, found bool
	var bestActivity time.Time
	var bestActiveWorkers int

	strictSession := opts.StrictSession || strings.EqualFold(opts.Role, "pm")
	scoped := opts.Session != "" || opts.Workdir != "" || opts.Role != ""
	var cleanWorkdir string
	if opts.Workdir != "" {
		cleanWorkdir = filepath.Clean(opts.Workdir)
	}

	for _, sw := range swarms {
		sessionMatch := false
		if scoped {
			foreign, sm := swarmMatchesScope(sw, opts.BrainDir, parsedByID, cache, opts.Session, opts.Role)
			if foreign || (strictSession && opts.Session != "" && !sm) {
				continue
			}
			sessionMatch = sm
			if !sessionMatch && !swarmTouchesWorkdir(sw, parsedByID, cleanWorkdir) {
				continue
			}
		}

		overlaps := false
		var maxAct time.Time
		activeWorkers := 0
		for name, m := range sw.MembersByName {
			if pc, ok := parsedByID[m.ConversationID]; ok {
				overlaps = true
				if pc.summary.LastActivity.After(maxAct) {
					maxAct = pc.summary.LastActivity
				}
			}
			if !isCoordinatorMember(name, m) && !isSwarmMemberKilled(m) {
				activeWorkers++
			}
		}
		if !overlaps && !opts.Since.IsZero() && sw.MembersModTime.Before(opts.Since) {
			continue
		}
		if maxAct.IsZero() {
			maxAct = sw.MembersModTime
		}

		better := !found ||
			(sessionMatch != bestSessionMatch && sessionMatch) ||
			(sessionMatch == bestSessionMatch && (maxAct.After(bestActivity) ||
				(maxAct.Equal(bestActivity) && (activeWorkers > bestActiveWorkers ||
					(activeWorkers == bestActiveWorkers && (sw.MembersModTime.After(best.MembersModTime) ||
						(sw.MembersModTime.Equal(best.MembersModTime) && sw.CoordConvID < best.CoordConvID)))))))
		if better {
			best, bestSessionMatch, bestActivity, bestActiveWorkers, found = sw, sessionMatch, maxAct, activeWorkers, true
		}
	}
	return best, found
}

func isCoordinatorMember(name string, m SwarmMember) bool {
	return name == "coordinator" || strings.EqualFold(m.Role, "coordinator")
}

func countExternalSession(snap *Snapshot, st AgentState) {
	snap.ExternalSessions++
	if st == StateWorking || st == StateWaiting || st == StateBgCmd {
		snap.ExternalActive++
	}
}

func populateSwarmSnapshot(snap *Snapshot, primary SwarmMeta, parsedByID map[string]parsedConv, parsedOrder []string, subagentsByOwner map[string][]SubagentMeta) []EventEntry {
	snap.SwarmTitle = primary.Title
	if snap.SwarmTitle == "" {
		if pc, ok := parsedByID[primary.CoordConvID]; ok {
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

	allEvents := append([]EventEntry(nil), primary.BoardEvents...)
	seenConvIDs := make(map[string]bool, len(memberNames))

	for _, name := range memberNames {
		m := primary.MembersByName[name]
		pc, hasTranscript := parsedByID[m.ConversationID]
		if !hasTranscript && isSwarmMemberKilled(m) {
			continue
		}
		a := AgentSummary{ID: m.ConversationID}
		if hasTranscript {
			a = pc.summary
			addBuckets(snap.ActivityBuckets, pc.buckets)
			allEvents = append(allEvents, pc.events...)
		}
		a.WorkspaceMode = m.WorkspaceMode
		a.Task = primary.Tasks[name]
		if a.Model == "" {
			if a.Model = m.AppliedModel; a.Model == "" {
				a.Model = m.Model
			}
		}

		if isCoordinatorMember(name, m) {
			a.Role, a.Name = "chief", "Chief of Staff"
			if isSwarmMemberKilled(m) {
				a.State = StateKilled
			} else if !hasTranscript {
				a.State = StateWaiting
				if strings.EqualFold(m.Phase, "STOPPED") {
					a.State = StateIdle
				}
			}
		} else {
			a.Role = "worker"
			if isCTOName(name) {
				a.Role = "cto"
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
		if a.Name = subagentWorkerName(sub.Role); a.Name == "" {
			a.Name = inferWorkerName(pc.firstUser, nil, snap.TotalWorkers+1, a.ID)
		}
		if strings.EqualFold(sub.State, "SUBAGENT_STATE_KILLED") && a.State != StateWorking {
			a.State = StateKilled
		}
		recordAgent(snap, a)
	}

	for _, convID := range parsedOrder {
		if !seenConvIDs[convID] {
			countExternalSession(snap, parsedByID[convID].summary.State)
		}
	}
	return allEvents
}

func populateFallbackSnapshot(snap *Snapshot, parsedByID map[string]parsedConv, parsedOrder []string, subagentByConvID map[string]SubagentMeta, foreignConvIDs map[string]bool, opts ScanOptions) []EventEntry {
	swarmNames := map[string]string{}
	killedNames := map[string]bool{}
	var allEvents []EventEntry

	strictSession := opts.StrictSession || strings.EqualFold(opts.Role, "pm")
	scoped := opts.Session != "" || opts.Workdir != "" || opts.Role != ""
	filteredOrder := make([]string, 0, len(parsedOrder))
	for _, convID := range parsedOrder {
		pc := parsedByID[convID]
		if scoped {
			matched := false
			switch {
			case foreignConvIDs[convID]:
			case opts.Role != "" && pc.sessionRole != "" && !strings.EqualFold(pc.sessionRole, opts.Role):
			case pc.sessionLabel != "":
				matched = opts.Session != "" && pc.sessionLabel == opts.Session
			case opts.Workdir != "" && !(strictSession && opts.Session != ""):
				matched = pc.touchesWorkdir
			}
			if !matched {
				countExternalSession(snap, pc.summary.State)
				continue
			}
		}
		filteredOrder = append(filteredOrder, convID)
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
			if m := strings.ToLower(parsedByID[convID].summary.Model); strings.Contains(m, "orchestrator") || strings.Contains(m, "neon") {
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
			a.Role, a.Name = "chief", "Chief of Staff"
		} else {
			workerNum++
			a.Name = inferWorkerName(pc.firstUser, swarmNames, workerNum, a.ID)
			a.Role = "worker"
			if isCTOName(a.Name) {
				a.Role = "cto"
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
			snap.CacheRegressionAlert = PickWorstCacheAlert(snap.CacheRegressionAlert, alert)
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
	suffix, ok := strings.CutPrefix(lower, "cto-")
	if !ok || suffix == "" {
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
	if r, ok := map[string]int{"chief": 0, "cto": 1}[role]; ok {
		return r
	}
	return 2
}

func addBuckets(dst, src []int) {
	for i := 0; i < len(dst) && i < len(src); i++ {
		dst[i] += src[i]
	}
}

func stateRank(s AgentState) int {
	if r, ok := map[AgentState]int{
		StateWorking: 0, StateBgCmd: 1, StateStalled: 2, StateError: 3,
		StateWaiting: 4, StateIdle: 5, StateKilled: 6,
	}[s]; ok {
		return r
	}
	return 7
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
	return telemetry.IsRepoEditPath(targetPath, brainDir, convID)
}

// IsRepoEditPathInWorkdir reports whether targetPath is a repository edit for
// workdir (when known) and outside brain, claude, and temp/scratch directories.
func IsRepoEditPathInWorkdir(targetPath, brainDir, convID, workdir string) bool {
	return telemetry.IsRepoEditPathInWorkdir(targetPath, brainDir, convID, workdir)
}

type bgTask struct {
	id    string
	desc  string
	since time.Time
}

func argString(args map[string]string, keys ...string) string {
	for _, k := range keys {
		if v := unquote(args[k]); v != "" {
			return v
		}
	}
	return ""
}

func fillActivityBuckets(buckets []int, bucketWidth time.Duration, now time.Time, hits []bucketHit) {
	if len(buckets) == 0 || bucketWidth <= 0 {
		return
	}
	windowStart := now.Add(-time.Duration(len(buckets)) * bucketWidth)
	for _, h := range hits {
		if !h.ts.Before(windowStart) && !h.ts.After(now) {
			if idx := int(h.ts.Sub(windowStart) / bucketWidth); idx >= 0 && idx < len(buckets) {
				buckets[idx] += h.weight
			}
		}
	}
}

func applyCursorMeta(sum *AgentSummary, path string, cur TailCursor) {
	sum.TranscriptPath = path
	sum.ByteOffset = cur.ByteOffset
	sum.LastGrowthAt = cur.LastGrowthAt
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
	inode, size, mtime := telemetry.FileInode(info), info.Size(), info.ModTime()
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
			cache.touchCursorMtime(path, mtime)
			return finaliseBrainEntry(entry, path, mtime, now, since, buckets, bucketWidth, thresholds)
		}
	}
	if entry == nil {
		entry, startOffset = newBrainTailEntry(convID), 0
	}

	agySess, newOffset, err := telemetry.ParseAgyTranscriptIncremental(path, startOffset, entry.agySess)
	if err != nil && startOffset > 0 {
		entry, startOffset = newBrainTailEntry(convID), 0
		agySess, newOffset, err = telemetry.ParseAgyTranscriptIncremental(path, 0, nil)
	}
	if err != nil {
		return parsedResult{}, "", nil, nil, nil, false
	}
	entry.agySess = &agySess

	for _, e := range agySess.Turns[entry.processedTurns:] {
		ts := e.CreatedAt
		if !ts.IsZero() {
			if entry.res.summary.FirstActivity.IsZero() || ts.Before(entry.res.summary.FirstActivity) {
				entry.res.summary.FirstActivity = ts
			}
			if ts.After(entry.res.summary.LastActivity) {
				entry.res.summary.LastActivity = ts
			}
		}

		switch e.Type {
		case "USER_INPUT":
			if entry.res.firstUser == "" {
				entry.res.firstUser = e.Content
			}
		case "SYSTEM_MESSAGE":
			if lbl, role := parseSessionLabelAndRole(e.Content); lbl != "" {
				entry.res.sessionLabel, entry.res.sessionRole = lbl, role
			}
			for id := range entry.openBgTasks {
				if strings.Contains(e.Content, id) {
					delete(entry.openBgTasks, id)
				}
			}
		case "GENERIC":
			if taskID, desc, ok := parseBgTaskGeneric(e.Content); ok {
				if _, exists := entry.openBgTasks[taskID]; !exists {
					entry.bgTaskOrder = append(entry.bgTaskOrder, taskID)
				}
				entry.openBgTasks[taskID] = bgTask{id: taskID, desc: desc, since: ts}
			}
		case "PLANNER_RESPONSE":
			s := &entry.res.summary
			s.Turns++
			if e.Model != "" {
				s.Model = e.Model
			}
			s.InputTokens += e.InputTokens
			if e.InputTokens > 0 {
				s.LastInputTokens = e.InputTokens
			}
			if turnCtx := e.InputTokens + e.CacheReadTokens; turnCtx > 0 {
				s.LastContextTokens = turnCtx
				s.MaxContextTokens = max(s.MaxContextTokens, turnCtx)
			}
			s.CacheReadTokens += e.CacheReadTokens
			s.OutputTokens += e.OutputTokens
			s.TurnCacheSamples = AppendTurnCacheSample(s.TurnCacheSamples, TurnCacheSample{
				InputTokens: e.InputTokens, CacheReadTokens: e.CacheReadTokens,
			})
			if !ts.IsZero() {
				entry.bucketHits = append(entry.bucketHits, bucketHit{ts: ts, weight: 1 + len(e.ToolCalls)})
			}

			for _, tc := range e.ToolCalls {
				s.ToolCalls++
				if cleanWorkdir != "" && !entry.res.touchesWorkdir {
					for _, key := range []string{"Path", "path", "Cwd", "cwd"} {
						if pathTouchesWorkdir(tc.Args[key], cleanWorkdir) {
							entry.res.touchesWorkdir = true
							break
						}
					}
				}
				if (tc.Name == "edit_file" || tc.Name == "write_file") &&
					IsRepoEditPathInWorkdir(argString(tc.Args, "Path", "path"), brainDir, convID, workdir) {
					s.RepoEdits++
				}
				desc := summariseToolCall(tc)
				if tc.Name != "swarm_wait" {
					s.LastAction = desc
				}
				if !ts.IsZero() {
					entry.events = append(entry.events, EventEntry{Time: ts, Agent: convID, Summary: desc})
				}

				switch tc.Name {
				case "swarm":
					entry.res.isSwarmCoord = true
					switch unquote(tc.Args["action"]) {
					case "title":
						if t := unquote(tc.Args["title"]); t != "" {
							entry.swarmTitle = t
						}
					case "add":
						if name := unquote(tc.Args["name"]); name != "" {
							brief := unquote(tc.Args["brief"])
							entry.added[name] = brief[:min(len(brief), 40)]
						}
					case "kill":
						if name := unquote(tc.Args["name"]); name != "" {
							entry.killed[name] = true
						}
					}
				case "manage_task":
					if strings.EqualFold(argString(tc.Args, "Action", "action"), "kill") {
						if taskID := argString(tc.Args, "TaskId", "task_id"); taskID != "" {
							delete(entry.openBgTasks, taskID)
						}
					}
				case "invoke_subagent":
					entry.res.isSwarmCoord = true
					if role := unquote(tc.Args["Role"]); role != "" {
						prompt := unquote(tc.Args["Prompt"])
						entry.added[role] = prompt[:min(len(prompt), 40)]
					}
				}
			}
			entry.lastHadTools = len(e.ToolCalls) > 0
		}

		entry.lastType, entry.lastStatus = e.Type, strings.ToUpper(e.Status)
	}
	entry.processedTurns = len(agySess.Turns)
	entry.cursor = TailCursor{
		Path: path, Inode: inode, ByteOffset: newOffset,
		LastGrowthAt: computeLastGrowthAt(entry.cursor.LastGrowthAt, newOffset > startOffset, hadPrevious, mtime, now),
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
	fillActivityBuckets(buckets, bucketWidth, now, entry.bucketHits)

	age := now.Sub(res.summary.LastActivity)
	switch {
	case strings.Contains(entry.lastStatus, "ERROR") || strings.Contains(entry.lastStatus, "FAIL"):
		res.summary.State = StateError
	case entry.lastStatus == "RUNNING" || entry.lastStatus == "PENDING" || entry.lastStatus == "IN_PROGRESS":
		res.summary.State = StateWorking
	case entry.lastType == "USER_INPUT" && age < thresholds.workingUserTTL:
		res.summary.State = StateWorking
	case entry.lastType == "PLANNER_RESPONSE" && entry.lastHadTools && age < thresholds.workingToolTTL:
		res.summary.State = StateWorking
	case entry.lastType == "PLANNER_RESPONSE" && !entry.lastHadTools && age < thresholds.waitingTTL:
		res.summary.State = StateWaiting
	default:
		res.summary.State = StateIdle
	}

	if len(entry.openBgTasks) > 0 {
		for i := len(entry.bgTaskOrder) - 1; i >= 0; i-- {
			if bt, ok := entry.openBgTasks[entry.bgTaskOrder[i]]; ok {
				res.summary.BgCmdDesc, res.summary.BgCmdSince = bt.desc, bt.since
				break
			}
		}
		if res.summary.State == StateWaiting || res.summary.State == StateIdle ||
			(res.summary.State == StateWorking && age >= thresholds.workingToolTTL) {
			res.summary.State = StateBgCmd
		}
	}

	applyCursorMeta(&res.summary, path, entry.cursor)
	return res, entry.swarmTitle, cloneMap(entry.added), cloneMap(entry.killed), append([]EventEntry(nil), entry.events...), true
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
	sess, err := telemetry.ParseAgyTranscript(path)
	if err != nil {
		return "", ""
	}
	var label, role string
	for _, t := range sess.Turns {
		if t.Type == "SYSTEM_MESSAGE" {
			if lbl, r := parseSessionLabelAndRole(t.Content); lbl != "" {
				label, role = lbl, r
			}
		}
	}
	return label, role
}

func pathTouchesWorkdir(rawPath, cleanWorkdir string) bool {
	p := unquote(rawPath)
	if cleanWorkdir == "" || strings.TrimSpace(p) == "" {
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

func lineAfterMarker(content, marker string) (string, bool) {
	idx := strings.Index(content, marker)
	if idx < 0 {
		return "", false
	}
	rest := content[idx+len(marker):]
	if nl := strings.IndexAny(rest, "\r\n"); nl >= 0 {
		rest = rest[:nl]
	}
	return strings.TrimSpace(rest), true
}

func parseBgTaskGeneric(content string) (string, string, bool) {
	taskID, ok := lineAfterMarker(content, "Tool is running as a background task with task id: ")
	if !ok || taskID == "" {
		return "", "", false
	}
	desc, ok := lineAfterMarker(content, "Task Description: ")
	if !ok || strings.HasPrefix(desc, "Timer:") || strings.HasPrefix(desc, "Cron:") {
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
		if p := argString(tc.Args, "Path", "path"); p != "" {
			return tc.Name + ": " + filepath.Base(p)
		}
	case "swarm":
		act, name := unquote(tc.Args["action"]), unquote(tc.Args["name"])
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

func cloneMap[K comparable, V any](src map[K]V) map[K]V {
	out := make(map[K]V, len(src))
	for k, v := range src {
		out[k] = v
	}
	return out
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

func truncate(s string, maxLen int) string {
	r := []rune(s)
	if len(r) <= maxLen {
		return s
	}
	if maxLen <= 1 {
		return string(r[:maxLen])
	}
	return string(r[:maxLen-1]) + "…"
}

// TotalTokens returns total tokens across uncached input, cached input, and output.
func TotalTokens(inputTokens, cacheReadTokens, outputTokens int64) int64 {
	return inputTokens + cacheReadTokens + outputTokens
}

// CacheHitPct returns the percentage of input tokens served from cache.
func CacheHitPct(inputTokens, cacheReadTokens int64) int {
	return int(telemetry.CacheHitPct(inputTokens, cacheReadTokens))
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
	return stateThresholds{workingUserTTL: DefaultWorkingUserTTL, workingToolTTL: DefaultWorkingToolTTL, waitingTTL: DefaultWaitingTTL}
}

func resolveStateThresholds(userTTL, toolTTL, waitingTTL time.Duration) stateThresholds {
	th := defaultStateThresholds()
	for dst, src := range map[*time.Duration]time.Duration{
		&th.workingUserTTL: userTTL, &th.workingToolTTL: toolTTL, &th.waitingTTL: waitingTTL,
	} {
		if src > 0 {
			*dst = src
		}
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
	data, err := os.ReadFile(envPath)
	if err != nil || strings.TrimSpace(key) == "" {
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
		k, v, ok := strings.Cut(line, "=")
		if !ok || strings.TrimSpace(k) != key {
			continue
		}
		val := strings.TrimSpace(v)
		if len(val) >= 2 && ((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
			val = val[1 : len(val)-1]
		}
		return strings.TrimSpace(val)
	}
	return ""
}

func resolveDashDualCandidates(workdir, key string, getenv func(string) string, match func(string) bool) {
	key = strings.TrimSpace(key)
	if key == "" {
		return
	}
	if match(resolveDashGetenv(getenv)(key)) || strings.TrimSpace(workdir) == "" {
		return
	}
	for _, filename := range []string{"bsq.env", ".bsq.env"} {
		if match(readDashEnvFileKey(filepath.Join(workdir, filename), key)) {
			return
		}
	}
}

func resolveDashConfig[T any](explicit T, isSet func(T) bool, fallback T, workdir, key string, getenv func(string) string, parse func(string) (T, bool)) T {
	if isSet(explicit) {
		return explicit
	}
	out := fallback
	resolveDashDualCandidates(workdir, key, getenv, func(raw string) bool {
		if v, ok := parse(raw); ok {
			out = v
			return true
		}
		return false
	})
	return out
}

func parsePositiveDuration(raw string) (time.Duration, bool) {
	d, err := time.ParseDuration(strings.TrimSpace(raw))
	return d, err == nil && d > 0
}

// ResolveWatchdogStallAfter resolves the watchdog stall threshold:
// explicit (> 0) -> BSQ_* env -> bsq.env -> .bsq.env -> DefaultWatchdogStallAfter.
func ResolveWatchdogStallAfter(explicit time.Duration, workdir string, getenv func(string) string) time.Duration {
	return resolveDashConfig(explicit, func(d time.Duration) bool { return d > 0 }, DefaultWatchdogStallAfter, workdir, EnvWatchdogStallAfter, getenv, parsePositiveDuration)
}

// ResolveWatchdogActiveProcs resolves the watchdog active-process allowlist:
// explicit (non-empty) -> BSQ_* env -> bsq.env -> .bsq.env -> DefaultWatchdogActiveProcs.
func ResolveWatchdogActiveProcs(explicit []string, workdir string, getenv func(string) string) []string {
	if len(explicit) > 0 {
		if parsed := ParseActiveProcNames(strings.Join(explicit, ",")); len(parsed) > 0 {
			return parsed
		}
	}
	return resolveDashConfig(nil, func(s []string) bool { return len(s) > 0 }, ParseActiveProcNames(DefaultWatchdogActiveProcs), workdir, EnvWatchdogActiveProcs, getenv, func(raw string) ([]string, bool) {
		parsed := ParseActiveProcNames(raw)
		return parsed, len(parsed) > 0
	})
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
	cursor         TailCursor
	agySess        *telemetry.AgySession
	processedTurns int
	res            parsedResult
	swarmTitle     string
	added          map[string]string
	killed         map[string]bool
	events         []EventEntry
	openBgTasks    map[string]bgTask
	bgTaskOrder    []string
	lastType       string
	lastStatus     string
	lastHadTools   bool
	bucketHits     []bucketHit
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
	c.mu.Lock()
	defer c.mu.Unlock()
	cur, ok := c.cursors[filepath.Clean(path)]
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
	c.brains, c.claude, c.cursors = map[string]*brainTailEntry{}, map[string]*claudeTailEntry{}, map[string]TailCursor{}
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

func lookupTailEntry[T any](c *TailCache, m map[string]*T, cursor func(*T) TailCursor, path string, inode uint64, size int64) (*T, int64, bool) {
	key := filepath.Clean(path)
	c.mu.Lock()
	defer c.mu.Unlock()
	entry, ok := m[key]
	if !ok {
		return nil, 0, false
	}
	cur := cursor(entry)
	if cur.Inode != inode || size < cur.ByteOffset {
		delete(m, key)
		delete(c.cursors, key)
		return nil, 0, true
	}
	return entry, cur.ByteOffset, true
}

func storeTailEntry[T any](c *TailCache, m map[string]*T, path string, entry *T, cur TailCursor) {
	key := filepath.Clean(path)
	c.mu.Lock()
	defer c.mu.Unlock()
	m[key], c.cursors[key] = entry, cur
}

func (c *TailCache) lookupBrain(path string, inode uint64, size int64) (*brainTailEntry, int64, bool) {
	return lookupTailEntry(c, c.brains, func(e *brainTailEntry) TailCursor { return e.cursor }, path, inode, size)
}

func (c *TailCache) storeBrain(path string, entry *brainTailEntry) {
	storeTailEntry(c, c.brains, path, entry, entry.cursor)
}

func (c *TailCache) lookupClaude(path string, inode uint64, size int64) (*claudeTailEntry, int64, bool) {
	return lookupTailEntry(c, c.claude, func(e *claudeTailEntry) TailCursor { return e.cursor }, path, inode, size)
}

func (c *TailCache) storeClaude(path string, entry *claudeTailEntry) {
	storeTailEntry(c, c.claude, path, entry, entry.cursor)
}

func computeLastGrowthAt(prev time.Time, grew, hadPrevious bool, mtime, now time.Time) time.Time {
	if grew && hadPrevious {
		return now
	}
	if grew || prev.IsZero() {
		if !mtime.IsZero() {
			return mtime
		}
		return now
	}
	return prev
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
		if name := strings.ToLower(strings.TrimSpace(part)); name != "" && !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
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
		if n := strings.ToLower(strings.TrimSpace(name)); n != "" {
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
		if !isZombieOrStoppedState(p.State) && processMatchesAllowlist(p, allowSet) {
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
	if comm := strings.TrimSpace(p.Comm); comm != "" && allowSet[strings.ToLower(filepath.Base(comm))] {
		return true
	}
	if fields := strings.Fields(p.Cmdline); len(fields) > 0 {
		return allowSet[strings.ToLower(filepath.Base(fields[0]))]
	}
	return false
}

func parseLinuxProcStat(raw string) (ProcessInfo, error) {
	openIdx, closeIdx := strings.IndexByte(raw, '('), strings.LastIndexByte(raw, ')')
	if openIdx <= 0 || closeIdx <= openIdx {
		return ProcessInfo{}, io.ErrUnexpectedEOF
	}
	pid, err := strconv.Atoi(strings.TrimSpace(raw[:openIdx]))
	if err != nil {
		return ProcessInfo{}, err
	}
	rest := strings.Fields(raw[closeIdx+1:])
	if len(rest) < 2 {
		return ProcessInfo{}, io.ErrUnexpectedEOF
	}
	ppid, err := strconv.Atoi(rest[1])
	if err != nil {
		return ProcessInfo{}, err
	}
	return ProcessInfo{PID: pid, PPID: ppid, State: rest[0], Comm: raw[openIdx+1 : closeIdx]}, nil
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
		pidStr, rest, ok1 := nextWhitespaceField(line)
		ppidStr, rest, ok2 := nextWhitespaceField(rest)
		stateStr, comm, ok3 := nextWhitespaceField(rest)
		if !ok1 || !ok2 || !ok3 {
			continue
		}
		pid, err1 := strconv.Atoi(pidStr)
		ppid, err2 := strconv.Atoi(ppidStr)
		if err1 != nil || err2 != nil {
			continue
		}
		out = append(out, ProcessInfo{PID: pid, PPID: ppid, State: stateStr, Comm: strings.TrimSpace(comm)})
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

func findDescendantsFromList(rootPID int, all []ProcessInfo) []ProcessInfo {
	if rootPID <= 0 || len(all) == 0 {
		return nil
	}
	children := make(map[int][]ProcessInfo, len(all))
	for _, p := range all {
		children[p.PPID] = append(children[p.PPID], p)
	}
	var descendants []ProcessInfo
	queue, visited := []int{rootPID}, map[int]bool{rootPID: true}
	for len(queue) > 0 {
		cur := queue[0]
		queue = queue[1:]
		for _, child := range children[cur] {
			if !visited[child.PID] {
				visited[child.PID] = true
				descendants = append(descendants, child)
				queue = append(queue, child.PID)
			}
		}
	}
	return descendants
}

func loadCriticStats(workdir string) *CriticStats {
	receipts, err := telemetry.LoadVerdictReceipts(workdir)
	if err != nil || len(receipts) == 0 {
		return nil
	}
	var stats CriticStats
	var latestTS time.Time
	for _, vf := range receipts {
		stats.Total++
		if vf.Verdict == "PASS" {
			stats.Passed++
		} else {
			stats.Failed++
		}
		if stats.Total == 1 || (!vf.CreatedAt.IsZero() && vf.CreatedAt.After(latestTS)) {
			latestTS, stats.LatestTaskID, stats.LatestResult = vf.CreatedAt, vf.TaskID, vf.Verdict
		}
	}
	return &stats
}

func loadMergeQueueSummary(workdir string) *MergeQueueSummary {
	store, err := telemetry.LoadMQQueue(workdir)
	if err != nil || store == nil {
		return nil
	}
	summary := &MergeQueueSummary{
		BaseBranch: store.BaseBranch, Paused: store.Paused, ActiveBatchID: store.ActiveBatchID,
		Total: len(store.Items), Items: store.Items,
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
	if acorn = strings.TrimSpace(acorn); acorn == "" {
		return
	}
	for i := range agents {
		if agents[i].Role == "chief" && strings.TrimSpace(agents[i].Acorn) == "" {
			agents[i].Acorn = acorn
		}
	}
}

func resolveDashAcorn(explicit, workdir string, getenv func(string) string) string {
	return resolveDashConfig(strings.TrimSpace(explicit), func(s string) bool { return s != "" }, "", workdir, "BSQ_ACORN", getenv, func(raw string) (string, bool) {
		v := strings.TrimSpace(raw)
		return v, v != ""
	})
}
