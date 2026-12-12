package bsq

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

	"github.com/gofastercloud/bordersquirrel/internal/ledger"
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
	BatchSize     int
	VerifyTimeout time.Duration
	FlakyRetries  int
	MergeMethod   string
	CheckInterval time.Duration
	MergePolicy   MergePolicy
	BaseBranch    string
}

// MQStorePath returns the path to the merge-queue state file
// (<workdir>/.bsq/mq/queue.json).
func MQStorePath(workdir string) string {
	return ResolveRepoStatePath(workdir, "mq", "queue.json")
}

func mqLockPath(workdir string) string {
	return MQStorePath(workdir) + ".lock"
}

// ResolveMQConfig resolves merge-queue configuration using 4-tier precedence:
// explicit -> getenv -> bsq.env/.bsq.env -> compiled defaults from config.go.
func ResolveMQConfig(workdir string, explicit MQConfig, getenv func(string) string) MQConfig {
	batchSize := int(ResolveInt64Config(int64(explicit.BatchSize), workdir, EnvMQBatchSize, DefaultMQBatchSize, getenv))

	var explicitTimeout *time.Duration
	if explicit.VerifyTimeout > 0 {
		d := explicit.VerifyTimeout
		explicitTimeout = &d
	}
	verifyTimeout := ResolveDurationConfig(explicitTimeout, workdir, EnvMQVerifyTimeout, DefaultMQVerifyTimeout, false, getenv)

	var explicitRetries *int64
	if explicit.FlakyRetries > 0 {
		r := int64(explicit.FlakyRetries)
		explicitRetries = &r
	}
	flakyRetries := int(ResolveNonNegativeInt64Config(explicitRetries, workdir, EnvMQFlakyRetries, DefaultMQFlakyRetries, getenv))

	method := strings.ToLower(strings.TrimSpace(ResolveStringConfig(explicit.MergeMethod, workdir, EnvMQMergeMethod, DefaultMQMergeMethod, getenv)))
	switch method {
	case "squash", "merge", "rebase":
	default:
		method = DefaultMQMergeMethod
	}

	var explicitInterval *time.Duration
	if explicit.CheckInterval > 0 {
		d := explicit.CheckInterval
		explicitInterval = &d
	}
	checkInterval := ResolveDurationConfig(explicitInterval, workdir, EnvMQCheckInterval, DefaultMQCheckInterval, false, getenv)

	rawPolicy := strings.ToLower(strings.TrimSpace(ResolveStringConfig(string(explicit.MergePolicy), workdir, "BSQ_MERGE_POLICY", string(MergePolicyAuto), getenv)))
	var policy MergePolicy
	switch rawPolicy {
	case string(MergePolicyAuto):
		policy = MergePolicyAuto
	case string(MergePolicyCIGreen):
		policy = MergePolicyCIGreen
	case string(MergePolicyHumanApproval):
		policy = MergePolicyHumanApproval
	default:
		policy = MergePolicyAuto
	}

	baseBranch := strings.TrimSpace(explicit.BaseBranch)
	if baseBranch == "" {
		baseBranch = "main"
	}

	return MQConfig{
		BatchSize:     batchSize,
		VerifyTimeout: verifyTimeout,
		FlakyRetries:  flakyRetries,
		MergeMethod:   method,
		CheckInterval: checkInterval,
		MergePolicy:   policy,
		BaseBranch:    baseBranch,
	}
}

func withMQLock(workdir string, exclusive bool, fn func() error) error {
	if strings.TrimSpace(workdir) == "" {
		return errors.New("mq: workdir must not be empty")
	}
	lockPath := mqLockPath(workdir)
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

func defaultMQStore() MQStore {
	return MQStore{
		SchemaVersion: MQSchemaVersion,
		BaseBranch:    "main",
		Items:         []MQItem{},
	}
}

func loadMQStoreUnlocked(workdir string) (MQStore, error) {
	path := MQStorePath(workdir)
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return defaultMQStore(), nil
		}
		return MQStore{}, fmt.Errorf("mq: read %s: %w", path, err)
	}
	var store MQStore
	if err := json.Unmarshal(data, &store); err != nil {
		return MQStore{}, fmt.Errorf("mq: parse %s: %w", path, err)
	}
	if store.SchemaVersion == "" {
		store.SchemaVersion = MQSchemaVersion
	}
	if store.BaseBranch == "" {
		store.BaseBranch = "main"
	}
	if store.Items == nil {
		store.Items = []MQItem{}
	}
	return store, nil
}

func saveMQStoreUnlocked(workdir string, store MQStore) error {
	if store.SchemaVersion == "" {
		store.SchemaVersion = MQSchemaVersion
	}
	if store.BaseBranch == "" {
		store.BaseBranch = "main"
	}
	if store.Items == nil {
		store.Items = []MQItem{}
	}
	if store.UpdatedAt.IsZero() {
		store.UpdatedAt = time.Now().UTC()
	}
	_ = EnsureGitInfoExclude(workdir, ".bsq/")
	_ = EnsureGitInfoExclude(workdir, ".bsq/")
	return WriteJSONAtomic(MQStorePath(workdir), store, 0o644)
}

// LoadMQStore reads the persisted merge-queue store under a shared Flock.
// If queue.json does not yet exist, it returns a default empty MQStore.
func LoadMQStore(workdir string) (MQStore, error) {
	var store MQStore
	if _, err := os.Stat(MQStorePath(workdir)); os.IsNotExist(err) {
		return defaultMQStore(), nil
	}
	err := withMQLock(workdir, false, func() error {
		var loadErr error
		store, loadErr = loadMQStoreUnlocked(workdir)
		return loadErr
	})
	return store, err
}

// SaveMQStore atomically writes the merge-queue store under an exclusive Flock.
func SaveMQStore(workdir string, store MQStore) error {
	return withMQLock(workdir, true, func() error {
		return saveMQStoreUnlocked(workdir, store)
	})
}

// MQEnqueueOptions configures EnqueueMQ.
type MQEnqueueOptions struct {
	Workdir         string
	PRNumber        int
	TaskID          string
	Branch          string
	BuilderName     string
	HeadSHA         string
	DiffSHA         string
	BaseRef         string
	OwnedPaths      []string
	ChangedFiles    []string
	NeedsHumanAppr  bool
	Priority        int
	SkipCriticCheck bool
	Session         string
	Now             func() time.Time
	Getenv          func(string) string
}

// EnqueueMQ validates Critic verdict freshness (unless SkipCriticCheck is true),
// resolves optional AcceptanceContract ownership and changed files, persists the
// item to queue.json, and appends EventMQEnqueued to the run ledger best-effort.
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
		store, err := LoadMQStore(opts.Workdir)
		if err == nil && store.BaseBranch != "" {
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
		PRNumber:       opts.PRNumber,
		TaskID:         opts.TaskID,
		Branch:         opts.Branch,
		BuilderName:    opts.BuilderName,
		HeadSHA:        headSHA,
		DiffSHA:        diffSHA,
		OwnedPaths:     ownedPaths,
		ChangedFiles:   changedFiles,
		NeedsHumanAppr: opts.NeedsHumanAppr,
		Priority:       opts.Priority,
		State:          MQStateQueued,
		EnqueuedAt:     now,
		UpdatedAt:      now,
	}

	err := withMQLock(opts.Workdir, true, func() error {
		store, err := loadMQStoreUnlocked(opts.Workdir)
		if err != nil {
			return err
		}
		replaced := false
		for i := range store.Items {
			if store.Items[i].PRNumber != opts.PRNumber {
				continue
			}
			if store.Items[i].State != MQStateEjected && store.Items[i].State != MQStateMerged {
				return fmt.Errorf("mq enqueue: PR #%d already in queue (state %s)", opts.PRNumber, store.Items[i].State)
			}
			store.Items[i] = item
			replaced = true
			break
		}
		if !replaced {
			store.Items = append(store.Items, item)
		}
		store.UpdatedAt = now
		return saveMQStoreUnlocked(opts.Workdir, store)
	})
	if err != nil {
		return MQItem{}, err
	}

	appendMQLedgerEventBestEffort(opts.Workdir, opts.Getenv, ledger.EventMQEnqueued, opts.Session, "", item.TaskID, ledger.MQEntry{
		PR:     item.PRNumber,
		Branch: item.Branch,
		TaskID: item.TaskID,
	})

	return item, nil
}

// EjectMQ transitions the given PR in queue.json to MQStateEjected with reason and conflictFiles.
func EjectMQ(workdir string, prNumber int, reason string, conflictFiles []string) (MQItem, error) {
	var updated MQItem
	err := withMQLock(workdir, true, func() error {
		store, err := loadMQStoreUnlocked(workdir)
		if err != nil {
			return err
		}
		idx := -1
		for i := range store.Items {
			if store.Items[i].PRNumber == prNumber {
				idx = i
				break
			}
		}
		if idx < 0 {
			return fmt.Errorf("mq eject: PR #%d not found in queue", prNumber)
		}
		now := time.Now().UTC()
		store.Items[idx].State = MQStateEjected
		store.Items[idx].EjectReason = reason
		store.Items[idx].ConflictFiles = append([]string(nil), conflictFiles...)
		store.Items[idx].UpdatedAt = now
		store.UpdatedAt = now
		updated = store.Items[idx]
		return saveMQStoreUnlocked(workdir, store)
	})
	return updated, err
}

// PauseMQ sets Paused=true on the merge-queue store.
func PauseMQ(workdir string) (MQStore, error) {
	return setMQPaused(workdir, true)
}

// ResumeMQ sets Paused=false on the merge-queue store.
func ResumeMQ(workdir string) (MQStore, error) {
	return setMQPaused(workdir, false)
}

func setMQPaused(workdir string, paused bool) (MQStore, error) {
	var store MQStore
	err := withMQLock(workdir, true, func() error {
		var err error
		store, err = loadMQStoreUnlocked(workdir)
		if err != nil {
			return err
		}
		store.Paused = paused
		store.UpdatedAt = time.Now().UTC()
		return saveMQStoreUnlocked(workdir, store)
	})
	return store, err
}

// SummariseMQStore computes per-state counts and active queue metadata.
func SummariseMQStore(store MQStore) MQSummary {
	summary := MQSummary{
		Total:         len(store.Items),
		Paused:        store.Paused,
		ActiveBatchID: store.ActiveBatchID,
		ByState:       make(map[MQState]int),
	}
	for _, it := range store.Items {
		summary.ByState[it.State]++
		switch it.State {
		case MQStateQueued:
			summary.Queued++
		case MQStatePrecheck:
			summary.Precheck++
		case MQStateBatchVerify:
			summary.BatchVerify++
		case MQStateBisecting:
			summary.Bisecting++
		case MQStateLanding:
			summary.Landing++
		case MQStateMerged:
			summary.Merged++
		case MQStateEjected:
			summary.Ejected++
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
		fmt.Fprintf(&b, "- PR #%d [%s] prio=%d branch=%s task=%s%s",
			it.PRNumber, it.State, it.Priority, it.Branch, it.TaskID, gated)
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

// ParseMergeTreeOutput parses NUL-delimited stdout from
// `git merge-tree --write-tree --no-messages --name-only -z <base> <branch>`.
// Token 0 is the resulting tree OID; subsequent non-empty tokens on exit code 1
// are exact unquoted conflicting file paths.
func ParseMergeTreeOutput(stdout []byte, exitCode int) (MergeTreeResult, error) {
	if exitCode < 0 || exitCode > 1 {
		return MergeTreeResult{}, fmt.Errorf("git merge-tree exited with code %d", exitCode)
	}
	rawTokens := bytes.Split(stdout, []byte{0})
	tokens := make([]string, 0, len(rawTokens))
	for _, tok := range rawTokens {
		if len(tok) == 0 {
			continue
		}
		tokens = append(tokens, string(tok))
	}
	if len(tokens) == 0 {
		return MergeTreeResult{}, errors.New("git merge-tree produced empty output")
	}

	treeOID := strings.TrimRight(tokens[0], "\r\n")
	if exitCode == 0 {
		return MergeTreeResult{
			Clean:   true,
			TreeOID: treeOID,
		}, nil
	}

	seen := make(map[string]struct{}, len(tokens)-1)
	conflicts := make([]string, 0, len(tokens)-1)
	for _, path := range tokens[1:] {
		if _, ok := seen[path]; ok {
			continue
		}
		seen[path] = struct{}{}
		conflicts = append(conflicts, path)
	}
	return MergeTreeResult{
		Clean:         false,
		TreeOID:       treeOID,
		ConflictFiles: conflicts,
	}, nil
}

// MergeTreeCheck runs zero-worktree `git merge-tree --write-tree --no-messages --name-only -z`.
func MergeTreeCheck(ctx context.Context, workdir, baseOID, branchOID string) (MergeTreeResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	cmd := exec.CommandContext(ctx, "git", "-C", workdir, "merge-tree", "--write-tree", "--no-messages", "--name-only", "-z", baseOID, branchOID)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()

	exitCode := 0
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			exitCode = exitErr.ExitCode()
		} else {
			return MergeTreeResult{}, fmt.Errorf("git merge-tree: %w (%s)", err, strings.TrimSpace(stderr.String()))
		}
	}
	if exitCode > 1 || exitCode < 0 {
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
	Gated    []MQItem
	Parked   []ParkedMQItem
	Runnable []MQItem
}

// PartitionMQBatch sorts QUEUED items by Priority asc, EnqueuedAt asc, PRNumber asc
// and enforces Failure Matrix #4 human-approval partitioning.
func PartitionMQBatch(items []MQItem, policy MergePolicy) MQPartitionResult {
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

	if policy == MergePolicyHumanApproval {
		return MQPartitionResult{Gated: queued}
	}

	var res MQPartitionResult
	var blockedPaths []string
	var gatedPRs []int

	for _, it := range queued {
		if it.NeedsHumanAppr {
			res.Gated = append(res.Gated, it)
			gatedPRs = append(gatedPRs, it.PRNumber)
			blockedPaths = append(blockedPaths, it.OwnedPaths...)
			blockedPaths = append(blockedPaths, it.ChangedFiles...)
			continue
		}
		candidatePaths := it.ChangedFiles
		if len(candidatePaths) == 0 {
			candidatePaths = it.OwnedPaths
		}
		overlaps := intersectingPaths(candidatePaths, blockedPaths)
		if len(overlaps) > 0 {
			res.Parked = append(res.Parked, ParkedMQItem{
				Item:         it,
				BlockedByPRs: append([]int(nil), gatedPRs...),
				OverlapPaths: overlaps,
			})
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
			if cp == bp || matchGlob(bp, cp) || matchGlob(cp, bp) {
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
	PRNumber   int
	Method     string
	HeadSHA    string
	Body       string
	ApprovedBy string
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
	fetchCmd := exec.CommandContext(ctx, "git", "-C", workdir, "fetch", "origin", baseBranch)
	if err := fetchCmd.Run(); err == nil {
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
	args := []string{"-C", workdir, "-c", "user.name=BorderSquirrel MQ", "-c", "user.email=mq@bsq.local", "commit-tree", treeOID}
	for _, p := range parents {
		args = append(args, "-p", p)
	}
	args = append(args, "-m", message)
	cmd := exec.CommandContext(ctx, "git", args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git commit-tree: %w (%s)", err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(stdout.String()), nil
}

func (DefaultMQGitRunner) UpdateRef(ctx context.Context, workdir, refName, oid string) error {
	cmd := exec.CommandContext(ctx, "git", "-C", workdir, "update-ref", refName, oid)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git update-ref %s: %w (%s)", refName, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (DefaultMQGitRunner) DeleteRef(workdir, refName string) error {
	cmd := exec.Command("git", "-C", workdir, "update-ref", "-d", refName)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("git update-ref -d %s: %w (%s)", refName, err, strings.TrimSpace(string(out)))
	}
	return nil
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
	cmd := exec.CommandContext(ctx, "git", "-C", workdir, "log", "--format=%B", revRange)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git log %s: %w (%s)", revRange, err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}

// DefaultMQGHRunner executes real `gh` CLI commands.
type DefaultMQGHRunner struct{}

func (DefaultMQGHRunner) CommentPR(ctx context.Context, workdir string, prNumber int, body string) error {
	if _, err := RunGHOutput(ctx, GHExecOptions{Workdir: workdir, Role: "mq"},
		"pr", "comment", strconv.Itoa(prNumber), "--body", body,
	); err != nil {
		return fmt.Errorf("gh pr comment #%d: %w", prNumber, err)
	}
	return nil
}

func (DefaultMQGHRunner) CheckPR(ctx context.Context, workdir string, prNumber int) (MQGHChecksStatus, string, error) {
	cmd, err := NewGHCommand(ctx, GHExecOptions{Workdir: workdir, Role: "mq"},
		"pr", "checks", strconv.Itoa(prNumber),
	)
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

// FormatApprovedByTrailer sanitises approvedBy against CR/LF/control-character
// injection and formats a `BSQ-Approved-By: <value>` git commit trailer.
// Returns "" when approvedBy is empty after sanitisation.
func FormatApprovedByTrailer(approvedBy string) string {
	val := SanitiseTrailerValue(approvedBy)
	if val == "" {
		return ""
	}
	return "BSQ-Approved-By: " + val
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

// BuildGHMergeArgs constructs the exact `gh pr merge` arguments enforcing Amendment 1.2
// (--match-head-commit, --<method>, --body with trailers on squash/merge, and NEVER --delete-branch).
func BuildGHMergeArgs(opts MQGHMergeOptions) []string {
	method := strings.ToLower(strings.TrimSpace(opts.Method))
	switch method {
	case "squash", "merge", "rebase":
	default:
		method = DefaultMQMergeMethod
	}
	args := []string{
		"pr", "merge", strconv.Itoa(opts.PRNumber),
		"--" + method,
		"--match-head-commit", opts.HeadSHA,
	}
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
	args := BuildGHMergeArgs(opts)
	if _, err := RunGHOutput(ctx, GHExecOptions{Workdir: workdir, Role: "mq"}, args...); err != nil {
		return fmt.Errorf("gh pr merge #%d: %w", opts.PRNumber, err)
	}
	return nil
}

// GHAppMQRunner implements MQGHRunner using the pure-stdlib GHClient and a GitHub App token source.
type GHAppMQRunner struct {
	Client *GHClient
}

// NewGHAppMQRunner constructs a GHAppMQRunner scoped to the "mq" role permissions.
func NewGHAppMQRunner(cfg GHAppConfig, repoName string) *GHAppMQRunner {
	ts := NewGHAppTokenSource(cfg)
	var provider TokenProvider
	if strings.TrimSpace(repoName) != "" {
		provider = ts.For("mq", repoName)
	} else {
		provider = ts.For("mq")
	}
	return &GHAppMQRunner{
		Client: NewGHClient(cfg.APIBaseURL, provider, cfg.HTTPClient),
	}
}

// ResolveMQGHRunner returns a GHAppMQRunner when a GitHub App is configured,
// or DefaultMQGHRunner (`gh` CLI fallback) when unconfigured.
func ResolveMQGHRunner(workdir string, getenv func(string) string) (MQGHRunner, error) {
	cfg, ok, err := ResolveGHAppConfig(workdir, getenv)
	if err != nil {
		return nil, err
	}
	if !ok {
		return DefaultMQGHRunner{}, nil
	}
	_, repo, _ := ResolveGitHubRepo(workdir)
	return NewGHAppMQRunner(cfg, repo), nil
}

func (r *GHAppMQRunner) CommentPR(ctx context.Context, workdir string, prNumber int, body string) error {
	owner, repo, err := ResolveGitHubRepo(workdir)
	if err != nil {
		return err
	}
	return r.Client.CommentPullRequest(ctx, owner, repo, prNumber, body)
}

func (r *GHAppMQRunner) CheckPR(ctx context.Context, workdir string, prNumber int) (MQGHChecksStatus, string, error) {
	owner, repo, err := ResolveGitHubRepo(workdir)
	if err != nil {
		return MQGHChecksFailed, "", err
	}
	// Always bypass TTL cache for merge-queue CI checks while still sending ETag If-None-Match.
	checkCtx := WithGHForceRefresh(ctx)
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

func aggregateGHCheckRuns(runs []GHCheckRun) MQGHChecksStatus {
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
	owner, repo, err := ResolveGitHubRepo(workdir)
	if err != nil {
		return err
	}
	method := strings.ToLower(strings.TrimSpace(opts.Method))
	switch method {
	case "squash", "merge", "rebase":
	default:
		method = DefaultMQMergeMethod
	}
	body := opts.Body
	if trailer := FormatApprovedByTrailer(opts.ApprovedBy); trailer != "" {
		body = appendTrailerToBody(body, trailer)
	}
	return r.Client.MergePullRequest(ctx, owner, repo, opts.PRNumber, GHMergeRequest{
		MergeMethod:   method,
		SHA:           opts.HeadSHA,
		CommitMessage: body,
	})
}

// lazyMQGHRunner defers ResolveMQGHRunner until a GitHub operation is actually needed,
// so paused or empty `mq run --once` invocations do not fail on GitHub App config.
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

// ExtractCommitTrailers extracts and sanitises BSQ-* and legacy FlightDeck-*
// trailers from commit messages, emitting canonical BSQ-* trailers and falling
// back to item metadata when any trailer is absent.
func ExtractCommitTrailers(logText string, item MQItem) string {
	suffixes := []string{"Run", "Role", "Task", "Critic"}
	found := make(map[string]string, len(suffixes))
	for _, rawLine := range strings.Split(logText, "\n") {
		line := strings.TrimSpace(rawLine)
		for _, suffix := range suffixes {
			canonicalKey := "BSQ-" + suffix
			if strings.HasPrefix(line, canonicalKey+":") {
				if val := SanitiseTrailerValue(strings.TrimPrefix(line, canonicalKey+":")); val != "" {
					found[canonicalKey] = val
				}
				continue
			}
			legacyKey := "FlightDeck-" + suffix
			if found[canonicalKey] == "" && strings.HasPrefix(line, legacyKey+":") {
				if val := SanitiseTrailerValue(strings.TrimPrefix(line, legacyKey+":")); val != "" {
					found[canonicalKey] = val
				}
			}
		}
	}
	if found["BSQ-Task"] == "" && strings.TrimSpace(item.TaskID) != "" {
		found["BSQ-Task"] = SanitiseTrailerValue(item.TaskID)
	}
	if found["BSQ-Role"] == "" {
		found["BSQ-Role"] = "builder"
	}

	var b strings.Builder
	fmt.Fprintf(&b, "Merged PR #%d (%s)", item.PRNumber, item.Branch)
	hasTrailer := false
	for _, suffix := range suffixes {
		k := "BSQ-" + suffix
		if v := found[k]; v != "" {
			if !hasTrailer {
				b.WriteString("\n\n")
				hasTrailer = true
			} else {
				b.WriteByte('\n')
			}
			fmt.Fprintf(&b, "%s: %s", k, v)
		}
	}
	return b.String()
}

// FormatMQEjectionMessage formats the board notification for an ejected PR.
// If the builder is alive and named, it posts `@<BuilderName> [mq:ejected]`;
// otherwise it posts `@cto [escalate]` with the mandatory 4-line Escalation Card.
func FormatMQEjectionMessage(item MQItem, builderAlive bool, failureSummary string) string {
	summary := SummariseTestFailure(failureSummary)
	if summary == "" {
		summary = strings.TrimSpace(failureSummary)
	}
	conflicts := "none"
	if len(item.ConflictFiles) > 0 {
		conflicts = strings.Join(item.ConflictFiles, ", ")
	}
	reason := strings.TrimSpace(item.EjectReason)
	if reason == "" {
		reason = "merge queue verification failed"
	}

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
	builderInfo := item.BuilderName
	if builderInfo == "" {
		builderInfo = "unknown"
	}
	return fmt.Sprintf(
		"@cto [escalate] MQ ejected PR #%d (%s)\n"+
			"1. **Why this needs your attention:** Builder %q is not active; %s\n"+
			"2. **Blast radius:** PR #%d (task=%s, branch=%s, conflicts=%s)\n"+
			"3. **Verification status:** %s\n"+
			"4. **Decision needed & CTO recommendation:** Re-assign a builder to rebase/fix PR #%d and re-enqueue.",
		item.PRNumber, item.Branch,
		builderInfo, reason,
		item.PRNumber, item.TaskID, item.Branch, conflicts,
		summary,
		item.PRNumber,
	)
}

// MQRunOptions configures RunMQ.
type MQRunOptions struct {
	Workdir         string
	Config          MQConfig
	Once            bool
	SkipCriticCheck bool
	YOLO            bool
	VerifyCommands  []string
	Session         string
	ApprovedBy      string
	Git             MQGitRunner
	GH              MQGHRunner
	CheckRunner     func(ctx context.Context, commands []string, opts CheckRunOptions) ([]CheckRunResult, bool)
	Notify          func(msg string)
	IsBuilderAlive  func(builderName string) bool
	Getenv          func(string) string
	Now             func() time.Time
}

// MQRunResult summarises the work performed by RunMQ.
type MQRunResult struct {
	Merged      []MQItem
	Ejected     []MQItem
	Parked      []ParkedMQItem
	Gated       []MQItem
	FlakyPasses int
	BisectCount int
	BatchesRun  int
	Paused      bool
}

// RunMQ processes the merge queue according to RFC-001 Section 3.4:
// human-approval partitioning, zero-worktree merge-tree pre-checks, speculative
// batch assembly, flaky-guarded binary bisect, and TOCTOU-guarded landing.
func RunMQ(ctx context.Context, opts MQRunOptions) (MQRunResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if strings.TrimSpace(opts.Workdir) == "" {
		return MQRunResult{}, errors.New("mq run: workdir is required")
	}
	cfg := ResolveMQConfig(opts.Workdir, opts.Config, opts.Getenv)
	yolo := opts.YOLO || ResolveYOLOEnv(opts.Getenv)
	if yolo {
		// Suppress non-safety-floor human-approval escalations in YOLO mode.
		cfg.MergePolicy = MergePolicyAuto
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
			itemsForPartition = make([]MQItem, len(store.Items))
			copy(itemsForPartition, store.Items)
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
			reason := fmt.Sprintf("mq_conflict_gated_pr: PR #%d overlaps gated PR(s) %v on %s",
				p.Item.PRNumber, p.BlockedByPRs, strings.Join(p.OverlapPaths, ", "))
			if !yolo {
				appendMQLedgerEventBestEffort(opts.Workdir, opts.Getenv, ledger.EventEscalationOpened, opts.Session, "", p.Item.TaskID, ledger.EscalationInfo{
					ID:     fmt.Sprintf("mq-gated-%d", p.Item.PRNumber),
					Reason: reason,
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
			// Either all runnable PRs conflicted with base (ejected) or remaining ones await next cycle.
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

func assembleSpeculativeBatch(
	ctx context.Context,
	opts MQRunOptions,
	cfg MQConfig,
	gitRunner MQGitRunner,
	baseOID string,
	candidates []MQItem,
	result *MQRunResult,
	nowFn func() time.Time,
) ([]MQItem, string, error) {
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

		var stepTreeOID string
		var parents []string
		if curOID == baseOID {
			stepTreeOID = baseCheck.TreeOID
			parents = []string{baseOID, item.HeadSHA}
		} else {
			batchCheck, err := gitRunner.MergeTree(ctx, opts.Workdir, curOID, item.HeadSHA)
			if err != nil {
				_ = setBatchState(opts.Workdir, []MQItem{item}, MQStateQueued, "", nowFn)
				return nil, baseOID, err
			}
			if !batchCheck.Clean {
				// Conflicts only with an earlier PR in this batch; hold in QUEUED for next batch.
				if err := setBatchState(opts.Workdir, []MQItem{item}, MQStateQueued, "", nowFn); err != nil {
					return nil, baseOID, err
				}
				continue
			}
			stepTreeOID = batchCheck.TreeOID
			parents = []string{curOID, item.HeadSHA}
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

func verifyBatchCandidate(
	ctx context.Context,
	opts MQRunOptions,
	cfg MQConfig,
	gitRunner MQGitRunner,
	checkRunner func(ctx context.Context, commands []string, opts CheckRunOptions) ([]CheckRunResult, bool),
	baseOID string,
	batch []MQItem,
	nowFn func() time.Time,
) (bool, string, error) {
	curOID := baseOID
	for _, item := range batch {
		mt, err := gitRunner.MergeTree(ctx, opts.Workdir, curOID, item.HeadSHA)
		if err != nil {
			return false, "", err
		}
		if !mt.Clean {
			return false, fmt.Sprintf("merge conflict on %s", strings.Join(mt.ConflictFiles, ", ")), nil
		}
		curOID, err = gitRunner.CommitTree(ctx, opts.Workdir, mt.TreeOID, []string{curOID, item.HeadSHA}, fmt.Sprintf("bsq mq verify PR #%d", item.PRNumber))
		if err != nil {
			return false, "", err
		}
	}

	batchID := fmt.Sprintf("%d", nowFn().UTC().UnixNano())
	sanitised := sanitiseToken(batchID)
	batchRef := "refs/bsq/mq/batch-" + sanitised
	if err := gitRunner.UpdateRef(ctx, opts.Workdir, batchRef, curOID); err != nil {
		return false, "", err
	}
	defer func() {
		_ = gitRunner.DeleteRef(opts.Workdir, batchRef)
	}()

	tmpWT := filepath.Join(os.TempDir(), fmt.Sprintf("bsq-mq-%s-%d", sanitised, time.Now().UnixNano()))
	if err := gitRunner.AddWorktree(ctx, opts.Workdir, tmpWT, curOID); err != nil {
		return false, "", err
	}
	defer func() {
		_ = gitRunner.RemoveWorktree(opts.Workdir, tmpWT)
	}()

	cmds := opts.VerifyCommands
	if len(cmds) == 0 {
		cmds = DefaultMQChecks(tmpWT)
	}
	results, passed := checkRunner(ctx, cmds, CheckRunOptions{
		Workdir:  tmpWT,
		Timeout:  cfg.VerifyTimeout,
		FailFast: true,
	})
	if passed {
		return true, "", nil
	}
	for _, r := range results {
		if !r.Passed {
			if r.Output != "" {
				return false, r.Output, nil
			}
			return false, r.Summary, nil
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

func landBatch(
	ctx context.Context,
	opts MQRunOptions,
	cfg MQConfig,
	gitRunner MQGitRunner,
	ghRunner MQGHRunner,
	baseOID string,
	batch []MQItem,
	result *MQRunResult,
	nowFn func() time.Time,
) (string, error) {
	curBase := baseOID
	for _, item := range batch {
		if err := setBatchState(opts.Workdir, []MQItem{item}, MQStateLanding, item.BatchID, nowFn); err != nil {
			return curBase, err
		}

		if !opts.SkipCriticCheck && item.TaskID != "" {
			verdict, err := LoadLatestCriticVerdict(opts.Workdir, item.TaskID)
			if err != nil {
				landErr := fmt.Errorf("mq land PR #%d: %w", item.PRNumber, err)
				ejectLandingFailure(ctx, opts, item, result, landErr)
				return curBase, landErr
			}
			if verdict.Verdict != VerdictPass {
				landErr := fmt.Errorf("mq land PR #%d: critic verdict is %s", item.PRNumber, verdict.Verdict)
				ejectLandingFailure(ctx, opts, item, result, landErr)
				return curBase, landErr
			}
			if verdict.HeadSHA != "" && verdict.HeadSHA != item.HeadSHA {
				landErr := fmt.Errorf("%s: PR #%d head_sha %s != verdict %s", FindingStaleVerdict, item.PRNumber, item.HeadSHA, verdict.HeadSHA)
				ejectLandingFailure(ctx, opts, item, result, landErr)
				return curBase, landErr
			}
			if item.DiffSHA != "" && item.DiffSHA != verdict.DiffSHA {
				landErr := fmt.Errorf("%s: PR #%d diff_sha %s != verdict %s", FindingStaleVerdict, item.PRNumber, item.DiffSHA, verdict.DiffSHA)
				ejectLandingFailure(ctx, opts, item, result, landErr)
				return curBase, landErr
			}
			diffBase := verdict.BaseSHA
			if diffBase == "" {
				diffBase = baseOID
			}
			currentDiff, err := gitRunner.DiffSHA(ctx, opts.Workdir, diffBase, item.HeadSHA)
			if err != nil {
				landErr := fmt.Errorf("mq land PR #%d: compute diff_sha: %w", item.PRNumber, err)
				ejectLandingFailure(ctx, opts, item, result, landErr)
				return curBase, landErr
			}
			if currentDiff != verdict.DiffSHA {
				landErr := fmt.Errorf("%s: PR #%d diff_sha %s != current diff %s", FindingStaleVerdict, item.PRNumber, verdict.DiffSHA, currentDiff)
				ejectLandingFailure(ctx, opts, item, result, landErr)
				return curBase, landErr
			}
		}

		if cfg.MergePolicy == MergePolicyCIGreen {
			if err := waitForCIGreen(ctx, opts.Workdir, ghRunner, item.PRNumber, cfg.CheckInterval); err != nil {
				ejectLandingFailure(ctx, opts, item, result, err)
				return curBase, err
			}
		}

		if err := ghRunner.CommentPR(ctx, opts.Workdir, item.PRNumber, "Approved by CTO"); err != nil {
			ejectLandingFailure(ctx, opts, item, result, err)
			return curBase, err
		}

		logText, _ := gitRunner.LogMessages(ctx, opts.Workdir, fmt.Sprintf("%s..%s", curBase, item.HeadSHA))
		body := ExtractCommitTrailers(logText, item)

		if err := ghRunner.MergePR(ctx, opts.Workdir, MQGHMergeOptions{
			PRNumber:   item.PRNumber,
			Method:     cfg.MergeMethod,
			HeadSHA:    item.HeadSHA,
			Body:       body,
			ApprovedBy: opts.ApprovedBy,
		}); err != nil {
			ejectLandingFailure(ctx, opts, item, result, err)
			return curBase, err
		}

		if err := setBatchState(opts.Workdir, []MQItem{item}, MQStateMerged, "", nowFn); err != nil {
			return curBase, err
		}
		appendMQLedgerEventBestEffort(opts.Workdir, opts.Getenv, ledger.EventPRMerged, opts.Session, "", item.TaskID, ledger.MergedPRInfo{
			PR:       item.PRNumber,
			SHA:      item.HeadSHA,
			MergedAt: nowFn().UTC(),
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
		interval = DefaultMQCheckInterval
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
	return withMQLock(workdir, true, func() error {
		store, err := loadMQStoreUnlocked(workdir)
		if err != nil {
			return err
		}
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
		store.UpdatedAt = now
		return saveMQStoreUnlocked(workdir, store)
	})
}

func clearActiveBatchID(workdir string, nowFn func() time.Time) error {
	return withMQLock(workdir, true, func() error {
		store, err := loadMQStoreUnlocked(workdir)
		if err != nil {
			return err
		}
		store.ActiveBatchID = ""
		store.UpdatedAt = nowFn().UTC()
		return saveMQStoreUnlocked(workdir, store)
	})
}

func notifyEjection(opts MQRunOptions, item MQItem, failureSummary string) {
	if opts.Notify == nil {
		return
	}
	alive := false
	if opts.IsBuilderAlive != nil && item.BuilderName != "" {
		alive = opts.IsBuilderAlive(item.BuilderName)
	}
	opts.Notify(FormatMQEjectionMessage(item, alive, failureSummary))
}

func appendMQLedgerEventBestEffort(workdir string, getenv func(string) string, evType ledger.EventType, session, pane, taskID string, payload any) {
	if strings.TrimSpace(workdir) == "" {
		return
	}
	ledgerDir := ResolveLedgerDir(workdir)
	if info, err := os.Stat(ledgerDir); err != nil || !info.IsDir() {
		if err := os.MkdirAll(ledgerDir, 0o755); err != nil {
			return
		}
	}
	fsyncPolicy := ledger.ParseFsyncPolicy(ResolveStringConfig("", workdir, EnvLedgerFsync, DefaultLedgerFsync, getenv))
	compactEvery := int(ResolveInt64Config(0, workdir, EnvLedgerCompactEvery, DefaultLedgerCompactEvery, getenv))
	store, _, err := ledger.Open(ledger.Options{
		Dir:          ledgerDir,
		Fsync:        fsyncPolicy,
		CompactEvery: compactEvery,
	})
	if err != nil {
		return
	}
	defer func() { _ = store.Close() }()

	rawPayload, err := json.Marshal(payload)
	if err != nil {
		rawPayload = []byte("{}")
	}
	_, _ = store.Append(ledger.Envelope{
		Type:    evType,
		Session: session,
		Pane:    pane,
		TaskID:  taskID,
		Payload: rawPayload,
	})
}
