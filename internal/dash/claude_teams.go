package dash

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// claudeFlexTime unmarshals timestamps encoded as either RFC3339/RFC3339Nano
// strings or Unix epoch milliseconds (numeric or numeric string).
type claudeFlexTime struct {
	time.Time
}

func (t *claudeFlexTime) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		t.Time = time.Time{}
		return nil
	}
	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(data, &s); err != nil {
			return nil
		}
		s = strings.TrimSpace(s)
		if s == "" {
			t.Time = time.Time{}
			return nil
		}
		if parsed, err := time.Parse(time.RFC3339Nano, s); err == nil {
			t.Time = parsed
			return nil
		}
		if parsed, err := time.Parse(time.RFC3339, s); err == nil {
			t.Time = parsed
			return nil
		}
		if ms, err := strconv.ParseFloat(s, 64); err == nil && ms > 0 {
			t.Time = time.UnixMilli(int64(ms))
			return nil
		}
		t.Time = time.Time{}
		return nil
	}
	var ms float64
	if err := json.Unmarshal(data, &ms); err == nil && ms > 0 {
		t.Time = time.UnixMilli(int64(ms))
		return nil
	}
	t.Time = time.Time{}
	return nil
}

// claudeFlexString unmarshals either a JSON string or JSON number as a string.
type claudeFlexString string

func (s *claudeFlexString) UnmarshalJSON(data []byte) error {
	trimmed := strings.TrimSpace(string(data))
	if trimmed == "" || trimmed == "null" {
		*s = ""
		return nil
	}
	if trimmed[0] == '"' {
		var v string
		if err := json.Unmarshal(data, &v); err == nil {
			*s = claudeFlexString(v)
			return nil
		}
		return nil
	}
	*s = claudeFlexString(trimmed)
	return nil
}

type claudeTeamConfig struct {
	Name          string             `json:"name"`
	Description   string             `json:"description"`
	CreatedAt     claudeFlexTime     `json:"createdAt"`
	LeadAgentID   string             `json:"leadAgentId"`
	LeadSessionID string             `json:"leadSessionId"`
	Members       []claudeTeamMember `json:"members"`
}

type claudeTeamMember struct {
	AgentID   string         `json:"agentId"`
	Name      string         `json:"name"`
	AgentType string         `json:"agentType"`
	Model     string         `json:"model"`
	JoinedAt  claudeFlexTime `json:"joinedAt"`
	Cwd       string         `json:"cwd"`
	SessionID string         `json:"sessionId"`
	IsActive  *bool          `json:"isActive"`
	Status    string         `json:"status"`
}

type claudeTask struct {
	ID          claudeFlexString `json:"id"`
	Subject     string           `json:"subject"`
	Description string           `json:"description"`
	ActiveForm  string           `json:"activeForm"`
	Status      string           `json:"status"`
	Owner       string           `json:"owner"`
}

type claudeInboxMessage struct {
	From      string         `json:"from"`
	Text      string         `json:"text"`
	Summary   string         `json:"summary"`
	Timestamp claudeFlexTime `json:"timestamp"`
	Read      bool           `json:"read"`
}

type claudeTeamMeta struct {
	TeamID          string
	Config          claudeTeamConfig
	ActivityTime    time.Time
	BoardHead        int
	BoardPosts       []BoardPost
	LastPostByAgent  map[string]string
	UnreadByAgent    map[string]int
	ActiveEscalation *EscalationAlert
	TaskByOwner      map[string]string
	FallbackGoal     string
}

func loadPrimaryClaudeTeam(
	claudeDir, workdir string,
	initialSessions []claudeParsedSession,
	maxBoardPosts int,
) (claudeTeamMeta, bool) {
	teamsDir := filepath.Join(claudeDir, "teams")
	entries, err := os.ReadDir(teamsDir)
	if err != nil {
		return claudeTeamMeta{}, false
	}

	sessionIDs := make(map[string]time.Time, len(initialSessions))
	for _, s := range initialSessions {
		if s.sessionID != "" {
			sessionIDs[s.sessionID] = s.modTime
		}
	}

	var candidates []claudeTeamMeta
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		teamID := e.Name()
		cfgPath := filepath.Join(teamsDir, teamID, "config.json")
		info, err := os.Stat(cfgPath)
		if err != nil || info.IsDir() {
			continue
		}
		raw, err := os.ReadFile(cfgPath)
		if err != nil {
			continue
		}
		var cfg claudeTeamConfig
		if err := json.Unmarshal(raw, &cfg); err != nil {
			continue
		}
		if len(cfg.Members) == 0 && strings.TrimSpace(cfg.Name) == "" {
			continue
		}
		if strings.TrimSpace(workdir) != "" && !claudeTeamMatchesWorkdir(cfg, workdir, sessionIDs) {
			continue
		}

		actTime := info.ModTime()
		if t := latestDirModTime(filepath.Join(teamsDir, teamID, "inboxes")); t.After(actTime) {
			actTime = t
		}
		if t := latestDirModTime(filepath.Join(claudeDir, "tasks", teamID)); t.After(actTime) {
			actTime = t
		}
		if cfg.LeadSessionID != "" {
			if t, ok := sessionIDs[cfg.LeadSessionID]; ok && t.After(actTime) {
				actTime = t
			}
		}
		for _, m := range cfg.Members {
			if m.SessionID != "" {
				if t, ok := sessionIDs[m.SessionID]; ok && t.After(actTime) {
					actTime = t
				}
			}
		}

		candidates = append(candidates, claudeTeamMeta{
			TeamID:       teamID,
			Config:       cfg,
			ActivityTime: actTime,
		})
	}

	if len(candidates) == 0 {
		return claudeTeamMeta{}, false
	}

	sort.Slice(candidates, func(i, j int) bool {
		if !candidates[i].ActivityTime.Equal(candidates[j].ActivityTime) {
			return candidates[i].ActivityTime.After(candidates[j].ActivityTime)
		}
		return candidates[i].TeamID < candidates[j].TeamID
	})

	primary := candidates[0]
	primary.TaskByOwner, primary.FallbackGoal = loadClaudeTeamTasks(filepath.Join(claudeDir, "tasks", primary.TeamID))
	primary.BoardHead, primary.BoardPosts, primary.LastPostByAgent, primary.UnreadByAgent, primary.ActiveEscalation =
		loadClaudeTeamInboxes(filepath.Join(teamsDir, primary.TeamID, "inboxes"), maxBoardPosts)

	return primary, true
}

func claudeTeamMatchesWorkdir(cfg claudeTeamConfig, workdir string, sessionIDs map[string]time.Time) bool {
	cleanWorkdir := filepath.Clean(workdir)
	if cfg.LeadSessionID != "" {
		if _, ok := sessionIDs[cfg.LeadSessionID]; ok {
			return true
		}
	}
	for _, m := range cfg.Members {
		if m.SessionID != "" {
			if _, ok := sessionIDs[m.SessionID]; ok {
				return true
			}
		}
		if strings.TrimSpace(m.Cwd) == "" {
			continue
		}
		cleanMember := filepath.Clean(m.Cwd)
		if cleanMember == cleanWorkdir || strings.HasPrefix(cleanMember, cleanWorkdir+string(filepath.Separator)) {
			return true
		}
	}
	return false
}

func latestDirModTime(dir string) time.Time {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return time.Time{}
	}
	var latest time.Time
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		if info, err := e.Info(); err == nil && info.ModTime().After(latest) {
			latest = info.ModTime()
		}
	}
	return latest
}

func loadClaudeTeamTasks(tasksDir string) (map[string]string, string) {
	entries, err := os.ReadDir(tasksDir)
	if err != nil {
		return nil, ""
	}
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].Name() < entries[j].Name()
	})

	var tasks []claudeTask
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(tasksDir, e.Name()))
		if err != nil {
			continue
		}
		var task claudeTask
		if err := json.Unmarshal(raw, &task); err != nil {
			continue
		}
		tasks = append(tasks, task)
	}

	sort.SliceStable(tasks, func(i, j int) bool {
		return string(tasks[i].ID) < string(tasks[j].ID)
	})

	inProgress := make(map[string]string)
	pending := make(map[string]string)
	var fallbackGoal string

	for _, t := range tasks {
		status := strings.ToLower(strings.TrimSpace(t.Status))
		subj := strings.TrimSpace(t.Subject)
		if fallbackGoal == "" && status != "completed" && subj != "" {
			fallbackGoal = subj
		}
		owner := strings.ToLower(strings.TrimSpace(t.Owner))
		if owner == "" {
			continue
		}
		switch status {
		case "in_progress":
			if _, exists := inProgress[owner]; !exists {
				label := strings.TrimSpace(t.ActiveForm)
				if label == "" {
					label = subj
				}
				if label != "" {
					inProgress[owner] = label
				}
			}
		case "pending":
			if _, exists := pending[owner]; !exists && subj != "" {
				pending[owner] = subj
			}
		}
	}

	out := make(map[string]string, len(pending)+len(inProgress))
	for owner, subj := range pending {
		out[owner] = subj
	}
	for owner, label := range inProgress {
		out[owner] = label
	}
	return out, fallbackGoal
}

func loadClaudeTeamInboxes(inboxesDir string, maxPosts int) (int, []BoardPost, map[string]string, map[string]int, *EscalationAlert) {
	if maxPosts <= 0 {
		maxPosts = 3
	}
	entries, err := os.ReadDir(inboxesDir)
	if err != nil {
		return 0, nil, nil, nil, nil
	}
	sort.Slice(entries, func(i, j int) bool {
		return entries[i].Name() < entries[j].Name()
	})

	unreadByAgent := make(map[string]int)
	seenBroadcast := make(map[string]bool)
	var posts []BoardPost

	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		agentStem := strings.ToLower(strings.TrimSuffix(e.Name(), ".json"))
		raw, err := os.ReadFile(filepath.Join(inboxesDir, e.Name()))
		if err != nil {
			continue
		}
		var msgs []claudeInboxMessage
		if err := json.Unmarshal(raw, &msgs); err != nil {
			continue
		}

		for _, msg := range msgs {
			summary, skip := parseClaudeInboxMessage(msg)
			if skip {
				continue
			}
			if !msg.Read {
				unreadByAgent[agentStem]++
			}

			tsKey := ""
			if !msg.Timestamp.IsZero() {
				tsKey = msg.Timestamp.UTC().Format(time.RFC3339Nano)
			}
			dedupKey := strings.TrimSpace(msg.From) + "\x00" + tsKey + "\x00" + strings.TrimSpace(msg.Text)
			if seenBroadcast[dedupKey] {
				continue
			}
			seenBroadcast[dedupKey] = true

			if summary == "" {
				continue
			}
			posts = append(posts, BoardPost{
				Time:    msg.Timestamp.Time,
				Agent:   strings.TrimSpace(msg.From),
				Summary: summary,
			})
		}
	}

	if len(posts) == 0 {
		return 0, nil, nil, unreadByAgent, nil
	}

	sort.SliceStable(posts, func(i, j int) bool {
		if !posts[i].Time.Equal(posts[j].Time) {
			return posts[i].Time.Before(posts[j].Time)
		}
		if posts[i].Agent != posts[j].Agent {
			return posts[i].Agent < posts[j].Agent
		}
		return posts[i].Summary < posts[j].Summary
	})

	head := len(posts)
	for i := range posts {
		posts[i].Seq = i + 1
	}

	// Reverse to newest-first, matching loadSwarmBoard semantics.
	for i, j := 0, len(posts)-1; i < j; i, j = i+1, j-1 {
		posts[i], posts[j] = posts[j], posts[i]
	}

	lastPostByAgent := make(map[string]string)
	for _, p := range posts {
		key := strings.ToLower(strings.TrimSpace(p.Agent))
		if key != "" && p.Summary != "" {
			if _, exists := lastPostByAgent[key]; !exists {
				lastPostByAgent[key] = p.Summary
			}
		}
	}

	activeEsc := DetectActiveEscalation(posts)
	if len(posts) > maxPosts {
		posts = posts[:maxPosts]
	}
	return head, posts, lastPostByAgent, unreadByAgent, activeEsc
}

func parseClaudeInboxMessage(msg claudeInboxMessage) (summary string, skip bool) {
	trimmed := strings.TrimSpace(msg.Text)
	if strings.HasPrefix(trimmed, "{") {
		var obj map[string]any
		if err := json.Unmarshal([]byte(trimmed), &obj); err == nil {
			if msgType, _ := obj["type"].(string); msgType != "" {
				switch msgType {
				case "idle_notification":
					return "", true
				case "shutdown_request":
					if s := firstLineSummary(msg.Summary); s != "" {
						return s, false
					}
					if reason, _ := obj["reason"].(string); strings.TrimSpace(reason) != "" {
						return "shutdown request: " + firstLineSummary(reason), false
					}
					return "shutdown requested", false
				case "shutdown_approved":
					if s := firstLineSummary(msg.Summary); s != "" {
						return s, false
					}
					return "shutdown approved", false
				}
			}
		}
	}

	if s := firstLineSummary(msg.Text); s != "" {
		return s, false
	}
	return firstLineSummary(msg.Summary), false
}

func discoverClaudeMemberTranscripts(
	claudeDir, workdir string,
	team claudeTeamMeta,
	since time.Time,
	now time.Time,
	buckets int,
	bucketWidth time.Duration,
	existingPaths []string,
) []claudeParsedSession {
	seenPaths := make(map[string]bool, len(existingPaths))
	for _, p := range existingPaths {
		seenPaths[filepath.Clean(p)] = true
	}

	seenDirs := make(map[string]bool)
	if strings.TrimSpace(workdir) != "" {
		if enc := EncodeClaudeProjectPath(workdir); enc != "" {
			seenDirs[enc] = true
		}
	}

	var extraPaths []string
	projectsRoot := filepath.Join(claudeDir, "projects")
	for _, m := range team.Config.Members {
		enc := EncodeClaudeProjectPath(m.Cwd)
		if enc == "" || seenDirs[enc] {
			continue
		}
		seenDirs[enc] = true
		for _, p := range listClaudeTranscriptFiles(filepath.Join(projectsRoot, enc), since) {
			cleanP := filepath.Clean(p)
			if seenPaths[cleanP] {
				continue
			}
			seenPaths[cleanP] = true
			extraPaths = append(extraPaths, p)
		}
	}

	var extra []claudeParsedSession
	for _, p := range extraPaths {
		sessBuckets := make([]int, buckets)
		if sess, ok := parseClaudeTranscript(p, claudeDir, now, since, sessBuckets, bucketWidth); ok {
			extra = append(extra, sess)
		}
	}
	return extra
}

func isClaudeTeamLead(m claudeTeamMember, cfg claudeTeamConfig) bool {
	if cfg.LeadAgentID != "" && m.AgentID == cfg.LeadAgentID {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(m.Name), "team-lead") ||
		strings.EqualFold(strings.TrimSpace(m.AgentType), "team-lead")
}

func populateClaudeTeamSnapshot(
	snap *Snapshot,
	team claudeTeamMeta,
	sessions []claudeParsedSession,
	workdir string,
	maxEvents int,
) {
	snap.SwarmTitle = strings.TrimSpace(team.Config.Name)
	if snap.SwarmTitle == "" {
		snap.SwarmTitle = team.TeamID
	}
	snap.SwarmGoal = strings.TrimSpace(team.Config.Description)
	if snap.SwarmGoal == "" {
		snap.SwarmGoal = team.FallbackGoal
	}
	snap.BoardHead = team.BoardHead
	snap.BoardPosts = team.BoardPosts
	snap.ActiveEscalation = team.ActiveEscalation

	matched := matchClaudeTeamMembers(team, sessions)
	usedSess := make([]bool, len(sessions))
	for _, idx := range matched {
		if idx >= 0 {
			usedSess[idx] = true
		}
	}

	leadCwd := resolveClaudeLeadCwd(team.Config, sessions, matched, workdir)
	var allEvents []EventEntry

	for i, m := range team.Config.Members {
		isLead := isClaudeTeamLead(m, team.Config)
		hasTranscript := matched[i] >= 0

		var a AgentSummary
		if hasTranscript {
			sess := sessions[matched[i]]
			a = sess.summary
			addBuckets(snap.ActivityBuckets, sess.buckets)
			allEvents = append(allEvents, sess.events...)
		} else {
			a = AgentSummary{
				ID: m.AgentID,
			}
			if a.ID == "" {
				a.ID = m.Name
			}
		}

		if a.Model == "" {
			a.Model = strings.TrimSpace(m.Model)
		}

		if isLead {
			a.Role = "chief"
			a.Name = "Chief of Staff"
		} else if isCTOName(m.Name) {
			a.Role = "cto"
			a.Name = m.Name
		} else {
			a.Role = "worker"
			a.Name = m.Name
		}

		a.State = deriveClaudeTeamMemberState(m, a.State, hasTranscript)

		if a.Role == "worker" && strings.TrimSpace(m.Cwd) != "" && leadCwd != "" {
			if filepath.Clean(m.Cwd) == filepath.Clean(leadCwd) {
				a.WorkspaceMode = "inherit"
			} else {
				a.WorkspaceMode = "worktree"
			}
		}

		nameKey := strings.ToLower(strings.TrimSpace(m.Name))
		if task := team.TaskByOwner[nameKey]; task != "" {
			a.Task = task
		} else if a.Task == "" && hasTranscript && sessions[matched[i]].firstUser != "" {
			a.Task = cleanClaudeTask(sessions[matched[i]].firstUser)
		}

		if lp := team.LastPostByAgent[nameKey]; lp != "" {
			a.LastBoardPost = lp
		}
		if a.State != StateKilled {
			a.UnreadBoard = team.UnreadByAgent[nameKey]
		}

		recordAgent(snap, a)
	}

	for i, sess := range sessions {
		if usedSess[i] {
			continue
		}
		snap.ExternalSessions++
		if sess.summary.State == StateWorking || sess.summary.State == StateWaiting {
			snap.ExternalActive++
		}
	}

	sortClaudeSnapshotAgents(snap.Agents)
	snap.RecentEvents = finaliseClaudeEvents(allEvents, snap.Agents, maxEvents)
}

func matchClaudeTeamMembers(team claudeTeamMeta, sessions []claudeParsedSession) []int {
	matched := make([]int, len(team.Config.Members))
	for i := range matched {
		matched[i] = -1
	}
	used := make([]bool, len(sessions))

	// Pass 1: exact sessionId match.
	for i, m := range team.Config.Members {
		sid := strings.TrimSpace(m.SessionID)
		if sid == "" && isClaudeTeamLead(m, team.Config) {
			sid = strings.TrimSpace(team.Config.LeadSessionID)
		}
		if sid == "" {
			continue
		}
		for j, s := range sessions {
			if !used[j] && s.sessionID == sid {
				matched[i] = j
				used[j] = true
				break
			}
		}
	}

	// Pass 2: exact agentName match (case-insensitive), matching teamName if present.
	for i, m := range team.Config.Members {
		if matched[i] >= 0 {
			continue
		}
		mName := strings.TrimSpace(m.Name)
		if mName == "" {
			continue
		}
		for j, s := range sessions {
			if used[j] || !strings.EqualFold(strings.TrimSpace(s.agentName), mName) {
				continue
			}
			if s.teamName != "" &&
				!strings.EqualFold(s.teamName, team.Config.Name) &&
				!strings.EqualFold(s.teamName, team.TeamID) {
				continue
			}
			matched[i] = j
			used[j] = true
			break
		}
	}

	// Pass 3: unique cwd match when only one unmatched session exists for that cwd.
	for i, m := range team.Config.Members {
		if matched[i] >= 0 || strings.TrimSpace(m.Cwd) == "" {
			continue
		}
		cleanCwd := filepath.Clean(m.Cwd)
		candidate := -1
		count := 0
		for j, s := range sessions {
			if used[j] || strings.TrimSpace(s.cwd) == "" {
				continue
			}
			if filepath.Clean(s.cwd) == cleanCwd {
				candidate = j
				count++
			}
		}
		if count == 1 {
			matched[i] = candidate
			used[candidate] = true
		}
	}

	return matched
}

func resolveClaudeLeadCwd(
	cfg claudeTeamConfig,
	sessions []claudeParsedSession,
	matched []int,
	workdir string,
) string {
	for i, m := range cfg.Members {
		if !isClaudeTeamLead(m, cfg) {
			continue
		}
		if strings.TrimSpace(m.Cwd) != "" {
			return filepath.Clean(m.Cwd)
		}
		if matched[i] >= 0 && strings.TrimSpace(sessions[matched[i]].cwd) != "" {
			return filepath.Clean(sessions[matched[i]].cwd)
		}
	}
	if strings.TrimSpace(workdir) != "" {
		return filepath.Clean(workdir)
	}
	return ""
}

func deriveClaudeTeamMemberState(m claudeTeamMember, transcriptState AgentState, hasTranscript bool) AgentState {
	status := strings.ToLower(strings.TrimSpace(m.Status))
	if status == "shutdown" || status == "killed" {
		return StateKilled
	}
	if hasTranscript {
		if m.IsActive != nil && *m.IsActive && transcriptState == StateIdle {
			return StateWaiting
		}
		return transcriptState
	}
	if m.IsActive != nil && *m.IsActive {
		return StateWaiting
	}
	return StateIdle
}
