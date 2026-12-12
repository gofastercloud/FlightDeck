package bsq

import (
	"encoding/json"
	"errors"
	"fmt"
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

// FormatFleetUnreadHookMessage formats unread Fleet Board messages for concise
// injection into Antigravity hook systemMessage payloads.
func FormatFleetUnreadHookMessage(project string, msgs []FleetBoardMessage) string {
	if len(msgs) == 0 {
		return ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "[BorderSquirrel Fleet Board — %s unread messages]", project)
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

	selfBin := resolveSelfBin(opts.SelfBin)
	label := "board"
	if p := SanitiseSessionName(opts.Project); p != "" && p != "default" {
		label = "board:" + p
	}
	cmd := []string{selfBin, "fleet", "board", "--view", "--project", opts.Project}
	if opts.Limit > 0 {
		cmd = append(cmd, "--limit", strconv.Itoa(opts.Limit))
	}

	return ToggleOrOpenFloatingDrawer(opts.Runner, FloatingDrawerOptions{
		RexSession:       session,
		LabelPrefix:      "board",
		NewLabel:         label,
		DrawerDesc:       "fleet board drawer",
		Close:            opts.Close,
		Bounds:           bounds,
		Workdir:          opts.Workdir,
		Command:          cmd,
		ExitOnCompletion: true,
	})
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
