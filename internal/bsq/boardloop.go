package bsq

import (
	"bufio"
	"cmp"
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

// ValidateProjectName ensures a non-empty project tag contains only [a-zA-Z0-9._-]+.
func ValidateProjectName(name string) error {
	if name != "" && !validProjectRe.MatchString(name) {
		return fmt.Errorf("invalid project name %q: must match [a-zA-Z0-9._-]+", name)
	}
	return nil
}

// ResolveProject resolves the project tag: explicit -> BSQ_PROJECT env -> bsq.env/.bsq.env.
func ResolveProject(explicit, workdir string, getenv func(string) string) (string, error) {
	dir := cmp.Or(workdir, ".")
	raw := cmp.Or(strings.TrimSpace(explicit), LookupEnv(getenv, "BSQ_PROJECT"), ReadRepoEnvKey(dir, "BSQ_PROJECT"))
	if raw == "" {
		return "", nil
	}
	if err := ValidateProjectName(raw); err != nil {
		return "", err
	}
	return raw, nil
}

// IsManagedSessionName reports whether name carries a BS-* Rex session prefix.
func IsManagedSessionName(name string) bool { return strings.HasPrefix(name, DefaultSessionPrefix) }

// IsPMSessionName reports whether name carries a BS-PM-* Pure PM session prefix.
func IsPMSessionName(name string) bool { return strings.HasPrefix(name, DefaultPMSessionPrefix) }

// TrimManagedSessionPrefix strips a leading BS- prefix from name, if present.
func TrimManagedSessionPrefix(name string) string {
	return strings.TrimPrefix(name, DefaultSessionPrefix)
}

// TrimPMSessionPrefix strips a leading BS-PM- prefix from name and reports whether it was present.
func TrimPMSessionPrefix(name string) (string, bool) {
	return strings.CutPrefix(name, DefaultPMSessionPrefix)
}

// PMSessionName returns the canonical BS-PM-<project> session name.
func PMSessionName(project string) string { return DefaultPMSessionPrefix + project }

// IsPMSessionForProject reports whether name matches BS-PM-<project> (case-insensitive).
func IsPMSessionForProject(name, project string) bool {
	p, ok := TrimPMSessionPrefix(strings.TrimSpace(name))
	return ok && strings.EqualFold(p, strings.TrimSpace(project))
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
	switch out {
	case "", ".", "..":
		return "default"
	case "latest":
		return "session-latest"
	default:
		return out
	}
}

// SessionMeta stores local metadata for a BorderSquirrel Rex session.
type SessionMeta struct {
	Session             string    `json:"session"`
	ParentSession       string    `json:"parent_session,omitempty"`
	WindowID            string    `json:"window_id,omitempty"`
	WindowName          string    `json:"window_name,omitempty"`
	OrchestratorBlockID string    `json:"orchestrator_block_id,omitempty"`
	Project             string    `json:"project,omitempty"`
	Role                string    `json:"role,omitempty"`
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

// SessionMetaDir returns $XDG_STATE_HOME/bsq/sessions.
func SessionMetaDir() string { return ResolveStateFile(nil, "sessions") }

// WriteSessionMeta persists meta as <SessionMetaDir>/<session>.json.
func WriteSessionMeta(meta SessionMeta) error {
	return WriteSessionMetaToDir(SessionMetaDir(), meta)
}

// WriteSessionMetaToDir writes SessionMeta into dir/<session>.json.
func WriteSessionMetaToDir(dir string, meta SessionMeta) error {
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
	return WriteJSONAtomic(filepath.Join(dir, session+".json"), meta, 0o644)
}

// ReadSessionMetaDir reads all *.json session metadata files from dir, ignoring errors.
func ReadSessionMetaDir(dir string) map[string]SessionMeta {
	if out, err := ReadSessionMetaDirErr(dir); err == nil && out != nil {
		return out
	}
	return make(map[string]SessionMeta)
}

// ReadSessionMetaDirErr reads all *.json session metadata files from dir,
// returning permission/directory-read errors explicitly.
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
		key := cmp.Or(strings.TrimSpace(meta.Session), strings.TrimSuffix(entry.Name(), ".json"))
		meta.Session = key
		out[key] = meta
	}
	return out, nil
}

// FleetBoardMessage represents a single append-only message on a project's shared Fleet Board.
type FleetBoardMessage struct {
	Seq        int64  `json:"seq"`
	MsgID      string `json:"msg_id,omitempty"`
	OriginHost string `json:"origin_host,omitempty"`
	AckedAt    string `json:"acked_at,omitempty"`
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
func GenerateFleetMsgID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err == nil {
		return hex.EncodeToString(b[:])
	}
	return fmt.Sprintf("%016x%016x", time.Now().UnixNano(), fleetMsgIDFallback.Add(1))
}

// FleetBoardDir returns $XDG_STATE_HOME/bsq/boards.
func FleetBoardDir(getenv func(string) string) (string, error) {
	return ResolveStateFile(getenv, "boards"), nil
}

// FleetBoardPath returns the JSONL file path for a project's Fleet Board.
func FleetBoardPath(boardsDir, project string) string {
	return filepath.Join(boardsDir, SanitiseSessionName(project)+".jsonl")
}

// FleetBoardCursorPath returns the per-session read cursor file path for a project's Fleet Board.
func FleetBoardCursorPath(boardsDir, project, session string) string {
	return filepath.Join(boardsDir, SanitiseSessionName(project)+".cursors", SanitiseSessionName(session)+".seq")
}

func validateFleetProject(project string) (string, error) {
	project = strings.TrimSpace(project)
	if project == "" {
		return "", errors.New("fleet board requires a non-empty project")
	}
	if err := ValidateProjectName(project); err != nil {
		return "", err
	}
	return project, nil
}

// AppendFleetMessage appends a message to the project's shared Fleet Board.
func AppendFleetMessage(project, from, to, text string) (FleetBoardMessage, error) {
	dir, err := FleetBoardDir(os.Getenv)
	if err != nil {
		return FleetBoardMessage{}, err
	}
	return AppendFleetMessageInDir(dir, project, from, to, text)
}

// AppendFleetMessageInDir appends a fleet board message in boardsDir.
func AppendFleetMessageInDir(boardsDir, project, from, to, text string) (FleetBoardMessage, error) {
	msg, _, err := IngestFleetMessageRecordInDir(boardsDir, FleetBoardMessage{
		MsgID:      GenerateFleetMsgID(),
		OriginHost: "local",
		TS:         time.Now().UTC().Format(time.RFC3339),
		Project:    project,
		From:       from,
		To:         to,
		Text:       text,
	})
	return msg, err
}

// IngestFleetMessage idempotently persists msg to the project's Fleet Board.
func IngestFleetMessage(msg FleetBoardMessage) (FleetBoardAck, error) {
	dir, err := FleetBoardDir(os.Getenv)
	if err != nil {
		return FleetBoardAck{}, err
	}
	return IngestFleetMessageInDir(dir, msg)
}

// IngestFleetMessageInDir idempotently persists msg under boardsDir.
func IngestFleetMessageInDir(boardsDir string, msg FleetBoardMessage) (FleetBoardAck, error) {
	_, ack, err := IngestFleetMessageRecordInDir(boardsDir, msg)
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
	defer func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN) }()
	return fn(f)
}

// NewBoardScanner returns a bufio.Scanner sized for JSONL board lines.
func NewBoardScanner(r io.Reader) *bufio.Scanner {
	s := bufio.NewScanner(r)
	s.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	return s
}

func scanBoardLines(f *os.File, fn func(line string, m FleetBoardMessage, valid bool) (bool, error)) error {
	scanner := NewBoardScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		var m FleetBoardMessage
		err := json.Unmarshal([]byte(line), &m)
		stop, cbErr := fn(line, m, err == nil)
		if cbErr != nil {
			return cbErr
		}
		if stop {
			return nil
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("scan fleet board: %w", err)
	}
	return nil
}

// IngestFleetMessageRecordInDir appends msg to the project board in boardsDir idempotently.
func IngestFleetMessageRecordInDir(boardsDir string, msg FleetBoardMessage) (FleetBoardMessage, FleetBoardAck, error) {
	project, err := validateFleetProject(msg.Project)
	if err != nil {
		return FleetBoardMessage{}, FleetBoardAck{}, err
	}
	if strings.TrimSpace(msg.Text) == "" {
		return FleetBoardMessage{}, FleetBoardAck{}, errors.New("fleet board message cannot be empty")
	}
	msgID := cmp.Or(strings.TrimSpace(msg.MsgID), GenerateFleetMsgID())
	ts := cmp.Or(strings.TrimSpace(msg.TS), time.Now().UTC().Format(time.RFC3339))
	if err := os.MkdirAll(boardsDir, 0o755); err != nil {
		return FleetBoardMessage{}, FleetBoardAck{}, fmt.Errorf("create fleet board directory: %w", err)
	}

	var persisted FleetBoardMessage
	var ack FleetBoardAck
	err = withLockedBoardFile(FleetBoardPath(boardsDir, project), os.O_CREATE|os.O_RDWR, syscall.LOCK_EX, func(f *os.File) error {
		var maxSeq int64
		var found bool
		if err := scanBoardLines(f, func(_ string, existing FleetBoardMessage, valid bool) (bool, error) {
			if !valid {
				return false, nil
			}
			if existing.Seq > maxSeq {
				maxSeq = existing.Seq
			}
			if existing.MsgID != "" && existing.MsgID == msgID {
				persisted = existing
				ack = FleetBoardAck{
					AckedSeq: existing.Seq,
					MsgID:    existing.MsgID,
					AckedAt:  cmp.Or(existing.AckedAt, time.Now().UTC().Format(time.RFC3339)),
				}
				found = true
				return true, nil
			}
			return false, nil
		}); err != nil {
			return err
		}
		if found {
			return nil
		}
		if _, err := f.Seek(0, io.SeekEnd); err != nil {
			return fmt.Errorf("seek fleet board end: %w", err)
		}
		persisted = FleetBoardMessage{
			Seq:        maxSeq + 1,
			MsgID:      msgID,
			OriginHost: strings.TrimSpace(msg.OriginHost),
			AckedAt:    strings.TrimSpace(msg.AckedAt),
			TS:         ts,
			Project:    project,
			From:       cmp.Or(strings.TrimSpace(msg.From), "unknown"),
			To:         cmp.Or(strings.TrimSpace(msg.To), "@all"),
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
		ack = FleetBoardAck{
			AckedSeq: persisted.Seq,
			MsgID:    persisted.MsgID,
			AckedAt:  cmp.Or(persisted.AckedAt, time.Now().UTC().Format(time.RFC3339)),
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
	project, msgID, ackedAt = strings.TrimSpace(project), strings.TrimSpace(msgID), strings.TrimSpace(ackedAt)
	if project == "" || msgID == "" || ackedAt == "" {
		return nil
	}
	return withLockedBoardFile(FleetBoardPath(boardsDir, project), os.O_RDWR, syscall.LOCK_EX, func(f *os.File) error {
		var lines [][]byte
		updated := false
		if err := scanBoardLines(f, func(line string, m FleetBoardMessage, valid bool) (bool, error) {
			if valid && m.MsgID == msgID {
				m.AckedAt = ackedAt
				raw, err := json.Marshal(m)
				if err != nil {
					return false, fmt.Errorf("marshal acked fleet board message: %w", err)
				}
				lines = append(lines, raw)
				updated = true
				return false, nil
			}
			lines = append(lines, []byte(line))
			return false, nil
		}); err != nil {
			return err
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

// ReadFleetMessages reads messages with seq > sinceSeq from project's Fleet Board.
func ReadFleetMessages(project string, sinceSeq int64, toFilter string) ([]FleetBoardMessage, error) {
	dir, err := FleetBoardDir(os.Getenv)
	if err != nil {
		return nil, err
	}
	return ReadFleetMessagesInDir(dir, project, sinceSeq, toFilter)
}

// ReadFleetMessagesInDir reads fleet board messages for project in boardsDir.
func ReadFleetMessagesInDir(boardsDir, project string, sinceSeq int64, toFilter string) ([]FleetBoardMessage, error) {
	project, err := validateFleetProject(project)
	if err != nil {
		return nil, err
	}
	toFilter = strings.TrimSpace(toFilter)
	var msgs []FleetBoardMessage
	err = withLockedBoardFile(FleetBoardPath(boardsDir, project), os.O_RDONLY, syscall.LOCK_SH, func(f *os.File) error {
		return scanBoardLines(f, func(_ string, m FleetBoardMessage, valid bool) (bool, error) {
			if valid && m.Seq > sinceSeq && matchesFleetRecipient(m.To, toFilter) {
				msgs = append(msgs, m)
			}
			return false, nil
		})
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
	if filter == "" || msgTo == filter || msgTo == "@all" {
		return true
	}
	p1, ok1 := TrimPMSessionPrefix(msgTo)
	p2, ok2 := TrimPMSessionPrefix(filter)
	return ok1 && ok2 && p1 == p2
}

// ReadUnreadFleetMessages reads unread messages addressed to session or "@all", optionally advancing cursor.
func ReadUnreadFleetMessages(project, session string, markRead bool) ([]FleetBoardMessage, error) {
	dir, err := FleetBoardDir(os.Getenv)
	if err != nil {
		return nil, err
	}
	return ReadUnreadFleetMessagesInDir(dir, project, session, markRead)
}

// ReadUnreadFleetMessagesInDir reads unread fleet board messages for session in boardsDir.
func ReadUnreadFleetMessagesInDir(boardsDir, project, session string, markRead bool) ([]FleetBoardMessage, error) {
	project, err := validateFleetProject(project)
	if err != nil {
		return nil, err
	}
	if session = strings.TrimSpace(session); session == "" {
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
	msgs, err := ReadFleetMessagesInDir(boardsDir, project, cursor, session)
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
			if err := WriteFleetCursor(cursorPath, maxSeq); err != nil {
				return nil, err
			}
		}
	}
	return msgs, nil
}

// WriteFleetCursor persists the fleet board read cursor to cursorPath.
func WriteFleetCursor(cursorPath string, seq int64) error {
	return WriteFileAtomic(cursorPath, []byte(fmt.Sprintf("%d\n", seq)), 0o644)
}
