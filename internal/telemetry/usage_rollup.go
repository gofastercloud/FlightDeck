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
	cache, ownsCache := opts.Cache, false
	if cache == nil && strings.TrimSpace(opts.CacheDir) != "" {
		cache, ownsCache = LoadDiskTranscriptCache(opts.CacheDir, opts.OnParse), true
	}
	res := UsageRollupResult{ByModel: make(map[string]*ModelUsage), ByRole: make(map[roles.Kind]*RoleUsage)}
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

	rb := r.ByRole[s.Role]
	if rb == nil {
		rb = &RoleUsage{Role: s.Role}
		r.ByRole[s.Role] = rb
	}
	rb.Turns += s.Turns
	rb.InputTokens += s.InputTokens
	rb.CachedTokens += s.CachedTokens
	rb.OutputTokens += s.OutputTokens
	rb.EstCostMicrosUSD += s.EstCostMicrosUSD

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

type parsedSessionResult struct {
	session SessionUsage
	turns   []TranscriptTurn
	alert   *CacheRegressionAlert
	touched bool
}

func collectAgyRollup(brainDir string, normWorkdirs []string, since *time.Time, ledgerSessions map[string]bool, minCachePct float64, cache *DiskTranscriptCache, norm *PathNormaliser, out *UsageRollupResult) {
	entries, err := os.ReadDir(brainDir)
	if err != nil {
		return
	}
	seenConvs := make(map[string]struct{})
	type memberRef struct{ convID, name, rawRole, defaultModel string }

	// Pass 1: Swarm runs via members.json. If any member workspace or tool call
	// touches normWorkdirs, attribute all in-window member turns to this repo.
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		coordID := entry.Name()
		raw, err := os.ReadFile(filepath.Join(brainDir, coordID, ".system_generated", "swarm", "members.json"))
		if err != nil {
			continue
		}
		var mf SwarmMembersFile
		if json.Unmarshal(raw, &mf) != nil {
			continue
		}
		swarmTouched := false
		var members []memberRef
		memberSeen := make(map[string]struct{})
		for name, m := range mf.Members {
			convID := strings.TrimSpace(m.ConversationID)
			if convID == "" && (name == "coordinator" || strings.EqualFold(m.Role, "coordinator")) {
				convID = coordID
			}
			if !swarmTouched && filepath.IsAbs(strings.TrimSpace(m.Workspace)) && NormPathTouchesAny(norm.Normalise(m.Workspace), normWorkdirs) {
				swarmTouched = true
			}
			if _, ok := memberSeen[convID]; convID != "" && !ok {
				memberSeen[convID] = struct{}{}
				model := strings.TrimSpace(m.AppliedModel)
				if model == "" {
					model = strings.TrimSpace(m.Model)
				}
				members = append(members, memberRef{convID, name, m.Role, model})
			}
		}
		if _, ok := memberSeen[coordID]; !ok {
			members = append(members, memberRef{coordID, "coordinator", "coordinator", ""})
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
			parsed := parseAgySessionForRollup(tPath, m.convID, m.defaultModel, roles.Classify(m.name, m.rawRole, "").Kind, normWorkdirs, since, minCachePct, cache, norm)
			swarmTouched = swarmTouched || parsed.touched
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
		convID := entry.Name()
		if !entry.IsDir() || ledgerSessions[convID] {
			continue
		}
		if _, ok := seenConvs[convID]; ok {
			continue
		}
		tPath := filepath.Join(brainDir, convID, ".system_generated", "logs", "transcript.jsonl")
		if parsed := parseAgySessionForRollup(tPath, convID, "", roles.KindCoS, normWorkdirs, since, minCachePct, cache, norm); parsed.touched && len(parsed.turns) > 0 {
			out.addSession(parsed.session, parsed.turns, parsed.alert)
		}
	}
}

func statTranscript(path string, since *time.Time) (canonPath string, mtimeNs, size int64, inode uint64, ok bool) {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() || !InWindow(info.ModTime(), since) {
		return "", 0, 0, 0, false
	}
	return filepath.Clean(path), info.ModTime().UnixNano(), info.Size(), FileInode(info), true
}

func parseAgySessionForRollup(path, convID, defaultModel string, roleKind roles.Kind, normWorkdirs []string, since *time.Time, minCachePct float64, cache *DiskTranscriptCache, norm *PathNormaliser) parsedSessionResult {
	canonPath, mtimeNs, size, inode, ok := statTranscript(path, since)
	if !ok {
		return parsedSessionResult{}
	}
	entry, hit := cache.Get(canonPath, KindAgy, mtimeNs, size)
	if !hit {
		prevEntry, startOffset, _ := cache.GetIncremental(canonPath, KindAgy, inode, size)
		cache.NotifyParse(canonPath)
		sess, newOffset, err := ParseAgyTranscriptIncremental(canonPath, startOffset, nil)
		if err != nil {
			return parsedSessionResult{}
		}
		turns := append([]CachedTranscriptTurn(nil), prevEntry.Turns...)
		for _, t := range sess.Turns {
			if t.Type == "PLANNER_RESPONSE" {
				turns = append(turns, CachedTranscriptTurn{
					TSUnixNano: unixNanoOrZero(t.CreatedAt), Model: t.Model,
					InputTokens: t.InputTokens, CachedTokens: t.CacheReadTokens, OutputTokens: t.OutputTokens,
				})
			}
		}
		paths := append(append([]string(nil), prevEntry.Paths...), CompactedNormPaths(sess.ToolPaths, norm)...)
		entry = CachedTranscriptEntry{
			Path: canonPath, Kind: KindAgy, MtimeNano: mtimeNs, Size: size, Inode: inode, ByteOffset: newOffset,
			Paths: dedupeSortedStrings(paths), Turns: turns,
		}
		cache.Put(canonPath, entry)
	}
	return buildRollupSessionResult(entry, convID, KindAgy, roleKind, defaultModel, normWorkdirs, since, minCachePct, false)
}

func collectClaudeRollup(claudeDir string, normWorkdirs []string, since *time.Time, ledgerSessions map[string]bool, minCachePct float64, cache *DiskTranscriptCache, norm *PathNormaliser, out *UsageRollupResult) {
	for _, p := range DiscoverClaudeTranscripts(claudeDir, "", since) {
		sessionID := strings.TrimSuffix(filepath.Base(p), ".jsonl")
		if ledgerSessions[sessionID] {
			continue
		}
		canonPath, mtimeNs, size, inode, ok := statTranscript(p, since)
		if !ok {
			continue
		}
		entry, hit := cache.Get(canonPath, KindClaude, mtimeNs, size)
		if !hit {
			cache.NotifyParse(canonPath)
			sess, newOffset, err := ParseClaudeTranscriptIncremental(canonPath, 0, nil)
			if err != nil {
				continue
			}
			turns := make([]CachedTranscriptTurn, 0, len(sess.Turns))
			for _, t := range sess.Turns {
				turns = append(turns, CachedTranscriptTurn{
					TSUnixNano: unixNanoOrZero(t.TS), Model: t.Model,
					InputTokens: t.Usage.UncachedInput(), CachedTokens: t.Usage.CacheReadInputTokens, OutputTokens: t.Usage.OutputTokens,
				})
			}
			entry = CachedTranscriptEntry{
				Path: canonPath, Kind: KindClaude, MtimeNano: mtimeNs, Size: size, Inode: inode, ByteOffset: newOffset,
				Paths: CompactedNormPaths(sess.Paths, norm), Turns: turns,
			}
			cache.Put(canonPath, entry)
		}
		if parsed := buildRollupSessionResult(entry, sessionID, KindClaude, roles.Classify(sessionID, "", "").Kind, "", normWorkdirs, since, minCachePct, true); parsed.touched && len(parsed.turns) > 0 {
			out.addSession(parsed.session, parsed.turns, parsed.alert)
		}
	}
}

func buildRollupSessionResult(entry CachedTranscriptEntry, sessionID string, backend TranscriptKind, roleKind roles.Kind, defaultModel string, normWorkdirs []string, since *time.Time, minCachePct float64, requireTouch bool) parsedSessionResult {
	touched := slices.ContainsFunc(entry.Paths, func(p string) bool { return NormPathTouchesAny(p, normWorkdirs) })
	if requireTouch && !touched {
		return parsedSessionResult{}
	}
	su := SessionUsage{SessionID: sessionID, Backend: backend, Role: roleKind, Model: defaultModel}
	var turns []TranscriptTurn
	var samples []TurnCacheSample
	model := defaultModel
	for _, t := range entry.Turns {
		if model == "" && t.Model != "" {
			model, su.Model = t.Model, t.Model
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
		turns = append(turns, TranscriptTurn{
			Timestamp: ts, Model: turnModel, InputTokens: t.InputTokens,
			CachedTokens: t.CachedTokens, OutputTokens: t.OutputTokens, EstCostMicrosUSD: cost,
		})
		samples = append(samples, TurnCacheSample{Agent: sessionID, InputTokens: t.InputTokens, CacheReadTokens: t.CachedTokens})
	}
	return parsedSessionResult{session: su, turns: turns, alert: DetectCacheRegression(samples, sessionID, minCachePct), touched: touched}
}

func unixNanoOrZero(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixNano()
}

func dedupeSortedStrings(in []string) []string {
	out := make([]string, 0, len(in))
	for _, s := range in {
		if s != "" {
			out = append(out, s)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}
