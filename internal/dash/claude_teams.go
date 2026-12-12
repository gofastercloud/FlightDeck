package dash

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/telemetry"
)

type claudeFlexTime = telemetry.ClaudeFlexTime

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

type claudeTeamConfig = telemetry.ClaudeTeamConfig

type claudeTeamMember = telemetry.ClaudeTeamMember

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
	TeamID           string
	Config           claudeTeamConfig
	ActivityTime     time.Time
	BoardHead        int
	BoardPosts       []BoardPost
	LastPostByAgent  map[string]string
	UnreadByAgent    map[string]int
	ActiveEscalation *EscalationAlert
	TaskByOwner      map[string]string
	FallbackGoal     string
}

func loadPrimaryClaudeTeam(claudeDir, workdir string, initialSessions []claudeParsedSession, maxBoardPosts int) (claudeTeamMeta, bool) {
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
		teamDir := filepath.Join(teamsDir, teamID)
		info, err := os.Stat(filepath.Join(teamDir, "config.json"))
		if err != nil || info.IsDir() {
			continue
		}
		cfg, err := telemetry.LoadClaudeTeam(teamDir)
		if err != nil || (len(cfg.Members) == 0 && strings.TrimSpace(cfg.Name) == "") ||
			(strings.TrimSpace(workdir) != "" && !claudeTeamMatchesWorkdir(cfg, workdir, sessionIDs)) {
			continue
		}

		actTime := info.ModTime()
		for _, t := range []time.Time{
			latestDirModTime(filepath.Join(teamsDir, teamID, "inboxes")),
			latestDirModTime(filepath.Join(claudeDir, "tasks", teamID)),
			sessionIDs[cfg.LeadSessionID],
		} {
			if t.After(actTime) {
				actTime = t
			}
		}
		for _, m := range cfg.Members {
			if t := sessionIDs[m.SessionID]; t.After(actTime) {
				actTime = t
			}
		}
		candidates = append(candidates, claudeTeamMeta{TeamID: teamID, Config: cfg, ActivityTime: actTime})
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

func forEachJSONFile(dir string, sorted bool, fn func(stem string, raw []byte)) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	if sorted {
		sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	}
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		if raw, err := os.ReadFile(filepath.Join(dir, e.Name())); err == nil {
			fn(strings.TrimSuffix(e.Name(), ".json"), raw)
		}
	}
}

func claudeTeamMatchesWorkdir(cfg claudeTeamConfig, workdir string, sessionIDs map[string]time.Time) bool {
	cleanWorkdir := filepath.Clean(workdir)
	if _, ok := sessionIDs[cfg.LeadSessionID]; cfg.LeadSessionID != "" && ok {
		return true
	}
	for _, m := range cfg.Members {
		if _, ok := sessionIDs[m.SessionID]; m.SessionID != "" && ok {
			return true
		}
		if pathTouchesWorkdir(m.Cwd, cleanWorkdir) {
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
	var tasks []claudeTask
	forEachJSONFile(tasksDir, true, func(_ string, raw []byte) {
		var task claudeTask
		if json.Unmarshal(raw, &task) == nil {
			tasks = append(tasks, task)
		}
	})
	if len(tasks) == 0 {
		return nil, ""
	}
	sort.SliceStable(tasks, func(i, j int) bool { return string(tasks[i].ID) < string(tasks[j].ID) })

	inProgress, pending := make(map[string]string), make(map[string]string)
	var fallbackGoal string
	for _, t := range tasks {
		status, subj := strings.ToLower(strings.TrimSpace(t.Status)), strings.TrimSpace(t.Subject)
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
	for owner, label := range inProgress {
		pending[owner] = label
	}
	return pending, fallbackGoal
}

func loadClaudeTeamInboxes(inboxesDir string, maxPosts int) (int, []BoardPost, map[string]string, map[string]int, *EscalationAlert) {
	if maxPosts <= 0 {
		maxPosts = 3
	}
	unreadByAgent := make(map[string]int)
	seenBroadcast := make(map[string]bool)
	var posts []BoardPost

	forEachJSONFile(inboxesDir, true, func(stem string, raw []byte) {
		var msgs []claudeInboxMessage
		if json.Unmarshal(raw, &msgs) != nil {
			return
		}
		agentStem := strings.ToLower(stem)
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
			if seenBroadcast[dedupKey] || summary == "" {
				seenBroadcast[dedupKey] = true
				continue
			}
			seenBroadcast[dedupKey] = true
			posts = append(posts, BoardPost{Time: msg.Timestamp.Time, Agent: strings.TrimSpace(msg.From), Summary: summary})
		}
	})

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
	for i, j := 0, len(posts)-1; i < j; i, j = i+1, j-1 {
		posts[i], posts[j] = posts[j], posts[i]
	}

	lastPostByAgent := make(map[string]string)
	for _, p := range posts {
		key := strings.ToLower(strings.TrimSpace(p.Agent))
		if key != "" && p.Summary != "" && lastPostByAgent[key] == "" {
			lastPostByAgent[key] = p.Summary
		}
	}
	activeEsc := DetectActiveEscalation(posts)
	if len(posts) > maxPosts {
		posts = posts[:maxPosts]
	}
	return head, posts, lastPostByAgent, unreadByAgent, activeEsc
}

func parseClaudeInboxMessage(msg claudeInboxMessage) (summary string, skip bool) {
	if trimmed := strings.TrimSpace(msg.Text); strings.HasPrefix(trimmed, "{") {
		var obj map[string]any
		if json.Unmarshal([]byte(trimmed), &obj) == nil {
			switch msgType, _ := obj["type"].(string); msgType {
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
	if s := firstLineSummary(msg.Text); s != "" {
		return s, false
	}
	return firstLineSummary(msg.Summary), false
}

func discoverClaudeMemberTranscripts(
	claudeDir, workdir string,
	team claudeTeamMeta,
	since, now time.Time,
	buckets int,
	bucketWidth time.Duration,
	existingPaths []string,
) []claudeParsedSession {
	seenPaths := make(map[string]bool, len(existingPaths))
	for _, p := range existingPaths {
		seenPaths[filepath.Clean(p)] = true
	}
	seenDirs := map[string]bool{}
	if enc := EncodeClaudeProjectPath(workdir); enc != "" {
		seenDirs[enc] = true
	}
	var extra []claudeParsedSession
	for _, m := range team.Config.Members {
		enc := EncodeClaudeProjectPath(m.Cwd)
		if enc == "" || seenDirs[enc] {
			continue
		}
		seenDirs[enc] = true
		for _, p := range discoverClaudeTranscripts(claudeDir, m.Cwd, since) {
			if cleanP := filepath.Clean(p); !seenPaths[cleanP] {
				seenPaths[cleanP] = true
				if sess, ok := parseClaudeTranscript(p, claudeDir, now, since, make([]int, buckets), bucketWidth); ok {
					extra = append(extra, sess)
				}
			}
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

func populateClaudeTeamSnapshot(snap *Snapshot, team claudeTeamMeta, sessions []claudeParsedSession, workdir string, maxEvents int) {
	snap.SwarmTitle = strings.TrimSpace(team.Config.Name)
	if snap.SwarmTitle == "" {
		snap.SwarmTitle = team.TeamID
	}
	snap.SwarmGoal = strings.TrimSpace(team.Config.Description)
	if snap.SwarmGoal == "" {
		snap.SwarmGoal = team.FallbackGoal
	}
	snap.BoardHead, snap.BoardPosts, snap.ActiveEscalation = team.BoardHead, team.BoardPosts, team.ActiveEscalation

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
		isLead, hasTranscript := isClaudeTeamLead(m, team.Config), matched[i] >= 0
		a := AgentSummary{ID: m.AgentID}
		if a.ID == "" {
			a.ID = m.Name
		}
		if hasTranscript {
			sess := sessions[matched[i]]
			a = sess.summary
			addBuckets(snap.ActivityBuckets, sess.buckets)
			allEvents = append(allEvents, sess.events...)
		}
		if a.Model == "" {
			a.Model = strings.TrimSpace(m.Model)
		}

		a.Role, a.Name = "worker", m.Name
		if isLead {
			a.Role, a.Name = "chief", "Chief of Staff"
		} else if isCTOName(m.Name) {
			a.Role = "cto"
		}
		a.State = deriveClaudeTeamMemberState(m, a.State, hasTranscript)
		if a.Role == "worker" && strings.TrimSpace(m.Cwd) != "" && leadCwd != "" {
			a.WorkspaceMode = "worktree"
			if filepath.Clean(m.Cwd) == filepath.Clean(leadCwd) {
				a.WorkspaceMode = "inherit"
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
		if !usedSess[i] {
			countExternalSession(snap, sess.summary.State)
		}
	}
	sortSnapshotAgents(snap.Agents)
	snap.RecentEvents = finaliseSnapshotEvents(allEvents, snap.Agents, maxEvents)
}

func matchClaudeTeamMembers(team claudeTeamMeta, sessions []claudeParsedSession) []int {
	matched := make([]int, len(team.Config.Members))
	for i := range matched {
		matched[i] = -1
	}
	used := make([]bool, len(sessions))
	claim := func(i, j int) { matched[i], used[j] = j, true }

	for i, m := range team.Config.Members {
		sid := strings.TrimSpace(m.SessionID)
		if sid == "" && isClaudeTeamLead(m, team.Config) {
			sid = strings.TrimSpace(team.Config.LeadSessionID)
		}
		for j, s := range sessions {
			if sid != "" && !used[j] && s.sessionID == sid {
				claim(i, j)
				break
			}
		}
	}
	for i, m := range team.Config.Members {
		mName := strings.TrimSpace(m.Name)
		if matched[i] >= 0 || mName == "" {
			continue
		}
		for j, s := range sessions {
			if !used[j] && strings.EqualFold(strings.TrimSpace(s.agentName), mName) &&
				(s.teamName == "" || strings.EqualFold(s.teamName, team.Config.Name) || strings.EqualFold(s.teamName, team.TeamID)) {
				claim(i, j)
				break
			}
		}
	}
	for i, m := range team.Config.Members {
		if matched[i] >= 0 || strings.TrimSpace(m.Cwd) == "" {
			continue
		}
		cleanCwd, candidate, count := filepath.Clean(m.Cwd), -1, 0
		for j, s := range sessions {
			if !used[j] && strings.TrimSpace(s.cwd) != "" && filepath.Clean(s.cwd) == cleanCwd {
				candidate, count = j, count+1
			}
		}
		if count == 1 {
			claim(i, candidate)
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
