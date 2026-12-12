package bsq

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/gofastercloud/bordersquirrel/internal/ledger"
)

const (
	// BriefingBudgetP0 is the byte cap for P0 (Header & Active Contract/Goal).
	BriefingBudgetP0 = 1500
	// BriefingBudgetP1 is the byte cap for P1 (Git Status & Diff Stat).
	BriefingBudgetP1 = 2500
	// BriefingBudgetP2 is the byte cap for P2 (Last Critic Verdict / Failure Tail).
	BriefingBudgetP2 = 3500
	// BriefingBudgetP3 is the byte cap for P3 (Last 15 Ledger Events).
	BriefingBudgetP3 = 4500
	// BriefingBudgetP4 is the byte cap for P4 (Open Worktrees / PRs / Port Leases).
	BriefingBudgetP4 = 2000

	briefingMaxRecentEvents = 15
	briefingTruncateMarker  = "\n... [truncated]"
)

// RecoveryBriefingOptions configures deterministic Recovery Briefing assembly.
type RecoveryBriefingOptions struct {
	Session      string
	Role         string
	Pane         string
	ResetAttempt int
	MergePolicy  string
	YOLO         bool
	WaveID       string
	Goal         string
	Reason       string
	Workdir      string
	MaxBytes     int
	Snapshot     *ledger.SnapshotState
	PortLeases   []PortLease
	Getenv       func(string) string
	GitOutput    func(workdir string, args ...string) (string, error)
}

// RecoveryBriefing is a deterministic, byte-bounded recovery briefing capsule.
type RecoveryBriefing struct {
	Content          string
	Hash             string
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
// capsule in strict priority order (P0 -> P1 -> P2 -> P3 -> P4), enforcing both
// per-section caps and the global MaxBytes budget with UTF-8-safe truncation.
func BuildRecoveryBriefing(opts RecoveryBriefingOptions) RecoveryBriefing {
	resolvedMax := ResolveInt64Config(
		int64(opts.MaxBytes),
		opts.Workdir,
		EnvResetBriefingMaxBytes,
		DefaultResetBriefingMaxBytes,
		opts.Getenv,
	)
	if resolvedMax <= 0 {
		resolvedMax = DefaultResetBriefingMaxBytes
	}
	maxBytes := int(resolvedMax)

	rawSections := []briefingSection{
		{name: "P0", budget: BriefingBudgetP0, body: buildBriefingP0(opts)},
		{name: "P1", budget: BriefingBudgetP1, body: buildBriefingP1(opts)},
		{name: "P2", budget: BriefingBudgetP2, body: buildBriefingP2(opts)},
		{name: "P3", budget: BriefingBudgetP3, body: buildBriefingP3(opts)},
		{name: "P4", budget: BriefingBudgetP4, body: buildBriefingP4(opts)},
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

		needed := len(sep) + len(secText)
		if needed <= remaining {
			out.WriteString(sep)
			out.WriteString(secText)
			included = append(included, sec.name)
			continue
		}

		// Lower-priority section exceeds remaining global budget.
		truncated = true
		availForBody := remaining - len(sep)
		if availForBody <= len(briefingTruncateMarker)+16 {
			// Insufficient space for a meaningful partial section; omit and stop.
			break
		}
		clipped, _ := truncateUTF8(secText, availForBody)
		if clipped == "" {
			break
		}
		out.WriteString(sep)
		out.WriteString(clipped)
		included = append(included, sec.name)
		break
	}

	content := out.String()
	sum := sha256.Sum256([]byte(content))
	return RecoveryBriefing{
		Content:          content,
		Hash:             fmt.Sprintf("%x", sum),
		ByteLen:          len(content),
		MaxBytes:         maxBytes,
		Truncated:        truncated,
		SectionsIncluded: included,
	}
}

// BriefingPath returns the worktree-local path for a pane's recovery briefing:
// <workdir>/.bsq/reset-briefing-<sanitised-pane>.md.
func BriefingPath(workdir, pane string) string {
	sanitised := sanitisePaneName(pane)
	return ResolveRepoStatePath(workdir, "reset-briefing-"+sanitised+".md")
}

// WriteRecoveryBriefing atomically writes a RecoveryBriefing to
// <workdir>/.bsq/reset-briefing-<sanitised-pane>.md (mode 0640) and
// best-effort excludes .bsq/ via git info/exclude.
func WriteRecoveryBriefing(workdir, pane string, b RecoveryBriefing) (string, error) {
	if strings.TrimSpace(workdir) == "" {
		return "", fmt.Errorf("workdir is required to write recovery briefing")
	}
	target := BriefingPath(workdir, pane)
	dir := filepath.Dir(target)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return "", fmt.Errorf("create briefing dir %s: %w", dir, err)
	}

	tmp, err := os.CreateTemp(dir, ".reset-briefing-*.tmp")
	if err != nil {
		return "", fmt.Errorf("create temp briefing file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmp.Chmod(0o640); err != nil {
		_ = tmp.Close()
		return "", fmt.Errorf("chmod temp briefing file: %w", err)
	}
	if _, err := tmp.WriteString(b.Content); err != nil {
		_ = tmp.Close()
		return "", fmt.Errorf("write temp briefing file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return "", fmt.Errorf("sync temp briefing file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return "", fmt.Errorf("close temp briefing file: %w", err)
	}
	if err := os.Rename(tmpPath, target); err != nil {
		return "", fmt.Errorf("rename temp briefing file: %w", err)
	}
	cleanup = false

	_ = EnsureGitInfoExclude(workdir, ".bsq/")
	_ = EnsureGitInfoExclude(workdir, ".bsq/")
	return target, nil
}

// ConsumeRecoveryBriefing reads the briefing at path and atomically renames it
// to <path>.injected so it is injected at most once.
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
	res = strings.Trim(res, "-.")
	if res == "" {
		return "pane"
	}
	return res
}

func truncateUTF8(s string, maxBytes int) (string, bool) {
	if maxBytes <= 0 {
		return "", len(s) > 0
	}
	if len(s) <= maxBytes {
		return s, false
	}

	marker := briefingTruncateMarker
	if maxBytes <= len(marker) {
		cut := maxBytes
		for cut > 0 && !utf8.RuneStart(s[cut]) {
			cut--
		}
		return s[:cut], true
	}

	cut := maxBytes - len(marker)
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return strings.TrimRight(s[:cut], " \t\r\n") + marker, true
}

func buildBriefingP0(opts RecoveryBriefingOptions) string {
	pane := strings.TrimSpace(opts.Pane)
	if pane == "" {
		pane = "orchestrator"
	}
	attempt := opts.ResetAttempt
	if attempt <= 0 {
		attempt = 1
	}
	waveID := strings.TrimSpace(opts.WaveID)
	if waveID == "" && opts.Snapshot != nil {
		waveID = strings.TrimSpace(opts.Snapshot.ActiveWave)
	}
	if waveID == "" {
		waveID = "(none)"
	}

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
	dir := ResolveRepoStatePath(workdir, "contracts")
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
	if len(names) == 0 {
		return ""
	}
	var b strings.Builder
	for _, name := range names {
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		summary := strings.TrimSpace(string(raw))
		if summary == "" {
			continue
		}
		summary, _ = truncateUTF8(strings.ReplaceAll(summary, "\n", " "), 240)
		fmt.Fprintf(&b, "  - %s: %s\n", name, summary)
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
		b.WriteString("(no workdir)\n")
		return strings.TrimRight(b.String(), "\n")
	}

	statusOut, statusErr := gitFn(opts.Workdir, "status", "--short")
	diffOut, diffErr := gitFn(opts.Workdir, "diff", "--stat")

	b.WriteString("### git status --short\n")
	if statusErr != nil {
		fmt.Fprintf(&b, "(unavailable: %v)\n", statusErr)
	} else if trimmed := strings.TrimSpace(statusOut); trimmed == "" {
		b.WriteString("(clean)\n")
	} else {
		b.WriteString(trimmed)
		b.WriteByte('\n')
	}

	b.WriteString("### git diff --stat\n")
	if diffErr != nil {
		fmt.Fprintf(&b, "(unavailable: %v)\n", diffErr)
	} else if trimmed := strings.TrimSpace(diffOut); trimmed == "" {
		b.WriteString("(no unstaged diff)\n")
	} else {
		b.WriteString(trimmed)
		b.WriteByte('\n')
	}

	return strings.TrimRight(b.String(), "\n")
}

func defaultGitOutput(workdir string, args ...string) (string, error) {
	cmdArgs := make([]string, 0, len(args)+2)
	if strings.TrimSpace(workdir) != "" {
		cmdArgs = append(cmdArgs, "-C", workdir)
	}
	cmdArgs = append(cmdArgs, args...)
	out, err := exec.Command("git", cmdArgs...).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

func buildBriefingP2(opts RecoveryBriefingOptions) string {
	var b strings.Builder
	b.WriteString("## P2 — Last Critic Verdict & Open Escalations\n")

	hasVerdict := false
	if opts.Snapshot != nil && len(opts.Snapshot.LastVerdicts) > 0 {
		keys := make([]string, 0, len(opts.Snapshot.LastVerdicts))
		for k := range opts.Snapshot.LastVerdicts {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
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
		escKeys := make([]string, 0, len(opts.Snapshot.OpenEscalations))
		for k := range opts.Snapshot.OpenEscalations {
			escKeys = append(escKeys, k)
		}
		sort.Strings(escKeys)
		b.WriteString("- Open Escalations:\n")
		for _, k := range escKeys {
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
	dir := ResolveRepoStatePath(workdir, "verdicts")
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
		b.WriteString("(no ledger events)\n")
		return strings.TrimRight(b.String(), "\n")
	}

	events := make([]ledger.Envelope, len(opts.Snapshot.RecentEvents))
	copy(events, opts.Snapshot.RecentEvents)
	sort.Slice(events, func(i, j int) bool {
		return events[i].Seq < events[j].Seq
	})
	if len(events) > briefingMaxRecentEvents {
		events = events[len(events)-briefingMaxRecentEvents:]
	}

	for _, ev := range events {
		ts := "-"
		if !ev.TS.IsZero() {
			ts = ev.TS.UTC().Format(time.RFC3339)
		}
		summary := summariseLedgerEvent(ev)
		fmt.Fprintf(&b, "- [#%d %s %s] %s\n", ev.Seq, ts, ev.Type, summary)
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
			payload, _ = truncateUTF8(payload, 140)
			if payload != "" && payload != "{}" {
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
		cleaned, keep := stripEmptyJSONValues(v)
		if !keep {
			return ""
		}
		if compact, err := json.Marshal(cleaned); err == nil {
			s := string(compact)
			if s == "{}" || s == "[]" || s == "null" {
				return ""
			}
			return s
		}
	}
	return strings.Join(strings.Fields(trimmed), " ")
}

func stripEmptyJSONValues(v any) (any, bool) {
	switch val := v.(type) {
	case nil:
		return nil, false
	case string:
		if strings.TrimSpace(val) == "" {
			return nil, false
		}
		return val, true
	case []any:
		out := make([]any, 0, len(val))
		for _, item := range val {
			if cleaned, keep := stripEmptyJSONValues(item); keep {
				out = append(out, cleaned)
			}
		}
		if len(out) == 0 {
			return nil, false
		}
		return out, true
	case map[string]any:
		out := make(map[string]any, len(val))
		for k, item := range val {
			if cleaned, keep := stripEmptyJSONValues(item); keep {
				out[k] = cleaned
			}
		}
		if len(out) == 0 {
			return nil, false
		}
		return out, true
	default:
		return val, true
	}
}

func buildBriefingP4(opts RecoveryBriefingOptions) string {
	var b strings.Builder
	b.WriteString("## P4 — Open Worktrees, PRs & Port Leases\n")

	if opts.Snapshot != nil && len(opts.Snapshot.Worktrees) > 0 {
		keys := make([]string, 0, len(opts.Snapshot.Worktrees))
		for k := range opts.Snapshot.Worktrees {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		b.WriteString("- Worktrees:\n")
		for _, k := range keys {
			wt := opts.Snapshot.Worktrees[k]
			fmt.Fprintf(&b, "  - %s (branch=%s pane=%s task=%s)\n", wt.Path, fallbackDash(wt.Branch), fallbackDash(wt.Pane), fallbackDash(wt.TaskID))
		}
	} else {
		b.WriteString("- Worktrees: (none)\n")
	}

	if opts.Snapshot != nil && len(opts.Snapshot.MQEnqueued) > 0 {
		prs := make([]int, 0, len(opts.Snapshot.MQEnqueued))
		for pr := range opts.Snapshot.MQEnqueued {
			prs = append(prs, pr)
		}
		sort.Ints(prs)
		b.WriteString("- Pending MQ PRs:\n")
		for _, pr := range prs {
			entry := opts.Snapshot.MQEnqueued[pr]
			fmt.Fprintf(&b, "  - PR #%d (branch=%s task=%s)\n", entry.PR, fallbackDash(entry.Branch), fallbackDash(entry.TaskID))
		}
	} else {
		b.WriteString("- Pending MQ PRs: (none)\n")
	}

	if len(opts.PortLeases) > 0 {
		leases := make([]PortLease, len(opts.PortLeases))
		copy(leases, opts.PortLeases)
		sort.Slice(leases, func(i, j int) bool {
			return leases[i].Slot < leases[j].Slot
		})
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

func fallbackDash(v string) string {
	trimmed := strings.TrimSpace(v)
	if trimmed == "" {
		return "-"
	}
	return trimmed
}
