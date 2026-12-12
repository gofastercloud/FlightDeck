package policy

import (
	"bytes"
	"cmp"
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

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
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

type ResolveDetails struct {
	Choice, Text, ResolvedVia string
	BiometricVerified         bool
}

// ResolveApprovalsDir returns the durable approval IPC directory for a workdir or host state directory.
func ResolveApprovalsDir(workdir string, getenv func(string) string) string {
	if getenv != nil {
		if envDir := strings.TrimSpace(bsq.LookupEnv(getenv, "BSQ_APPROVALS_DIR")); envDir != "" {
			return envDir
		}
	}
	if strings.TrimSpace(workdir) != "" {
		return filepath.Join(bsq.ResolveLedgerDir(workdir), "approvals")
	}
	return bsq.ResolveStateFile(getenv, "approvals")
}

// ApprovalIPCStore manages a durable, atomic file-backed approval IPC queue.
type ApprovalIPCStore struct {
	dir, pendingDir, resolvedDir, lockPath string
	lockFile                               *os.File
	ledger                                 *ledger.Store
	now                                    func() time.Time
	pollInterval                           time.Duration
	mu                                     sync.Mutex
}

// NewApprovalIPCStore opens or initialises a durable approval IPC queue under dir.
func NewApprovalIPCStore(dir string, ledgerStore *ledger.Store) (*ApprovalIPCStore, error) {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		return nil, errors.New("approval ipc: dir must not be empty")
	}
	pendingDir, resolvedDir := filepath.Join(dir, "pending"), filepath.Join(dir, "resolved")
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
		dir: dir, pendingDir: pendingDir, resolvedDir: resolvedDir, lockPath: lockPath,
		lockFile: lockFile, ledger: ledgerStore, now: time.Now, pollInterval: defaultApprovalPollInterval,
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
	return strings.Join([]string{
		strings.TrimSpace(req.Host), strings.TrimSpace(req.Session), strings.TrimSpace(req.Pane),
		strings.TrimSpace(req.Source), strings.TrimSpace(req.Kind), bsq.FirstNonEmpty(req.RequestID, req.ID),
		strings.TrimSpace(req.Title), strings.TrimSpace(req.Summary),
	}, "\x00")
}

func (s *ApprovalIPCStore) recordPath(resolved bool, id string) string {
	if resolved {
		return filepath.Join(s.resolvedDir, id+".json")
	}
	return filepath.Join(s.pendingDir, id+".json")
}

func (s *ApprovalIPCStore) withLock(how int, fn func() error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lockFile == nil {
		return errors.New("approval ipc: store is closed")
	}
	if err := syscall.Flock(int(s.lockFile.Fd()), how); err != nil {
		return err
	}
	defer func() { _ = syscall.Flock(int(s.lockFile.Fd()), syscall.LOCK_UN) }()
	return fn()
}

func (s *ApprovalIPCStore) findRecord(id string) (ApprovalIPCRecord, bool, bool, error) {
	for _, isResolved := range []bool{true, false} {
		rec, ok, err := readIPCRecord(s.recordPath(isResolved, id))
		if err != nil {
			return ApprovalIPCRecord{}, isResolved, false, err
		}
		if ok {
			return rec, isResolved, true, nil
		}
	}
	return ApprovalIPCRecord{}, false, false, nil
}

func (s *ApprovalIPCStore) writeResolvedRecord(pendingPath, resolvedPath string, rec ApprovalIPCRecord) error {
	if err := bsq.WriteJSONAtomic(resolvedPath, rec, 0o600); err != nil {
		return err
	}
	_ = os.Remove(pendingPath)
	s.emitResolvedLedger(rec)
	return nil
}

// OpenApproval idempotently writes a durable pending approval record and emits APPROVAL_OPENED.
func (s *ApprovalIPCStore) OpenApproval(req ApprovalIPCRequest) (ApprovalIPCRecord, bool, error) {
	dedupKey := BuildDedupKey(req)
	id := cmp.Or(sanitiseApprovalID(req.ID), DeterministicApprovalID(dedupKey))
	var rec ApprovalIPCRecord
	var created bool
	err := s.withLock(syscall.LOCK_EX, func() error {
		if existing, _, ok, _ := s.findRecord(id); ok {
			rec = existing
			return nil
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
		rec = ApprovalIPCRecord{
			ID: id, DedupKey: dedupKey, RequestID: strings.TrimSpace(req.RequestID),
			Source: strings.TrimSpace(req.Source), Host: strings.TrimSpace(req.Host),
			Session: strings.TrimSpace(req.Session), Pane: strings.TrimSpace(req.Pane),
			Kind: bsq.FirstNonEmpty(req.Kind, "permission"), Title: strings.TrimSpace(req.Title),
			Summary: strings.TrimSpace(req.Summary), Excerpt: req.Excerpt,
			HeadSHA: strings.TrimSpace(req.HeadSHA), Project: strings.TrimSpace(req.Project),
			OpenedAt: now, ExpiresAt: expiresAt,
		}
		if err := bsq.WriteJSONAtomic(s.recordPath(false, id), rec, 0o600); err != nil {
			return fmt.Errorf("approval ipc: write pending %s: %w", id, err)
		}
		s.emitLedger(ledger.EventApprovalOpened, rec, ledger.ApprovalInfo{
			ID: rec.ID, DedupKey: rec.DedupKey, Channel: "ipc",
			Host: rec.Host, Session: rec.Session, Pane: rec.Pane,
			Kind: rec.Kind, Title: rec.Title, Summary: rec.Summary,
			HeadSHA: rec.HeadSHA, OpenedAt: rec.OpenedAt,
		})
		created = true
		return nil
	})
	if err != nil {
		return ApprovalIPCRecord{}, false, err
	}
	if created && strings.TrimSpace(req.CallbackURL) != "" {
		go notifyIPCCallback(strings.TrimSpace(req.CallbackURL), rec)
	}
	return rec, created, nil
}

// ListPending scans durable pending records, pruning resolved or expired records,
// and returns active pending records sorted newest-first.
func (s *ApprovalIPCStore) ListPending() ([]ApprovalIPCRecord, error) {
	var out []ApprovalIPCRecord
	err := s.withLock(syscall.LOCK_EX, func() error {
		entries, err := os.ReadDir(s.pendingDir)
		if err != nil {
			return fmt.Errorf("approval ipc: read pending dir: %w", err)
		}
		now := s.now().UTC()
		out = make([]ApprovalIPCRecord, 0, len(entries))
		for _, entry := range entries {
			if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
				continue
			}
			pendingPath := filepath.Join(s.pendingDir, entry.Name())
			resolvedPath := filepath.Join(s.resolvedDir, entry.Name())
			if _, err := os.Stat(resolvedPath); err == nil {
				_ = os.Remove(pendingPath)
				continue
			}
			rec, ok, err := readIPCRecord(pendingPath)
			if err != nil || !ok {
				continue
			}
			if rec.ExpiresAt != nil && !now.Before(*rec.ExpiresAt) {
				rec.ResolvedAt, rec.Decision, rec.Approved = &now, "expired", false
				rec.ResolvedVia, rec.Note = "ttl", "approval expired"
				_ = s.writeResolvedRecord(pendingPath, resolvedPath, rec)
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
		return nil
	})
	return out, err
}

// GetRecord returns a pending or resolved approval record by ID.
func (s *ApprovalIPCStore) GetRecord(id string) (ApprovalIPCRecord, bool, error) {
	if id = sanitiseApprovalID(id); id == "" {
		return ApprovalIPCRecord{}, false, nil
	}
	var out ApprovalIPCRecord
	var found bool
	err := s.withLock(syscall.LOCK_SH, func() error {
		rec, _, ok, _ := s.findRecord(id)
		out, found = rec, ok
		return nil
	})
	return out, found, err
}

// ResolveApproval atomically transitions a pending approval to resolved.
func (s *ApprovalIPCStore) ResolveApproval(id, decision, actor, note string) (ApprovalIPCResolution, error) {
	return s.ResolveApprovalWithDetails(id, decision, actor, note, ResolveDetails{})
}

// ResolveApprovalWithDetails atomically transitions a pending approval to resolved with optional details.
func (s *ApprovalIPCStore) ResolveApprovalWithDetails(id, decision, actor, note string, details ResolveDetails) (ApprovalIPCResolution, error) {
	if id = sanitiseApprovalID(id); id == "" {
		return ApprovalIPCResolution{Stale: true}, ErrApprovalIPCNotFound
	}
	var res ApprovalIPCResolution
	err := s.withLock(syscall.LOCK_EX, func() error {
		resolvedPath, pendingPath := s.recordPath(true, id), s.recordPath(false, id)
		if existing, ok, err := readIPCRecord(resolvedPath); err == nil && ok {
			_ = os.Remove(pendingPath)
			res = resolutionFromRecord(existing)
			res.AlreadyResolved, res.Stale = true, true
			return nil
		}
		rec, ok, err := readIPCRecord(pendingPath)
		if err != nil {
			return fmt.Errorf("approval ipc: read pending %s: %w", id, err)
		}
		if !ok {
			res = ApprovalIPCResolution{ID: id, Stale: true}
			return ErrApprovalIPCNotFound
		}
		now := s.now().UTC()
		normDecision := normaliseIPCDecision(decision)
		rec.ResolvedAt, rec.Decision = &now, normDecision
		rec.Approved = isApprovedDecision(normDecision)
		rec.Actor, rec.Note = strings.TrimSpace(actor), strings.TrimSpace(note)
		rec.Choice, rec.Text = strings.TrimSpace(details.Choice), details.Text
		rec.ResolvedVia = bsq.FirstNonEmpty(details.ResolvedVia, "ipc")
		rec.BiometricVerified = details.BiometricVerified
		if err := s.writeResolvedRecord(pendingPath, resolvedPath, rec); err != nil {
			return fmt.Errorf("approval ipc: write resolved %s: %w", id, err)
		}
		res = resolutionFromRecord(rec)
		return nil
	})
	return res, err
}

// WaitResolution blocks until the specified approval ID is resolved, ctx is cancelled, or timeout expires.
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
		if res, done, err := s.checkResolved(id); err != nil || done {
			return res, err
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
	var res ApprovalIPCResolution
	var done bool
	err := s.withLock(syscall.LOCK_SH, func() error {
		if rec, ok, err := readIPCRecord(s.recordPath(true, id)); err == nil && ok {
			res, done = resolutionFromRecord(rec), true
			return nil
		}
		rec, ok, err := readIPCRecord(s.recordPath(false, id))
		if err != nil {
			return err
		}
		if !ok {
			return ErrApprovalIPCNotFound
		}
		if rec.ExpiresAt != nil && !s.now().UTC().Before(*rec.ExpiresAt) {
			return ErrApprovalIPCTimeout
		}
		return nil
	})
	return res, done, err
}

func (s *ApprovalIPCStore) emitResolvedLedger(rec ApprovalIPCRecord) {
	s.emitLedger(ledger.EventApprovalResolved, rec, ledger.ApprovalResolvedPayload{
		ApprovalID: rec.ID, Channel: "ipc", Action: rec.Decision,
		Resolution: rec.Decision, ResolvedVia: rec.ResolvedVia,
		HeadSHA: rec.HeadSHA, UserID: rec.Actor, BiometricVerified: rec.BiometricVerified,
	})
}

func (s *ApprovalIPCStore) emitLedger(eventType ledger.EventType, rec ApprovalIPCRecord, payloadObj any) {
	if s.ledger == nil {
		return
	}
	if payload, err := json.Marshal(payloadObj); err == nil {
		_, _ = s.ledger.Append(ledger.Envelope{Type: eventType, Session: rec.Session, Pane: rec.Pane, TaskID: rec.ID, Payload: payload})
	}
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

func sanitiseApprovalID(raw string) string {
	var b strings.Builder
	for _, r := range strings.TrimSpace(raw) {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func normaliseIPCDecision(raw string) string {
	switch d := strings.ToLower(strings.TrimSpace(raw)); d {
	case "approve", "approved", "yes", "y", "allow":
		return "approve"
	case "deny", "denied", "no", "n", "reject":
		return "deny"
	default:
		return d
	}
}

// IsApprovedDecision reports whether decision represents an approval.
func IsApprovedDecision(decision string) bool {
	return isApprovedDecision(decision)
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
		ID: rec.ID, DedupKey: rec.DedupKey, Decision: rec.Decision, Approved: rec.Approved,
		Actor: rec.Actor, Note: rec.Note, Choice: rec.Choice, Text: rec.Text,
		ResolvedVia: rec.ResolvedVia, BiometricVerified: rec.BiometricVerified, ResolvedAt: resolvedAt,
	}
}

func notifyIPCCallback(callbackURL string, rec ApprovalIPCRecord) {
	body, err := json.Marshal(rec)
	if err != nil {
		return
	}
	req, err := http.NewRequest(http.MethodPost, callbackURL, bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	if resp, err := (&http.Client{Timeout: 2 * time.Second}).Do(req); err == nil && resp != nil {
		_ = resp.Body.Close()
	}
}
