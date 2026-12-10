package flightdeck

import (
	"bufio"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// DefaultBoardBounds is the default normalised [x, y, w, h] geometry for the
// full-width floating Fleet Board drawer.
var DefaultBoardBounds = [4]float64{0.02, 0.15, 0.96, 0.70}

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

// FleetBoardOptions configures `flightdeck fleet board` operations.
type FleetBoardOptions struct {
	Project    string
	Session    string
	Limit      int
	Width      int
	Drawer     bool
	Close      bool
	View       bool
	IngestJSON bool
	Workdir    string
	SelfBin    string
	StateDir   string
	Bounds     [4]float64
	Getenv     func(string) string
	Runner     RexAPIRunner
	In         io.Reader
	Out        io.Writer
}

var (
	fleetBoardMu    sync.Mutex
	fleetMsgIDFallback atomic.Uint64
)

func generateFleetMsgID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err == nil {
		return hex.EncodeToString(b[:])
	}
	seq := fleetMsgIDFallback.Add(1)
	return fmt.Sprintf("%016x%016x", time.Now().UnixNano(), seq)
}

// FleetBoardDir returns the directory where project Fleet Boards and cursors
// are stored ($XDG_STATE_HOME/flightdeck/boards or
// ~/.local/state/flightdeck/boards).
func FleetBoardDir(getenv func(string) string) (string, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	if xdg := strings.TrimSpace(getenv("XDG_STATE_HOME")); xdg != "" {
		return filepath.Join(xdg, "flightdeck", "boards"), nil
	}
	home := strings.TrimSpace(getenv("HOME"))
	if home == "" {
		var err error
		home, err = os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("resolve home directory: %w", err)
		}
	}
	return filepath.Join(home, ".local", "state", "flightdeck", "boards"), nil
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

	fleetBoardMu.Lock()
	defer fleetBoardMu.Unlock()

	f, err := os.OpenFile(boardPath, os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return FleetBoardMessage{}, FleetBoardAck{}, fmt.Errorf("open fleet board: %w", err)
	}
	defer f.Close()

	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return FleetBoardMessage{}, FleetBoardAck{}, fmt.Errorf("lock fleet board: %w", err)
	}
	defer func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	}()

	var maxSeq int64
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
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
				return existing, FleetBoardAck{
					AckedSeq: existing.Seq,
					MsgID:    existing.MsgID,
					AckedAt:  ackedAt,
				}, nil
			}
		}
	}
	if err := scanner.Err(); err != nil {
		return FleetBoardMessage{}, FleetBoardAck{}, fmt.Errorf("scan fleet board: %w", err)
	}

	if _, err := f.Seek(0, io.SeekEnd); err != nil {
		return FleetBoardMessage{}, FleetBoardAck{}, fmt.Errorf("seek fleet board end: %w", err)
	}

	persisted := FleetBoardMessage{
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
		return FleetBoardMessage{}, FleetBoardAck{}, fmt.Errorf("marshal fleet board message: %w", err)
	}
	raw = append(raw, '\n')
	if _, err := f.Write(raw); err != nil {
		return FleetBoardMessage{}, FleetBoardAck{}, fmt.Errorf("write fleet board message: %w", err)
	}
	if err := f.Sync(); err != nil {
		return FleetBoardMessage{}, FleetBoardAck{}, fmt.Errorf("sync fleet board: %w", err)
	}
	ackedAt := persisted.AckedAt
	if ackedAt == "" {
		ackedAt = time.Now().UTC().Format(time.RFC3339)
	}
	return persisted, FleetBoardAck{
		AckedSeq: persisted.Seq,
		MsgID:    persisted.MsgID,
		AckedAt:  ackedAt,
	}, nil
}

func markFleetMessageAckedInDir(boardsDir, project, msgID, ackedAt string) error {
	project = strings.TrimSpace(project)
	msgID = strings.TrimSpace(msgID)
	ackedAt = strings.TrimSpace(ackedAt)
	if project == "" || msgID == "" || ackedAt == "" {
		return nil
	}
	boardPath := FleetBoardPath(boardsDir, project)

	fleetBoardMu.Lock()
	defer fleetBoardMu.Unlock()

	f, err := os.OpenFile(boardPath, os.O_RDWR, 0o644)
	if err != nil {
		return fmt.Errorf("open fleet board for ack update: %w", err)
	}
	defer f.Close()

	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		return fmt.Errorf("lock fleet board for ack update: %w", err)
	}
	defer func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	}()

	var lines [][]byte
	updated := false
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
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

	fleetBoardMu.Lock()
	defer fleetBoardMu.Unlock()

	f, err := os.Open(boardPath)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("open fleet board: %w", err)
	}
	defer f.Close()

	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH); err != nil {
		return nil, fmt.Errorf("lock fleet board: %w", err)
	}
	defer func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	}()

	var msgs []FleetBoardMessage
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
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
		if toFilter != "" && m.To != toFilter && m.To != "@all" {
			continue
		}
		msgs = append(msgs, m)
	}
	if err := scanner.Err(); err != nil {
		return nil, fmt.Errorf("scan fleet board: %w", err)
	}
	return msgs, nil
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
	} else if !os.IsNotExist(err) {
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
	if err := os.MkdirAll(filepath.Dir(cursorPath), 0o755); err != nil {
		return fmt.Errorf("create cursor directory: %w", err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(cursorPath), ".seq-*")
	if err != nil {
		return fmt.Errorf("create temp cursor file: %w", err)
	}
	tmpName := tmp.Name()
	if _, err := fmt.Fprintf(tmp, "%d\n", seq); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpName)
		return fmt.Errorf("write cursor file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("close cursor file: %w", err)
	}
	if err := os.Rename(tmpName, cursorPath); err != nil {
		_ = os.Remove(tmpName)
		return fmt.Errorf("rename cursor file: %w", err)
	}
	return nil
}

// FormatFleetUnreadHookMessage formats unread Fleet Board messages for concise
// injection into Antigravity hook systemMessage payloads.
func FormatFleetUnreadHookMessage(project string, msgs []FleetBoardMessage) string {
	if len(msgs) == 0 {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "[FlightDeck Fleet Board — %s unread messages]", project)
	for _, m := range msgs {
		text := strings.TrimSpace(m.Text)
		fmt.Fprintf(&b, "\n#%d %s -> %s: %s", m.Seq, m.From, m.To, text)
	}
	return b.String()
}

// RenderFleetBoard renders a clean, width-aware view of the project's PM <-> CoS
// Fleet Board feed.
func RenderFleetBoard(project string, msgs []FleetBoardMessage, width int) string {
	if width <= 0 {
		width = 80
	}
	ruleWidth := width
	if ruleWidth > 100 {
		ruleWidth = 100
	}
	if ruleWidth < 20 {
		ruleWidth = 20
	}
	rule := strings.Repeat("─", ruleWidth)

	var b strings.Builder
	b.WriteString("\x1b[1;36mFLEET BOARD — ")
	b.WriteString(project)
	b.WriteString("\x1b[0m\n")
	b.WriteString("\x1b[2m")
	b.WriteString(rule)
	b.WriteString("\x1b[0m\n")

	if len(msgs) == 0 {
		b.WriteString("\x1b[2m(no messages on board yet)\x1b[0m\n")
		return b.String()
	}

	bodyWidth := width - 4
	if bodyWidth < 20 {
		bodyWidth = 20
	}

	for _, m := range msgs {
		ts := formatBoardTimestamp(m.TS)
		fmt.Fprintf(&b, "\x1b[1m#%d\x1b[0m \x1b[2m%s\x1b[0m \x1b[33m%s\x1b[0m → \x1b[32m%s\x1b[0m\n",
			m.Seq, ts, m.From, m.To)
		for _, rawLine := range strings.Split(strings.TrimRight(m.Text, "\n"), "\n") {
			for _, wrapped := range wrapFleetBoardLine(rawLine, bodyWidth) {
				b.WriteString("    ")
				b.WriteString(wrapped)
				b.WriteByte('\n')
			}
		}
	}
	return b.String()
}

func formatBoardTimestamp(ts string) string {
	if ts == "" {
		return "--:--:--"
	}
	if parsed, err := time.Parse(time.RFC3339, ts); err == nil {
		return parsed.Local().Format("15:04:05")
	}
	return ts
}

func wrapFleetBoardLine(line string, maxWidth int) []string {
	if maxWidth <= 0 || len(line) <= maxWidth {
		return []string{line}
	}
	words := strings.Fields(line)
	if len(words) == 0 {
		return []string{""}
	}
	var out []string
	var cur strings.Builder
	for _, w := range words {
		if cur.Len() == 0 {
			if len(w) > maxWidth {
				for len(w) > maxWidth {
					out = append(out, w[:maxWidth])
					w = w[maxWidth:]
				}
			}
			cur.WriteString(w)
			continue
		}
		if cur.Len()+1+len(w) <= maxWidth {
			cur.WriteByte(' ')
			cur.WriteString(w)
		} else {
			out = append(out, cur.String())
			cur.Reset()
			if len(w) > maxWidth {
				for len(w) > maxWidth {
					out = append(out, w[:maxWidth])
					w = w[maxWidth:]
				}
			}
			cur.WriteString(w)
		}
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

func resolveFleetBoardDir(opts FleetBoardOptions) (string, error) {
	if strings.TrimSpace(opts.StateDir) != "" {
		return opts.StateDir, nil
	}
	return FleetBoardDir(opts.Getenv)
}

func tailFleetMessages(msgs []FleetBoardMessage, limit int) []FleetBoardMessage {
	if limit > 0 && len(msgs) > limit {
		return msgs[len(msgs)-limit:]
	}
	return msgs
}

// RunFleetBoard displays the one-shot or live Fleet Board feed, or opens/closes
// a full-width floating Rex drawer labelled `board:<project>`.
func RunFleetBoard(opts FleetBoardOptions) error {
	getenv := opts.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	out := opts.Out
	if out == nil {
		out = os.Stdout
	}

	if opts.IngestJSON {
		in := opts.In
		if in == nil {
			in = os.Stdin
		}
		raw, err := io.ReadAll(io.LimitReader(in, 4*1024*1024))
		if err != nil {
			return fmt.Errorf("read ingest json: %w", err)
		}
		var msg FleetBoardMessage
		if err := json.Unmarshal(raw, &msg); err != nil {
			return fmt.Errorf("parse ingest json: %w", err)
		}
		if strings.TrimSpace(msg.Project) == "" {
			project, err := ResolveProject(opts.Project, opts.Workdir, getenv)
			if err != nil {
				return err
			}
			msg.Project = project
		}
		dir, err := resolveFleetBoardDir(opts)
		if err != nil {
			return err
		}
		ack, err := IngestFleetMessageInDir(dir, msg)
		if err != nil {
			return err
		}
		ackBytes, err := json.Marshal(ack)
		if err != nil {
			return fmt.Errorf("marshal fleet board ack: %w", err)
		}
		_, err = out.Write(append(ackBytes, '\n'))
		return err
	}

	project, err := ResolveProject(opts.Project, opts.Workdir, getenv)
	if err != nil {
		return err
	}
	if project == "" {
		return errors.New("fleet board requires a project (--project, FLIGHTDECK_PROJECT, or .flightdeck.env)")
	}
	opts.Project = project

	if opts.Close || opts.Drawer {
		msg, err := RunFleetBoardDrawer(opts)
		if err != nil {
			return err
		}
		if msg != "" {
			_, _ = fmt.Fprintln(out, msg)
		}
		return nil
	}

	if opts.View {
		return RunFleetBoardView(opts)
	}

	dir, err := resolveFleetBoardDir(opts)
	if err != nil {
		return err
	}
	msgs, err := readFleetMessagesInDir(dir, project, 0, "")
	if err != nil {
		return err
	}
	msgs = tailFleetMessages(msgs, opts.Limit)
	_, err = io.WriteString(out, RenderFleetBoard(project, msgs, opts.Width))
	return err
}

// RunFleetBoardDrawer opens, toggles, or closes the full-width floating Rex
// Fleet Board drawer without disturbing the tiled FlightDeck layout.
func RunFleetBoardDrawer(opts FleetBoardOptions) (string, error) {
	getenv := opts.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	session := strings.TrimSpace(opts.Session)
	if session == "" {
		session = ResolveSessionEnv(getenv)
	}
	if session == "" {
		session = strings.TrimSpace(getenv("REX_BLOCK"))
	}
	if session == "" {
		return "", errors.New("no Rex session specified: pass --session, set FLIGHTDECK_SESSION, or run inside a Rex pane")
	}

	bounds := opts.Bounds
	if bounds == [4]float64{} {
		bounds = DefaultBoardBounds
	}
	if err := validateReviewBounds(bounds); err != nil {
		return "", err
	}

	runner := opts.Runner
	if runner == nil {
		runner = defaultRexAPIRunner
	}

	viewRaw, err := runner(session, "session.view", []byte("{}"))
	if err != nil {
		return "", err
	}
	var view rexViewResponse
	if err := json.Unmarshal(viewRaw, &view); err != nil {
		return "", fmt.Errorf("parse session.view response: %w", err)
	}

	sid := view.SessionID
	if sid == "" {
		sid = session
	}
	windowID, existing := findBoardTarget(view)
	if windowID == "" {
		return "", errors.New("no active window found in Rex session")
	}

	if opts.Close {
		if existing == nil {
			return "No floating fleet board drawer open.", nil
		}
		if err := callCloseLayer(runner, session, sid, existing.LayerID); err != nil {
			return "", err
		}
		return fmt.Sprintf("Closed floating fleet board drawer %s.", existing.LayerID), nil
	}

	if existing != nil {
		if existing.State == "minimized" {
			focus := true
			if err := callSetLayerState(runner, session, sid, existing.LayerID, "normal", &focus); err != nil {
				return "", err
			}
			return fmt.Sprintf("Restored floating fleet board drawer %s.", existing.LayerID), nil
		}
		if err := callSetLayerState(runner, session, sid, existing.LayerID, "minimized", nil); err != nil {
			return "", err
		}
		return fmt.Sprintf("Minimised floating fleet board drawer %s.", existing.LayerID), nil
	}

	selfBin := strings.TrimSpace(opts.SelfBin)
	if selfBin == "" {
		if exe, err := os.Executable(); err == nil {
			selfBin = exe
		} else {
			selfBin = "flightdeck"
		}
	}

	workdir := strings.TrimSpace(opts.Workdir)
	if workdir == "" {
		if cwd, err := os.Getwd(); err == nil {
			workdir = cwd
		} else {
			workdir = "."
		}
	} else if abs, err := filepath.Abs(workdir); err == nil {
		workdir = abs
	}

	label := "board"
	if p := SanitiseSessionName(opts.Project); p != "" && p != "default" {
		label = "board:" + p
	}

	cmd := []string{selfBin, "fleet", "board", "--view", "--project", opts.Project}
	if opts.Limit > 0 {
		cmd = append(cmd, "--limit", strconv.Itoa(opts.Limit))
	}

	req := rexNewLayerRequest{
		SessionID: sid,
		WindowID:  windowID,
		Bounds:    bounds,
		Focus:     true,
		Layout: RexLayoutNode{
			Block: &RexBlockSpec{
				Flavor: rexTerminalFlavor,
				Label:  label,
				Options: RexTerminalOptions{
					Cwd:     workdir,
					Command: cmd,
					Exit:    &RexExitOptions{OnCompletion: true},
				},
			},
		},
	}
	payload, err := json.Marshal(req)
	if err != nil {
		return "", fmt.Errorf("marshal session.new_layer request: %w", err)
	}
	rawResp, err := runner(session, "session.new_layer", payload)
	if err != nil {
		return "", err
	}
	var resp rexNewLayerResponse
	if err := json.Unmarshal(rawResp, &resp); err != nil || resp.LayerID == "" {
		return "", fmt.Errorf("parse session.new_layer response: %s", string(rawResp))
	}
	return fmt.Sprintf("Opened floating fleet board drawer %s (%s).", resp.LayerID, label), nil
}

func findBoardTarget(view rexViewResponse) (string, *rexReviewLayer) {
	windowID := view.ActiveWindowID
	if windowID == "" && len(view.Windows) > 0 {
		windowID = view.Windows[0].WindowID
	}
	for _, w := range view.Windows {
		if w.WindowID != windowID {
			continue
		}
		for _, layer := range w.Layers {
			if layer.Kind != "floating" {
				continue
			}
			for _, blk := range layer.Blocks {
				if blk.Label == "board" || strings.HasPrefix(blk.Label, "board:") {
					return windowID, &rexReviewLayer{
						LayerID: layer.LayerID,
						State:   layer.State,
					}
				}
			}
		}
	}
	return windowID, nil
}

// RenderFleetBoardView formats the interactive Fleet Board drawer screen.
func RenderFleetBoardView(project string, msgs []FleetBoardMessage, width int, status string) string {
	if width <= 0 {
		width = 80
	}
	ruleWidth := width
	if ruleWidth > 100 {
		ruleWidth = 100
	}
	if ruleWidth < 20 {
		ruleWidth = 20
	}
	var b strings.Builder
	b.WriteString("\x1b[2J\x1b[H")
	b.WriteString(RenderFleetBoard(project, msgs, width))
	b.WriteString("\n\x1b[2m")
	b.WriteString(strings.Repeat("─", ruleWidth))
	b.WriteString("\x1b[0m\n")
	b.WriteString("[r] refresh  •  [q] close")
	if status != "" {
		b.WriteString("   \x1b[1;32m")
		b.WriteString(status)
		b.WriteString("\x1b[0m")
	}
	b.WriteByte('\n')
	return b.String()
}

// RunFleetBoardView renders the interactive Fleet Board viewer inside the
// floating drawer and handles [r] refresh and [q]/Esc/Ctrl-C close.
func RunFleetBoardView(opts FleetBoardOptions) error {
	dir, err := resolveFleetBoardDir(opts)
	if err != nil {
		return err
	}
	out := opts.Out
	if out == nil {
		out = os.Stdout
	}
	limit := opts.Limit
	if limit <= 0 {
		limit = 50
	}

	in := opts.In
	var restore func()
	if in == nil {
		tty, ttyErr := os.Open("/dev/tty")
		if ttyErr == nil {
			defer tty.Close()
			in = tty
			restore = enterRawStty(tty)
		} else {
			in = os.Stdin
			if f, ok := in.(*os.File); ok {
				restore = enterRawStty(f)
			}
		}
	}
	if restore != nil {
		defer restore()
	}

	_, _ = io.WriteString(out, "\x1b[?25l")
	defer func() {
		_, _ = io.WriteString(out, "\x1b[?25h")
	}()

	render := func(status string) error {
		msgs, readErr := readFleetMessagesInDir(dir, opts.Project, 0, "")
		if readErr != nil {
			return readErr
		}
		msgs = tailFleetMessages(msgs, limit)
		_, _ = io.WriteString(out, RenderFleetBoardView(opts.Project, msgs, opts.Width, status))
		return nil
	}

	if err := render(""); err != nil {
		return err
	}

	buf := make([]byte, 1)
	for {
		n, readErr := in.Read(buf)
		if n > 0 {
			switch buf[0] {
			case 'r', 'R':
				if err := render("Refreshed"); err != nil {
					return err
				}
			case 'q', 'Q', 0x1b, 0x03:
				return nil
			}
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				return nil
			}
			return readErr
		}
	}
}


