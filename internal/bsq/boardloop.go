package bsq

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

const (
	// DefaultSessionPrefix is the canonical Rex session prefix for BorderSquirrel workspaces.
	DefaultSessionPrefix = "BS-"
	// DefaultPMSessionPrefix is the canonical Rex session prefix for BorderSquirrel Pure PM workspaces.
	DefaultPMSessionPrefix = "BS-PM-"
)

var validProjectRe = regexp.MustCompile(`^[a-zA-Z0-9._-]+$`)

// ValidateProjectName ensures a non-empty project tag contains only
// [a-zA-Z0-9._-]+ (no spaces, slashes, or control characters).
func ValidateProjectName(name string) error {
	if name == "" {
		return nil
	}
	if !validProjectRe.MatchString(name) {
		return fmt.Errorf("invalid project name %q: must match [a-zA-Z0-9._-]+", name)
	}
	return nil
}

// ResolveProject resolves the project tag with precedence:
// explicit flag -> BSQ_PROJECT env -> bsq.env / .bsq.env in workdir.
// Empty values are allowed and return ("", nil); non-empty values are validated.
func ResolveProject(explicit, workdir string, getenv func(string) string) (string, error) {
	raw := strings.TrimSpace(explicit)
	if raw == "" {
		raw = LookupEnv(getenv, "BSQ_PROJECT")
	}
	if raw == "" {
		dir := workdir
		if dir == "" {
			dir = "."
		}
		raw = ReadRepoEnvKey(dir, "BSQ_PROJECT")
	}
	if raw == "" {
		return "", nil
	}
	if err := ValidateProjectName(raw); err != nil {
		return "", err
	}
	return raw, nil
}

// IsManagedSessionName reports whether name carries a BorderSquirrel (BS-*) Rex session prefix.
func IsManagedSessionName(name string) bool {
	return strings.HasPrefix(name, DefaultSessionPrefix)
}

// IsPMSessionName reports whether name carries a Pure PM session prefix (BS-PM-*).
func IsPMSessionName(name string) bool {
	return strings.HasPrefix(name, DefaultPMSessionPrefix)
}

// TrimManagedSessionPrefix strips a leading BS- prefix from name, if present.
func TrimManagedSessionPrefix(name string) string {
	if strings.HasPrefix(name, DefaultSessionPrefix) {
		return strings.TrimPrefix(name, DefaultSessionPrefix)
	}
	return name
}

// TrimPMSessionPrefix strips a leading BS-PM- prefix from name and
// reports whether a PM prefix was present.
func TrimPMSessionPrefix(name string) (string, bool) {
	if strings.HasPrefix(name, DefaultPMSessionPrefix) {
		return strings.TrimPrefix(name, DefaultPMSessionPrefix), true
	}
	return "", false
}

// PMSessionName returns the canonical BS-PM-<project> session name.
func PMSessionName(project string) string {
	return DefaultPMSessionPrefix + project
}

// IsPMSessionForProject reports whether name matches BS-PM-<project> (case-insensitive).
func IsPMSessionForProject(name, project string) bool {
	p, ok := TrimPMSessionPrefix(strings.TrimSpace(name))
	if !ok {
		return false
	}
	return strings.EqualFold(p, strings.TrimSpace(project))
}

// SanitiseSessionName converts a session name into a safe filename stem.
func SanitiseSessionName(session string) string {
	s := strings.TrimSpace(session)
	if s == "" {
		return "default"
	}
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	out := b.String()
	if out == "" || out == "." || out == ".." {
		return "default"
	}
	if out == "latest" {
		return "session-latest"
	}
	return out
}

// SessionMeta stores local metadata for a BorderSquirrel Rex session so fleet
// discovery and `bsq ls` can map sessions to projects, roles, and repos.
type SessionMeta struct {
	Session             string    `json:"session"`
	ParentSession       string    `json:"parent_session,omitempty"`
	WindowID            string    `json:"window_id,omitempty"`
	WindowName          string    `json:"window_name,omitempty"`
	OrchestratorBlockID string    `json:"orchestrator_block_id,omitempty"`
	Project             string    `json:"project,omitempty"`
	Role                string    `json:"role,omitempty"` // "orchestrator" or "pm"
	Acorn               string    `json:"acorn,omitempty"`
	Workspace           string    `json:"workspace,omitempty"`
	Repos               []string  `json:"repos,omitempty"`
	Backend             string    `json:"backend,omitempty"`
	Yolo                bool      `json:"yolo,omitempty"`
	CosModel            string    `json:"cos_model,omitempty"`
	CtoModel            string    `json:"cto_model,omitempty"`
	WorkerModel         string    `json:"worker_model,omitempty"`
	MergePolicy         string    `json:"merge_policy,omitempty"`
	MaxParallelBuilders int       `json:"max_parallel_builders,omitempty"`
	BinaryVersion       string    `json:"binary_version,omitempty"`
	UpdatedAt           time.Time `json:"updated_at"`
}

// SessionMetaDir returns the directory where per-session metadata JSON files
// are persisted ($XDG_STATE_HOME/bsq/sessions).
func SessionMetaDir() string {
	return ResolveStateFile(nil, "sessions")
}

// WriteSessionMeta persists meta as <SessionMetaDir>/<session>.json.
func WriteSessionMeta(meta SessionMeta) error {
	return writeSessionMetaToDir(SessionMetaDir(), meta)
}

func writeSessionMetaToDir(dir string, meta SessionMeta) error {
	session := strings.TrimSpace(meta.Session)
	if session == "" {
		return errors.New("session name is required")
	}
	if strings.ContainsAny(session, `/\`) || session == "." || session == ".." {
		return fmt.Errorf("invalid session name %q for metadata file", session)
	}
	meta.Session = session
	if meta.UpdatedAt.IsZero() {
		meta.UpdatedAt = time.Now().UTC()
	}
	dst := filepath.Join(dir, session+".json")
	return WriteJSONAtomic(dst, meta, 0o644)
}

// ReadSessionMetaDir reads all *.json session metadata files from dir,
// returning a map keyed by session name. Missing directories or malformed files
// are ignored gracefully.
func ReadSessionMetaDir(dir string) map[string]SessionMeta {
	out, err := ReadSessionMetaDirErr(dir)
	if err != nil || out == nil {
		return make(map[string]SessionMeta)
	}
	return out
}

// ReadSessionMetaDirErr reads all *.json session metadata files from dir,
// returning a map keyed by session name. Missing directories (ENOENT) return an
// empty map with nil error; permission or other directory-read errors are
// returned explicitly.
func ReadSessionMetaDirErr(dir string) (map[string]SessionMeta, error) {
	out := make(map[string]SessionMeta)
	if dir == "" {
		return out, nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) || errors.Is(err, fs.ErrNotExist) {
			return out, nil
		}
		return nil, fmt.Errorf("read session metadata dir %s: %w", dir, err)
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, entry.Name()))
		if err != nil {
			if IsPermissionError(err) {
				return nil, fmt.Errorf("read session metadata %s: %w", entry.Name(), err)
			}
			continue
		}
		var meta SessionMeta
		if err := json.Unmarshal(data, &meta); err != nil {
			continue
		}
		key := strings.TrimSpace(meta.Session)
		if key == "" {
			key = strings.TrimSuffix(entry.Name(), ".json")
			meta.Session = key
		}
		out[key] = meta
	}
	return out, nil
}

// FleetBoardMessage represents a single append-only message on a project's
// shared Fleet Board.
type FleetBoardMessage struct {
	Seq        int64  `json:"seq"`
	MsgID      string `json:"msg_id,omitempty"`      // 16-byte crypto/rand hex ID for deduplication
	OriginHost string `json:"origin_host,omitempty"` // "local" or Rex host label
	AckedAt    string `json:"acked_at,omitempty"`    // RFC3339 timestamp when remote target persisted
	TS         string `json:"ts"`
	Project    string `json:"project"`
	From       string `json:"from"`
	To         string `json:"to"`
	Text       string `json:"text"`
}

// FleetBoardAck is returned when a FleetBoardMessage is idempotently persisted.
type FleetBoardAck struct {
	AckedSeq int64  `json:"acked_seq"`
	MsgID    string `json:"msg_id"`
	AckedAt  string `json:"acked_at,omitempty"`
}

var (
	fleetBoardMu       sync.Mutex
	fleetMsgIDFallback atomic.Uint64
)

// GenerateFleetMsgID generates a unique fleet board message ID.
func GenerateFleetMsgID() string { return generateFleetMsgID() }

func generateFleetMsgID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err == nil {
		return hex.EncodeToString(b[:])
	}
	seq := fleetMsgIDFallback.Add(1)
	return fmt.Sprintf("%016x%016x", time.Now().UnixNano(), seq)
}

// FleetBoardDir returns the directory where project Fleet Boards and cursors
// are stored ($XDG_STATE_HOME/bsq/boards).
func FleetBoardDir(getenv func(string) string) (string, error) {
	return ResolveStateFile(getenv, "boards"), nil
}

// FleetBoardPath returns the JSONL file path for a project's Fleet Board.
func FleetBoardPath(boardsDir, project string) string {
	return filepath.Join(boardsDir, SanitiseSessionName(project)+".jsonl")
}

// FleetBoardCursorPath returns the per-session read cursor file path for a
// project's Fleet Board.
func FleetBoardCursorPath(boardsDir, project, session string) string {
	cursorsDir := filepath.Join(boardsDir, SanitiseSessionName(project)+".cursors")
	return filepath.Join(cursorsDir, SanitiseSessionName(session)+".seq")
}

// AppendFleetMessage appends a message to the project's shared Fleet Board
// using a file lock to guarantee atomic appends and monotonic sequence numbers.
func AppendFleetMessage(project, from, to, text string) (FleetBoardMessage, error) {
	dir, err := FleetBoardDir(os.Getenv)
	if err != nil {
		return FleetBoardMessage{}, err
	}
	return appendFleetMessageInDir(dir, project, from, to, text)
}

func appendFleetMessageInDir(boardsDir, project, from, to, text string) (FleetBoardMessage, error) {
	msg, _, err := ingestFleetMessageInDir(boardsDir, FleetBoardMessage{
		MsgID:      generateFleetMsgID(),
		OriginHost: "local",
		TS:         time.Now().UTC().Format(time.RFC3339),
		Project:    project,
		From:       from,
		To:         to,
		Text:       text,
	})
	return msg, err
}

// IngestFleetMessage idempotently persists msg to the project's Fleet Board,
// deduplicating by MsgID and returning a persistence acknowledgement.
func IngestFleetMessage(msg FleetBoardMessage) (FleetBoardAck, error) {
	dir, err := FleetBoardDir(os.Getenv)
	if err != nil {
		return FleetBoardAck{}, err
	}
	return IngestFleetMessageInDir(dir, msg)
}

// IngestFleetMessageInDir idempotently persists msg under boardsDir,
// deduplicating by MsgID and returning a persistence acknowledgement.
func IngestFleetMessageInDir(boardsDir string, msg FleetBoardMessage) (FleetBoardAck, error) {
	_, ack, err := ingestFleetMessageInDir(boardsDir, msg)
	return ack, err
}

func withLockedBoardFile(boardPath string, flags int, lockMode int, fn func(f *os.File) error) error {
	fleetBoardMu.Lock()
	defer fleetBoardMu.Unlock()

	f, err := os.OpenFile(boardPath, flags, 0o644)
	if err != nil {
		return err
	}
	defer f.Close()

	if err := syscall.Flock(int(f.Fd()), lockMode); err != nil {
		return fmt.Errorf("lock fleet board: %w", err)
	}
	defer func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	}()

	return fn(f)
}

// NewBoardScanner returns a bufio.Scanner sized for JSONL board lines.
func NewBoardScanner(r io.Reader) *bufio.Scanner {
	return newBoardScanner(r)
}

func newBoardScanner(r io.Reader) *bufio.Scanner {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	return scanner
}

// IngestFleetMessageRecordInDir appends msg to the project board in boardsDir idempotently and returns the stored message and ack.
func IngestFleetMessageRecordInDir(boardsDir string, msg FleetBoardMessage) (FleetBoardMessage, FleetBoardAck, error) {
	return ingestFleetMessageInDir(boardsDir, msg)
}

func ingestFleetMessageInDir(boardsDir string, msg FleetBoardMessage) (FleetBoardMessage, FleetBoardAck, error) {
	project := strings.TrimSpace(msg.Project)
	if project == "" {
		return FleetBoardMessage{}, FleetBoardAck{}, errors.New("fleet board requires a non-empty project")
	}
	if err := ValidateProjectName(project); err != nil {
		return FleetBoardMessage{}, FleetBoardAck{}, err
	}
	if strings.TrimSpace(msg.Text) == "" {
		return FleetBoardMessage{}, FleetBoardAck{}, errors.New("fleet board message cannot be empty")
	}
	from := strings.TrimSpace(msg.From)
	if from == "" {
		from = "unknown"
	}
	to := strings.TrimSpace(msg.To)
	if to == "" {
		to = "@all"
	}
	msgID := strings.TrimSpace(msg.MsgID)
	if msgID == "" {
		msgID = generateFleetMsgID()
	}
	ts := strings.TrimSpace(msg.TS)
	if ts == "" {
		ts = time.Now().UTC().Format(time.RFC3339)
	}
	originHost := strings.TrimSpace(msg.OriginHost)

	if err := os.MkdirAll(boardsDir, 0o755); err != nil {
		return FleetBoardMessage{}, FleetBoardAck{}, fmt.Errorf("create fleet board directory: %w", err)
	}
	boardPath := FleetBoardPath(boardsDir, project)

	var persisted FleetBoardMessage
	var ack FleetBoardAck
	err := withLockedBoardFile(boardPath, os.O_CREATE|os.O_RDWR, syscall.LOCK_EX, func(f *os.File) error {
		var maxSeq int64
		scanner := newBoardScanner(f)
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line == "" {
				continue
			}
			var existing FleetBoardMessage
			if err := json.Unmarshal([]byte(line), &existing); err == nil {
				if existing.Seq > maxSeq {
					maxSeq = existing.Seq
				}
				if existing.MsgID != "" && existing.MsgID == msgID {
					ackedAt := existing.AckedAt
					if ackedAt == "" {
						ackedAt = time.Now().UTC().Format(time.RFC3339)
					}
					persisted = existing
					ack = FleetBoardAck{
						AckedSeq: existing.Seq,
						MsgID:    existing.MsgID,
						AckedAt:  ackedAt,
					}
					return nil
				}
			}
		}
		if err := scanner.Err(); err != nil {
			return fmt.Errorf("scan fleet board: %w", err)
		}
		if _, err := f.Seek(0, io.SeekEnd); err != nil {
			return fmt.Errorf("seek fleet board end: %w", err)
		}

		persisted = FleetBoardMessage{
			Seq:        maxSeq + 1,
			MsgID:      msgID,
			OriginHost: originHost,
			AckedAt:    strings.TrimSpace(msg.AckedAt),
			TS:         ts,
			Project:    project,
			From:       from,
			To:         to,
			Text:       msg.Text,
		}
		raw, err := json.Marshal(persisted)
		if err != nil {
			return fmt.Errorf("marshal fleet board message: %w", err)
		}
		if _, err := f.Write(append(raw, '\n')); err != nil {
			return fmt.Errorf("write fleet board message: %w", err)
		}
		if err := f.Sync(); err != nil {
			return fmt.Errorf("sync fleet board: %w", err)
		}
		ackedAt := persisted.AckedAt
		if ackedAt == "" {
			ackedAt = time.Now().UTC().Format(time.RFC3339)
		}
		ack = FleetBoardAck{
			AckedSeq: persisted.Seq,
			MsgID:    persisted.MsgID,
			AckedAt:  ackedAt,
		}
		return nil
	})
	if err != nil {
		return FleetBoardMessage{}, FleetBoardAck{}, err
	}
	return persisted, ack, nil
}

// MarkFleetMessageAckedInDir records ackedAt for msgID in boardsDir.
func MarkFleetMessageAckedInDir(boardsDir, project, msgID, ackedAt string) error {
	return markFleetMessageAckedInDir(boardsDir, project, msgID, ackedAt)
}

func markFleetMessageAckedInDir(boardsDir, project, msgID, ackedAt string) error {
	project = strings.TrimSpace(project)
	msgID = strings.TrimSpace(msgID)
	ackedAt = strings.TrimSpace(ackedAt)
	if project == "" || msgID == "" || ackedAt == "" {
		return nil
	}
	boardPath := FleetBoardPath(boardsDir, project)

	return withLockedBoardFile(boardPath, os.O_RDWR, syscall.LOCK_EX, func(f *os.File) error {
		var lines [][]byte
		updated := false
		scanner := newBoardScanner(f)
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line == "" {
				continue
			}
			var m FleetBoardMessage
			if err := json.Unmarshal([]byte(line), &m); err == nil && m.MsgID == msgID {
				m.AckedAt = ackedAt
				raw, err := json.Marshal(m)
				if err != nil {
					return fmt.Errorf("marshal acked fleet board message: %w", err)
				}
				lines = append(lines, raw)
				updated = true
				continue
			}
			lines = append(lines, []byte(line))
		}
		if err := scanner.Err(); err != nil {
			return fmt.Errorf("scan fleet board for ack update: %w", err)
		}
		if !updated {
			return nil
		}
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return fmt.Errorf("seek fleet board start: %w", err)
		}
		if err := f.Truncate(0); err != nil {
			return fmt.Errorf("truncate fleet board: %w", err)
		}
		for _, l := range lines {
			if _, err := f.Write(append(l, '\n')); err != nil {
				return fmt.Errorf("rewrite fleet board: %w", err)
			}
		}
		return f.Sync()
	})
}

// ReadFleetMessages reads messages with seq > sinceSeq from project's Fleet
// Board. When toFilter is non-empty, only messages addressed to toFilter or
// "@all" are returned.
func ReadFleetMessages(project string, sinceSeq int64, toFilter string) ([]FleetBoardMessage, error) {
	dir, err := FleetBoardDir(os.Getenv)
	if err != nil {
		return nil, err
	}
	return readFleetMessagesInDir(dir, project, sinceSeq, toFilter)
}

func readFleetMessagesInDir(boardsDir, project string, sinceSeq int64, toFilter string) ([]FleetBoardMessage, error) {
	project = strings.TrimSpace(project)
	if project == "" {
		return nil, errors.New("fleet board requires a non-empty project")
	}
	if err := ValidateProjectName(project); err != nil {
		return nil, err
	}
	toFilter = strings.TrimSpace(toFilter)
	boardPath := FleetBoardPath(boardsDir, project)

	var msgs []FleetBoardMessage
	err := withLockedBoardFile(boardPath, os.O_RDONLY, syscall.LOCK_SH, func(f *os.File) error {
		scanner := newBoardScanner(f)
		for scanner.Scan() {
			line := strings.TrimSpace(scanner.Text())
			if line == "" {
				continue
			}
			var m FleetBoardMessage
			if err := json.Unmarshal([]byte(line), &m); err != nil {
				continue
			}
			if m.Seq <= sinceSeq {
				continue
			}
			if !matchesFleetRecipient(m.To, toFilter) {
				continue
			}
			msgs = append(msgs, m)
		}
		if err := scanner.Err(); err != nil {
			return fmt.Errorf("scan fleet board: %w", err)
		}
		return nil
	})
	if err != nil {
		if os.IsNotExist(err) || errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	return msgs, nil
}

func matchesFleetRecipient(msgTo, filter string) bool {
	if filter == "" {
		return true
	}
	if msgTo == filter || msgTo == "@all" {
		return true
	}
	if p1, ok1 := TrimPMSessionPrefix(msgTo); ok1 {
		if p2, ok2 := TrimPMSessionPrefix(filter); ok2 && p1 == p2 {
			return true
		}
	}
	return false
}

// ReadUnreadFleetMessages reads messages with seq > cursor addressed to session
// or "@all". When markRead is true and messages were found, it advances the
// per-session cursor to the highest returned seq.
func ReadUnreadFleetMessages(project, session string, markRead bool) ([]FleetBoardMessage, error) {
	dir, err := FleetBoardDir(os.Getenv)
	if err != nil {
		return nil, err
	}
	return readUnreadFleetMessagesInDir(dir, project, session, markRead)
}

func readUnreadFleetMessagesInDir(boardsDir, project, session string, markRead bool) ([]FleetBoardMessage, error) {
	project = strings.TrimSpace(project)
	if project == "" {
		return nil, errors.New("fleet board requires a non-empty project")
	}
	if err := ValidateProjectName(project); err != nil {
		return nil, err
	}
	session = strings.TrimSpace(session)
	if session == "" {
		return nil, errors.New("fleet board unread check requires a non-empty session")
	}

	cursorPath := FleetBoardCursorPath(boardsDir, project, session)
	var cursor int64
	if raw, err := os.ReadFile(cursorPath); err == nil {
		if parsed, parseErr := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64); parseErr == nil && parsed > 0 {
			cursor = parsed
		}
	} else if !os.IsNotExist(err) && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("read fleet board cursor: %w", err)
	}

	msgs, err := readFleetMessagesInDir(boardsDir, project, cursor, session)
	if err != nil {
		return nil, err
	}
	if markRead && len(msgs) > 0 {
		maxSeq := cursor
		for _, m := range msgs {
			if m.Seq > maxSeq {
				maxSeq = m.Seq
			}
		}
		if maxSeq > cursor {
			if err := writeFleetCursor(cursorPath, maxSeq); err != nil {
				return nil, err
			}
		}
	}
	return msgs, nil
}

func writeFleetCursor(cursorPath string, seq int64) error {
	return WriteFileAtomic(cursorPath, []byte(fmt.Sprintf("%d\n", seq)), 0o644)
}
