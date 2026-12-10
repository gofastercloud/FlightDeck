package ledger

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

// Store manages an append-only, crash-durable JSONL run ledger and its
// materialised snapshot under a single directory.
type Store struct {
	opts               Options
	ledgerPath         string
	lockPath           string
	snapshotPath       string
	lockFile *os.File
	// mu serialises all in-process flock calls on lockFile because kernel flock(2)
	// is per-open-file-description rather than refcounted per goroutine; a shared
	// RLock would let one reader's LOCK_UN release another reader's LOCK_SH.
	mu                 sync.Mutex
	lastSeq            uint64
	eventsSinceCompact int
}

// Open initialises or opens a ledger Store in opts.Dir, acquires an exclusive
// sibling lock, reconciles sequence numbers against any existing snapshot, and
// repairs a torn final line if present.
func Open(opts Options) (*Store, RepairReport, error) {
	if opts.Dir == "" {
		return nil, RepairReport{}, errors.New("ledger: Dir must not be empty")
	}
	if opts.Fsync == "" {
		opts.Fsync = FsyncAlways
	} else {
		opts.Fsync = ParseFsyncPolicy(string(opts.Fsync))
	}
	if opts.CompactEvery <= 0 && !opts.DisableAutoCompact {
		opts.CompactEvery = DefaultCompactEvery
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}

	if err := os.MkdirAll(opts.Dir, 0o750); err != nil {
		return nil, RepairReport{}, fmt.Errorf("ledger: mkdir %s: %w", opts.Dir, err)
	}

	lockPath := filepath.Join(opts.Dir, lockFileName)
	lockFile, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o640)
	if err != nil {
		return nil, RepairReport{}, fmt.Errorf("ledger: open lock %s: %w", lockPath, err)
	}

	s := &Store{
		opts:         opts,
		ledgerPath:   filepath.Join(opts.Dir, ledgerFileName),
		lockPath:     lockPath,
		snapshotPath: filepath.Join(opts.Dir, snapshotFileName),
		lockFile:     lockFile,
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.flock(syscall.LOCK_EX); err != nil {
		_ = lockFile.Close()
		return nil, RepairReport{}, err
	}
	defer func() { _ = s.flock(syscall.LOCK_UN) }()

	snap, err := s.readSnapshotLocked()
	if err != nil {
		_ = lockFile.Close()
		return nil, RepairReport{}, err
	}
	s.lastSeq = snap.LastSeq

	report, maxSeq, retainedAfterSnap, err := s.scanAndRepairLocked(snap.LastSeq)
	if err != nil {
		_ = lockFile.Close()
		return nil, RepairReport{}, err
	}
	if maxSeq > s.lastSeq {
		s.lastSeq = maxSeq
	}
	s.eventsSinceCompact = retainedAfterSnap

	return s, report, nil
}

// Close releases the underlying sibling lock file descriptor.
func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lockFile == nil {
		return nil
	}
	err := s.lockFile.Close()
	s.lockFile = nil
	return err
}

// Append assigns the next monotonic sequence number, computes the IEEE CRC32,
// writes the event in a single O_APPEND write, applies the configured fsync
// policy, and triggers compaction when CompactEvery is reached.
func (s *Store) Append(ev Envelope) (Envelope, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.flock(syscall.LOCK_EX); err != nil {
		return Envelope{}, err
	}
	defer func() { _ = s.flock(syscall.LOCK_UN) }()

	// Re-synchronise lastSeq in case another process appended while unlocked.
	if diskMax, err := s.maxSeqOnDiskLocked(); err == nil && diskMax > s.lastSeq {
		s.lastSeq = diskMax
	}

	s.lastSeq++
	ev.Seq = s.lastSeq
	if ev.TS.IsZero() {
		ev.TS = s.now().UTC()
	}
	if len(bytes.TrimSpace(ev.Payload)) == 0 {
		ev.Payload = json.RawMessage("{}")
	}

	crc, err := computeEnvelopeCRC(ev)
	if err != nil {
		s.lastSeq--
		return Envelope{}, fmt.Errorf("ledger: compute crc32: %w", err)
	}
	ev.CRC32 = crc

	encoded, err := json.Marshal(ev)
	if err != nil {
		s.lastSeq--
		return Envelope{}, fmt.Errorf("ledger: marshal envelope: %w", err)
	}
	line := make([]byte, len(encoded)+1)
	copy(line, encoded)
	line[len(encoded)] = '\n'

	f, err := os.OpenFile(s.ledgerPath, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o640)
	if err != nil {
		s.lastSeq--
		return Envelope{}, fmt.Errorf("ledger: open append %s: %w", s.ledgerPath, err)
	}

	n, writeErr := f.Write(line)
	if writeErr == nil && n != len(line) {
		writeErr = fmt.Errorf("short write: %d of %d bytes", n, len(line))
	}
	if writeErr != nil {
		_ = f.Close()
		s.lastSeq--
		return Envelope{}, fmt.Errorf("ledger: write %s: %w", s.ledgerPath, writeErr)
	}

	if s.shouldSync(ev.Type) {
		if err := f.Sync(); err != nil {
			_ = f.Close()
			return Envelope{}, fmt.Errorf("ledger: sync %s: %w", s.ledgerPath, err)
		}
	}
	if err := f.Close(); err != nil {
		return Envelope{}, fmt.Errorf("ledger: close %s: %w", s.ledgerPath, err)
	}

	s.eventsSinceCompact++
	if !s.opts.DisableAutoCompact && s.opts.CompactEvery > 0 && s.eventsSinceCompact >= s.opts.CompactEvery {
		if _, err := s.compactLocked(); err != nil {
			return ev, fmt.Errorf("ledger: auto-compact: %w", err)
		}
	}

	return ev, nil
}

// ReadAll reads and CRC-verifies all events currently in ledger.jsonl under a
// shared lock, returning valid events and any mid-file corruption diagnostics.
func (s *Store) ReadAll() ([]Envelope, []Diagnostic, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.flock(syscall.LOCK_SH); err != nil {
		return nil, nil, err
	}
	defer func() { _ = s.flock(syscall.LOCK_UN) }()

	return s.readAllLocked()
}

// Snapshot returns the current materialised SnapshotState from ledger.snapshot.json.
func (s *Store) Snapshot() (SnapshotState, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.flock(syscall.LOCK_SH); err != nil {
		return SnapshotState{}, err
	}
	defer func() { _ = s.flock(syscall.LOCK_UN) }()

	return s.readSnapshotLocked()
}

// Tail returns events with Seq > sinceSeq up to limit (all when limit <= 0),
// setting NeedsSnapshot when sinceSeq > 0 and compaction has pruned events
// needed for contiguous incremental synchronisation.
func (s *Store) Tail(sinceSeq uint64, limit int) (TailResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.flock(syscall.LOCK_SH); err != nil {
		return TailResult{}, err
	}
	defer func() { _ = s.flock(syscall.LOCK_UN) }()

	snap, err := s.readSnapshotLocked()
	if err != nil {
		return TailResult{}, err
	}
	events, _, err := s.readAllLocked()
	if err != nil {
		return TailResult{}, err
	}

	lastSeq := snap.LastSeq
	if len(events) > 0 && events[len(events)-1].Seq > lastSeq {
		lastSeq = events[len(events)-1].Seq
	}

	needsSnapshot := false
	if sinceSeq > 0 {
		if len(events) > 0 {
			if events[0].Seq > sinceSeq+1 {
				needsSnapshot = true
			}
		} else if snap.LastSeq > sinceSeq {
			needsSnapshot = true
		}
	}

	var filtered []Envelope
	for _, ev := range events {
		if ev.Seq <= sinceSeq {
			continue
		}
		filtered = append(filtered, ev)
		if limit > 0 && len(filtered) >= limit {
			break
		}
	}

	return TailResult{
		Events:        filtered,
		LastSeq:       lastSeq,
		NeedsSnapshot: needsSnapshot,
	}, nil
}

func (s *Store) now() time.Time {
	if s.opts.Now != nil {
		return s.opts.Now()
	}
	return time.Now()
}

func (s *Store) shouldSync(t EventType) bool {
	switch s.opts.Fsync {
	case FsyncNever:
		return false
	case FsyncCritical:
		return IsCriticalEvent(t)
	default:
		return true
	}
}

func (s *Store) flock(how int) error {
	if s.lockFile == nil {
		return errors.New("ledger: store is closed")
	}
	for {
		err := syscall.Flock(int(s.lockFile.Fd()), how)
		if err == nil {
			return nil
		}
		if errors.Is(err, syscall.EINTR) {
			continue
		}
		return fmt.Errorf("ledger: flock(%d): %w", how, err)
	}
}

func (s *Store) readSnapshotLocked() (SnapshotState, error) {
	data, err := os.ReadFile(s.snapshotPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return SnapshotState{SchemaVersion: CurrentSchemaVersion}, nil
		}
		return SnapshotState{}, fmt.Errorf("ledger: read snapshot %s: %w", s.snapshotPath, err)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return SnapshotState{SchemaVersion: CurrentSchemaVersion}, nil
	}
	var state SnapshotState
	if err := json.Unmarshal(data, &state); err != nil {
		return SnapshotState{}, fmt.Errorf("ledger: unmarshal snapshot %s: %w", s.snapshotPath, err)
	}
	if state.SchemaVersion == 0 {
		state.SchemaVersion = CurrentSchemaVersion
	}
	return state, nil
}

func (s *Store) readAllLocked() ([]Envelope, []Diagnostic, error) {
	data, err := os.ReadFile(s.ledgerPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil, nil
		}
		return nil, nil, fmt.Errorf("ledger: read %s: %w", s.ledgerPath, err)
	}

	var events []Envelope
	var diags []Diagnostic
	offset := int64(0)
	lineNum := 0

	for offset < int64(len(data)) {
		lineNum++
		relNL := bytes.IndexByte(data[offset:], '\n')
		var lineEnd int64
		if relNL < 0 {
			lineEnd = int64(len(data))
		} else {
			lineEnd = offset + int64(relNL) + 1
		}

		raw := bytes.TrimRight(data[offset:lineEnd], "\r\n")
		if len(bytes.TrimSpace(raw)) == 0 {
			offset = lineEnd
			continue
		}

		ev, reason := parseAndVerifyEnvelope(raw)
		if reason != "" {
			diags = append(diags, Diagnostic{
				Line:   lineNum,
				Offset: offset,
				Reason: reason,
			})
		} else {
			events = append(events, ev)
		}
		offset = lineEnd
	}

	return events, diags, nil
}

func (s *Store) maxSeqOnDiskLocked() (uint64, error) {
	snap, err := s.readSnapshotLocked()
	if err != nil {
		return 0, err
	}
	maxSeq := snap.LastSeq
	events, _, err := s.readAllLocked()
	if err != nil {
		return maxSeq, err
	}
	for _, ev := range events {
		if ev.Seq > maxSeq {
			maxSeq = ev.Seq
		}
	}
	return maxSeq, nil
}

func (s *Store) scanAndRepairLocked(snapSeq uint64) (RepairReport, uint64, int, error) {
	data, err := os.ReadFile(s.ledgerPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return RepairReport{}, snapSeq, 0, nil
		}
		return RepairReport{}, 0, 0, fmt.Errorf("ledger: read %s: %w", s.ledgerPath, err)
	}
	if len(data) == 0 {
		return RepairReport{}, snapSeq, 0, nil
	}

	var report RepairReport
	maxSeq := snapSeq
	retainedAfterSnap := 0
	offset := int64(0)
	lineNum := 0

	for offset < int64(len(data)) {
		lineNum++
		relNL := bytes.IndexByte(data[offset:], '\n')
		var lineEnd int64
		if relNL < 0 {
			lineEnd = int64(len(data))
		} else {
			lineEnd = offset + int64(relNL) + 1
		}

		isFinalLine := lineEnd == int64(len(data))
		raw := bytes.TrimRight(data[offset:lineEnd], "\r\n")
		if len(bytes.TrimSpace(raw)) == 0 {
			offset = lineEnd
			continue
		}

		ev, reason := parseAndVerifyEnvelope(raw)
		if reason != "" {
			if isFinalLine {
				tornBytes := data[offset:]
				bakPath := filepath.Join(s.opts.Dir, fmt.Sprintf("ledger.torn.%d.bak", s.now().UnixNano()))
				if err := writeFileSync(bakPath, tornBytes, 0o640); err != nil {
					return report, 0, 0, fmt.Errorf("ledger: write torn backup %s: %w", bakPath, err)
				}
				if err := os.Truncate(s.ledgerPath, offset); err != nil {
					return report, 0, 0, fmt.Errorf("ledger: truncate %s: %w", s.ledgerPath, err)
				}
				if f, err := os.OpenFile(s.ledgerPath, os.O_RDWR, 0o640); err == nil {
					_ = f.Sync()
					_ = f.Close()
				}
				_ = syncDir(s.opts.Dir)
				report.Repaired = true
				report.BackupPath = bakPath
				report.TruncatedBytes = int64(len(tornBytes))
				break
			}
			report.Diagnostics = append(report.Diagnostics, Diagnostic{
				Line:   lineNum,
				Offset: offset,
				Reason: reason,
			})
			offset = lineEnd
			continue
		}

		if ev.Seq > maxSeq {
			maxSeq = ev.Seq
		}
		if ev.Seq > snapSeq && ev.Type != EventSnapshotCompacted {
			retainedAfterSnap++
		}
		offset = lineEnd
	}

	return report, maxSeq, retainedAfterSnap, nil
}

func parseAndVerifyEnvelope(raw []byte) (Envelope, string) {
	var ev Envelope
	if err := json.Unmarshal(raw, &ev); err != nil {
		return Envelope{}, fmt.Sprintf("invalid json: %v", err)
	}
	if ev.CRC32 == "" {
		return Envelope{}, "missing crc32"
	}
	expected, err := computeEnvelopeCRC(ev)
	if err != nil {
		return Envelope{}, fmt.Sprintf("crc32 computation failed: %v", err)
	}
	if !stringsEqualFold(ev.CRC32, expected) {
		return Envelope{}, fmt.Sprintf("crc32 mismatch: got %s want %s", ev.CRC32, expected)
	}
	return ev, ""
}

func stringsEqualFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		ca, cb := a[i], b[i]
		if ca >= 'A' && ca <= 'F' {
			ca += 'a' - 'A'
		}
		if cb >= 'A' && cb <= 'F' {
			cb += 'a' - 'A'
		}
		if ca != cb {
			return false
		}
	}
	return true
}

func computeEnvelopeCRC(ev Envelope) (string, error) {
	ev.CRC32 = ""
	if len(ev.Payload) == 0 {
		ev.Payload = json.RawMessage("{}")
	}
	canonical, err := json.Marshal(ev)
	if err != nil {
		return "", err
	}
	sum := crc32.ChecksumIEEE(canonical)
	return fmt.Sprintf("%08x", sum), nil
}

func writeFileSync(path string, data []byte, perm os.FileMode) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, perm)
	if err != nil {
		return err
	}
	if _, err := f.Write(data); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	syncErr := d.Sync()
	closeErr := d.Close()
	if syncErr != nil {
		return syncErr
	}
	return closeErr
}
