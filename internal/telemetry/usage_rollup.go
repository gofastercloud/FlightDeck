package telemetry

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/roles"
)

// TranscriptTurn is the unified per-turn telemetry record across Agy and Claude.
type TranscriptTurn struct {
	Timestamp        time.Time
	Model            string
	InputTokens      int64
	CachedTokens     int64
	OutputTokens     int64
	EstCostMicrosUSD int64
}

// ModelUsage aggregates token and cost totals for a single model.
type ModelUsage struct {
	Model            string
	Turns            int
	InputTokens      int64
	CachedTokens     int64
	OutputTokens     int64
	EstCostMicrosUSD int64
}

// RoleUsage aggregates token and cost totals for a canonical roles.Kind.
type RoleUsage struct {
	Role             roles.Kind
	Turns            int
	InputTokens      int64
	CachedTokens     int64
	OutputTokens     int64
	EstCostMicrosUSD int64
}

// SessionUsage records aggregated usage for a single attributed session.
type SessionUsage struct {
	SessionID        string
	Backend          TranscriptKind
	Role             roles.Kind
	Model            string
	InputTokens      int64
	CachedTokens     int64
	OutputTokens     int64
	EstCostMicrosUSD int64
	Turns            int
}

// UsageRollupOptions configures CollectTranscriptUsage.
type UsageRollupOptions struct {
	BrainDir                string
	ClaudeDir               string
	Workdirs                []string
	Since                   *time.Time
	LedgerSessionsWithUsage map[string]bool
	MinCacheHitPct          float64
	CacheDir                string
	Cache                   *DiskTranscriptCache
	OnParse                 func(path string)
}

// UsageRollupResult holds aggregated transcript usage, breakdowns, and alerts.
type UsageRollupResult struct {
	InputTokens          int64
	CachedTokens         int64
	OutputTokens         int64
	EstCostMicrosUSD     int64
	CacheHitPct          float64
	Sessions             []SessionUsage
	ByModel              map[string]*ModelUsage
	ByRole               map[roles.Kind]*RoleUsage
	CacheRegressionAlert *CacheRegressionAlert
}

// CollectTranscriptUsage aggregates time-windowed token usage, estimated cost,
// model/role breakdowns, and cache-regression alerts across Agy and Claude
// transcripts touching opts.Workdirs.
func CollectTranscriptUsage(opts UsageRollupOptions) UsageRollupResult {
	normWorkdirs := NormaliseWorkdirList(opts.Workdirs)
	if len(normWorkdirs) == 0 {
		return UsageRollupResult{}
	}
	minCachePct := opts.MinCacheHitPct
	if minCachePct <= 0 || minCachePct > 100 {
		minCachePct = DefaultCacheHitMinPct
	}

	cache := opts.Cache
	ownsCache := false
	if cache == nil && strings.TrimSpace(opts.CacheDir) != "" {
		cache = LoadDiskTranscriptCache(opts.CacheDir, opts.OnParse)
		ownsCache = true
	}

	res := UsageRollupResult{
		ByModel: make(map[string]*ModelUsage),
		ByRole:  make(map[roles.Kind]*RoleUsage),
	}
	norm := NewPathNormaliser()

	if strings.TrimSpace(opts.BrainDir) != "" {
		collectAgyRollup(opts.BrainDir, normWorkdirs, opts.Since, opts.LedgerSessionsWithUsage, minCachePct, cache, norm, &res)
	}
	if strings.TrimSpace(opts.ClaudeDir) != "" {
		collectClaudeRollup(opts.ClaudeDir, normWorkdirs, opts.Since, opts.LedgerSessionsWithUsage, minCachePct, cache, norm, &res)
	}
	if ownsCache && cache != nil {
		cache.PruneMissingAndSave()
	}

	res.CacheHitPct = CacheHitPct(res.InputTokens, res.CachedTokens)
	return res
}

func (r *UsageRollupResult) addSession(s SessionUsage, turns []TranscriptTurn, alert *CacheRegressionAlert) {
	r.InputTokens += s.InputTokens
	r.CachedTokens += s.CachedTokens
	r.OutputTokens += s.OutputTokens
	r.EstCostMicrosUSD += s.EstCostMicrosUSD
	r.Sessions = append(r.Sessions, s)
	r.CacheRegressionAlert = PickWorstCacheAlert(r.CacheRegressionAlert, alert)

	roleBucket := r.ByRole[s.Role]
	if roleBucket == nil {
		roleBucket = &RoleUsage{Role: s.Role}
		r.ByRole[s.Role] = roleBucket
	}
	roleBucket.Turns += s.Turns
	roleBucket.InputTokens += s.InputTokens
	roleBucket.CachedTokens += s.CachedTokens
	roleBucket.OutputTokens += s.OutputTokens
	roleBucket.EstCostMicrosUSD += s.EstCostMicrosUSD

	for _, t := range turns {
		m := t.Model
		if m == "" {
			m = "unknown"
		}
		mb := r.ByModel[m]
		if mb == nil {
			mb = &ModelUsage{Model: m}
			r.ByModel[m] = mb
		}
		mb.Turns++
		mb.InputTokens += t.InputTokens
		mb.CachedTokens += t.CachedTokens
		mb.OutputTokens += t.OutputTokens
		mb.EstCostMicrosUSD += t.EstCostMicrosUSD
	}
}

type agySwarmMemberRef struct {
	convID       string
	name         string
	rawRole      string
	defaultModel string
}

type parsedSessionResult struct {
	session SessionUsage
	turns   []TranscriptTurn
	alert   *CacheRegressionAlert
	touched bool
}

func collectAgyRollup(
	brainDir string,
	normWorkdirs []string,
	since *time.Time,
	ledgerSessions map[string]bool,
	minCachePct float64,
	cache *DiskTranscriptCache,
	norm *PathNormaliser,
	out *UsageRollupResult,
) {
	entries, err := os.ReadDir(brainDir)
	if err != nil {
		return
	}

	seenConvs := make(map[string]struct{})

	// Pass 1: Swarm runs via members.json. If any member workspace or tool call
	// touches normWorkdirs, attribute all in-window member turns to this repo.
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		coordID := entry.Name()
		membersPath := filepath.Join(brainDir, coordID, ".system_generated", "swarm", "members.json")
		raw, err := os.ReadFile(membersPath)
		if err != nil {
			continue
		}
		var mf SwarmMembersFile
		if json.Unmarshal(raw, &mf) != nil {
			continue
		}

		swarmTouched := false
		var members []agySwarmMemberRef
		hasCoord := false
		memberSeen := make(map[string]struct{})

		for name, m := range mf.Members {
			convID := strings.TrimSpace(m.ConversationID)
			if convID == "" && (name == "coordinator" || strings.EqualFold(m.Role, "coordinator")) {
				convID = coordID
			}
			if convID == coordID {
				hasCoord = true
			}
			if !swarmTouched && filepath.IsAbs(strings.TrimSpace(m.Workspace)) && NormPathTouchesAny(norm.Normalise(m.Workspace), normWorkdirs) {
				swarmTouched = true
			}
			if convID != "" {
				if _, ok := memberSeen[convID]; !ok {
					memberSeen[convID] = struct{}{}
					model := strings.TrimSpace(m.AppliedModel)
					if model == "" {
						model = strings.TrimSpace(m.Model)
					}
					members = append(members, agySwarmMemberRef{
						convID:       convID,
						name:         name,
						rawRole:      m.Role,
						defaultModel: model,
					})
				}
			}
		}
		if !hasCoord {
			if _, ok := memberSeen[coordID]; !ok {
				memberSeen[coordID] = struct{}{}
				members = append(members, agySwarmMemberRef{
					convID:  coordID,
					name:    "coordinator",
					rawRole: "coordinator",
				})
			}
		}

		var swarmResults []parsedSessionResult
		for _, m := range members {
			if _, already := seenConvs[m.convID]; already {
				continue
			}
			if ledgerSessions[m.convID] {
				seenConvs[m.convID] = struct{}{}
				continue
			}
			tPath := filepath.Join(brainDir, m.convID, ".system_generated", "logs", "transcript.jsonl")
			roleKind := roles.Classify(m.name, m.rawRole, "").Kind
			parsed := parseAgySessionForRollup(tPath, m.convID, m.defaultModel, roleKind, normWorkdirs, since, minCachePct, cache, norm)
			if parsed.touched {
				swarmTouched = true
			}
			swarmResults = append(swarmResults, parsed)
		}

		if swarmTouched {
			for _, m := range members {
				seenConvs[m.convID] = struct{}{}
			}
			for _, r := range swarmResults {
				if len(r.turns) > 0 {
					out.addSession(r.session, r.turns, r.alert)
				}
			}
		}
	}

	// Pass 2: Standalone agy sessions not already attributed via a swarm.
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		convID := entry.Name()
		if _, ok := seenConvs[convID]; ok || ledgerSessions[convID] {
			continue
		}
		tPath := filepath.Join(brainDir, convID, ".system_generated", "logs", "transcript.jsonl")
		parsed := parseAgySessionForRollup(tPath, convID, "", roles.KindCoS, normWorkdirs, since, minCachePct, cache, norm)
		if !parsed.touched || len(parsed.turns) == 0 {
			continue
		}
		out.addSession(parsed.session, parsed.turns, parsed.alert)
	}
}

func parseAgySessionForRollup(
	path, convID, defaultModel string,
	roleKind roles.Kind,
	normWorkdirs []string,
	since *time.Time,
	minCachePct float64,
	cache *DiskTranscriptCache,
	norm *PathNormaliser,
) parsedSessionResult {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return parsedSessionResult{}
	}
	if since != nil && !since.IsZero() && info.ModTime().Before(*since) {
		return parsedSessionResult{}
	}

	canonPath := filepath.Clean(path)
	mtimeNs := info.ModTime().UnixNano()
	size := info.Size()
	inode := FileInode(info)

	entry, hit := cache.Get(canonPath, KindAgy, mtimeNs, size)
	if !hit {
		var prevEntry CachedTranscriptEntry
		var startOffset int64
		if incEntry, incOffset, ok := cache.GetIncremental(canonPath, KindAgy, inode, size); ok {
			prevEntry = incEntry
			startOffset = incOffset
		}
		cache.NotifyParse(canonPath)
		sess, newOffset, err := ParseAgyTranscriptIncremental(canonPath, startOffset, nil)
		if err != nil {
			return parsedSessionResult{}
		}
		entry = mergeCachedAgyEntry(canonPath, mtimeNs, size, inode, newOffset, prevEntry, sess, norm)
		cache.Put(canonPath, entry)
	}

	var res parsedSessionResult
	for _, p := range entry.Paths {
		if NormPathTouchesAny(p, normWorkdirs) {
			res.touched = true
			break
		}
	}

	su := SessionUsage{
		SessionID: convID,
		Backend:   KindAgy,
		Role:      roleKind,
		Model:     defaultModel,
	}
	var samples []TurnCacheSample
	model := defaultModel
	for _, t := range entry.Turns {
		if model == "" && t.Model != "" {
			model = t.Model
			su.Model = model
		}
		var ts time.Time
		if t.TSUnixNano != 0 {
			ts = time.Unix(0, t.TSUnixNano).UTC()
		}
		if !InWindow(ts, since) {
			continue
		}
		turnModel := t.Model
		if turnModel == "" {
			turnModel = model
		}
		cost := EstimateCostMicrosUSD(turnModel, t.InputTokens, t.CachedTokens, t.OutputTokens)
		su.InputTokens += t.InputTokens
		su.CachedTokens += t.CachedTokens
		su.OutputTokens += t.OutputTokens
		su.EstCostMicrosUSD += cost
		su.Turns++
		res.turns = append(res.turns, TranscriptTurn{
			Timestamp:        ts,
			Model:            turnModel,
			InputTokens:      t.InputTokens,
			CachedTokens:     t.CachedTokens,
			OutputTokens:     t.OutputTokens,
			EstCostMicrosUSD: cost,
		})
		samples = append(samples, TurnCacheSample{
			Agent:           convID,
			InputTokens:     t.InputTokens,
			CacheReadTokens: t.CachedTokens,
		})
	}
	res.session = su
	res.alert = DetectCacheRegression(samples, convID, minCachePct)
	return res
}

func mergeCachedAgyEntry(
	canonPath string,
	mtimeNs, size int64,
	inode uint64,
	newOffset int64,
	prev CachedTranscriptEntry,
	delta AgySession,
	norm *PathNormaliser,
) CachedTranscriptEntry {
	turns := append([]CachedTranscriptTurn(nil), prev.Turns...)
	for _, t := range delta.Turns {
		if t.Type != "PLANNER_RESPONSE" {
			continue
		}
		var tsNs int64
		if !t.CreatedAt.IsZero() {
			tsNs = t.CreatedAt.UnixNano()
		}
		turns = append(turns, CachedTranscriptTurn{
			TSUnixNano:   tsNs,
			Model:        t.Model,
			InputTokens:  t.InputTokens,
			CachedTokens: t.CacheReadTokens,
			OutputTokens: t.OutputTokens,
		})
	}
	combinedPaths := append([]string(nil), prev.Paths...)
	combinedPaths = append(combinedPaths, CompactedNormPaths(delta.ToolPaths, norm)...)
	return CachedTranscriptEntry{
		Path:       canonPath,
		Kind:       KindAgy,
		MtimeNano:  mtimeNs,
		Size:       size,
		Inode:      inode,
		ByteOffset: newOffset,
		Paths:      dedupeSortedStrings(combinedPaths),
		Turns:      turns,
	}
}

func collectClaudeRollup(
	claudeDir string,
	normWorkdirs []string,
	since *time.Time,
	ledgerSessions map[string]bool,
	minCachePct float64,
	cache *DiskTranscriptCache,
	norm *PathNormaliser,
	out *UsageRollupResult,
) {
	paths := DiscoverClaudeTranscripts(claudeDir, "", since)
	for _, p := range paths {
		sessionID := strings.TrimSuffix(filepath.Base(p), ".jsonl")
		if ledgerSessions[sessionID] {
			continue
		}
		info, err := os.Stat(p)
		if err != nil || info.IsDir() {
			continue
		}
		if since != nil && !since.IsZero() && info.ModTime().Before(*since) {
			continue
		}
		parsed := parseClaudeSessionForRollup(p, info, sessionID, normWorkdirs, since, minCachePct, cache, norm)
		if !parsed.touched || len(parsed.turns) == 0 {
			continue
		}
		out.addSession(parsed.session, parsed.turns, parsed.alert)
	}
}

func parseClaudeSessionForRollup(
	path string,
	info os.FileInfo,
	sessionID string,
	normWorkdirs []string,
	since *time.Time,
	minCachePct float64,
	cache *DiskTranscriptCache,
	norm *PathNormaliser,
) parsedSessionResult {
	canonPath := filepath.Clean(path)
	mtimeNs := info.ModTime().UnixNano()
	size := info.Size()
	inode := FileInode(info)

	entry, hit := cache.Get(canonPath, KindClaude, mtimeNs, size)
	if !hit {
		cache.NotifyParse(canonPath)
		// Claude transcripts can update an existing streaming message.id across
		// appended lines; if we have an incremental offset we only need to
		// re-parse when the file changed, and ParseClaudeTranscript handles dedupe.
		sess, newOffset, err := ParseClaudeTranscriptIncremental(canonPath, 0, nil)
		if err != nil {
			return parsedSessionResult{}
		}
		turns := make([]CachedTranscriptTurn, 0, len(sess.Turns))
		for _, t := range sess.Turns {
			var tsNs int64
			if !t.TS.IsZero() {
				tsNs = t.TS.UnixNano()
			}
			turns = append(turns, CachedTranscriptTurn{
				TSUnixNano:   tsNs,
				Model:        t.Model,
				InputTokens:  t.Usage.UncachedInput(),
				CachedTokens: t.Usage.CacheReadInputTokens,
				OutputTokens: t.Usage.OutputTokens,
			})
		}
		entry = CachedTranscriptEntry{
			Path:       canonPath,
			Kind:       KindClaude,
			MtimeNano:  mtimeNs,
			Size:       size,
			Inode:      inode,
			ByteOffset: newOffset,
			Paths:      CompactedNormPaths(sess.Paths, norm),
			Turns:      turns,
		}
		cache.Put(canonPath, entry)
	}

	touched := false
	for _, p := range entry.Paths {
		if NormPathTouchesAny(p, normWorkdirs) {
			touched = true
			break
		}
	}
	if !touched {
		return parsedSessionResult{}
	}

	su := SessionUsage{
		SessionID: sessionID,
		Backend:   KindClaude,
		Role:      roles.Classify(sessionID, "", "").Kind,
	}
	var turns []TranscriptTurn
	var samples []TurnCacheSample
	for _, t := range entry.Turns {
		if su.Model == "" && t.Model != "" {
			su.Model = t.Model
		}
		var ts time.Time
		if t.TSUnixNano != 0 {
			ts = time.Unix(0, t.TSUnixNano).UTC()
		}
		if !InWindow(ts, since) {
			continue
		}
		cost := EstimateCostMicrosUSD(t.Model, t.InputTokens, t.CachedTokens, t.OutputTokens)
		su.InputTokens += t.InputTokens
		su.CachedTokens += t.CachedTokens
		su.OutputTokens += t.OutputTokens
		su.EstCostMicrosUSD += cost
		su.Turns++
		turns = append(turns, TranscriptTurn{
			Timestamp:        ts,
			Model:            t.Model,
			InputTokens:      t.InputTokens,
			CachedTokens:     t.CachedTokens,
			OutputTokens:     t.OutputTokens,
			EstCostMicrosUSD: cost,
		})
		samples = append(samples, TurnCacheSample{
			Agent:           sessionID,
			InputTokens:     t.InputTokens,
			CacheReadTokens: t.CachedTokens,
		})
	}
	return parsedSessionResult{
		session: su,
		turns:   turns,
		alert:   DetectCacheRegression(samples, sessionID, minCachePct),
		touched: true,
	}
}

func dedupeSortedStrings(in []string) []string {
	if len(in) <= 1 {
		return in
	}
	seen := make(map[string]struct{}, len(in))
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s == "" {
			continue
		}
		if _, ok := seen[s]; ok {
			continue
		}
		seen[s] = struct{}{}
		out = append(out, s)
	}
	slices.Sort(out)
	return out
}
