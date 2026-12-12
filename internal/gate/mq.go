package gate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"github.com/gofastercloud/bordersquirrel/internal/gh"
	"github.com/gofastercloud/bordersquirrel/internal/ledger"
	"github.com/gofastercloud/bordersquirrel/internal/policy"
)

// MQSchemaVersion is the current persisted merge-queue schema version.
const MQSchemaVersion = "1.0"

// MQState represents the lifecycle state of a pull request in the merge queue.
type MQState string

const (
	MQStateQueued      MQState = "QUEUED"
	MQStatePrecheck    MQState = "PRECHECK"
	MQStateBatchVerify MQState = "BATCH_VERIFY"
	MQStateBisecting   MQState = "BISECTING"
	MQStateLanding     MQState = "LANDING"
	MQStateMerged      MQState = "MERGED"
	MQStateEjected     MQState = "EJECTED"
)

// MQItem represents a single pull request tracked in the merge queue.
type MQItem struct {
	PRNumber       int       `json:"pr_number"`
	TaskID         string    `json:"task_id"`
	Branch         string    `json:"branch"`
	BuilderName    string    `json:"builder_name,omitempty"`
	HeadSHA        string    `json:"head_sha"`
	DiffSHA        string    `json:"diff_sha"`
	OwnedPaths     []string  `json:"owned_paths,omitempty"`
	ChangedFiles   []string  `json:"changed_files,omitempty"`
	NeedsHumanAppr bool      `json:"needs_human_approval,omitempty"`
	Priority       int       `json:"priority"`
	State          MQState   `json:"state"`
	BatchID        string    `json:"batch_id,omitempty"`
	EjectReason    string    `json:"eject_reason,omitempty"`
	ConflictFiles  []string  `json:"conflict_files,omitempty"`
	EnqueuedAt     time.Time `json:"enqueued_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// MQStore is the crash-durable persisted state of the merge queue.
type MQStore struct {
	SchemaVersion string    `json:"schema_version"`
	BaseBranch    string    `json:"base_branch"`
	Paused        bool      `json:"paused"`
	ActiveBatchID string    `json:"active_batch_id,omitempty"`
	Items         []MQItem  `json:"items"`
	UpdatedAt     time.Time `json:"updated_at"`
}

// MQSummary aggregates merge-queue item counts and status for TUI/CLI surfaces.
type MQSummary struct {
	Total         int             `json:"total"`
	Queued        int             `json:"queued"`
	Precheck      int             `json:"precheck"`
	BatchVerify   int             `json:"batch_verify"`
	Bisecting     int             `json:"bisecting"`
	Landing       int             `json:"landing"`
	Merged        int             `json:"merged"`
	Ejected       int             `json:"ejected"`
	Paused        bool            `json:"paused"`
	ActiveBatchID string          `json:"active_batch_id,omitempty"`
	ByState       map[MQState]int `json:"by_state,omitempty"`
}

// MQConfig holds resolved merge-queue runtime settings.
type MQConfig struct {
	BatchSize, FlakyRetries      int
	VerifyTimeout, CheckInterval time.Duration
	MergeMethod, BaseBranch      string
	MergePolicy                  bsq.MergePolicy
}

// MQStorePath returns the path to the merge-queue state file (<workdir>/.bsq/mq/queue.json).
func MQStorePath(workdir string) string { return bsq.ResolveRepoStatePath(workdir, "mq", "queue.json") }

func normalizeMergeMethod(raw string) string {
	switch m := strings.ToLower(strings.TrimSpace(raw)); m {
	case "squash", "merge", "rebase":
		return m
	default:
		return bsq.DefaultMQMergeMethod
	}
}

// ResolveMQConfig resolves merge-queue configuration using 4-tier precedence.
func ResolveMQConfig(workdir string, explicit MQConfig, getenv func(string) string) MQConfig {
	var explicitTimeout, explicitInterval *time.Duration
	if explicit.VerifyTimeout > 0 {
		d := explicit.VerifyTimeout
		explicitTimeout = &d
	}
	if explicit.CheckInterval > 0 {
		d := explicit.CheckInterval
		explicitInterval = &d
	}
	var explicitRetries *int64
	if explicit.FlakyRetries > 0 {
		r := int64(explicit.FlakyRetries)
		explicitRetries = &r
	}
	rawPolicy := strings.ToLower(strings.TrimSpace(bsq.ResolveStringConfig(string(explicit.MergePolicy), workdir, "BSQ_MERGE_POLICY", string(bsq.MergePolicyAuto), getenv)))
	policy, err := resolveMergePolicyFromValue(rawPolicy)
	if err != nil {
		policy = bsq.MergePolicyAuto
	}
	return MQConfig{
		BatchSize:     int(bsq.ResolveInt64Config(int64(explicit.BatchSize), workdir, bsq.EnvMQBatchSize, bsq.DefaultMQBatchSize, getenv)),
		VerifyTimeout: bsq.ResolveDurationConfig(explicitTimeout, workdir, bsq.EnvMQVerifyTimeout, bsq.DefaultMQVerifyTimeout, false, getenv),
		FlakyRetries:  int(bsq.ResolveNonNegativeInt64Config(explicitRetries, workdir, bsq.EnvMQFlakyRetries, bsq.DefaultMQFlakyRetries, getenv)),
		MergeMethod:   normalizeMergeMethod(bsq.ResolveStringConfig(explicit.MergeMethod, workdir, bsq.EnvMQMergeMethod, bsq.DefaultMQMergeMethod, getenv)),
		CheckInterval: bsq.ResolveDurationConfig(explicitInterval, workdir, bsq.EnvMQCheckInterval, bsq.DefaultMQCheckInterval, false, getenv),
		MergePolicy:   policy,
		BaseBranch:    bsq.FirstNonEmpty(strings.TrimSpace(explicit.BaseBranch), "main"),
	}
}

func withMQLock(workdir string, exclusive bool, fn func() error) error {
	if strings.TrimSpace(workdir) == "" {
		return errors.New("mq: workdir must not be empty")
	}
	lockPath := MQStorePath(workdir) + ".lock"
	if err := os.MkdirAll(filepath.Dir(lockPath), 0o755); err != nil {
		return fmt.Errorf("mq: create lock dir: %w", err)
	}
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return fmt.Errorf("mq: open lock %s: %w", lockPath, err)
	}
	defer func() { _ = f.Close() }()
	how := syscall.LOCK_SH
	if exclusive {
		how = syscall.LOCK_EX
	}
	if err := syscall.Flock(int(f.Fd()), how); err != nil {
		return fmt.Errorf("mq: flock %s: %w", lockPath, err)
	}
	defer func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN) }()
	return fn()
}

func normalizeMQStore(s *MQStore) {
	if s.SchemaVersion == "" {
		s.SchemaVersion = MQSchemaVersion
	}
	if s.BaseBranch == "" {
		s.BaseBranch = "main"
	}
	if s.Items == nil {
		s.Items = []MQItem{}
	}
}

func loadMQStoreUnlocked(workdir string) (MQStore, error) {
	path := MQStorePath(workdir)
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return MQStore{SchemaVersion: MQSchemaVersion, BaseBranch: "main", Items: []MQItem{}}, nil
		}
		return MQStore{}, fmt.Errorf("mq: read %s: %w", path, err)
	}
	var store MQStore
	if err := json.Unmarshal(data, &store); err != nil {
		return MQStore{}, fmt.Errorf("mq: parse %s: %w", path, err)
	}
	normalizeMQStore(&store)
	return store, nil
}

func saveMQStoreUnlocked(workdir string, store MQStore) error {
	normalizeMQStore(&store)
	if store.UpdatedAt.IsZero() {
		store.UpdatedAt = time.Now().UTC()
	}
	_ = bsq.EnsureGitInfoExclude(workdir, ".bsq/")
	return bsq.WriteJSONAtomic(MQStorePath(workdir), store, 0o644)
}

func updateMQStore(workdir string, nowFn func() time.Time, fn func(*MQStore) error) (MQStore, error) {
	var store MQStore
	err := withMQLock(workdir, true, func() error {
		var err error
		if store, err = loadMQStoreUnlocked(workdir); err != nil {
			return err
		}
		if err := fn(&store); err != nil {
			return err
		}
		if nowFn != nil {
			store.UpdatedAt = nowFn().UTC()
		} else {
			store.UpdatedAt = time.Now().UTC()
		}
		return saveMQStoreUnlocked(workdir, store)
	})
	return store, err
}

// LoadMQStore reads the persisted merge-queue store under a shared Flock.
func LoadMQStore(workdir string) (MQStore, error) {
	if _, err := os.Stat(MQStorePath(workdir)); os.IsNotExist(err) {
		return MQStore{SchemaVersion: MQSchemaVersion, BaseBranch: "main", Items: []MQItem{}}, nil
	}
	var store MQStore
	err := withMQLock(workdir, false, func() error {
		var err error
		store, err = loadMQStoreUnlocked(workdir)
		return err
	})
	return store, err
}

// SaveMQStore atomically writes the merge-queue store under an exclusive Flock.
func SaveMQStore(workdir string, store MQStore) error {
	return withMQLock(workdir, true, func() error { return saveMQStoreUnlocked(workdir, store) })
}

// MQEnqueueOptions configures EnqueueMQ.
type MQEnqueueOptions struct {
	Workdir, TaskID, Branch, BuilderName, HeadSHA, DiffSHA, BaseRef, Session string
	PRNumber, Priority                                                       int
	OwnedPaths, ChangedFiles                                                 []string
	NeedsHumanAppr, SkipCriticCheck                                          bool
	Now                                                                      func() time.Time
	Getenv                                                                   func(string) string
}

// EnqueueMQ validates Critic verdict freshness (unless SkipCriticCheck is true),
// persists the item to queue.json, and appends EventMQEnqueued to the run ledger.
func EnqueueMQ(ctx context.Context, opts MQEnqueueOptions) (MQItem, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(opts.Workdir) == "" {
		return MQItem{}, errors.New("mq enqueue: workdir is required")
	}
	if opts.PRNumber <= 0 {
		return MQItem{}, fmt.Errorf("mq enqueue: invalid pr_number %d", opts.PRNumber)
	}
	if strings.TrimSpace(opts.Branch) == "" {
		return MQItem{}, errors.New("mq enqueue: branch is required")
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn().UTC()

	headSHA := strings.TrimSpace(opts.HeadSHA)
	if headSHA == "" {
		resolved, err := gitRevParse(ctx, opts.Workdir, opts.Branch)
		if err != nil {
			return MQItem{}, fmt.Errorf("mq enqueue: resolve head sha for %s: %w", opts.Branch, err)
		}
		headSHA = resolved
	}
	baseRef := strings.TrimSpace(opts.BaseRef)
	if baseRef == "" {
		if store, err := LoadMQStore(opts.Workdir); err == nil && store.BaseBranch != "" {
			baseRef = store.BaseBranch
		} else {
			baseRef = "main"
		}
	}

	diffSHA := strings.TrimSpace(opts.DiffSHA)
	if !opts.SkipCriticCheck {
		if strings.TrimSpace(opts.TaskID) == "" {
			return MQItem{}, errors.New("mq enqueue: task_id is required when critic check is enabled")
		}
		verdict, err := LoadLatestCriticVerdict(opts.Workdir, opts.TaskID)
		if err != nil {
			return MQItem{}, fmt.Errorf("mq enqueue: load critic verdict: %w", err)
		}
		if verdict.Verdict != VerdictPass {
			return MQItem{}, fmt.Errorf("mq enqueue: critic verdict for %s is %s, want PASS", opts.TaskID, verdict.Verdict)
		}
		if err := VerifyVerdictFreshness(ctx, opts.Workdir, verdict, baseRef, headSHA); err != nil {
			return MQItem{}, fmt.Errorf("mq enqueue: %w", err)
		}
		if diffSHA == "" {
			diffSHA = verdict.DiffSHA
		}
	}

	ownedPaths := append([]string(nil), opts.OwnedPaths...)
	if len(ownedPaths) == 0 && strings.TrimSpace(opts.TaskID) != "" {
		if contract, err := LoadAcceptanceContract(opts.Workdir, opts.TaskID); err == nil {
			ownedPaths = append([]string(nil), contract.OwnedPaths...)
		}
	}
	changedFiles := append([]string(nil), opts.ChangedFiles...)
	if len(changedFiles) == 0 {
		if files, err := gitDiffNameOnly(ctx, opts.Workdir, baseRef, headSHA); err == nil {
			changedFiles = files
		}
	}
	if diffSHA == "" {
		if computed, err := ComputeDiffSHA(ctx, opts.Workdir, baseRef, headSHA); err == nil {
			diffSHA = computed
		}
	}

	item := MQItem{
		PRNumber: opts.PRNumber, TaskID: opts.TaskID, Branch: opts.Branch, BuilderName: opts.BuilderName,
		HeadSHA: headSHA, DiffSHA: diffSHA, OwnedPaths: ownedPaths, ChangedFiles: changedFiles,
		NeedsHumanAppr: opts.NeedsHumanAppr, Priority: opts.Priority, State: MQStateQueued,
		EnqueuedAt: now, UpdatedAt: now,
	}
	if _, err := updateMQStore(opts.Workdir, nowFn, func(store *MQStore) error {
		for i := range store.Items {
			if store.Items[i].PRNumber != opts.PRNumber {
				continue
			}
			if store.Items[i].State != MQStateEjected && store.Items[i].State != MQStateMerged {
				return fmt.Errorf("mq enqueue: PR #%d already in queue (state %s)", opts.PRNumber, store.Items[i].State)
			}
			store.Items[i] = item
			return nil
		}
		store.Items = append(store.Items, item)
		return nil
	}); err != nil {
		return MQItem{}, err
	}

	bsq.AppendGateLedgerEventBestEffort(opts.Workdir, "", 0o755, false, opts.Getenv, nil, ledger.EventMQEnqueued, opts.Session, "", item.TaskID, ledger.MQEntry{
		PR: item.PRNumber, Branch: item.Branch, TaskID: item.TaskID,
	})
	return item, nil
}

// EjectMQ transitions the given PR in queue.json to MQStateEjected with reason and conflictFiles.
func EjectMQ(workdir string, prNumber int, reason string, conflictFiles []string) (MQItem, error) {
	var updated MQItem
	_, err := updateMQStore(workdir, nil, func(store *MQStore) error {
		for i := range store.Items {
			if store.Items[i].PRNumber == prNumber {
				now := time.Now().UTC()
				store.Items[i].State = MQStateEjected
				store.Items[i].EjectReason = reason
				store.Items[i].ConflictFiles = append([]string(nil), conflictFiles...)
				store.Items[i].UpdatedAt = now
				updated = store.Items[i]
				return nil
			}
		}
		return fmt.Errorf("mq eject: PR #%d not found in queue", prNumber)
	})
	return updated, err
}

// PauseMQ sets Paused=true on the merge-queue store.
func PauseMQ(workdir string) (MQStore, error) { return setMQPaused(workdir, true) }

// ResumeMQ sets Paused=false on the merge-queue store.
func ResumeMQ(workdir string) (MQStore, error) { return setMQPaused(workdir, false) }

func setMQPaused(workdir string, paused bool) (MQStore, error) {
	return updateMQStore(workdir, nil, func(store *MQStore) error {
		store.Paused = paused
		return nil
	})
}

// SummariseMQStore computes per-state counts and active queue metadata.
func SummariseMQStore(store MQStore) MQSummary {
	summary := MQSummary{Total: len(store.Items), Paused: store.Paused, ActiveBatchID: store.ActiveBatchID, ByState: make(map[MQState]int)}
	counters := map[MQState]*int{
		MQStateQueued: &summary.Queued, MQStatePrecheck: &summary.Precheck, MQStateBatchVerify: &summary.BatchVerify,
		MQStateBisecting: &summary.Bisecting, MQStateLanding: &summary.Landing, MQStateMerged: &summary.Merged, MQStateEjected: &summary.Ejected,
	}
	for _, it := range store.Items {
		summary.ByState[it.State]++
		if ptr, ok := counters[it.State]; ok {
			*ptr++
		}
	}
	return summary
}

// FormatMQStatus formats the merge-queue store as JSON or human-readable text.
func FormatMQStatus(store MQStore, asJSON bool) (string, error) {
	if asJSON {
		data, err := json.MarshalIndent(store, "", "  ")
		if err != nil {
			return "", err
		}
		return string(data) + "\n", nil
	}
	sum := SummariseMQStore(store)
	var b strings.Builder
	fmt.Fprintf(&b, "Merge Queue (base=%s paused=%t total=%d queued=%d merged=%d ejected=%d)\n",
		store.BaseBranch, store.Paused, sum.Total, sum.Queued, sum.Merged, sum.Ejected)
	if store.ActiveBatchID != "" {
		fmt.Fprintf(&b, "Active Batch: %s\n", store.ActiveBatchID)
	}
	for _, it := range store.Items {
		gated := ""
		if it.NeedsHumanAppr {
			gated = " [human-approval]"
		}
		fmt.Fprintf(&b, "- PR #%d [%s] prio=%d branch=%s task=%s%s", it.PRNumber, it.State, it.Priority, it.Branch, it.TaskID, gated)
		if it.EjectReason != "" {
			fmt.Fprintf(&b, " reason=%q", it.EjectReason)
		}
		b.WriteByte('\n')
	}
	return b.String(), nil
}

// MergeTreeResult holds the parsed output of `git merge-tree --write-tree --no-messages --name-only -z`.
type MergeTreeResult struct {
	Clean         bool
	TreeOID       string
	ConflictFiles []string
}

// ParseMergeTreeOutput parses NUL-delimited stdout from `git merge-tree --write-tree --no-messages --name-only -z`.
func ParseMergeTreeOutput(stdout []byte, exitCode int) (MergeTreeResult, error) {
	if exitCode < 0 || exitCode > 1 {
		return MergeTreeResult{}, fmt.Errorf("git merge-tree exited with code %d", exitCode)
	}
	var tokens []string
	for _, tok := range bytes.Split(stdout, []byte{0}) {
		if len(tok) > 0 {
			tokens = append(tokens, string(tok))
		}
	}
	if len(tokens) == 0 {
		return MergeTreeResult{}, errors.New("git merge-tree produced empty output")
	}
	treeOID := strings.TrimRight(tokens[0], "\r\n")
	if exitCode == 0 {
		return MergeTreeResult{Clean: true, TreeOID: treeOID}, nil
	}
	seen := make(map[string]struct{}, len(tokens)-1)
	conflicts := make([]string, 0, len(tokens)-1)
	for _, path := range tokens[1:] {
		if _, ok := seen[path]; !ok {
			seen[path] = struct{}{}
			conflicts = append(conflicts, path)
		}
	}
	return MergeTreeResult{TreeOID: treeOID, ConflictFiles: conflicts}, nil
}

// MergeTreeCheck runs zero-worktree `git merge-tree --write-tree --no-messages --name-only -z`.
func MergeTreeCheck(ctx context.Context, workdir, baseOID, branchOID string) (MergeTreeResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	cmd := exec.CommandContext(ctx, "git", "-C", workdir, "merge-tree", "--write-tree", "--no-messages", "--name-only", "-z", baseOID, branchOID)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	exitCode := 0
	if err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			return MergeTreeResult{}, fmt.Errorf("git merge-tree: %w (%s)", err, strings.TrimSpace(stderr.String()))
		}
		exitCode = exitErr.ExitCode()
	}
	if exitCode < 0 || exitCode > 1 {
		return MergeTreeResult{}, fmt.Errorf("git merge-tree exit %d: %s", exitCode, strings.TrimSpace(stderr.String()))
	}
	return ParseMergeTreeOutput(stdout.Bytes(), exitCode)
}

// ParkedMQItem describes a downstream PR parked behind a pending human-approval PR.
type ParkedMQItem struct {
	Item         MQItem
	BlockedByPRs []int
	OverlapPaths []string
}

// MQPartitionResult is the result of PartitionMQBatch.
type MQPartitionResult struct {
	Gated, Runnable []MQItem
	Parked          []ParkedMQItem
}

// PartitionMQBatch sorts QUEUED items and enforces Failure Matrix #4 human-approval partitioning.
func PartitionMQBatch(items []MQItem, policy bsq.MergePolicy) MQPartitionResult {
	queued := make([]MQItem, 0, len(items))
	for _, it := range items {
		if it.State == MQStateQueued {
			queued = append(queued, it)
		}
	}
	sort.Slice(queued, func(i, j int) bool {
		if queued[i].Priority != queued[j].Priority {
			return queued[i].Priority < queued[j].Priority
		}
		if !queued[i].EnqueuedAt.Equal(queued[j].EnqueuedAt) {
			return queued[i].EnqueuedAt.Before(queued[j].EnqueuedAt)
		}
		return queued[i].PRNumber < queued[j].PRNumber
	})
	if policy == bsq.MergePolicyHumanApproval {
		return MQPartitionResult{Gated: queued}
	}
	var res MQPartitionResult
	var blockedPaths []string
	var gatedPRs []int
	for _, it := range queued {
		if it.NeedsHumanAppr {
			res.Gated = append(res.Gated, it)
			gatedPRs = append(gatedPRs, it.PRNumber)
			blockedPaths = append(append(blockedPaths, it.OwnedPaths...), it.ChangedFiles...)
			continue
		}
		candidatePaths := it.ChangedFiles
		if len(candidatePaths) == 0 {
			candidatePaths = it.OwnedPaths
		}
		if overlaps := intersectingPaths(candidatePaths, blockedPaths); len(overlaps) > 0 {
			res.Parked = append(res.Parked, ParkedMQItem{Item: it, BlockedByPRs: append([]int(nil), gatedPRs...), OverlapPaths: overlaps})
			continue
		}
		res.Runnable = append(res.Runnable, it)
	}
	return res
}

func intersectingPaths(candidatePaths, blockedPaths []string) []string {
	if len(candidatePaths) == 0 || len(blockedPaths) == 0 {
		return nil
	}
	seen := make(map[string]struct{})
	var out []string
	for _, cp := range candidatePaths {
		for _, bp := range blockedPaths {
			if cp == bp || policy.MatchGlob(bp, cp) || policy.MatchGlob(cp, bp) {
				if _, ok := seen[cp]; !ok {
					seen[cp] = struct{}{}
					out = append(out, cp)
				}
				break
			}
		}
	}
	return out
}

// MQGitRunner abstracts git operations used by the merge queue.
type MQGitRunner interface {
	RevParse(ctx context.Context, workdir, ref string) (string, error)
	FetchAndRevParse(ctx context.Context, workdir, baseBranch string) (string, error)
	MergeTree(ctx context.Context, workdir, baseOID, branchOID string) (MergeTreeResult, error)
	CommitTree(ctx context.Context, workdir, treeOID string, parents []string, message string) (string, error)
	UpdateRef(ctx context.Context, workdir, refName, oid string) error
	DeleteRef(workdir, refName string) error
	AddWorktree(ctx context.Context, workdir, wtPath, oid string) error
	RemoveWorktree(workdir, wtPath string) error
	DiffSHA(ctx context.Context, workdir, baseRef, headRef string) (string, error)
	LogMessages(ctx context.Context, workdir, revRange string) (string, error)
}

// MQGHMergeOptions configures MQGHRunner.MergePR.
type MQGHMergeOptions struct {
	PRNumber                          int
	Method, HeadSHA, Body, ApprovedBy string
}

// MQGHChecksStatus represents the aggregate state of `gh pr checks`.
type MQGHChecksStatus string

const (
	MQGHChecksPassed  MQGHChecksStatus = "PASSED"
	MQGHChecksPending MQGHChecksStatus = "PENDING"
	MQGHChecksFailed  MQGHChecksStatus = "FAILED"
)

// MQGHRunner abstracts GitHub CLI operations used by the merge queue.
type MQGHRunner interface {
	CommentPR(ctx context.Context, workdir string, prNumber int, body string) error
	CheckPR(ctx context.Context, workdir string, prNumber int) (MQGHChecksStatus, string, error)
	MergePR(ctx context.Context, workdir string, opts MQGHMergeOptions) error
}

// DefaultMQGitRunner executes real git commands against workdir.
type DefaultMQGitRunner struct{}

func (DefaultMQGitRunner) RevParse(ctx context.Context, workdir, ref string) (string, error) {
	return gitRevParse(ctx, workdir, ref)
}
func (DefaultMQGitRunner) FetchAndRevParse(ctx context.Context, workdir, baseBranch string) (string, error) {
	if _, err := bsq.RunGitOutput(ctx, workdir, "fetch", "origin", baseBranch); err == nil {
		if oid, revErr := gitRevParse(ctx, workdir, "origin/"+baseBranch); revErr == nil {
			return oid, nil
		}
	}
	return gitRevParse(ctx, workdir, baseBranch)
}
func (DefaultMQGitRunner) MergeTree(ctx context.Context, workdir, baseOID, branchOID string) (MergeTreeResult, error) {
	return MergeTreeCheck(ctx, workdir, baseOID, branchOID)
}
func (DefaultMQGitRunner) CommitTree(ctx context.Context, workdir, treeOID string, parents []string, message string) (string, error) {
	args := []string{"-c", "user.name=BorderSquirrel MQ", "-c", "user.email=mq@bsq.local", "commit-tree", treeOID}
	for _, p := range parents {
		args = append(args, "-p", p)
	}
	out, err := bsq.RunGitOutput(ctx, workdir, append(args, "-m", message)...)
	return strings.TrimSpace(out), wrapErr("git commit-tree", err)
}
func (DefaultMQGitRunner) UpdateRef(ctx context.Context, workdir, refName, oid string) error {
	_, err := bsq.RunGitOutput(ctx, workdir, "update-ref", refName, oid)
	return wrapErr("git update-ref "+refName, err)
}
func (DefaultMQGitRunner) DeleteRef(workdir, refName string) error {
	_, err := bsq.RunGitOutput(context.Background(), workdir, "update-ref", "-d", refName)
	return wrapErr("git update-ref -d "+refName, err)
}
func (DefaultMQGitRunner) AddWorktree(ctx context.Context, workdir, wtPath, oid string) error {
	return addDetachedWorktree(ctx, workdir, wtPath, oid)
}
func (DefaultMQGitRunner) RemoveWorktree(workdir, wtPath string) error {
	return removeDetachedWorktree(workdir, wtPath)
}
func (DefaultMQGitRunner) DiffSHA(ctx context.Context, workdir, baseRef, headRef string) (string, error) {
	return ComputeDiffSHA(ctx, workdir, baseRef, headRef)
}
func (DefaultMQGitRunner) LogMessages(ctx context.Context, workdir, revRange string) (string, error) {
	out, err := bsq.RunGitOutput(ctx, workdir, "log", "--format=%B", revRange)
	return out, wrapErr("git log "+revRange, err)
}

func wrapErr(op string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%s: %w", op, err)
}

// DefaultMQGHRunner executes real `gh` CLI commands.
type DefaultMQGHRunner struct{}

func (DefaultMQGHRunner) CommentPR(ctx context.Context, workdir string, prNumber int, body string) error {
	if _, err := gh.RunGHOutput(ctx, gh.GHExecOptions{Workdir: workdir, Role: "mq"}, "pr", "comment", strconv.Itoa(prNumber), "--body", body); err != nil {
		return fmt.Errorf("gh pr comment #%d: %w", prNumber, err)
	}
	return nil
}

func (DefaultMQGHRunner) CheckPR(ctx context.Context, workdir string, prNumber int) (MQGHChecksStatus, string, error) {
	cmd, err := gh.NewGHCommand(ctx, gh.GHExecOptions{Workdir: workdir, Role: "mq"}, "pr", "checks", strconv.Itoa(prNumber))
	if err != nil {
		return MQGHChecksFailed, err.Error(), nil
	}
	out, err := cmd.CombinedOutput()
	outStr := strings.TrimSpace(string(out))
	if err == nil {
		return MQGHChecksPassed, outStr, nil
	}
	var exitErr *exec.ExitError
	if errors.As(err, &exitErr) && exitErr.ExitCode() == 8 {
		return MQGHChecksPending, outStr, nil
	}
	return MQGHChecksFailed, outStr, nil
}

// FormatApprovedByTrailer sanitises approvedBy and formats `BSQ-Approved-By: <value>`.
func FormatApprovedByTrailer(approvedBy string) string {
	if val := bsq.SanitiseTrailerValue(approvedBy); val != "" {
		return "BSQ-Approved-By: " + val
	}
	return ""
}

func appendTrailerToBody(body, trailer string) string {
	if strings.TrimSpace(trailer) == "" {
		return body
	}
	trimmed := strings.TrimRight(body, "\r\n")
	if trimmed == "" {
		return trailer
	}
	if strings.Contains(trimmed, "\n\n") {
		return trimmed + "\n" + trailer
	}
	return trimmed + "\n\n" + trailer
}

// BuildGHMergeArgs constructs the exact `gh pr merge` arguments enforcing Amendment 1.2.
func BuildGHMergeArgs(opts MQGHMergeOptions) []string {
	method := normalizeMergeMethod(opts.Method)
	args := []string{"pr", "merge", strconv.Itoa(opts.PRNumber), "--" + method, "--match-head-commit", opts.HeadSHA}
	body := opts.Body
	if trailer := FormatApprovedByTrailer(opts.ApprovedBy); trailer != "" {
		body = appendTrailerToBody(body, trailer)
	}
	if (method == "squash" || method == "merge") && strings.TrimSpace(body) != "" {
		args = append(args, "--body", body)
	}
	return args
}

func (DefaultMQGHRunner) MergePR(ctx context.Context, workdir string, opts MQGHMergeOptions) error {
	if _, err := gh.RunGHOutput(ctx, gh.GHExecOptions{Workdir: workdir, Role: "mq"}, BuildGHMergeArgs(opts)...); err != nil {
		return fmt.Errorf("gh pr merge #%d: %w", opts.PRNumber, err)
	}
	return nil
}

// GHAppMQRunner implements MQGHRunner using the pure-stdlib GHClient and a GitHub App token source.
type GHAppMQRunner struct{ Client *gh.GHClient }

// NewGHAppMQRunner constructs a GHAppMQRunner scoped to the "mq" role permissions.
func NewGHAppMQRunner(cfg gh.GHAppConfig, repoName string) *GHAppMQRunner {
	ts := gh.NewGHAppTokenSource(cfg)
	var provider gh.TokenProvider
	if strings.TrimSpace(repoName) != "" {
		provider = ts.For("mq", repoName)
	} else {
		provider = ts.For("mq")
	}
	return &GHAppMQRunner{Client: gh.NewGHClient(cfg.APIBaseURL, provider, cfg.HTTPClient)}
}

// ResolveMQGHRunner returns a GHAppMQRunner when a GitHub App is configured, or DefaultMQGHRunner.
func ResolveMQGHRunner(workdir string, getenv func(string) string) (MQGHRunner, error) {
	cfg, ok, err := gh.ResolveGHAppConfig(workdir, getenv)
	if err != nil {
		return nil, err
	}
	if !ok {
		return DefaultMQGHRunner{}, nil
	}
	_, repo, _ := bsq.ResolveGitHubRepo(workdir)
	return NewGHAppMQRunner(cfg, repo), nil
}

func (r *GHAppMQRunner) CommentPR(ctx context.Context, workdir string, prNumber int, body string) error {
	owner, repo, err := bsq.ResolveGitHubRepo(workdir)
	if err != nil {
		return err
	}
	return r.Client.CommentPullRequest(ctx, owner, repo, prNumber, body)
}

func (r *GHAppMQRunner) CheckPR(ctx context.Context, workdir string, prNumber int) (MQGHChecksStatus, string, error) {
	owner, repo, err := bsq.ResolveGitHubRepo(workdir)
	if err != nil {
		return MQGHChecksFailed, "", err
	}
	checkCtx := gh.WithGHForceRefresh(ctx)
	pr, err := r.Client.GetPullRequest(checkCtx, owner, repo, prNumber)
	if err != nil {
		return MQGHChecksFailed, "", err
	}
	runs, err := r.Client.ListCheckRunsForRef(checkCtx, owner, repo, pr.HeadSHA)
	if err != nil {
		return MQGHChecksFailed, "", err
	}
	return aggregateGHCheckRuns(runs), fmt.Sprintf("%d check run(s) inspected", len(runs)), nil
}

func aggregateGHCheckRuns(runs []gh.GHCheckRun) MQGHChecksStatus {
	hasPending := false
	for _, run := range runs {
		if !strings.EqualFold(strings.TrimSpace(run.Status), "completed") {
			hasPending = true
			continue
		}
		switch strings.ToLower(strings.TrimSpace(run.Conclusion)) {
		case "failure", "timed_out", "cancelled", "action_required", "startup_failure":
			return MQGHChecksFailed
		}
	}
	if hasPending {
		return MQGHChecksPending
	}
	return MQGHChecksPassed
}

func (r *GHAppMQRunner) MergePR(ctx context.Context, workdir string, opts MQGHMergeOptions) error {
	owner, repo, err := bsq.ResolveGitHubRepo(workdir)
	if err != nil {
		return err
	}
	body := opts.Body
	if trailer := FormatApprovedByTrailer(opts.ApprovedBy); trailer != "" {
		body = appendTrailerToBody(body, trailer)
	}
	return r.Client.MergePullRequest(ctx, owner, repo, opts.PRNumber, gh.GHMergeRequest{
		MergeMethod: normalizeMergeMethod(opts.Method), SHA: opts.HeadSHA, CommitMessage: body,
	})
}

type lazyMQGHRunner struct {
	workdir string
	getenv  func(string) string
}

func (l lazyMQGHRunner) CommentPR(ctx context.Context, workdir string, prNumber int, body string) error {
	r, err := ResolveMQGHRunner(l.workdir, l.getenv)
	if err != nil {
		return err
	}
	return r.CommentPR(ctx, workdir, prNumber, body)
}
func (l lazyMQGHRunner) CheckPR(ctx context.Context, workdir string, prNumber int) (MQGHChecksStatus, string, error) {
	r, err := ResolveMQGHRunner(l.workdir, l.getenv)
	if err != nil {
		return MQGHChecksFailed, "", err
	}
	return r.CheckPR(ctx, workdir, prNumber)
}
func (l lazyMQGHRunner) MergePR(ctx context.Context, workdir string, opts MQGHMergeOptions) error {
	r, err := ResolveMQGHRunner(l.workdir, l.getenv)
	if err != nil {
		return err
	}
	return r.MergePR(ctx, workdir, opts)
}

// ExtractCommitTrailers extracts and sanitises BSQ-* and legacy FlightDeck-* trailers.
func ExtractCommitTrailers(logText string, item MQItem) string {
	suffixes := []string{"Run", "Role", "Task", "Critic"}
	found := make(map[string]string, len(suffixes))
	for _, rawLine := range strings.Split(logText, "\n") {
		line := strings.TrimSpace(rawLine)
		for _, suffix := range suffixes {
			canonicalKey := "BSQ-" + suffix
			if strings.HasPrefix(line, canonicalKey+":") {
				if val := bsq.SanitiseTrailerValue(strings.TrimPrefix(line, canonicalKey+":")); val != "" {
					found[canonicalKey] = val
				}
				continue
			}
			legacyKey := "FlightDeck-" + suffix
			if found[canonicalKey] == "" && strings.HasPrefix(line, legacyKey+":") {
				if val := bsq.SanitiseTrailerValue(strings.TrimPrefix(line, legacyKey+":")); val != "" {
					found[canonicalKey] = val
				}
			}
		}
	}
	if found["BSQ-Task"] == "" && strings.TrimSpace(item.TaskID) != "" {
		found["BSQ-Task"] = bsq.SanitiseTrailerValue(item.TaskID)
	}
	if found["BSQ-Role"] == "" {
		found["BSQ-Role"] = "builder"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Merged PR #%d (%s)", item.PRNumber, item.Branch)
	hasTrailer := false
	for _, suffix := range suffixes {
		if v := found["BSQ-"+suffix]; v != "" {
			if !hasTrailer {
				b.WriteString("\n\n")
				hasTrailer = true
			} else {
				b.WriteByte('\n')
			}
			fmt.Fprintf(&b, "BSQ-%s: %s", suffix, v)
		}
	}
	return b.String()
}

// FormatMQEjectionMessage formats the board notification for an ejected PR.
func FormatMQEjectionMessage(item MQItem, builderAlive bool, failureSummary string) string {
	summary := bsq.FirstNonEmpty(SummariseTestFailure(failureSummary), strings.TrimSpace(failureSummary))
	conflicts := "none"
	if len(item.ConflictFiles) > 0 {
		conflicts = strings.Join(item.ConflictFiles, ", ")
	}
	reason := bsq.FirstNonEmpty(strings.TrimSpace(item.EjectReason), "merge queue verification failed")
	if builderAlive && strings.TrimSpace(item.BuilderName) != "" {
		var b strings.Builder
		fmt.Fprintf(&b, "@%s [mq:ejected] PR #%d (%s) ejected: %s", item.BuilderName, item.PRNumber, item.Branch, reason)
		if len(item.ConflictFiles) > 0 {
			fmt.Fprintf(&b, "\nConflict files: %s", conflicts)
		}
		if summary != "" {
			fmt.Fprintf(&b, "\nFailure summary: %s", summary)
		}
		return b.String()
	}
	if summary == "" {
		summary = reason
	}
	return fmt.Sprintf(
		"@cto [escalate] MQ ejected PR #%d (%s)\n"+
			"1. **Why this needs your attention:** Builder %q is not active; %s\n"+
			"2. **Blast radius:** PR #%d (task=%s, branch=%s, conflicts=%s)\n"+
			"3. **Verification status:** %s\n"+
			"4. **Decision needed & CTO recommendation:** Re-assign a builder to rebase/fix PR #%d and re-enqueue.",
		item.PRNumber, item.Branch, bsq.FirstNonEmpty(item.BuilderName, "unknown"), reason,
		item.PRNumber, item.TaskID, item.Branch, conflicts, summary, item.PRNumber,
	)
}

// MQRunOptions configures RunMQ.
type MQRunOptions struct {
	Workdir, Session, ApprovedBy string
	Config                       MQConfig
	Once, SkipCriticCheck, YOLO  bool
	VerifyCommands               []string
	Git                          MQGitRunner
	GH                           MQGHRunner
	CheckRunner                  func(ctx context.Context, commands []string, opts CheckRunOptions) ([]CheckRunResult, bool)
	Notify                       func(msg string)
	IsBuilderAlive               func(builderName string) bool
	Getenv                       func(string) string
	Now                          func() time.Time
}

// MQRunResult summarises the work performed by RunMQ.
type MQRunResult struct {
	Merged, Ejected, Gated               []MQItem
	Parked                               []ParkedMQItem
	FlakyPasses, BisectCount, BatchesRun int
	Paused                               bool
}

// RunMQ processes the merge queue according to RFC-001 Section 3.4.
func RunMQ(ctx context.Context, opts MQRunOptions) (MQRunResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(opts.Workdir) == "" {
		return MQRunResult{}, errors.New("mq run: workdir is required")
	}
	cfg := ResolveMQConfig(opts.Workdir, opts.Config, opts.Getenv)
	yolo := opts.YOLO || bsq.ResolveYOLOEnv(opts.Getenv)
	if yolo {
		cfg.MergePolicy = bsq.MergePolicyAuto
	}
	gitRunner := opts.Git
	if gitRunner == nil {
		gitRunner = DefaultMQGitRunner{}
	}
	ghRunner := opts.GH
	if ghRunner == nil {
		ghRunner = lazyMQGHRunner{workdir: opts.Workdir, getenv: opts.Getenv}
	}
	checkRunner := opts.CheckRunner
	if checkRunner == nil {
		checkRunner = RunChecks
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}

	var result MQRunResult
	emittedParked := make(map[int]struct{})
	for {
		if ctx.Err() != nil {
			return result, ctx.Err()
		}
		store, err := LoadMQStore(opts.Workdir)
		if err != nil {
			return result, err
		}
		if store.Paused {
			result.Paused = true
			return result, nil
		}
		itemsForPartition := store.Items
		if yolo {
			itemsForPartition = append([]MQItem(nil), store.Items...)
			for i := range itemsForPartition {
				itemsForPartition[i].NeedsHumanAppr = false
			}
		}
		part := PartitionMQBatch(itemsForPartition, cfg.MergePolicy)
		result.Gated = part.Gated
		for _, p := range part.Parked {
			if _, seen := emittedParked[p.Item.PRNumber]; seen {
				continue
			}
			emittedParked[p.Item.PRNumber] = struct{}{}
			result.Parked = append(result.Parked, p)
			reason := fmt.Sprintf("mq_conflict_gated_pr: PR #%d overlaps gated PR(s) %v on %s", p.Item.PRNumber, p.BlockedByPRs, strings.Join(p.OverlapPaths, ", "))
			if !yolo {
				bsq.AppendGateLedgerEventBestEffort(opts.Workdir, "", 0o755, false, opts.Getenv, nil, ledger.EventEscalationOpened, opts.Session, "", p.Item.TaskID, ledger.EscalationInfo{
					ID: fmt.Sprintf("mq-gated-%d", p.Item.PRNumber), Reason: reason,
				})
				if opts.Notify != nil {
					opts.Notify(fmt.Sprintf("@coordinator [escalate] %s", reason))
				}
			} else if opts.Notify != nil {
				opts.Notify(fmt.Sprintf("@cto [mq:parked] %s", reason))
			}
		}
		if len(part.Runnable) == 0 {
			return result, nil
		}

		baseOID, err := gitRunner.FetchAndRevParse(ctx, opts.Workdir, cfg.BaseBranch)
		if err != nil {
			return result, fmt.Errorf("mq run: resolve base %s: %w", cfg.BaseBranch, err)
		}
		batch, nextBaseOID, err := assembleSpeculativeBatch(ctx, opts, cfg, gitRunner, baseOID, part.Runnable, &result, nowFn)
		if err != nil {
			return result, err
		}
		baseOID = nextBaseOID
		if len(batch) == 0 {
			if opts.Once {
				return result, nil
			}
			continue
		}

		result.BatchesRun++
		batchID := fmt.Sprintf("b-%d", nowFn().UTC().UnixNano())
		if err := setBatchState(opts.Workdir, batch, MQStateBatchVerify, batchID, nowFn); err != nil {
			return result, err
		}
		bisectRes, err := BisectBatch(ctx, baseOID, batch, BisectOptions{
			FlakyRetries: cfg.FlakyRetries,
			Verify: func(vCtx context.Context, curBase string, sub []MQItem) (bool, string, error) {
				return verifyBatchCandidate(vCtx, opts, cfg, gitRunner, checkRunner, curBase, sub, nowFn)
			},
			Land: func(lCtx context.Context, curBase string, sub []MQItem) (string, error) {
				return landBatch(lCtx, opts, cfg, gitRunner, ghRunner, curBase, sub, &result, nowFn)
			},
			Eject: func(eCtx context.Context, item MQItem, reason string) error {
				ejected, eErr := EjectMQ(opts.Workdir, item.PRNumber, reason, item.ConflictFiles)
				if eErr != nil {
					return eErr
				}
				result.Ejected = append(result.Ejected, ejected)
				notifyEjection(opts, ejected, reason)
				return nil
			},
			Requeue: func(rCtx context.Context, items []MQItem) error {
				return setBatchState(opts.Workdir, items, MQStateQueued, "", nowFn)
			},
			OnBisect: func(bCtx context.Context, sub []MQItem) error {
				return setBatchState(opts.Workdir, sub, MQStateBisecting, batchID, nowFn)
			},
		})
		_ = clearActiveBatchID(opts.Workdir, nowFn)
		if err != nil {
			return result, err
		}
		result.Merged = append(result.Merged, bisectRes.Merged...)
		result.FlakyPasses += bisectRes.FlakyPasses
		result.BisectCount += bisectRes.BisectCount
		if opts.Once {
			return result, nil
		}
	}
}

func assembleSpeculativeBatch(ctx context.Context, opts MQRunOptions, cfg MQConfig, gitRunner MQGitRunner, baseOID string, candidates []MQItem, result *MQRunResult, nowFn func() time.Time) ([]MQItem, string, error) {
	batch := make([]MQItem, 0, cfg.BatchSize)
	curOID := baseOID
	for _, item := range candidates {
		if len(batch) >= cfg.BatchSize {
			break
		}
		if err := setBatchState(opts.Workdir, []MQItem{item}, MQStatePrecheck, "", nowFn); err != nil {
			return nil, baseOID, err
		}
		baseCheck, err := gitRunner.MergeTree(ctx, opts.Workdir, baseOID, item.HeadSHA)
		if err != nil {
			_ = setBatchState(opts.Workdir, []MQItem{item}, MQStateQueued, "", nowFn)
			return nil, baseOID, err
		}
		if !baseCheck.Clean {
			ejected, eErr := EjectMQ(opts.Workdir, item.PRNumber, "merge conflict with base branch", baseCheck.ConflictFiles)
			if eErr != nil {
				return nil, baseOID, eErr
			}
			result.Ejected = append(result.Ejected, ejected)
			notifyEjection(opts, ejected, "merge conflict with base branch")
			continue
		}
		stepTreeOID, parents := baseCheck.TreeOID, []string{baseOID, item.HeadSHA}
		if curOID != baseOID {
			batchCheck, err := gitRunner.MergeTree(ctx, opts.Workdir, curOID, item.HeadSHA)
			if err != nil {
				_ = setBatchState(opts.Workdir, []MQItem{item}, MQStateQueued, "", nowFn)
				return nil, baseOID, err
			}
			if !batchCheck.Clean {
				if err := setBatchState(opts.Workdir, []MQItem{item}, MQStateQueued, "", nowFn); err != nil {
					return nil, baseOID, err
				}
				continue
			}
			stepTreeOID, parents = batchCheck.TreeOID, []string{curOID, item.HeadSHA}
		}
		commitOID, err := gitRunner.CommitTree(ctx, opts.Workdir, stepTreeOID, parents, fmt.Sprintf("bsq mq speculative fold PR #%d", item.PRNumber))
		if err != nil {
			_ = setBatchState(opts.Workdir, []MQItem{item}, MQStateQueued, "", nowFn)
			return nil, baseOID, err
		}
		curOID = commitOID
		batch = append(batch, item)
	}
	return batch, baseOID, nil
}

func verifyBatchCandidate(ctx context.Context, opts MQRunOptions, cfg MQConfig, gitRunner MQGitRunner, checkRunner func(context.Context, []string, CheckRunOptions) ([]CheckRunResult, bool), baseOID string, batch []MQItem, nowFn func() time.Time) (bool, string, error) {
	curOID := baseOID
	for _, item := range batch {
		mt, err := gitRunner.MergeTree(ctx, opts.Workdir, curOID, item.HeadSHA)
		if err != nil {
			return false, "", err
		}
		if !mt.Clean {
			return false, fmt.Sprintf("merge conflict on %s", strings.Join(mt.ConflictFiles, ", ")), nil
		}
		if curOID, err = gitRunner.CommitTree(ctx, opts.Workdir, mt.TreeOID, []string{curOID, item.HeadSHA}, fmt.Sprintf("bsq mq verify PR #%d", item.PRNumber)); err != nil {
			return false, "", err
		}
	}
	sanitised := sanitiseToken(fmt.Sprintf("%d", nowFn().UTC().UnixNano()))
	batchRef := "refs/bsq/mq/batch-" + sanitised
	if err := gitRunner.UpdateRef(ctx, opts.Workdir, batchRef, curOID); err != nil {
		return false, "", err
	}
	defer func() { _ = gitRunner.DeleteRef(opts.Workdir, batchRef) }()

	tmpWT := filepath.Join(os.TempDir(), fmt.Sprintf("bsq-mq-%s-%d", sanitised, time.Now().UnixNano()))
	if err := gitRunner.AddWorktree(ctx, opts.Workdir, tmpWT, curOID); err != nil {
		return false, "", err
	}
	defer func() { _ = gitRunner.RemoveWorktree(opts.Workdir, tmpWT) }()

	cmds := opts.VerifyCommands
	if len(cmds) == 0 {
		cmds = DefaultMQChecks(tmpWT)
	}
	results, passed := checkRunner(ctx, cmds, CheckRunOptions{Workdir: tmpWT, Timeout: cfg.VerifyTimeout, FailFast: true})
	if passed {
		return true, "", nil
	}
	for _, r := range results {
		if !r.Passed {
			return false, bsq.FirstNonEmpty(r.Output, r.Summary), nil
		}
	}
	return false, "verification failed", nil
}

func ejectLandingFailure(ctx context.Context, opts MQRunOptions, item MQItem, result *MQRunResult, err error) {
	if ctx.Err() != nil {
		return
	}
	if ejected, eErr := EjectMQ(opts.Workdir, item.PRNumber, err.Error(), item.ConflictFiles); eErr == nil {
		if result != nil {
			result.Ejected = append(result.Ejected, ejected)
		}
		notifyEjection(opts, ejected, err.Error())
	}
}

func verifyCriticForLanding(ctx context.Context, workdir, baseOID string, item MQItem, gitRunner MQGitRunner) error {
	verdict, err := LoadLatestCriticVerdict(workdir, item.TaskID)
	if err != nil {
		return fmt.Errorf("mq land PR #%d: %w", item.PRNumber, err)
	}
	if verdict.Verdict != VerdictPass {
		return fmt.Errorf("mq land PR #%d: critic verdict is %s", item.PRNumber, verdict.Verdict)
	}
	if verdict.HeadSHA != "" && verdict.HeadSHA != item.HeadSHA {
		return fmt.Errorf("%s: PR #%d head_sha %s != verdict %s", FindingStaleVerdict, item.PRNumber, item.HeadSHA, verdict.HeadSHA)
	}
	if item.DiffSHA != "" && item.DiffSHA != verdict.DiffSHA {
		return fmt.Errorf("%s: PR #%d diff_sha %s != verdict %s", FindingStaleVerdict, item.PRNumber, item.DiffSHA, verdict.DiffSHA)
	}
	diffBase := bsq.FirstNonEmpty(verdict.BaseSHA, baseOID)
	currentDiff, err := gitRunner.DiffSHA(ctx, workdir, diffBase, item.HeadSHA)
	if err != nil {
		return fmt.Errorf("mq land PR #%d: compute diff_sha: %w", item.PRNumber, err)
	}
	if currentDiff != verdict.DiffSHA {
		return fmt.Errorf("%s: PR #%d diff_sha %s != current diff %s", FindingStaleVerdict, item.PRNumber, verdict.DiffSHA, currentDiff)
	}
	return nil
}

func landBatch(ctx context.Context, opts MQRunOptions, cfg MQConfig, gitRunner MQGitRunner, ghRunner MQGHRunner, baseOID string, batch []MQItem, result *MQRunResult, nowFn func() time.Time) (string, error) {
	curBase := baseOID
	fail := func(item MQItem, err error) (string, error) {
		ejectLandingFailure(ctx, opts, item, result, err)
		return curBase, err
	}
	for _, item := range batch {
		if err := setBatchState(opts.Workdir, []MQItem{item}, MQStateLanding, item.BatchID, nowFn); err != nil {
			return curBase, err
		}
		if !opts.SkipCriticCheck && item.TaskID != "" {
			if err := verifyCriticForLanding(ctx, opts.Workdir, baseOID, item, gitRunner); err != nil {
				return fail(item, err)
			}
		}
		if cfg.MergePolicy == bsq.MergePolicyCIGreen {
			if err := waitForCIGreen(ctx, opts.Workdir, ghRunner, item.PRNumber, cfg.CheckInterval); err != nil {
				return fail(item, err)
			}
		}
		if err := ghRunner.CommentPR(ctx, opts.Workdir, item.PRNumber, "Approved by CTO"); err != nil {
			return fail(item, err)
		}
		logText, _ := gitRunner.LogMessages(ctx, opts.Workdir, fmt.Sprintf("%s..%s", curBase, item.HeadSHA))
		if err := ghRunner.MergePR(ctx, opts.Workdir, MQGHMergeOptions{
			PRNumber: item.PRNumber, Method: cfg.MergeMethod, HeadSHA: item.HeadSHA,
			Body: ExtractCommitTrailers(logText, item), ApprovedBy: opts.ApprovedBy,
		}); err != nil {
			return fail(item, err)
		}
		if err := setBatchState(opts.Workdir, []MQItem{item}, MQStateMerged, "", nowFn); err != nil {
			return curBase, err
		}
		bsq.AppendGateLedgerEventBestEffort(opts.Workdir, "", 0o755, false, opts.Getenv, nil, ledger.EventPRMerged, opts.Session, "", item.TaskID, ledger.MergedPRInfo{
			PR: item.PRNumber, SHA: item.HeadSHA, MergedAt: nowFn().UTC(),
		})
		refreshed, err := gitRunner.FetchAndRevParse(ctx, opts.Workdir, cfg.BaseBranch)
		if err != nil {
			return curBase, fmt.Errorf("mq land: refresh base %s: %w", cfg.BaseBranch, err)
		}
		curBase = refreshed
	}
	return curBase, nil
}

func waitForCIGreen(ctx context.Context, workdir string, ghRunner MQGHRunner, prNumber int, interval time.Duration) error {
	if interval <= 0 {
		interval = bsq.DefaultMQCheckInterval
	}
	for {
		status, out, err := ghRunner.CheckPR(ctx, workdir, prNumber)
		if err != nil {
			return err
		}
		switch status {
		case MQGHChecksPassed:
			return nil
		case MQGHChecksFailed:
			return fmt.Errorf("ci-green check failed for PR #%d: %s", prNumber, out)
		case MQGHChecksPending:
			timer := time.NewTimer(interval)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
		}
	}
}

func setBatchState(workdir string, items []MQItem, state MQState, batchID string, nowFn func() time.Time) error {
	prSet := make(map[int]struct{}, len(items))
	for _, it := range items {
		prSet[it.PRNumber] = struct{}{}
	}
	_, err := updateMQStore(workdir, nowFn, func(store *MQStore) error {
		now := nowFn().UTC()
		if batchID != "" {
			store.ActiveBatchID = batchID
		}
		for i := range store.Items {
			if _, ok := prSet[store.Items[i].PRNumber]; ok {
				store.Items[i].State = state
				if batchID != "" {
					store.Items[i].BatchID = batchID
				} else if state == MQStateQueued || state == MQStateMerged || state == MQStateEjected {
					store.Items[i].BatchID = ""
				}
				store.Items[i].UpdatedAt = now
			}
		}
		return nil
	})
	return err
}

func clearActiveBatchID(workdir string, nowFn func() time.Time) error {
	_, err := updateMQStore(workdir, nowFn, func(store *MQStore) error {
		store.ActiveBatchID = ""
		return nil
	})
	return err
}

func notifyEjection(opts MQRunOptions, item MQItem, failureSummary string) {
	if opts.Notify == nil {
		return
	}
	alive := opts.IsBuilderAlive != nil && item.BuilderName != "" && opts.IsBuilderAlive(item.BuilderName)
	opts.Notify(FormatMQEjectionMessage(item, alive, failureSummary))
}
