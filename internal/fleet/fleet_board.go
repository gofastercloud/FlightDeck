package fleet

import (
	"encoding/json"
	"errors"
	"fmt"
	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"io"
	"os"
	"strconv"
	"strings"
	"time"
)

// DefaultBoardBounds is the default normalised [x, y, w, h] geometry for the
// full-width floating Fleet Board drawer.
var DefaultBoardBounds = [4]float64{0.02, 0.15, 0.96, 0.70}

// FleetBoardOptions configures `bsq fleet board` operations.
type FleetBoardOptions struct {
	Project, Session, Workdir, SelfBin, StateDir string
	Limit, Width                                 int
	Drawer, Close, View, IngestJSON              bool
	Bounds                                       [4]float64
	Getenv                                       func(string) string
	Runner                                       bsq.RexAPIRunner
	In                                           io.Reader
	Out                                          io.Writer
}

// FormatFleetUnreadHookMessage formats unread Fleet Board messages for concise
// injection into Antigravity hook systemMessage payloads.
func FormatFleetUnreadHookMessage(project string, msgs []bsq.FleetBoardMessage) string {
	if len(msgs) == 0 {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "[BorderSquirrel Fleet Board — %s unread messages]", project)
	for _, m := range msgs {
		fmt.Fprintf(&b, "\n#%d %s -> %s: %s", m.Seq, m.From, m.To, strings.TrimSpace(m.Text))
	}
	return b.String()
}

func boardRule(width int) string {
	if width <= 0 {
		width = 80
	}
	return strings.Repeat("─", max(20, min(100, width)))
}

// RenderFleetBoard renders a width-aware view of the project's Fleet Board feed.
func RenderFleetBoard(project string, msgs []bsq.FleetBoardMessage, width int) string {
	if width <= 0 {
		width = 80
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\x1b[1;36mFLEET BOARD — %s\x1b[0m\n\x1b[2m%s\x1b[0m\n", project, boardRule(width))
	if len(msgs) == 0 {
		return b.String() + "\x1b[2m(no messages on board yet)\x1b[0m\n"
	}
	bodyWidth := max(20, width-4)
	for _, m := range msgs {
		ts := "--:--:--"
		if m.TS != "" {
			if parsed, err := time.Parse(time.RFC3339, m.TS); err == nil {
				ts = parsed.Local().Format("15:04:05")
			} else {
				ts = m.TS
			}
		}
		fmt.Fprintf(&b, "\x1b[1m#%d\x1b[0m \x1b[2m%s\x1b[0m \x1b[33m%s\x1b[0m → \x1b[32m%s\x1b[0m\n", m.Seq, ts, m.From, m.To)
		for _, rawLine := range strings.Split(strings.TrimRight(m.Text, "\n"), "\n") {
			for _, wrapped := range wrapFleetBoardLine(rawLine, bodyWidth) {
				b.WriteString("    " + wrapped + "\n")
			}
		}
	}
	return b.String()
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
		if cur.Len() > 0 && cur.Len()+1+len(w) <= maxWidth {
			cur.WriteByte(' ')
			cur.WriteString(w)
			continue
		}
		if cur.Len() > 0 {
			out = append(out, cur.String())
			cur.Reset()
		}
		for len(w) > maxWidth {
			out = append(out, w[:maxWidth])
			w = w[maxWidth:]
		}
		cur.WriteString(w)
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
	return bsq.FleetBoardDir(opts.Getenv)
}

func tailFleetMessages(msgs []bsq.FleetBoardMessage, limit int) []bsq.FleetBoardMessage {
	if limit > 0 && len(msgs) > limit {
		return msgs[len(msgs)-limit:]
	}
	return msgs
}

// RunFleetBoard displays the Fleet Board feed or opens/closes the floating drawer.
func RunFleetBoard(opts FleetBoardOptions) error {
	getenv := bsq.ResolveGetenv(opts.Getenv)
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
		var msg bsq.FleetBoardMessage
		if err := json.Unmarshal(raw, &msg); err != nil {
			return fmt.Errorf("parse ingest json: %w", err)
		}
		if strings.TrimSpace(msg.Project) == "" {
			if msg.Project, err = bsq.ResolveProject(opts.Project, opts.Workdir, getenv); err != nil {
				return err
			}
		}
		dir, err := resolveFleetBoardDir(opts)
		if err != nil {
			return err
		}
		ack, err := bsq.IngestFleetMessageInDir(dir, msg)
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

	project, err := bsq.ResolveProject(opts.Project, opts.Workdir, getenv)
	if err != nil {
		return err
	}
	if project == "" {
		return errors.New("fleet board requires a project (--project, BSQ_PROJECT, or bsq.env)")
	}
	opts.Project = project

	if opts.Close || opts.Drawer {
		msg, err := RunFleetBoardDrawer(opts)
		if err == nil && msg != "" {
			_, _ = fmt.Fprintln(out, msg)
		}
		return err
	}
	if opts.View {
		return RunFleetBoardView(opts)
	}
	dir, err := resolveFleetBoardDir(opts)
	if err != nil {
		return err
	}
	msgs, err := bsq.ReadFleetMessagesInDir(dir, project, 0, "")
	if err != nil {
		return err
	}
	_, err = io.WriteString(out, RenderFleetBoard(project, tailFleetMessages(msgs, opts.Limit), opts.Width))
	return err
}

// RunFleetBoardDrawer opens, toggles, or closes the floating Rex Fleet Board drawer.
func RunFleetBoardDrawer(opts FleetBoardOptions) (string, error) {
	getenv := bsq.ResolveGetenv(opts.Getenv)
	session := strings.TrimSpace(opts.Session)
	if session == "" {
		session = bsq.ResolveSessionEnv(getenv)
	}
	if session == "" {
		session = strings.TrimSpace(getenv("REX_BLOCK"))
	}
	if session == "" {
		return "", errors.New("no Rex session specified: pass --session, set BSQ_SESSION, or run inside a Rex pane")
	}
	bounds := opts.Bounds
	if bounds == [4]float64{} {
		bounds = DefaultBoardBounds
	}
	if err := bsq.ValidateReviewBounds(bounds); err != nil {
		return "", err
	}
	label := "board"
	if p := bsq.SanitiseSessionName(opts.Project); p != "" && p != "default" {
		label = "board:" + p
	}
	cmd := []string{bsq.ResolveSelfBin(opts.SelfBin), "fleet", "board", "--view", "--project", opts.Project}
	if opts.Limit > 0 {
		cmd = append(cmd, "--limit", strconv.Itoa(opts.Limit))
	}
	return bsq.ToggleOrOpenFloatingDrawer(opts.Runner, bsq.FloatingDrawerOptions{
		RexSession: session, LabelPrefix: "board", NewLabel: label, DrawerDesc: "fleet board drawer",
		Close: opts.Close, Bounds: bounds, Workdir: opts.Workdir, Command: cmd, ExitOnCompletion: true,
	})
}

// RenderFleetBoardView formats the interactive Fleet Board drawer screen.
func RenderFleetBoardView(project string, msgs []bsq.FleetBoardMessage, width int, status string) string {
	var b strings.Builder
	b.WriteString("\x1b[2J\x1b[H")
	b.WriteString(RenderFleetBoard(project, msgs, width))
	fmt.Fprintf(&b, "\n\x1b[2m%s\x1b[0m\n[r] refresh  •  [q] close", boardRule(width))
	if status != "" {
		fmt.Fprintf(&b, "   \x1b[1;32m%s\x1b[0m", status)
	}
	return b.String() + "\n"
}

// RunFleetBoardView renders the interactive Fleet Board viewer inside the floating drawer.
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
		if tty, ttyErr := os.Open("/dev/tty"); ttyErr == nil {
			defer tty.Close()
			in, restore = tty, bsq.EnterRawStty(tty)
		} else {
			in = os.Stdin
			if f, ok := in.(*os.File); ok {
				restore = bsq.EnterRawStty(f)
			}
		}
	}
	if restore != nil {
		defer restore()
	}
	_, _ = io.WriteString(out, "\x1b[?25l")
	defer func() { _, _ = io.WriteString(out, "\x1b[?25h") }()

	render := func(status string) error {
		msgs, readErr := bsq.ReadFleetMessagesInDir(dir, opts.Project, 0, "")
		if readErr != nil {
			return readErr
		}
		_, _ = io.WriteString(out, RenderFleetBoardView(opts.Project, tailFleetMessages(msgs, limit), opts.Width, status))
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
