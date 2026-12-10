package flightdeck

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/gofastercloud/FlightDeck/internal/dash"
)

// DefaultClipBounds is the default normalised [x, y, w, h] geometry for the
// full-width floating command snippet drawer.
var DefaultClipBounds = [4]float64{0.02, 0.15, 0.96, 0.70}

// ClipAction specifies the lifecycle operation for `flightdeck clip`.
type ClipAction string

const (
	ClipDrawer       ClipAction = "drawer"
	ClipClose        ClipAction = "close"
	ClipSet          ClipAction = "set"
	ClipCopy         ClipAction = "copy"
	ClipView         ClipAction = "view"
	ClipLastResponse ClipAction = "last-response"
)

// ClipOptions configures `flightdeck clip` operations.
type ClipOptions struct {
	Session      string
	Window       string
	Host         string
	Action       ClipAction
	SetValue     string
	Workdir      string
	Backend      string
	BrainDir     string
	ClaudeDir    string
	Stdout       bool
	View         bool
	SelfBin      string
	StateDir     string
	MetaDir      string
	Bounds       [4]float64
	Getenv       func(string) string
	GOOS         string
	LookPath     func(string) (string, error)
	RunClipboard func(name string, args []string, content string) error
	Runner       RexAPIRunner
	RemoteClient *RexRemoteClient
	FleetRunner  FleetRunner
	In           io.Reader
	Out          io.Writer
}

// ResolveClipSession resolves the snippet session name from an explicit flag,
// FLIGHTDECK_SESSION, or "default".
func ResolveClipSession(session string, getenv func(string) string) string {
	if s := strings.TrimSpace(session); s != "" {
		return s
	}
	if s := ResolveSessionEnv(getenv); s != "" {
		return s
	}
	return "default"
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

// ClipStateDir returns the directory where FlightDeck command snippets are stored.
func ClipStateDir(getenv func(string) string) (string, error) {
	if getenv == nil {
		getenv = os.Getenv
	}
	if xdg := strings.TrimSpace(getenv("XDG_STATE_HOME")); xdg != "" {
		return filepath.Join(xdg, "flightdeck", "snippets"), nil
	}
	home := strings.TrimSpace(getenv("HOME"))
	if home == "" {
		var err error
		home, err = os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("resolve home directory: %w", err)
		}
	}
	return filepath.Join(home, ".local", "state", "flightdeck", "snippets"), nil
}

// ClipSnippetPath returns the file path for a session's saved snippet.
func ClipSnippetPath(stateDir, session string) string {
	return filepath.Join(stateDir, SanitiseSessionName(session)+".txt")
}

// ClipLatestPath returns the file path for the most recently saved snippet.
func ClipLatestPath(stateDir string) string {
	return filepath.Join(stateDir, "latest.txt")
}

func resolveClipDir(opts ClipOptions) (string, error) {
	if strings.TrimSpace(opts.StateDir) != "" {
		return opts.StateDir, nil
	}
	return ClipStateDir(opts.Getenv)
}

func resolveClipRemoteHost(opts ClipOptions, session string) string {
	h := strings.TrimSpace(opts.Host)
	if h != "" {
		if strings.EqualFold(h, "local") {
			return ""
		}
		return h
	}
	if opts.FleetRunner != nil && session != "" && session != "default" {
		fleetReport := DiscoverFleet(FleetOptions{
			Runner:   opts.FleetRunner,
			StateDir: opts.StateDir,
		})
		for _, fs := range fleetReport.Sessions {
			if fs.Session == session && fs.Host != "" && !strings.EqualFold(fs.Host, "local") {
				return fs.Host
			}
		}
	}
	return ""
}

func resolveClipRemoteClient(opts ClipOptions) *RexRemoteClient {
	if opts.RemoteClient != nil {
		return opts.RemoteClient
	}
	return NewRexRemoteClient(RexRemoteOptions{
		Config: ResolveRexRemoteConfig(opts.Workdir, RexRemoteConfig{}, opts.Getenv),
	})
}

func resolveRemoteClipDir(ctx context.Context, client *RexRemoteClient, host, session, explicitStateDir string) (string, error) {
	if s := strings.TrimSpace(explicitStateDir); s != "" {
		return s, nil
	}
	res, err := client.Run(ctx, host, RemoteRunRequest{
		Session: session,
		Command: `printf '%s/flightdeck/snippets' "${XDG_STATE_HOME:-$HOME/.local/state}"`,
	})
	if err != nil {
		return "", fmt.Errorf("resolve remote snippet directory on %s: %w", host, err)
	}
	dir := strings.TrimSpace(string(res.Stdout))
	if dir == "" {
		return "", fmt.Errorf("resolve remote snippet directory on %s: empty path", host)
	}
	return dir, nil
}

func saveRemoteSnippet(opts ClipOptions, host, session, content string) (string, string, error) {
	client := resolveClipRemoteClient(opts)
	ctx := context.Background()
	sanitised := SanitiseSessionName(session)

	var dirExpr string
	if s := strings.TrimSpace(opts.StateDir); s != "" {
		dirExpr = shellQuotePosix(s)
	} else {
		dirExpr = `"${XDG_STATE_HOME:-$HOME/.local/state}/flightdeck/snippets"`
	}
	sessionFile := sanitised + ".txt"
	cmd := fmt.Sprintf(
		`dir=%s && mkdir -p "$dir" && cat > "$dir/%s" && cp "$dir/%s" "$dir/latest.txt" && printf '%%s' "$dir/%s"`,
		dirExpr, sessionFile, sessionFile, sessionFile,
	)
	res, err := client.Run(ctx, host, RemoteRunRequest{
		Session: session,
		Command: cmd,
		Stdin:   []byte(content),
	})
	if err != nil {
		return "", "", fmt.Errorf("save remote snippet on %s: %w", host, err)
	}
	remotePath := strings.TrimSpace(string(res.Stdout))
	if remotePath == "" {
		remotePath = path.Join(sanitised + ".txt")
	}
	return remotePath, session, nil
}

func loadRemoteSnippet(opts ClipOptions, host, session string) (string, string, bool, error) {
	client := resolveClipRemoteClient(opts)
	ctx := context.Background()
	remoteDir, err := resolveRemoteClipDir(ctx, client, host, session, opts.StateDir)
	if err != nil {
		return "", session, false, err
	}

	tmpDir, err := os.MkdirTemp("", "fd-clip-pull-*")
	if err != nil {
		return "", session, false, fmt.Errorf("create temp dir for remote snippet: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	localPath := filepath.Join(tmpDir, "snippet.txt")
	remoteSessionPath := path.Join(remoteDir, SanitiseSessionName(session)+".txt")
	if err := client.CopyFrom(ctx, host, remoteSessionPath, localPath); err == nil {
		data, readErr := os.ReadFile(localPath)
		if readErr != nil {
			return "", session, false, fmt.Errorf("read fetched snippet: %w", readErr)
		}
		return string(data), session, true, nil
	} else if IsTransientTransportError(err) {
		return "", session, false, fmt.Errorf("copy remote snippet from %s: %w", host, err)
	}

	remoteLatestPath := path.Join(remoteDir, "latest.txt")
	if err := client.CopyFrom(ctx, host, remoteLatestPath, localPath); err == nil {
		data, readErr := os.ReadFile(localPath)
		if readErr != nil {
			return "", session, false, fmt.Errorf("read fetched latest snippet: %w", readErr)
		}
		return string(data), session, true, nil
	} else if IsTransientTransportError(err) {
		return "", session, false, fmt.Errorf("copy remote latest snippet from %s: %w", host, err)
	}

	return "", session, false, nil
}

// SaveSnippet writes the exact unwrapped command(s) to both the session
// snippet file and latest.txt.
func SaveSnippet(opts ClipOptions, content string) (path string, session string, err error) {
	if content == "" {
		return "", "", errors.New("snippet content cannot be empty")
	}
	session = ResolveClipSession(opts.Session, opts.Getenv)
	if host := resolveClipRemoteHost(opts, session); host != "" {
		return saveRemoteSnippet(opts, host, session, content)
	}
	dir, err := resolveClipDir(opts)
	if err != nil {
		return "", "", err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", "", fmt.Errorf("create snippet directory: %w", err)
	}
	sessionPath := ClipSnippetPath(dir, session)
	if err := os.WriteFile(sessionPath, []byte(content), 0o644); err != nil {
		return "", "", fmt.Errorf("write snippet: %w", err)
	}
	if err := os.WriteFile(ClipLatestPath(dir), []byte(content), 0o644); err != nil {
		return "", "", fmt.Errorf("write latest snippet: %w", err)
	}
	return sessionPath, session, nil
}

// LoadSnippet reads the saved snippet for the resolved session, falling back
// to latest.txt when the session file does not exist.
func LoadSnippet(opts ClipOptions) (content string, session string, found bool, err error) {
	session = ResolveClipSession(opts.Session, opts.Getenv)
	if host := resolveClipRemoteHost(opts, session); host != "" {
		return loadRemoteSnippet(opts, host, session)
	}
	dir, err := resolveClipDir(opts)
	if err != nil {
		return "", session, false, err
	}
	data, err := os.ReadFile(ClipSnippetPath(dir, session))
	if err == nil {
		return string(data), session, true, nil
	}
	if !os.IsNotExist(err) {
		return "", session, false, fmt.Errorf("read snippet: %w", err)
	}
	data, err = os.ReadFile(ClipLatestPath(dir))
	if err == nil {
		return string(data), session, true, nil
	}
	if !os.IsNotExist(err) {
		return "", session, false, fmt.Errorf("read latest snippet: %w", err)
	}
	return "", session, false, nil
}

// SelectClipboardCommand chooses the platform clipboard command if available.
func SelectClipboardCommand(goos string, lookPath func(string) (string, error)) (name string, args []string, ok bool) {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	switch goos {
	case "darwin":
		if _, err := lookPath("pbcopy"); err == nil {
			return "pbcopy", nil, true
		}
	case "linux":
		if _, err := lookPath("wl-copy"); err == nil {
			return "wl-copy", nil, true
		}
		if _, err := lookPath("xclip"); err == nil {
			return "xclip", []string{"-selection", "clipboard"}, true
		}
	}
	return "", nil, false
}

// EncodeOSC52 encodes content as an OSC 52 clipboard escape sequence.
func EncodeOSC52(content string) string {
	return "\x1b]52;c;" + base64.StdEncoding.EncodeToString([]byte(content)) + "\x07"
}

func defaultRunClipboard(name string, args []string, content string) error {
	cmd := exec.Command(name, args...)
	cmd.Stdin = strings.NewReader(content)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%s failed: %w: %s", name, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// CopyToClipboard copies content to the system clipboard using the platform
// clipboard command, falling back to an OSC 52 escape sequence on opts.Out.
func CopyToClipboard(opts ClipOptions, content string) (string, error) {
	goos := opts.GOOS
	if goos == "" {
		goos = runtime.GOOS
	}
	if name, args, ok := SelectClipboardCommand(goos, opts.LookPath); ok {
		run := opts.RunClipboard
		if run == nil {
			run = defaultRunClipboard
		}
		if err := run(name, args, content); err != nil {
			return "", err
		}
		return name, nil
	}
	out := opts.Out
	if out == nil {
		out = os.Stdout
	}
	if _, err := io.WriteString(out, EncodeOSC52(content)); err != nil {
		return "", fmt.Errorf("write OSC 52 clipboard sequence: %w", err)
	}
	return "osc52", nil
}

// ReadSnippetInput reads snippet text from --set (or stdin when value is "-").
func ReadSnippetInput(setVal string, stdin io.Reader) (string, error) {
	if setVal != "-" {
		return setVal, nil
	}
	if stdin == nil {
		stdin = os.Stdin
	}
	data, err := io.ReadAll(stdin)
	if err != nil {
		return "", fmt.Errorf("read snippet from stdin: %w", err)
	}
	text := string(data)
	// Trim only a single trailing newline added by echo/heredoc so multi-line
	// commands keep their structure without executing immediately on paste.
	text = strings.TrimSuffix(text, "\n")
	text = strings.TrimSuffix(text, "\r")
	return text, nil
}

// RunClip executes the requested `flightdeck clip` action.
func RunClip(opts ClipOptions) (string, error) {
	out := opts.Out
	if out == nil {
		out = os.Stdout
	}
	action := opts.Action
	if action == "" {
		action = ClipDrawer
	}

	switch action {
	case ClipSet:
		text, err := ReadSnippetInput(opts.SetValue, opts.In)
		if err != nil {
			return "", err
		}
		path, session, err := SaveSnippet(opts, text)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("Saved snippet for %s (%d bytes) to %s.", session, len(text), path), nil

	case ClipCopy:
		content, session, found, err := LoadSnippet(opts)
		if err != nil {
			return "", err
		}
		if !found {
			return "", fmt.Errorf("no saved snippet found for session %q", session)
		}
		method, err := CopyToClipboard(opts, content)
		if err != nil {
			return "", err
		}
		return fmt.Sprintf("Copied snippet for %s to clipboard via %s (%d bytes).", session, method, len(content)), nil

	case ClipView:
		return "", RunClipView(opts)

	case ClipLastResponse:
		return runClipLastResponse(opts, out)

	case ClipDrawer, ClipClose:
		return RunClipDrawer(opts)

	default:
		return "", fmt.Errorf("invalid clip action %q", action)
	}
}

func runClipLastResponse(opts ClipOptions, out io.Writer) (string, error) {
	getenv := opts.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	session := strings.TrimSpace(opts.Session)
	if session == "" {
		session = ResolveSessionEnv(getenv)
	}

	var responseText string
	var sourceBackend string
	host := resolveClipRemoteHost(opts, session)
	if host != "" {
		client := resolveClipRemoteClient(opts)
		cmdParts := []string{"flightdeck", "clip", "--last-response", "--stdout"}
		if session != "" {
			cmdParts = append(cmdParts, "--session", shellQuotePosix(session))
		}
		if wd := strings.TrimSpace(opts.Workdir); wd != "" {
			cmdParts = append(cmdParts, "--workdir", shellQuotePosix(wd))
		}
		if be := strings.TrimSpace(opts.Backend); be != "" {
			cmdParts = append(cmdParts, "--backend", shellQuotePosix(be))
		}
		res, err := client.Run(context.Background(), host, RemoteRunRequest{
			Session: session,
			Command: strings.Join(cmdParts, " "),
		})
		if err != nil {
			return "", fmt.Errorf("remote clip last-response on %s: %w", host, err)
		}
		responseText = string(res.Stdout)
		sourceBackend = opts.Backend
	} else {
		workdir := strings.TrimSpace(opts.Workdir)
		if workdir == "" {
			if cwd, err := os.Getwd(); err == nil {
				workdir = cwd
			}
		} else if abs, err := filepath.Abs(workdir); err == nil {
			workdir = abs
		}

		res, err := dash.ExtractLastAssistantResponse(dash.LastResponseOptions{
			Session:   session,
			Workdir:   workdir,
			Backend:   opts.Backend,
			BrainDir:  opts.BrainDir,
			ClaudeDir: opts.ClaudeDir,
		})
		if err != nil {
			return "", err
		}
		responseText = res.Text
		sourceBackend = res.Backend
	}

	if opts.Stdout {
		if _, err := io.WriteString(out, responseText); err != nil {
			return "", fmt.Errorf("write last response to stdout: %w", err)
		}
		return "", nil
	}

	if opts.View {
		if _, _, err := SaveSnippet(opts, responseText); err != nil {
			return "", err
		}
		return "", RunClipView(opts)
	}

	if _, err := CopyToClipboard(opts, responseText); err != nil {
		return "", err
	}
	sourceLabel := session
	if sourceLabel == "" {
		sourceLabel = sourceBackend
	}
	if host != "" {
		return fmt.Sprintf("Copied last response (%d chars) from %s@%s to clipboard", len(responseText), sourceLabel, host), nil
	}
	return fmt.Sprintf("Copied last response (%d chars) from %s to clipboard", len(responseText), sourceLabel), nil
}

// RunClipDrawer opens, toggles, or closes the full-width floating Rex clip
// drawer without disturbing the tiled FlightDeck layout.
func RunClipDrawer(opts ClipOptions) (string, error) {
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
		bounds = DefaultClipBounds
	}
	if err := validateReviewBounds(bounds); err != nil {
		return "", err
	}

	runner := opts.Runner
	if runner == nil {
		runner = defaultRexAPIRunner
	}

	metaDir := strings.TrimSpace(opts.MetaDir)
	if metaDir == "" {
		metaDir = SessionMetaDir()
	}
	rexSession := session
	targetWindow := strings.TrimSpace(opts.Window)
	metaMap := ReadSessionMetaDir(metaDir)
	if meta, ok := metaMap[session]; ok && strings.TrimSpace(meta.ParentSession) != "" {
		rexSession = meta.ParentSession
		if targetWindow == "" {
			if wid := strings.TrimSpace(meta.WindowID); wid != "" {
				targetWindow = wid
			} else {
				targetWindow = strings.TrimSpace(meta.WindowName)
			}
		}
	} else if targetWindow != "" {
		for _, cand := range metaMap {
			if cand.ParentSession == session && ((cand.WindowID != "" && cand.WindowID == targetWindow) || (cand.WindowName != "" && cand.WindowName == targetWindow)) {
				session = cand.Session
				break
			}
		}
	}

	viewRaw, err := runner(rexSession, "session.view", []byte("{}"))
	if err != nil {
		return "", err
	}
	var view rexViewResponse
	if err := json.Unmarshal(viewRaw, &view); err != nil {
		return "", fmt.Errorf("parse session.view response: %w", err)
	}

	sid := view.SessionID
	if sid == "" {
		sid = rexSession
	}
	windowID, existing := findClipTarget(view, targetWindow)
	if windowID == "" {
		return "", errors.New("no active window found in Rex session")
	}

	if opts.Action == ClipClose {
		if existing == nil {
			return "No floating clip drawer open.", nil
		}
		if err := callCloseLayer(runner, rexSession, sid, existing.LayerID); err != nil {
			return "", err
		}
		return fmt.Sprintf("Closed floating clip drawer %s.", existing.LayerID), nil
	}

	if existing != nil {
		if existing.State == "minimized" {
			focus := true
			if err := callSetLayerState(runner, rexSession, sid, existing.LayerID, "normal", &focus); err != nil {
				return "", err
			}
			return fmt.Sprintf("Restored floating clip drawer %s.", existing.LayerID), nil
		}
		if err := callSetLayerState(runner, rexSession, sid, existing.LayerID, "minimized", nil); err != nil {
			return "", err
		}
		return fmt.Sprintf("Minimised floating clip drawer %s.", existing.LayerID), nil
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

	label := "clip"
	if s := SanitiseSessionName(session); s != "" && s != "default" {
		label = "clip:" + s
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
					Command: []string{selfBin, "clip", "--view", "--session", session},
					Exit:    &RexExitOptions{OnCompletion: true},
				},
			},
		},
	}
	payload, err := json.Marshal(req)
	if err != nil {
		return "", fmt.Errorf("marshal session.new_layer request: %w", err)
	}
	rawResp, err := runner(rexSession, "session.new_layer", payload)
	if err != nil {
		return "", err
	}
	var resp rexNewLayerResponse
	if err := json.Unmarshal(rawResp, &resp); err != nil || resp.LayerID == "" {
		return "", fmt.Errorf("parse session.new_layer response: %s", string(rawResp))
	}
	return fmt.Sprintf("Opened floating clip drawer %s (%s).", resp.LayerID, label), nil
}

func findClipTarget(view rexViewResponse, targetWindow string) (string, *rexReviewLayer) {
	windowID := ""
	if targetWindow != "" {
		for _, w := range view.Windows {
			if w.WindowID == targetWindow || (w.Label != "" && w.Label == targetWindow) {
				windowID = w.WindowID
				break
			}
		}
	}
	if windowID == "" {
		windowID = view.ActiveWindowID
	}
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
				if blk.Label == "clip" || strings.HasPrefix(blk.Label, "clip:") {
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

// RenderClipView formats the interactive snippet viewer screen.
func RenderClipView(session, content string, found bool, status string) string {
	var b strings.Builder
	b.WriteString("\x1b[2J\x1b[H")
	b.WriteString("\x1b[1;36mCOMMAND SNIPPET — ")
	b.WriteString(session)
	b.WriteString("\x1b[0m\n")
	b.WriteString("\x1b[2m────────────────────────────────────────────────────────────────────────────────\x1b[0m\n\n")
	if !found {
		b.WriteString("\x1b[2m(no snippet saved yet — run: flightdeck clip --set \"<cmd>\")\x1b[0m\n")
	} else {
		b.WriteString(content)
		if !strings.HasSuffix(content, "\n") {
			b.WriteByte('\n')
		}
	}
	b.WriteString("\n\x1b[2m────────────────────────────────────────────────────────────────────────────────\x1b[0m\n")
	b.WriteString("[c] copy to clipboard  •  [q] close")
	if status != "" {
		b.WriteString("   \x1b[1;32m")
		b.WriteString(status)
		b.WriteString("\x1b[0m")
	}
	b.WriteByte('\n')
	return b.String()
}

// RunClipView renders the interactive full-width snippet viewer and handles
// single-keypress copy ('c') and close ('q', Esc, Ctrl-C) commands.
func RunClipView(opts ClipOptions) error {
	content, session, found, err := LoadSnippet(opts)
	if err != nil {
		return err
	}
	out := opts.Out
	if out == nil {
		out = os.Stdout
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

	status := ""
	_, _ = io.WriteString(out, RenderClipView(session, content, found, status))

	buf := make([]byte, 1)
	for {
		n, err := in.Read(buf)
		if n > 0 {
			switch buf[0] {
			case 'c', 'C':
				if !found {
					status = "No snippet to copy."
				} else if _, copyErr := CopyToClipboard(opts, content); copyErr != nil {
					status = fmt.Sprintf("Copy failed: %v", copyErr)
				} else {
					status = "Copied to clipboard!"
				}
				_, _ = io.WriteString(out, RenderClipView(session, content, found, status))
			case 'q', 'Q', 0x1b, 0x03:
				return nil
			}
		}
		if err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
}

func enterRawStty(f *os.File) func() {
	if f == nil {
		return nil
	}
	saveCmd := exec.Command("stty", "-g")
	saveCmd.Stdin = f
	var saved bytes.Buffer
	saveCmd.Stdout = &saved
	if err := saveCmd.Run(); err != nil {
		return nil
	}
	state := strings.TrimSpace(saved.String())
	if state == "" {
		return nil
	}
	rawCmd := exec.Command("stty", "-icanon", "-echo", "-isig", "min", "1", "time", "0")
	rawCmd.Stdin = f
	if err := rawCmd.Run(); err != nil {
		return nil
	}
	return func() {
		restCmd := exec.Command("stty", state)
		restCmd.Stdin = f
		_ = restCmd.Run()
	}
}
