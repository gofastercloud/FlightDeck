package dash

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// ClaudeScanOptions controls how Claude Code JSONL transcripts are discovered and windowed.
type ClaudeScanOptions struct {
	ClaudeDir      string        // root ~/.claude directory (defaults to DefaultClaudeDir())
	Workdir        string        // optional project cwd to filter project dir; if empty, scans all dirs under <ClaudeDir>/projects/
	Acorn          string        // optional explicit Acorn cartridge name
	Since          time.Time     // ignore sessions with no activity since this time
	Now            time.Time     // reference clock (defaults to time.Now())
	Buckets        int           // activity sparkline bucket count (default 20)
	BucketWidth    time.Duration // duration per bucket (default 30s)
	MaxEvents      int           // max recent events to keep (default 6)
	MaxBoardPosts  int           // max board posts to keep (default 3)
	TailCache      *TailCache    // optional incremental transcript cache
	StallAfter     time.Duration // optional watchdog stall threshold override
	WorkingUserTTL time.Duration // optional TTL for working state after user turn (default 2m)
	WorkingToolTTL time.Duration // optional TTL for working state after tool call (default 90s)
	WaitingTTL     time.Duration // optional TTL for waiting state after end_turn (default 15m)
	Getenv         func(string) string
}

// DefaultClaudeDir returns ~/.claude when the user's home directory is available.
func DefaultClaudeDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".claude")
}

// EncodeClaudeProjectPath cleans cwd and encodes any character outside [a-zA-Z0-9-] as '-'.
func EncodeClaudeProjectPath(cwd string) string {
	if strings.TrimSpace(cwd) == "" {
		return ""
	}
	clean := filepath.Clean(cwd)
	var b strings.Builder
	b.Grow(len(clean))
	for i := 0; i < len(clean); i++ {
		c := clean[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' {
			b.WriteByte(c)
		} else {
			b.WriteByte('-')
		}
	}
	return b.String()
}

type claudeParsedSession struct {
	summary   AgentSummary
	sessionID string
	cwd       string
	agentName string
	teamName  string
	firstUser string
	events    []EventEntry
	buckets   []int
	modTime   time.Time
}

type claudeJournalEntry struct {
	Type              string          `json:"type"`
	SessionID         string          `json:"sessionId"`
	Cwd               string          `json:"cwd"`
	Timestamp         string          `json:"timestamp"`
	AgentName         string          `json:"agentName"`
	TeamName          string          `json:"teamName"`
	IsAPIErrorMessage bool            `json:"isApiErrorMessage"`
	Error             json.RawMessage `json:"error"`
	Message           *claudeMessage  `json:"message"`
}

type claudeMessage struct {
	ID         string          `json:"id"`
	Role       string          `json:"role"`
	Model      string          `json:"model"`
	StopReason string          `json:"stop_reason"`
	Content    json.RawMessage `json:"content"`
	Usage      *claudeUsage    `json:"usage"`
}

type claudeUsage struct {
	InputTokens              int64 `json:"input_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
}

type claudeContentBlock struct {
	Type    string          `json:"type"`
	Text    string          `json:"text"`
	ID      string          `json:"id"`
	Name    string          `json:"name"`
	Input   json.RawMessage `json:"input"`
	IsError bool            `json:"is_error"`
}

type claudeTurnTool struct {
	id    string
	name  string
	input json.RawMessage
	ts    time.Time
}

type claudeTurn struct {
	msgID      string
	model      string
	stopReason string
	usage      claudeUsage
	tools      []claudeTurnTool
	ts         time.Time
}

// ScanClaude reads Claude Code JSONL transcripts under opts.ClaudeDir and produces a Snapshot.
// Quota is always left nil because Claude quota scraping is intentionally excluded.
func ScanClaude(opts ClaudeScanOptions) Snapshot {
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
	claudeDir := opts.ClaudeDir
	if claudeDir == "" {
		claudeDir = DefaultClaudeDir()
	}

	snap := Snapshot{
		GeneratedAt:     now,
		ActivityBuckets: make([]int, buckets),
		Quota:           nil,
	}
	if claudeDir == "" {
		return snap
	}

	thresholds := resolveStateThresholds(opts.WorkingUserTTL, opts.WorkingToolTTL, opts.WaitingTTL)
	paths := discoverClaudeTranscripts(claudeDir, opts.Workdir, opts.Since)
	sessions := make([]claudeParsedSession, 0, len(paths))
	for _, p := range paths {
		sessBuckets := make([]int, buckets)
		sess, ok := parseClaudeTranscriptWithCache(p, claudeDir, now, opts.Since, sessBuckets, bucketWidth, opts.TailCache, thresholds)
		if !ok {
			continue
		}
		sessions = append(sessions, sess)
	}

	if team, ok := loadPrimaryClaudeTeam(claudeDir, opts.Workdir, sessions, opts.MaxBoardPosts); ok {
		extra := discoverClaudeMemberTranscripts(claudeDir, opts.Workdir, team, opts.Since, now, buckets, bucketWidth, paths)
		sessions = append(sessions, extra...)
		populateClaudeTeamSnapshot(&snap, team, sessions, opts.Workdir, maxEvents)
		applySessionAcorn(snap.Agents, resolveDashAcorn(opts.Acorn, opts.Workdir, opts.Getenv))
		return snap
	}

	if len(sessions) == 0 {
		return snap
	}

	assignClaudeFallbackRoles(sessions)

	var allEvents []EventEntry
	for _, sess := range sessions {
		recordAgent(&snap, sess.summary)
		addBuckets(snap.ActivityBuckets, sess.buckets)
		allEvents = append(allEvents, sess.events...)
	}

	applySessionAcorn(snap.Agents, resolveDashAcorn(opts.Acorn, opts.Workdir, opts.Getenv))
	sortClaudeSnapshotAgents(snap.Agents)
	snap.RecentEvents = finaliseClaudeEvents(allEvents, snap.Agents, maxEvents)

	return snap
}

func sortClaudeSnapshotAgents(agents []AgentSummary) {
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

func finaliseClaudeEvents(allEvents []EventEntry, agents []AgentSummary, maxEvents int) []EventEntry {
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

func discoverClaudeTranscripts(claudeDir, workdir string, since time.Time) []string {
	projectsRoot := filepath.Join(claudeDir, "projects")
	var dirs []string
	if strings.TrimSpace(workdir) != "" {
		encoded := EncodeClaudeProjectPath(workdir)
		if encoded == "" {
			return nil
		}
		dirs = []string{filepath.Join(projectsRoot, encoded)}
	} else {
		entries, err := os.ReadDir(projectsRoot)
		if err != nil {
			return nil
		}
		for _, e := range entries {
			if e.IsDir() {
				dirs = append(dirs, filepath.Join(projectsRoot, e.Name()))
			}
		}
	}

	var paths []string
	for _, dir := range dirs {
		paths = append(paths, listClaudeTranscriptFiles(dir, since)...)
	}
	return paths
}

func listClaudeTranscriptFiles(dir string, since time.Time) []string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var paths []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		if !since.IsZero() && !since.After(time.Now()) && info.ModTime().Before(since) {
			continue
		}
		paths = append(paths, filepath.Join(dir, e.Name()))
	}
	return paths
}

func assignClaudeFallbackRoles(sessions []claudeParsedSession) {
	hasChief := false
	for i := range sessions {
		name := strings.TrimSpace(sessions[i].agentName)
		if name == "" {
			continue
		}
		switch {
		case isCTOName(name):
			sessions[i].summary.Role = "cto"
			sessions[i].summary.Name = name
		case strings.EqualFold(name, "team-lead"):
			sessions[i].summary.Role = "chief"
			sessions[i].summary.Name = "Chief of Staff"
			hasChief = true
		default:
			sessions[i].summary.Role = "worker"
			sessions[i].summary.Name = name
		}
	}

	if !hasChief {
		chiefIdx := pickClaudePrimarySession(sessions)
		if chiefIdx >= 0 {
			sessions[chiefIdx].summary.Role = "chief"
			sessions[chiefIdx].summary.Name = "Chief of Staff"
		}
	}

	workerNum := 0
	for i := range sessions {
		if sessions[i].summary.Role == "" {
			workerNum++
			sessions[i].summary.Role = "worker"
			sessions[i].summary.Name = inferClaudeWorkerName(sessions[i], workerNum)
		}
		if sessions[i].summary.Task == "" && sessions[i].firstUser != "" {
			sessions[i].summary.Task = cleanClaudeTask(sessions[i].firstUser)
		}
	}
}

func pickClaudePrimarySession(sessions []claudeParsedSession) int {
	bestIdx := -1
	var bestTime time.Time
	for i := range sessions {
		if sessions[i].summary.Role != "" {
			continue
		}
		t := sessions[i].summary.FirstActivity
		if t.IsZero() {
			t = sessions[i].summary.LastActivity
		}
		if bestIdx == -1 || (!t.IsZero() && (bestTime.IsZero() || t.Before(bestTime))) {
			bestIdx = i
			bestTime = t
		}
	}
	return bestIdx
}

func inferClaudeWorkerName(sess claudeParsedSession, idx int) string {
	if sess.agentName != "" {
		return sess.agentName
	}
	if len(sess.sessionID) >= 6 {
		return "worker-" + sess.sessionID[:6]
	}
	if sess.sessionID != "" {
		return sess.sessionID
	}
	return "worker-" + string(rune('0'+idx%10))
}

func cleanClaudeTask(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	return truncate(s, 80)
}

type claudeTailEntry struct {
	cursor                       TailCursor
	sessionID                    string
	cwd                          string
	agentName                    string
	teamName                     string
	firstUser                    string
	firstActivity                time.Time
	lastActivity                 time.Time
	turns                        []*claudeTurn
	turnByMsgID                  map[string]*claudeTurn
	seenToolIDs                  map[string]bool
	lastEntryType                string
	lastEntryIsError             bool
	lastAssistantStopReason      string
	lastAssistantHasPendingTools bool
}

func newClaudeTailEntry(fallbackID string) *claudeTailEntry {
	return &claudeTailEntry{
		sessionID:   fallbackID,
		turnByMsgID: map[string]*claudeTurn{},
		seenToolIDs: map[string]bool{},
	}
}

func parseClaudeTranscript(
	path, claudeDir string,
	now, since time.Time,
	buckets []int,
	bucketWidth time.Duration,
) (claudeParsedSession, bool) {
	return parseClaudeTranscriptWithCache(path, claudeDir, now, since, buckets, bucketWidth, nil, defaultStateThresholds())
}

func parseClaudeTranscriptWithCache(
	path, claudeDir string,
	now, since time.Time,
	buckets []int,
	bucketWidth time.Duration,
	cache *TailCache,
	thresholds stateThresholds,
) (claudeParsedSession, bool) {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return claudeParsedSession{}, false
	}
	inode := fileInode(info)
	size := info.Size()
	mtime := info.ModTime()
	fallbackID := strings.TrimSuffix(filepath.Base(path), ".jsonl")

	var entry *claudeTailEntry
	var startOffset int64
	var hadPrevious bool

	if cache != nil {
		entry, startOffset, hadPrevious = cache.lookupClaude(path, inode, size)
		if entry != nil && startOffset == size {
			// Zero-read cache hit: recompute time-windowed buckets and state against current now.
			cache.touchCursorMtime(path, mtime)
			return buildClaudeParsedSession(entry, path, claudeDir, mtime, now, since, buckets, bucketWidth, thresholds)
		}
	}

	if entry == nil {
		entry = newClaudeTailEntry(fallbackID)
		startOffset = 0
	}

	f, err := os.Open(path)
	if err != nil {
		return claudeParsedSession{}, false
	}
	defer f.Close()

	if startOffset > 0 {
		if _, err := f.Seek(startOffset, io.SeekStart); err != nil {
			if _, err2 := f.Seek(0, io.SeekStart); err2 != nil {
				return claudeParsedSession{}, false
			}
			entry = newClaudeTailEntry(fallbackID)
			startOffset = 0
		}
	}

	newOffset := readCompleteLines(f, startOffset, func(line string) {
		var e claudeJournalEntry
		if err := json.Unmarshal([]byte(line), &e); err != nil {
			return
		}

		if e.SessionID != "" {
			entry.sessionID = e.SessionID
		}
		if e.Cwd != "" {
			entry.cwd = e.Cwd
		}
		if e.AgentName != "" {
			entry.agentName = e.AgentName
		}
		if e.TeamName != "" {
			entry.teamName = e.TeamName
		}

		ts, _ := time.Parse(time.RFC3339Nano, e.Timestamp)
		if !ts.IsZero() {
			if entry.firstActivity.IsZero() || ts.Before(entry.firstActivity) {
				entry.firstActivity = ts
			}
			if ts.After(entry.lastActivity) {
				entry.lastActivity = ts
			}
		}

		entry.lastEntryType = e.Type
		entry.lastEntryIsError = e.IsAPIErrorMessage || hasClaudeError(e.Error) || e.Type == "error"

		if e.Type == "user" {
			entry.lastAssistantHasPendingTools = false
			if entry.firstUser == "" && e.Message != nil {
				entry.firstUser = extractClaudeUserText(e.Message.Content)
			}
		}

		if e.Type == "assistant" && e.Message != nil {
			msg := e.Message
			var turn *claudeTurn
			if msg.ID != "" {
				turn = entry.turnByMsgID[msg.ID]
			}
			if turn == nil {
				turn = &claudeTurn{msgID: msg.ID}
				entry.turns = append(entry.turns, turn)
				if msg.ID != "" {
					entry.turnByMsgID[msg.ID] = turn
				}
			}
			if msg.Model != "" {
				turn.model = msg.Model
			}
			if msg.StopReason != "" {
				turn.stopReason = msg.StopReason
				entry.lastAssistantStopReason = msg.StopReason
			}
			if !ts.IsZero() {
				turn.ts = ts
			}
			if msg.Usage != nil {
				turn.usage = mergeClaudeUsage(turn.usage, *msg.Usage)
			}

			for _, block := range extractClaudeContentBlocks(msg.Content) {
				if block.Type != "tool_use" {
					continue
				}
				if block.ID != "" {
					if entry.seenToolIDs[block.ID] {
						continue
					}
					entry.seenToolIDs[block.ID] = true
				}
				toolTS := ts
				if toolTS.IsZero() {
					toolTS = turn.ts
				}
				turn.tools = append(turn.tools, claudeTurnTool{
					id:    block.ID,
					name:  block.Name,
					input: block.Input,
					ts:    toolTS,
				})
				entry.lastAssistantHasPendingTools = true
			}

			if msg.StopReason == "end_turn" {
				entry.lastAssistantHasPendingTools = false
			} else if msg.StopReason == "tool_use" {
				entry.lastAssistantHasPendingTools = true
			}
		}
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
		cache.storeClaude(path, entry)
	}

	return buildClaudeParsedSession(entry, path, claudeDir, mtime, now, since, buckets, bucketWidth, thresholds)
}

func buildClaudeParsedSession(
	entry *claudeTailEntry,
	path, claudeDir string,
	modTime, now, since time.Time,
	buckets []int,
	bucketWidth time.Duration,
	thresholds stateThresholds,
) (claudeParsedSession, bool) {
	sess := claudeParsedSession{
		summary: AgentSummary{
			ID:             entry.sessionID,
			State:          StateIdle,
			FirstActivity:  entry.firstActivity,
			LastActivity:   entry.lastActivity,
			TranscriptPath: path,
			ByteOffset:     entry.cursor.ByteOffset,
			LastGrowthAt:   entry.cursor.LastGrowthAt,
		},
		sessionID: entry.sessionID,
		cwd:       entry.cwd,
		agentName: entry.agentName,
		teamName:  entry.teamName,
		firstUser: entry.firstUser,
		buckets:   buckets,
		modTime:   modTime,
	}

	if sess.summary.LastActivity.IsZero() && !modTime.IsZero() {
		sess.summary.LastActivity = modTime
	}
	if !since.IsZero() && sess.summary.LastActivity.Before(since) {
		return claudeParsedSession{}, false
	}

	totalSpan := time.Duration(len(buckets)) * bucketWidth
	windowStart := now.Add(-totalSpan)

	for _, turn := range entry.turns {
		sess.summary.Turns++
		if turn.model != "" {
			sess.summary.Model = turn.model
		}

		uncachedIn := turn.usage.InputTokens + turn.usage.CacheCreationInputTokens
		turnCtx := uncachedIn + turn.usage.CacheReadInputTokens
		if turnCtx > 0 {
			sess.summary.LastContextTokens = turnCtx
			if turnCtx > sess.summary.MaxContextTokens {
				sess.summary.MaxContextTokens = turnCtx
			}
		}
		if uncachedIn > 0 {
			sess.summary.LastInputTokens = uncachedIn
		}
		sess.summary.InputTokens += uncachedIn
		sess.summary.CacheReadTokens += turn.usage.CacheReadInputTokens
		sess.summary.OutputTokens += turn.usage.OutputTokens
		sess.summary.TurnCacheSamples = AppendTurnCacheSample(sess.summary.TurnCacheSamples, TurnCacheSample{
			InputTokens:     uncachedIn,
			CacheReadTokens: turn.usage.CacheReadInputTokens,
		})

		if len(buckets) > 0 && bucketWidth > 0 && !turn.ts.IsZero() && !turn.ts.Before(windowStart) && !turn.ts.After(now) {
			idx := int(turn.ts.Sub(windowStart) / bucketWidth)
			if idx >= 0 && idx < len(buckets) {
				buckets[idx] += 1 + len(turn.tools)
			}
		}

		for _, tc := range turn.tools {
			sess.summary.ToolCalls++
			if isClaudeEditTool(tc.name) {
				if target := extractClaudeToolPath(tc.input); isClaudeRepoEditPath(target, claudeDir, sess.cwd) {
					sess.summary.RepoEdits++
				}
			}
			desc := summariseClaudeToolCall(tc.name, tc.input)
			sess.summary.LastAction = desc
			if !tc.ts.IsZero() {
				sess.events = append(sess.events, EventEntry{
					Time:    tc.ts,
					Agent:   sess.sessionID,
					Summary: desc,
				})
			}
		}
	}

	sess.summary.State = deriveClaudeState(now, sess.summary.LastActivity, entry.lastEntryType, entry.lastEntryIsError, entry.lastAssistantStopReason, entry.lastAssistantHasPendingTools, thresholds)
	sess.summary.ActivityBuckets = sess.buckets
	return sess, true
}

func deriveClaudeState(
	now, lastActivity time.Time,
	lastEntryType string,
	lastEntryIsError bool,
	lastAssistantStopReason string,
	lastAssistantHasPendingTools bool,
	thresholds stateThresholds,
) AgentState {
	age := now.Sub(lastActivity)
	switch {
	case lastEntryIsError:
		return StateError
	case lastEntryType == "user" && age < thresholds.workingUserTTL:
		return StateWorking
	case lastEntryType == "assistant" && (lastAssistantStopReason == "tool_use" || lastAssistantHasPendingTools) && age < thresholds.workingToolTTL:
		return StateWorking
	case lastEntryType == "assistant" && (lastAssistantStopReason == "end_turn" || !lastAssistantHasPendingTools) && age < thresholds.waitingTTL:
		return StateWaiting
	default:
		return StateIdle
	}
}

func mergeClaudeUsage(prev, next claudeUsage) claudeUsage {
	if next.InputTokens > prev.InputTokens {
		prev.InputTokens = next.InputTokens
	}
	if next.CacheCreationInputTokens > prev.CacheCreationInputTokens {
		prev.CacheCreationInputTokens = next.CacheCreationInputTokens
	}
	if next.CacheReadInputTokens > prev.CacheReadInputTokens {
		prev.CacheReadInputTokens = next.CacheReadInputTokens
	}
	if next.OutputTokens > prev.OutputTokens {
		prev.OutputTokens = next.OutputTokens
	}
	return prev
}

func hasClaudeError(raw json.RawMessage) bool {
	s := strings.TrimSpace(string(raw))
	return s != "" && s != "null" && s != `""` && s != "false"
}

func extractClaudeUserText(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return ""
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err == nil {
			return s
		}
		return ""
	}
	for _, b := range extractClaudeContentBlocks(raw) {
		if b.Type == "text" && strings.TrimSpace(b.Text) != "" {
			return b.Text
		}
	}
	return ""
}

func extractClaudeContentBlocks(raw json.RawMessage) []claudeContentBlock {
	trimmed := strings.TrimSpace(string(raw))
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return nil
	}
	var blocks []claudeContentBlock
	if err := json.Unmarshal(raw, &blocks); err != nil {
		return nil
	}
	return blocks
}

func isClaudeEditTool(name string) bool {
	switch name {
	case "Edit", "Write", "MultiEdit", "NotebookEdit":
		return true
	default:
		return false
	}
}

func isClaudeRepoEditPath(targetPath, claudeDir, workdir string) bool {
	if strings.TrimSpace(targetPath) == "" {
		return false
	}
	clean := filepath.Clean(targetPath)
	if claudeDir != "" {
		cleanClaude := filepath.Clean(claudeDir)
		if clean == cleanClaude || strings.HasPrefix(clean, cleanClaude+string(filepath.Separator)) {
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

func extractClaudeToolPath(raw json.RawMessage) string {
	var fields map[string]any
	if len(raw) == 0 || json.Unmarshal(raw, &fields) != nil {
		return ""
	}
	for _, key := range []string{"file_path", "notebook_path", "path"} {
		if v, ok := fields[key].(string); ok && v != "" {
			return v
		}
	}
	return ""
}

func summariseClaudeToolCall(name string, raw json.RawMessage) string {
	var fields map[string]any
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &fields)
	}
	switch name {
	case "Bash":
		if desc, ok := fields["description"].(string); ok && desc != "" {
			return "cmd: " + truncate(desc, 40)
		}
		if cmd, ok := fields["command"].(string); ok && cmd != "" {
			return "cmd: " + truncate(cmd, 28)
		}
	case "Edit", "Write", "MultiEdit", "Read", "NotebookEdit":
		if p := extractClaudeToolPath(raw); p != "" {
			return name + ": " + filepath.Base(p)
		}
	case "Grep", "Glob":
		if pat, ok := fields["pattern"].(string); ok && pat != "" {
			return name + ": " + truncate(pat, 28)
		}
	}
	return name
}
