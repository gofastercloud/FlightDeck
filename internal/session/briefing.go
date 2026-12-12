package session

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"github.com/gofastercloud/bordersquirrel/internal/ledger"
)

const (
	BriefingBudgetP0 = 1500
	BriefingBudgetP1 = 2500
	BriefingBudgetP2 = 3500
	BriefingBudgetP3 = 4500
	BriefingBudgetP4 = 2000

	briefingMaxRecentEvents = 15
	briefingTruncateMarker  = "\n... [truncated]"
)

// RecoveryBriefingOptions configures deterministic Recovery Briefing assembly.
type RecoveryBriefingOptions struct {
	Session, Role, Pane, MergePolicy, WaveID, Goal, Reason, Workdir string
	ResetAttempt, MaxBytes                                          int
	YOLO                                                            bool
	Snapshot                                                        *ledger.SnapshotState
	PortLeases                                                      []PortLease
	Getenv                                                          func(string) string
	GitOutput                                                       func(workdir string, args ...string) (string, error)
}

// RecoveryBriefing is a deterministic, byte-bounded recovery briefing capsule.
type RecoveryBriefing struct {
	Content, Hash    string
	ByteLen          int
	MaxBytes         int
	Truncated        bool
	SectionsIncluded []string
}

type briefingSection struct {
	name   string
	budget int
	body   string
}

// BuildRecoveryBriefing assembles a deterministic <4k-token Recovery Briefing
// capsule in strict priority order (P0 -> P1 -> P2 -> P3 -> P4).
func BuildRecoveryBriefing(opts RecoveryBriefingOptions) RecoveryBriefing {
	maxBytes := int(bsq.ResolveInt64Config(int64(opts.MaxBytes), opts.Workdir, bsq.EnvResetBriefingMaxBytes, bsq.DefaultResetBriefingMaxBytes, opts.Getenv))
	if maxBytes <= 0 {
		maxBytes = int(bsq.DefaultResetBriefingMaxBytes)
	}

	rawSections := []briefingSection{
		{"P0", BriefingBudgetP0, buildBriefingP0(opts)},
		{"P1", BriefingBudgetP1, buildBriefingP1(opts)},
		{"P2", BriefingBudgetP2, buildBriefingP2(opts)},
		{"P3", BriefingBudgetP3, buildBriefingP3(opts)},
		{"P4", BriefingBudgetP4, buildBriefingP4(opts)},
	}

	var out strings.Builder
	var included []string
	truncated := false

	for idx, sec := range rawSections {
		secText, secTrunc := truncateUTF8(sec.body, sec.budget)
		if secTrunc {
			truncated = true
		}
		remaining := maxBytes - out.Len()
		if remaining <= 0 {
			truncated = true
			continue
		}
		sep := ""
		if out.Len() > 0 {
			sep = "\n\n"
		}
		if idx == 0 {
			if len(secText) > remaining {
				secText, _ = truncateUTF8(secText, remaining)
				truncated = true
			}
			if secText != "" {
				out.WriteString(secText)
				included = append(included, sec.name)
			}
			continue
		}
		if len(sep)+len(secText) <= remaining {
			out.WriteString(sep)
			out.WriteString(secText)
			included = append(included, sec.name)
			continue
		}
		truncated = true
		availForBody := remaining - len(sep)
		if availForBody <= len(briefingTruncateMarker)+16 {
			break
		}
		if clipped, _ := truncateUTF8(secText, availForBody); clipped != "" {
			out.WriteString(sep)
			out.WriteString(clipped)
			included = append(included, sec.name)
		}
		break
	}

	content := out.String()
	sum := sha256.Sum256([]byte(content))
	return RecoveryBriefing{
		Content: content, Hash: fmt.Sprintf("%x", sum), ByteLen: len(content),
		MaxBytes: maxBytes, Truncated: truncated, SectionsIncluded: included,
	}
}

// BriefingPath returns <workdir>/.bsq/reset-briefing-<sanitised-pane>.md.
func BriefingPath(workdir, pane string) string {
	return bsq.ResolveRepoStatePath(workdir, "reset-briefing-"+sanitisePaneName(pane)+".md")
}

// WriteRecoveryBriefing atomically writes a RecoveryBriefing (mode 0640) and excludes .bsq/.
func WriteRecoveryBriefing(workdir, pane string, b RecoveryBriefing) (string, error) {
	if strings.TrimSpace(workdir) == "" {
		return "", fmt.Errorf("workdir is required to write recovery briefing")
	}
	target := BriefingPath(workdir, pane)
	if err := os.MkdirAll(filepath.Dir(target), 0o750); err != nil {
		return "", fmt.Errorf("create briefing dir %s: %w", filepath.Dir(target), err)
	}
	if err := bsq.WriteFileAtomic(target, []byte(b.Content), 0o640); err != nil {
		return "", fmt.Errorf("write briefing file: %w", err)
	}
	_ = bsq.EnsureGitInfoExclude(workdir, ".bsq/")
	return target, nil
}

// ConsumeRecoveryBriefing reads the briefing at path and renames it to <path>.injected.
func ConsumeRecoveryBriefing(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	if err := os.Rename(path, path+".injected"); err != nil {
		return "", fmt.Errorf("mark briefing injected: %w", err)
	}
	return strings.TrimSpace(string(data)), nil
}

func sanitisePaneName(pane string) string {
	trimmed := strings.TrimSpace(pane)
	if trimmed == "" {
		return "pane"
	}
	var b strings.Builder
	for i := 0; i < len(trimmed); i++ {
		c := trimmed[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' {
			b.WriteByte(c)
		} else {
			b.WriteByte('-')
		}
	}
	res := b.String()
	for strings.Contains(res, "..") {
		res = strings.ReplaceAll(res, "..", "-")
	}
	return defaultStr(strings.Trim(res, "-."), "pane")
}

func truncateUTF8(s string, maxBytes int) (string, bool) {
	if maxBytes <= 0 {
		return "", len(s) > 0
	}
	if len(s) <= maxBytes {
		return s, false
	}
	if maxBytes <= len(briefingTruncateMarker) {
		cut := maxBytes
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		return s[:cut], true
	}
	cut := maxBytes - len(briefingTruncateMarker)
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return strings.TrimRight(s[:cut], " \t\r\n") + briefingTruncateMarker, true
}

func buildBriefingP0(opts RecoveryBriefingOptions) string {
	pane := defaultStr(opts.Pane, "orchestrator")
	attempt := max(opts.ResetAttempt, 1)
	waveID := strings.TrimSpace(opts.WaveID)
	if waveID == "" && opts.Snapshot != nil {
		waveID = strings.TrimSpace(opts.Snapshot.ActiveWave)
	}
	waveID = defaultStr(waveID, "(none)")

	var b strings.Builder
	b.WriteString("## P0 — Recovery Context & Active Goal\n")
	fmt.Fprintf(&b, "- Session: %s\n", fallbackDash(opts.Session))
	fmt.Fprintf(&b, "- Role: %s | Pane: %s | Reset Attempt: #%d\n", fallbackDash(opts.Role), pane, attempt)
	fmt.Fprintf(&b, "- MergePolicy: %s | YOLO: %t\n", fallbackDash(opts.MergePolicy), opts.YOLO)
	fmt.Fprintf(&b, "- Active Wave: %s\n", waveID)
	if reason := strings.TrimSpace(opts.Reason); reason != "" {
		fmt.Fprintf(&b, "- Reset Reason: %s\n", reason)
	}
	if goal := strings.TrimSpace(opts.Goal); goal != "" {
		fmt.Fprintf(&b, "- Goal: %s\n", goal)
	}
	if contracts := readContractSummaries(opts.Workdir); contracts != "" {
		b.WriteString("- Contracts:\n")
		b.WriteString(contracts)
	}
	return strings.TrimRight(b.String(), "\n")
}

func readContractSummaries(workdir string) string {
	if strings.TrimSpace(workdir) == "" {
		return ""
	}
	dir := bsq.ResolveRepoStatePath(workdir, "contracts")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	var names []string
	for _, entry := range entries {
		if !entry.IsDir() {
			names = append(names, entry.Name())
		}
	}
	sort.Strings(names)
	var b strings.Builder
	for _, name := range names {
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		if summary := strings.TrimSpace(string(raw)); summary != "" {
			summary, _ = truncateUTF8(strings.ReplaceAll(summary, "\n", " "), 240)
			fmt.Fprintf(&b, "  - %s: %s\n", name, summary)
		}
	}
	return b.String()
}

func buildBriefingP1(opts RecoveryBriefingOptions) string {
	var b strings.Builder
	b.WriteString("## P1 — Git Status & Diff Stat\n")
	gitFn := opts.GitOutput
	if gitFn == nil {
		gitFn = defaultGitOutput
	}
	if strings.TrimSpace(opts.Workdir) == "" && opts.GitOutput == nil {
		return b.String() + "(no workdir)"
	}
	writeGitSection := func(heading, emptyMsg string, args ...string) {
		out, err := gitFn(opts.Workdir, args...)
		fmt.Fprintf(&b, "### %s\n", heading)
		if err != nil {
			fmt.Fprintf(&b, "(unavailable: %v)\n", err)
		} else if trimmed := strings.TrimSpace(out); trimmed == "" {
			b.WriteString(emptyMsg + "\n")
		} else {
			b.WriteString(trimmed + "\n")
		}
	}
	writeGitSection("git status --short", "(clean)", "status", "--short")
	writeGitSection("git diff --stat", "(no unstaged diff)", "diff", "--stat")
	return strings.TrimRight(b.String(), "\n")
}

func buildBriefingP2(opts RecoveryBriefingOptions) string {
	var b strings.Builder
	b.WriteString("## P2 — Last Critic Verdict & Open Escalations\n")
	hasVerdict := false
	if opts.Snapshot != nil && len(opts.Snapshot.LastVerdicts) > 0 {
		for _, k := range slices.Sorted(maps.Keys(opts.Snapshot.LastVerdicts)) {
			hasVerdict = true
			fmt.Fprintf(&b, "- Verdict [%s]: %s\n", k, strings.TrimSpace(string(opts.Snapshot.LastVerdicts[k])))
		}
	} else if verdictName, verdictBody := readLatestDiskVerdict(opts.Workdir); verdictName != "" {
		hasVerdict = true
		fmt.Fprintf(&b, "- Verdict [%s]: %s\n", verdictName, verdictBody)
	}
	if !hasVerdict {
		b.WriteString("- Verdict: (none)\n")
	}
	if opts.Snapshot != nil && len(opts.Snapshot.OpenEscalations) > 0 {
		b.WriteString("- Open Escalations:\n")
		for _, k := range slices.Sorted(maps.Keys(opts.Snapshot.OpenEscalations)) {
			esc := opts.Snapshot.OpenEscalations[k]
			fmt.Fprintf(&b, "  - [%s] pane=%s reason=%s\n", esc.ID, fallbackDash(esc.Pane), fallbackDash(esc.Reason))
		}
	} else {
		b.WriteString("- Open Escalations: (none)\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

func readLatestDiskVerdict(workdir string) (string, string) {
	if strings.TrimSpace(workdir) == "" {
		return "", ""
	}
	dir := bsq.ResolveRepoStatePath(workdir, "verdicts")
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", ""
	}
	var jsonFiles []string
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".json") {
			jsonFiles = append(jsonFiles, entry.Name())
		}
	}
	sort.Strings(jsonFiles)
	if len(jsonFiles) == 0 {
		return "", ""
	}
	latest := jsonFiles[len(jsonFiles)-1]
	raw, err := os.ReadFile(filepath.Join(dir, latest))
	if err != nil {
		return "", ""
	}
	var compacted json.RawMessage
	if json.Unmarshal(raw, &compacted) == nil {
		return latest, strings.TrimSpace(string(compacted))
	}
	return latest, strings.TrimSpace(string(raw))
}

func buildBriefingP3(opts RecoveryBriefingOptions) string {
	var b strings.Builder
	b.WriteString("## P3 — Last 15 Ledger Events\n")
	if opts.Snapshot == nil || len(opts.Snapshot.RecentEvents) == 0 {
		return b.String() + "(no ledger events)"
	}
	events := slices.Clone(opts.Snapshot.RecentEvents)
	sort.Slice(events, func(i, j int) bool { return events[i].Seq < events[j].Seq })
	if len(events) > briefingMaxRecentEvents {
		events = events[len(events)-briefingMaxRecentEvents:]
	}
	for _, ev := range events {
		ts := "-"
		if !ev.TS.IsZero() {
			ts = ev.TS.UTC().Format(time.RFC3339)
		}
		fmt.Fprintf(&b, "- [#%d %s %s] %s\n", ev.Seq, ts, ev.Type, summariseLedgerEvent(ev))
	}
	return strings.TrimRight(b.String(), "\n")
}

func summariseLedgerEvent(ev ledger.Envelope) string {
	var parts []string
	if ev.Pane != "" {
		parts = append(parts, "pane="+ev.Pane)
	}
	if ev.TaskID != "" {
		parts = append(parts, "task="+ev.TaskID)
	}
	if len(ev.Payload) > 0 {
		if payload := compactLedgerPayload(ev.Payload); payload != "" {
			if payload, _ = truncateUTF8(payload, 140); payload != "" && payload != "{}" {
				parts = append(parts, payload)
			}
		}
	}
	if len(parts) == 0 {
		return "-"
	}
	return strings.Join(parts, " ")
}

func compactLedgerPayload(raw json.RawMessage) string {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "{}" || trimmed == "null" {
		return ""
	}
	var v any
	if err := json.Unmarshal([]byte(trimmed), &v); err == nil {
		if cleaned, keep := stripEmptyJSONValues(v); keep {
			if compact, err := json.Marshal(cleaned); err == nil {
				if s := string(compact); s != "{}" && s != "[]" && s != "null" {
					return s
				}
				return ""
			}
		} else {
			return ""
		}
	}
	return strings.Join(strings.Fields(trimmed), " ")
}

func stripEmptyJSONValues(v any) (any, bool) {
	switch val := v.(type) {
	case nil:
		return nil, false
	case string:
		return val, strings.TrimSpace(val) != ""
	case []any:
		out := make([]any, 0, len(val))
		for _, item := range val {
			if cleaned, keep := stripEmptyJSONValues(item); keep {
				out = append(out, cleaned)
			}
		}
		return out, len(out) > 0
	case map[string]any:
		out := make(map[string]any, len(val))
		for k, item := range val {
			if cleaned, keep := stripEmptyJSONValues(item); keep {
				out[k] = cleaned
			}
		}
		return out, len(out) > 0
	default:
		return val, true
	}
}

func buildBriefingP4(opts RecoveryBriefingOptions) string {
	var b strings.Builder
	b.WriteString("## P4 — Open Worktrees, PRs & Port Leases\n")
	if opts.Snapshot != nil && len(opts.Snapshot.Worktrees) > 0 {
		b.WriteString("- Worktrees:\n")
		for _, k := range slices.Sorted(maps.Keys(opts.Snapshot.Worktrees)) {
			wt := opts.Snapshot.Worktrees[k]
			fmt.Fprintf(&b, "  - %s (branch=%s pane=%s task=%s)\n", wt.Path, fallbackDash(wt.Branch), fallbackDash(wt.Pane), fallbackDash(wt.TaskID))
		}
	} else {
		b.WriteString("- Worktrees: (none)\n")
	}
	if opts.Snapshot != nil && len(opts.Snapshot.MQEnqueued) > 0 {
		b.WriteString("- Pending MQ PRs:\n")
		for _, pr := range slices.Sorted(maps.Keys(opts.Snapshot.MQEnqueued)) {
			entry := opts.Snapshot.MQEnqueued[pr]
			fmt.Fprintf(&b, "  - PR #%d (branch=%s task=%s)\n", entry.PR, fallbackDash(entry.Branch), fallbackDash(entry.TaskID))
		}
	} else {
		b.WriteString("- Pending MQ PRs: (none)\n")
	}
	if len(opts.PortLeases) > 0 {
		leases := slices.Clone(opts.PortLeases)
		sort.Slice(leases, func(i, j int) bool { return leases[i].Slot < leases[j].Slot })
		b.WriteString("- Port Leases:\n")
		for _, l := range leases {
			fmt.Fprintf(&b, "  - slot=%d ports=%d..%d pgid=%d session=%s worktree=%s\n",
				l.Slot, l.BasePort, l.BasePort+l.Stride-1, l.PGID, fallbackDash(l.Session), fallbackDash(l.WorktreePath))
		}
	} else {
		b.WriteString("- Port Leases: (none)\n")
	}
	return strings.TrimRight(b.String(), "\n")
}

func fallbackDash(v string) string { return defaultStr(v, "-") }
