package bsq

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/ledger"
)

const (
	defaultApprovalTTL          = 24 * time.Hour
	defaultApprovalPollInterval = 25 * time.Millisecond
)

var (
	// ErrApprovalIPCNotFound indicates an approval ID does not exist in pending or resolved state.
	ErrApprovalIPCNotFound = errors.New("approval ipc: not found")
	// ErrApprovalIPCTimeout indicates WaitResolution timed out before a decision arrived.
	ErrApprovalIPCTimeout = errors.New("approval ipc: timed out waiting for resolution")
)

// ApprovalIPCRequest describes a durable approval request opened by a hook,
// ACP client, escalation, or CLI caller.
type ApprovalIPCRequest struct {
	ID          string        `json:"id,omitempty"`
	DedupKey    string        `json:"dedup_key,omitempty"`
	RequestID   string        `json:"request_id,omitempty"`
	Source      string        `json:"source,omitempty"`
	Host        string        `json:"host,omitempty"`
	Session     string        `json:"session,omitempty"`
	Pane        string        `json:"pane,omitempty"`
	Kind        string        `json:"kind,omitempty"`
	Title       string        `json:"title,omitempty"`
	Summary     string        `json:"summary,omitempty"`
	Excerpt     string        `json:"excerpt,omitempty"`
	HeadSHA     string        `json:"head_sha,omitempty"`
	Project     string        `json:"project,omitempty"`
	TTL         time.Duration `json:"ttl,omitempty"`
	CallbackURL string        `json:"callback_url,omitempty"`
}

// ApprovalIPCRecord is the durable JSON record persisted in pending/ or resolved/.
type ApprovalIPCRecord struct {
	ID                string     `json:"id"`
	DedupKey          string     `json:"dedup_key"`
	RequestID         string     `json:"request_id,omitempty"`
	Source            string     `json:"source,omitempty"`
	Host              string     `json:"host,omitempty"`
	Session           string     `json:"session,omitempty"`
	Pane              string     `json:"pane,omitempty"`
	Kind              string     `json:"kind"`
	Title             string     `json:"title"`
	Summary           string     `json:"summary,omitempty"`
	Excerpt           string     `json:"excerpt,omitempty"`
	HeadSHA           string     `json:"head_sha,omitempty"`
	Project           string     `json:"project,omitempty"`
	OpenedAt          time.Time  `json:"opened_at"`
	ExpiresAt         *time.Time `json:"expires_at,omitempty"`
	ResolvedAt        *time.Time `json:"resolved_at,omitempty"`
	Decision          string     `json:"decision,omitempty"`
	Approved          bool       `json:"approved,omitempty"`
	Actor             string     `json:"actor,omitempty"`
	Note              string     `json:"note,omitempty"`
	Choice            string     `json:"choice,omitempty"`
	Text              string     `json:"text,omitempty"`
	ResolvedVia       string     `json:"resolved_via,omitempty"`
	BiometricVerified bool       `json:"biometric_verified,omitempty"`
}

// ApprovalIPCResolution is returned by ResolveApproval and WaitResolution.
type ApprovalIPCResolution struct {
	ID                string    `json:"id"`
	DedupKey          string    `json:"dedup_key,omitempty"`
	Decision          string    `json:"decision"`
	Approved          bool      `json:"approved"`
	Actor             string    `json:"actor,omitempty"`
	Note              string    `json:"note,omitempty"`
	Choice            string    `json:"choice,omitempty"`
	Text              string    `json:"text,omitempty"`
	ResolvedVia       string    `json:"resolved_via,omitempty"`
	BiometricVerified bool      `json:"biometric_verified,omitempty"`
	ResolvedAt        time.Time `json:"resolved_at"`
	AlreadyResolved   bool      `json:"already_resolved,omitempty"`
	Stale             bool      `json:"stale,omitempty"`
}

// ResolveDetails carries optional structured fields for ResolveApprovalWithDetails.
type ResolveDetails struct {
	Choice            string
	Text              string
	ResolvedVia       string
	BiometricVerified bool
}

// ResolveApprovalsDir returns the durable approval IPC directory for a workdir
// or host state directory.
func ResolveApprovalsDir(workdir string, getenv func(string) string) string {
	if getenv != nil {
		if envDir := strings.TrimSpace(LookupEnvDual(getenv, "FLIGHTDECK_APPROVALS_DIR")); envDir != "" {
			return envDir
		}
	}
	if strings.TrimSpace(workdir) != "" {
		return filepath.Join(ResolveLedgerDir(workdir), "approvals")
	}
	return ResolveStateFile(getenv, "approvals")
}

// ApprovalIPCStore manages a durable, atomic file-backed approval IPC queue
// with flock locking and optional ledger event emission.
type ApprovalIPCStore struct {
	dir          string
	pendingDir   string
	resolvedDir  string
	lockPath     string
	lockFile     *os.File
	ledger       *ledger.Store
	now          func() time.Time
	pollInterval time.Duration
	mu           sync.Mutex
}

// NewApprovalIPCStore opens or initialises a durable approval IPC queue under dir.
func NewApprovalIPCStore(dir string, ledgerStore *ledger.Store) (*ApprovalIPCStore, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return nil, errors.New("approval ipc: dir must not be empty")
	}
	pendingDir := filepath.Join(dir, "pending")
	resolvedDir := filepath.Join(dir, "resolved")
	for _, d := range []string{dir, pendingDir, resolvedDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return nil, fmt.Errorf("approval ipc: mkdir %s: %w", d, err)
		}
	}
	lockPath := filepath.Join(dir, "ipc.lock")
	lockFile, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("approval ipc: open lock %s: %w", lockPath, err)
	}
	return &ApprovalIPCStore{
		dir:          dir,
		pendingDir:   pendingDir,
		resolvedDir:  resolvedDir,
		lockPath:     lockPath,
		lockFile:     lockFile,
		ledger:       ledgerStore,
		now:          time.Now,
		pollInterval: defaultApprovalPollInterval,
	}, nil
}

// Close releases the underlying flock file descriptor.
func (s *ApprovalIPCStore) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lockFile == nil {
		return nil
	}
	err := s.lockFile.Close()
	s.lockFile = nil
	return err
}

// SetNow overrides the clock function (primarily for deterministic tests).
func (s *ApprovalIPCStore) SetNow(fn func() time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if fn != nil {
		s.now = fn
	}
}

// DeterministicApprovalID returns a 16-hex-character ID derived from dedupKey.
func DeterministicApprovalID(dedupKey string) string {
	sum := sha256.Sum256([]byte(dedupKey))
	return hex.EncodeToString(sum[:])[:16]
}

// BuildDedupKey constructs a deterministic deduplication key from request attributes.
func BuildDedupKey(req ApprovalIPCRequest) string {
	if dk := strings.TrimSpace(req.DedupKey); dk != "" {
		return dk
	}
	reqID := strings.TrimSpace(req.RequestID)
	if reqID == "" {
		reqID = strings.TrimSpace(req.ID)
	}
	parts := []string{
		strings.TrimSpace(req.Host),
		strings.TrimSpace(req.Session),
		strings.TrimSpace(req.Pane),
		strings.TrimSpace(req.Source),
		strings.TrimSpace(req.Kind),
		reqID,
		strings.TrimSpace(req.Title),
		strings.TrimSpace(req.Summary),
	}
	return strings.Join(parts, "\x00")
}

// OpenApproval idempotently writes a durable pending approval record using a
// deterministic DedupKey and emits APPROVAL_OPENED to the ledger if configured.
// Returns (record, created, err). If an approval with the same ID is already
// pending or already resolved, created is false and the existing record is returned.
func (s *ApprovalIPCStore) OpenApproval(req ApprovalIPCRequest) (ApprovalIPCRecord, bool, error) {
	dedupKey := BuildDedupKey(req)
	id := sanitiseApprovalID(req.ID)
	if id == "" {
		id = DeterministicApprovalID(dedupKey)
	}
	kind := strings.TrimSpace(req.Kind)
	if kind == "" {
		kind = "permission"
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.flockLocked(syscall.LOCK_EX); err != nil {
		return ApprovalIPCRecord{}, false, err
	}
	defer func() { _ = s.flockLocked(syscall.LOCK_UN) }()

	// Never re-open an already-resolved approval.
	resolvedPath := filepath.Join(s.resolvedDir, id+".json")
	if existing, ok, err := readIPCRecord(resolvedPath); err == nil && ok {
		return existing, false, nil
	}

	pendingPath := filepath.Join(s.pendingDir, id+".json")
	if existing, ok, err := readIPCRecord(pendingPath); err == nil && ok {
		return existing, false, nil
	}

	now := s.now().UTC()
	var expiresAt *time.Time
	ttl := req.TTL
	if ttl == 0 {
		ttl = defaultApprovalTTL
	}
	if ttl > 0 {
		exp := now.Add(ttl)
		expiresAt = &exp
	}

	rec := ApprovalIPCRecord{
		ID:        id,
		DedupKey:  dedupKey,
		RequestID: strings.TrimSpace(req.RequestID),
		Source:    strings.TrimSpace(req.Source),
		Host:      strings.TrimSpace(req.Host),
		Session:   strings.TrimSpace(req.Session),
		Pane:      strings.TrimSpace(req.Pane),
		Kind:      kind,
		Title:     strings.TrimSpace(req.Title),
		Summary:   strings.TrimSpace(req.Summary),
		Excerpt:   req.Excerpt,
		HeadSHA:   strings.TrimSpace(req.HeadSHA),
		Project:   strings.TrimSpace(req.Project),
		OpenedAt:  now,
		ExpiresAt: expiresAt,
	}

	if err := writeIPCRecordAtomic(pendingPath, rec); err != nil {
		return ApprovalIPCRecord{}, false, fmt.Errorf("approval ipc: write pending %s: %w", id, err)
	}

	if s.ledger != nil {
		s.emitOpenedLedger(rec)
	}

	if cb := strings.TrimSpace(req.CallbackURL); cb != "" {
		go notifyIPCCallback(cb, rec)
	}

	return rec, true, nil
}

// ListPending scans durable pending records, pruning/reconciling any records
// that are already resolved or expired, and returns active pending records
// sorted newest-first.
func (s *ApprovalIPCStore) ListPending() ([]ApprovalIPCRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.flockLocked(syscall.LOCK_EX); err != nil {
		return nil, err
	}
	defer func() { _ = s.flockLocked(syscall.LOCK_UN) }()

	entries, err := os.ReadDir(s.pendingDir)
	if err != nil {
		return nil, fmt.Errorf("approval ipc: read pending dir: %w", err)
	}

	now := s.now().UTC()
	out := make([]ApprovalIPCRecord, 0, len(entries))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		pendingPath := filepath.Join(s.pendingDir, entry.Name())
		resolvedPath := filepath.Join(s.resolvedDir, entry.Name())

		// Reconcile if resolved file already exists.
		if _, err := os.Stat(resolvedPath); err == nil {
			_ = os.Remove(pendingPath)
			continue
		}

		rec, ok, err := readIPCRecord(pendingPath)
		if err != nil || !ok {
			continue
		}

		if rec.ExpiresAt != nil && !now.Before(*rec.ExpiresAt) {
			rec.ResolvedAt = &now
			rec.Decision = "expired"
			rec.Approved = false
			rec.ResolvedVia = "ttl"
			rec.Note = "approval expired"
			_ = writeIPCRecordAtomic(resolvedPath, rec)
			_ = os.Remove(pendingPath)
			if s.ledger != nil {
				s.emitResolvedLedger(rec)
			}
			continue
		}

		out = append(out, rec)
	}

	sort.Slice(out, func(i, j int) bool {
		if !out[i].OpenedAt.Equal(out[j].OpenedAt) {
			return out[i].OpenedAt.After(out[j].OpenedAt)
		}
		return out[i].ID < out[j].ID
	})
	return out, nil
}

// GetRecord returns a pending or resolved approval record by ID.
func (s *ApprovalIPCStore) GetRecord(id string) (ApprovalIPCRecord, bool, error) {
	id = sanitiseApprovalID(id)
	if id == "" {
		return ApprovalIPCRecord{}, false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.flockLocked(syscall.LOCK_SH); err != nil {
		return ApprovalIPCRecord{}, false, err
	}
	defer func() { _ = s.flockLocked(syscall.LOCK_UN) }()

	if rec, ok, err := readIPCRecord(filepath.Join(s.resolvedDir, id+".json")); err == nil && ok {
		return rec, true, nil
	}
	if rec, ok, err := readIPCRecord(filepath.Join(s.pendingDir, id+".json")); err == nil && ok {
		return rec, true, nil
	}
	return ApprovalIPCRecord{}, false, nil
}

// ResolveApproval atomically transitions a pending approval to resolved.
// Duplicate resolutions return AlreadyResolved=true, Stale=true without error
// or double-execution. Missing IDs return ErrApprovalIPCNotFound.
func (s *ApprovalIPCStore) ResolveApproval(id, decision, actor, note string) (ApprovalIPCResolution, error) {
	return s.ResolveApprovalWithDetails(id, decision, actor, note, ResolveDetails{})
}

// ResolveApprovalWithDetails atomically transitions a pending approval to
// resolved with optional choice/text/biometric metadata.
func (s *ApprovalIPCStore) ResolveApprovalWithDetails(id, decision, actor, note string, details ResolveDetails) (ApprovalIPCResolution, error) {
	id = sanitiseApprovalID(id)
	if id == "" {
		return ApprovalIPCResolution{Stale: true}, ErrApprovalIPCNotFound
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.flockLocked(syscall.LOCK_EX); err != nil {
		return ApprovalIPCResolution{}, err
	}
	defer func() { _ = s.flockLocked(syscall.LOCK_UN) }()

	resolvedPath := filepath.Join(s.resolvedDir, id+".json")
	if existing, ok, err := readIPCRecord(resolvedPath); err == nil && ok {
		_ = os.Remove(filepath.Join(s.pendingDir, id+".json"))
		res := resolutionFromRecord(existing)
		res.AlreadyResolved = true
		res.Stale = true
		return res, nil
	}

	pendingPath := filepath.Join(s.pendingDir, id+".json")
	rec, ok, err := readIPCRecord(pendingPath)
	if err != nil {
		return ApprovalIPCResolution{}, fmt.Errorf("approval ipc: read pending %s: %w", id, err)
	}
	if !ok {
		return ApprovalIPCResolution{ID: id, Stale: true}, ErrApprovalIPCNotFound
	}

	now := s.now().UTC()
	normDecision := normaliseIPCDecision(decision)
	via := strings.TrimSpace(details.ResolvedVia)
	if via == "" {
		via = "ipc"
	}

	rec.ResolvedAt = &now
	rec.Decision = normDecision
	rec.Approved = isApprovedDecision(normDecision)
	rec.Actor = strings.TrimSpace(actor)
	rec.Note = strings.TrimSpace(note)
	rec.Choice = strings.TrimSpace(details.Choice)
	rec.Text = details.Text
	rec.ResolvedVia = via
	rec.BiometricVerified = details.BiometricVerified

	if err := writeIPCRecordAtomic(resolvedPath, rec); err != nil {
		return ApprovalIPCResolution{}, fmt.Errorf("approval ipc: write resolved %s: %w", id, err)
	}
	_ = os.Remove(pendingPath)

	if s.ledger != nil {
		s.emitResolvedLedger(rec)
	}

	return resolutionFromRecord(rec), nil
}

// WaitResolution blocks until the specified approval ID is resolved, ctx is
// cancelled, or timeout expires, without touching any Rex PTY.
func (s *ApprovalIPCStore) WaitResolution(ctx context.Context, id string, timeout time.Duration) (ApprovalIPCResolution, error) {
	id = sanitiseApprovalID(id)
	if id == "" {
		return ApprovalIPCResolution{}, ErrApprovalIPCNotFound
	}

	if timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, timeout)
		defer cancel()
	}

	interval := s.pollInterval
	if interval <= 0 {
		interval = defaultApprovalPollInterval
	}

	for {
		if res, done, err := s.checkResolved(id); err != nil {
			return ApprovalIPCResolution{}, err
		} else if done {
			return res, nil
		}

		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			if errors.Is(ctx.Err(), context.DeadlineExceeded) {
				return ApprovalIPCResolution{}, ErrApprovalIPCTimeout
			}
			return ApprovalIPCResolution{}, ctx.Err()
		case <-timer.C:
		}
	}
}

func (s *ApprovalIPCStore) checkResolved(id string) (ApprovalIPCResolution, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.flockLocked(syscall.LOCK_SH); err != nil {
		return ApprovalIPCResolution{}, false, err
	}
	defer func() { _ = s.flockLocked(syscall.LOCK_UN) }()

	resolvedPath := filepath.Join(s.resolvedDir, id+".json")
	if rec, ok, err := readIPCRecord(resolvedPath); err == nil && ok {
		return resolutionFromRecord(rec), true, nil
	}

	pendingPath := filepath.Join(s.pendingDir, id+".json")
	rec, ok, err := readIPCRecord(pendingPath)
	if err != nil {
		return ApprovalIPCResolution{}, false, err
	}
	if !ok {
		return ApprovalIPCResolution{}, false, ErrApprovalIPCNotFound
	}
	if rec.ExpiresAt != nil && !s.now().UTC().Before(*rec.ExpiresAt) {
		return ApprovalIPCResolution{}, false, ErrApprovalIPCTimeout
	}
	return ApprovalIPCResolution{}, false, nil
}

func (s *ApprovalIPCStore) flockLocked(how int) error {
	if s.lockFile == nil {
		return errors.New("approval ipc: store is closed")
	}
	return syscall.Flock(int(s.lockFile.Fd()), how)
}

func (s *ApprovalIPCStore) emitOpenedLedger(rec ApprovalIPCRecord) {
	payload, err := json.Marshal(ledger.ApprovalInfo{
		ID:       rec.ID,
		DedupKey: rec.DedupKey,
		Channel:  "ipc",
		Host:     rec.Host,
		Session:  rec.Session,
		Pane:     rec.Pane,
		Kind:     rec.Kind,
		Title:    rec.Title,
		Summary:  rec.Summary,
		HeadSHA:  rec.HeadSHA,
		OpenedAt: rec.OpenedAt,
	})
	if err != nil {
		return
	}
	_, _ = s.ledger.Append(ledger.Envelope{
		Type:    ledger.EventApprovalOpened,
		Session: rec.Session,
		Pane:    rec.Pane,
		TaskID:  rec.ID,
		Payload: payload,
	})
}

func (s *ApprovalIPCStore) emitResolvedLedger(rec ApprovalIPCRecord) {
	payload, err := json.Marshal(ledger.ApprovalResolvedPayload{
		ApprovalID:        rec.ID,
		Channel:           "ipc",
		Action:            rec.Decision,
		Resolution:        rec.Decision,
		ResolvedVia:       rec.ResolvedVia,
		HeadSHA:           rec.HeadSHA,
		UserID:            rec.Actor,
		BiometricVerified: rec.BiometricVerified,
	})
	if err != nil {
		return
	}
	_, _ = s.ledger.Append(ledger.Envelope{
		Type:    ledger.EventApprovalResolved,
		Session: rec.Session,
		Pane:    rec.Pane,
		TaskID:  rec.ID,
		Payload: payload,
	})
}

func readIPCRecord(path string) (ApprovalIPCRecord, bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return ApprovalIPCRecord{}, false, nil
		}
		return ApprovalIPCRecord{}, false, err
	}
	var rec ApprovalIPCRecord
	if err := json.Unmarshal(data, &rec); err != nil {
		return ApprovalIPCRecord{}, false, err
	}
	return rec, true, nil
}

func writeIPCRecordAtomic(path string, rec ApprovalIPCRecord) error {
	data, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".tmp-approval-*.json")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func sanitiseApprovalID(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(len(raw))
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func normaliseIPCDecision(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "approve", "approved", "yes", "y", "allow":
		return "approve"
	case "deny", "denied", "no", "n", "reject":
		return "deny"
	case "choice":
		return "choice"
	case "text":
		return "text"
	case "expired", "timeout":
		return strings.ToLower(strings.TrimSpace(raw))
	default:
		return strings.ToLower(strings.TrimSpace(raw))
	}
}

func isApprovedDecision(decision string) bool {
	return decision == "approve" || decision == "choice" || decision == "text"
}

func resolutionFromRecord(rec ApprovalIPCRecord) ApprovalIPCResolution {
	var resolvedAt time.Time
	if rec.ResolvedAt != nil {
		resolvedAt = *rec.ResolvedAt
	}
	return ApprovalIPCResolution{
		ID:                rec.ID,
		DedupKey:          rec.DedupKey,
		Decision:          rec.Decision,
		Approved:          rec.Approved,
		Actor:             rec.Actor,
		Note:              rec.Note,
		Choice:            rec.Choice,
		Text:              rec.Text,
		ResolvedVia:       rec.ResolvedVia,
		BiometricVerified: rec.BiometricVerified,
		ResolvedAt:        resolvedAt,
	}
}

func notifyIPCCallback(callbackURL string, rec ApprovalIPCRecord) {
	body, err := json.Marshal(rec)
	if err != nil {
		return
	}
	client := &http.Client{Timeout: 2 * time.Second}
	req, err := http.NewRequest(http.MethodPost, callbackURL, bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err == nil && resp != nil {
		_ = resp.Body.Close()
	}
}
