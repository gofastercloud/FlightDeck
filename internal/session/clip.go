package session

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"github.com/gofastercloud/bordersquirrel/internal/dash"
	"github.com/gofastercloud/bordersquirrel/internal/fleet"
)

// DefaultClipBounds is the default normalised [x, y, w, h] geometry for the clip drawer.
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
	Session, Window, Host, SetValue, Workdir, Backend, BrainDir, ClaudeDir, SelfBin, StateDir, MetaDir, GOOS string
	Action                                                                                                   ClipAction
	Stdout, View                                                                                             bool
	Bounds                                                                                                   [4]float64
	Getenv                                                                                                   func(string) string
	LookPath                                                                                                 func(string) (string, error)
	RunClipboard                                                                                             func(name string, args []string, content string) error
	Runner                                                                                                   bsq.RexAPIRunner
	RemoteClient                                                                                             *fleet.RexRemoteClient
	FleetRunner                                                                                              fleet.FleetRunner
	In                                                                                                       io.Reader
	Out                                                                                                      io.Writer
}

// ResolveClipSession resolves the snippet session name from an explicit flag, BSQ_SESSION, or "default".
func ResolveClipSession(session string, getenv func(string) string) string {
	return defaultStr(session, defaultStr(bsq.ResolveSessionEnv(getenv), "default"))
}

// ClipStateDir returns the directory where BorderSquirrel command snippets are stored.
func ClipStateDir(getenv func(string) string) (string, error) {
	return bsq.ResolveStateFile(getenv, "snippets"), nil
}

// ClipSnippetPath returns the file path for a session's saved snippet.
func ClipSnippetPath(stateDir, session string) string {
	return filepath.Join(stateDir, bsq.SanitiseSessionName(session)+".txt")
}

// ClipLatestPath returns the file path for the most recently saved snippet.
func ClipLatestPath(stateDir string) string { return filepath.Join(stateDir, "latest.txt") }

func resolveClipDir(opts ClipOptions) (string, error) {
	if s := strings.TrimSpace(opts.StateDir); s != "" {
		return s, nil
	}
	return ClipStateDir(opts.Getenv)
}

func resolveClipRemoteHost(opts ClipOptions, session string) string {
	if h := strings.TrimSpace(opts.Host); h != "" {
		if strings.EqualFold(h, "local") {
			return ""
		}
		return h
	}
	if opts.FleetRunner != nil && session != "" && session != "default" {
		for _, fs := range fleet.DiscoverFleet(fleet.FleetOptions{Runner: opts.FleetRunner, StateDir: opts.StateDir}).Sessions {
			if fs.Session == session && fs.Host != "" && !strings.EqualFold(fs.Host, "local") {
				return fs.Host
			}
		}
	}
	return ""
}

func resolveClipRemoteClient(opts ClipOptions) *fleet.RexRemoteClient {
	if opts.RemoteClient != nil {
		return opts.RemoteClient
	}
	return fleet.NewRexRemoteClient(fleet.RexRemoteOptions{
		Config: fleet.ResolveRexRemoteConfig(opts.Workdir, fleet.RexRemoteConfig{}, opts.Getenv),
	})
}

func resolveRemoteClipDir(ctx context.Context, client *fleet.RexRemoteClient, host, session, explicitStateDir string) (string, error) {
	if s := strings.TrimSpace(explicitStateDir); s != "" {
		return s, nil
	}
	res, err := client.Run(ctx, host, fleet.RemoteRunRequest{
		Session: session,
		Command: `base="${XDG_STATE_HOME:-$HOME/.local/state}"; printf '%s/bsq/snippets' "$base"`,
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
	sanitised := bsq.SanitiseSessionName(session)
	dirExpr := `"$(base="${XDG_STATE_HOME:-$HOME/.local/state}"; printf '%s/bsq/snippets' "$base")"`
	if s := strings.TrimSpace(opts.StateDir); s != "" {
		dirExpr = bsq.ShellQuotePosix(s)
	}
	sessionFile := sanitised + ".txt"
	res, err := client.Run(context.Background(), host, fleet.RemoteRunRequest{
		Session: session,
		Command: fmt.Sprintf(`dir=%s && mkdir -p "$dir" && cat > "$dir/%s" && cp "$dir/%s" "$dir/latest.txt" && printf '%%s' "$dir/%s"`, dirExpr, sessionFile, sessionFile, sessionFile),
		Stdin:   []byte(content),
	})
	if err != nil {
		return "", "", fmt.Errorf("save remote snippet on %s: %w", host, err)
	}
	return defaultStr(string(res.Stdout), path.Join(sessionFile)), session, nil
}

func loadRemoteSnippet(opts ClipOptions, host, session string) (string, string, bool, error) {
	client := resolveClipRemoteClient(opts)
	ctx := context.Background()
	remoteDir, err := resolveRemoteClipDir(ctx, client, host, session, opts.StateDir)
	if err != nil {
		return "", session, false, err
	}
	tmpDir, err := os.MkdirTemp("", "bsq-clip-pull-*")
	if err != nil {
		return "", session, false, fmt.Errorf("create temp dir for remote snippet: %w", err)
	}
	defer os.RemoveAll(tmpDir)

	localPath := filepath.Join(tmpDir, "snippet.txt")
	for _, rel := range []string{bsq.SanitiseSessionName(session) + ".txt", "latest.txt"} {
		if err := client.CopyFrom(ctx, host, path.Join(remoteDir, rel), localPath); err == nil {
			data, readErr := os.ReadFile(localPath)
			if readErr != nil {
				return "", session, false, fmt.Errorf("read fetched snippet: %w", readErr)
			}
			return string(data), session, true, nil
		} else if fleet.IsTransientTransportError(err) {
			return "", session, false, fmt.Errorf("copy remote snippet from %s: %w", host, err)
		}
	}
	return "", session, false, nil
}

// SaveSnippet writes the exact unwrapped command(s) to both the session snippet file and latest.txt.
func SaveSnippet(opts ClipOptions, content string) (string, string, error) {
	if content == "" {
		return "", "", errors.New("snippet content cannot be empty")
	}
	session := ResolveClipSession(opts.Session, opts.Getenv)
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
	for _, target := range []string{sessionPath, ClipLatestPath(dir)} {
		if err := os.WriteFile(target, []byte(content), 0o644); err != nil {
			return "", "", fmt.Errorf("write snippet %s: %w", filepath.Base(target), err)
		}
	}
	return sessionPath, session, nil
}

// LoadSnippet reads the saved snippet for the resolved session, falling back to latest.txt.
func LoadSnippet(opts ClipOptions) (string, string, bool, error) {
	session := ResolveClipSession(opts.Session, opts.Getenv)
	if host := resolveClipRemoteHost(opts, session); host != "" {
		return loadRemoteSnippet(opts, host, session)
	}
	dir, err := resolveClipDir(opts)
	if err != nil {
		return "", session, false, err
	}
	for _, p := range []string{ClipSnippetPath(dir, session), ClipLatestPath(dir)} {
		if data, err := os.ReadFile(p); err == nil {
			return string(data), session, true, nil
		} else if !os.IsNotExist(err) {
			return "", session, false, fmt.Errorf("read snippet: %w", err)
		}
	}
	return "", session, false, nil
}

// SelectClipboardCommand chooses the platform clipboard command if available.
func SelectClipboardCommand(goos string, lookPath func(string) (string, error)) (name string, args []string, ok bool) {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	type cand struct {
		goos, bin string
		args      []string
	}
	for _, c := range []cand{
		{"darwin", "pbcopy", nil},
		{"linux", "wl-copy", nil},
		{"linux", "xclip", []string{"-selection", "clipboard"}},
	} {
		if goos == c.goos {
			if _, err := lookPath(c.bin); err == nil {
				return c.bin, c.args, true
			}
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

// CopyToClipboard copies content to the system clipboard, falling back to OSC 52.
func CopyToClipboard(opts ClipOptions, content string) (string, error) {
	goos := defaultStr(opts.GOOS, runtime.GOOS)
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
	return strings.TrimSuffix(strings.TrimSuffix(string(data), "\n"), "\r"), nil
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
	getenv := bsq.ResolveGetenv(opts.Getenv)
	session := defaultStr(opts.Session, bsq.ResolveSessionEnv(getenv))

	var responseText, sourceBackend string
	host := resolveClipRemoteHost(opts, session)
	if host != "" {
		cmdParts := []string{"bsq", "clip", "--last-response", "--stdout"}
		for _, flag := range []struct{ k, v string }{{"--session", session}, {"--workdir", opts.Workdir}, {"--backend", opts.Backend}} {
			if v := strings.TrimSpace(flag.v); v != "" {
				cmdParts = append(cmdParts, flag.k, bsq.ShellQuotePosix(v))
			}
		}
		res, err := resolveClipRemoteClient(opts).Run(context.Background(), host, fleet.RemoteRunRequest{
			Session: session, Command: strings.Join(cmdParts, " "),
		})
		if err != nil {
			return "", fmt.Errorf("remote clip last-response on %s: %w", host, err)
		}
		responseText, sourceBackend = string(res.Stdout), opts.Backend
	} else {
		workdir := resolveWorkdir(opts.Workdir)
		if abs, err := filepath.Abs(workdir); err == nil && strings.TrimSpace(opts.Workdir) != "" {
			workdir = abs
		}
		res, err := dash.ExtractLastAssistantResponse(dash.LastResponseOptions{
			Session: session, Workdir: workdir, Backend: opts.Backend, BrainDir: opts.BrainDir, ClaudeDir: opts.ClaudeDir,
		})
		if err != nil {
			return "", err
		}
		responseText, sourceBackend = res.Text, res.Backend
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
	sourceLabel := defaultStr(session, sourceBackend)
	if host != "" {
		return fmt.Sprintf("Copied last response (%d chars) from %s@%s to clipboard", len(responseText), sourceLabel, host), nil
	}
	return fmt.Sprintf("Copied last response (%d chars) from %s to clipboard", len(responseText), sourceLabel), nil
}

// RunClipDrawer opens, toggles, or closes the full-width floating Rex clip drawer.
func RunClipDrawer(opts ClipOptions) (string, error) {
	getenv := bsq.ResolveGetenv(opts.Getenv)
	session := defaultStr(opts.Session, defaultStr(bsq.ResolveSessionEnv(getenv), strings.TrimSpace(getenv("REX_BLOCK"))))
	if session == "" {
		return "", errors.New("no Rex session specified: pass --session, set BSQ_SESSION, or run inside a Rex pane")
	}
	bounds := opts.Bounds
	if bounds == [4]float64{} {
		bounds = DefaultClipBounds
	}
	if err := bsq.ValidateReviewBounds(bounds); err != nil {
		return "", err
	}
	rexSession, targetWindow, session, _ := resolveSessionAndWindowTarget(resolveStateDir(opts.MetaDir), session, opts.Window)
	label := "clip"
	if s := bsq.SanitiseSessionName(session); s != "" && s != "default" {
		label = "clip:" + s
	}
	return bsq.ToggleOrOpenFloatingDrawer(opts.Runner, bsq.FloatingDrawerOptions{
		RexSession: rexSession, TargetWindow: targetWindow, LabelPrefix: "clip", NewLabel: label,
		DrawerDesc: "clip drawer", Close: opts.Action == ClipClose, Bounds: bounds, Workdir: opts.Workdir,
		Command: []string{bsq.ResolveSelfBin(opts.SelfBin), "clip", "--view", "--session", session}, ExitOnCompletion: true,
	})
}

// RenderClipView formats the interactive snippet viewer screen.
func RenderClipView(session, content string, found bool, status string) string {
	var b strings.Builder
	b.WriteString("\x1b[2J\x1b[H\x1b[1;36mCOMMAND SNIPPET — " + session + "\x1b[0m\n")
	b.WriteString("\x1b[2m────────────────────────────────────────────────────────────────────────────────\x1b[0m\n\n")
	if !found {
		b.WriteString("\x1b[2m(no snippet saved yet — run: bsq clip --set \"<cmd>\")\x1b[0m\n")
	} else {
		b.WriteString(content)
		if !strings.HasSuffix(content, "\n") {
			b.WriteByte('\n')
		}
	}
	b.WriteString("\n\x1b[2m────────────────────────────────────────────────────────────────────────────────\x1b[0m\n")
	b.WriteString("[c] copy to clipboard  •  [q] close")
	if status != "" {
		b.WriteString("   \x1b[1;32m" + status + "\x1b[0m")
	}
	b.WriteByte('\n')
	return b.String()
}

// RunClipView renders the interactive full-width snippet viewer.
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
	_, _ = io.WriteString(out, RenderClipView(session, content, found, ""))

	buf := make([]byte, 1)
	for {
		n, err := in.Read(buf)
		if n > 0 {
			switch buf[0] {
			case 'c', 'C':
				status := "Copied to clipboard!"
				if !found {
					status = "No snippet to copy."
				} else if _, copyErr := CopyToClipboard(opts, content); copyErr != nil {
					status = fmt.Sprintf("Copy failed: %v", copyErr)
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
