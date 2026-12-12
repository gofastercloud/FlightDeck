package session

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"github.com/gofastercloud/bordersquirrel/internal/fleet"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestClipStateDirAndSanitise(t *testing.T) {
	t.Parallel()
	xdgDir, err := ClipStateDir(func(k string) string {
		if k == "XDG_STATE_HOME" {
			return "/tmp/xdg-state"
		}
		return ""
	})
	if err != nil {
		t.Fatalf("ClipStateDir(XDG): %v", err)
	}
	if xdgDir != filepath.Join("/tmp/xdg-state", "bsq", "snippets") {
		t.Fatalf("xdgDir = %q", xdgDir)
	}

	homeDir, err := ClipStateDir(func(k string) string {
		if k == "HOME" {
			return "/Users/alice"
		}
		return ""
	})
	if err != nil {
		t.Fatalf("ClipStateDir(HOME): %v", err)
	}
	if homeDir != filepath.Join("/Users/alice", ".local", "state", "bsq", "snippets") {
		t.Fatalf("homeDir = %q", homeDir)
	}

	cases := map[string]string{
		"":              "default",
		"  ":            "default",
		"BS-FlightDeck": "BS-FlightDeck",
		"a/b:c d":       "a_b_c_d",
		"..":            "default",
		"latest":        "session-latest",
	}
	for in, want := range cases {
		if got := bsq.SanitiseSessionName(in); got != want {
			t.Errorf("SanitiseSessionName(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestSaveAndLoadSnippetWithXDGAndLatestFallback(t *testing.T) {
	t.Parallel()
	xdg := t.TempDir()
	env := func(k string) string {
		switch k {
		case "XDG_STATE_HOME":
			return xdg
		case "BSQ_SESSION":
			return "BS-Alpha"
		default:
			return ""
		}
	}

	longCmd := "go test -race -count=1 ./internal/bsq/... && gh pr create --title \"feat: super long unwrapped command line that should never be wrapped\""
	msg, err := RunClip(ClipOptions{
		Action:   ClipSet,
		SetValue: longCmd,
		Getenv:   env,
	})
	if err != nil {
		t.Fatalf("RunClip(set): %v", err)
	}
	if !strings.Contains(msg, "BS-Alpha") {
		t.Fatalf("unexpected set confirmation: %q", msg)
	}

	sessionPath := filepath.Join(xdg, "bsq", "snippets", "BS-Alpha.txt")
	gotSession, err := os.ReadFile(sessionPath)
	if err != nil {
		t.Fatalf("read session snippet: %v", err)
	}
	if string(gotSession) != longCmd {
		t.Fatalf("session snippet = %q, want %q", string(gotSession), longCmd)
	}

	latestPath := filepath.Join(xdg, "bsq", "snippets", "latest.txt")
	gotLatest, err := os.ReadFile(latestPath)
	if err != nil {
		t.Fatalf("read latest snippet: %v", err)
	}
	if string(gotLatest) != longCmd {
		t.Fatalf("latest snippet = %q, want %q", string(gotLatest), longCmd)
	}

	// Loading a different session falls back to latest.txt.
	loaded, session, found, err := LoadSnippet(ClipOptions{
		Session: "BS-Beta",
		Getenv:  env,
	})
	if err != nil {
		t.Fatalf("LoadSnippet fallback: %v", err)
	}
	if !found || session != "BS-Beta" || loaded != longCmd {
		t.Fatalf("LoadSnippet fallback = (%q, %q, %v), want (%q, %q, true)", loaded, session, found, longCmd, "BS-Beta")
	}
}

func TestClipSetFromStdinAndEmptyError(t *testing.T) {
	t.Parallel()
	xdg := t.TempDir()
	env := func(k string) string {
		if k == "XDG_STATE_HOME" {
			return xdg
		}
		return ""
	}

	multi := "echo one\necho two --very-long-flag=value\n"
	_, err := RunClip(ClipOptions{
		Session:  "BS-Stdin",
		Action:   ClipSet,
		SetValue: "-",
		In:       strings.NewReader(multi),
		Getenv:   env,
	})
	if err != nil {
		t.Fatalf("RunClip(set -): %v", err)
	}

	got, _, found, err := LoadSnippet(ClipOptions{Session: "BS-Stdin", Getenv: env})
	if err != nil || !found {
		t.Fatalf("LoadSnippet: found=%v err=%v", found, err)
	}
	want := "echo one\necho two --very-long-flag=value"
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}

	if _, err := RunClip(ClipOptions{Action: ClipSet, SetValue: "", Getenv: env}); err == nil {
		t.Fatal("expected error for empty snippet")
	}
}

func TestClipboardSelectionAndOSC52Fallback(t *testing.T) {
	t.Parallel()
	notFound := func(string) (string, error) { return "", errors.New("not found") }

	if name, args, ok := SelectClipboardCommand("darwin", func(bin string) (string, error) {
		if bin == "pbcopy" {
			return "/usr/bin/pbcopy", nil
		}
		return "", errors.New("not found")
	}); !ok || name != "pbcopy" || len(args) != 0 {
		t.Fatalf("darwin SelectClipboardCommand = (%q, %v, %v)", name, args, ok)
	}

	if name, args, ok := SelectClipboardCommand("linux", func(bin string) (string, error) {
		if bin == "wl-copy" {
			return "/usr/bin/wl-copy", nil
		}
		return "", errors.New("not found")
	}); !ok || name != "wl-copy" || len(args) != 0 {
		t.Fatalf("linux wl-copy = (%q, %v, %v)", name, args, ok)
	}

	if name, args, ok := SelectClipboardCommand("linux", func(bin string) (string, error) {
		if bin == "xclip" {
			return "/usr/bin/xclip", nil
		}
		return "", errors.New("not found")
	}); !ok || name != "xclip" || len(args) != 2 || args[0] != "-selection" || args[1] != "clipboard" {
		t.Fatalf("linux xclip = (%q, %v, %v)", name, args, ok)
	}

	// CopyToClipboard with pbcopy runner preserves exact unwrapped content.
	var capturedName, capturedContent string
	xdg := t.TempDir()
	env := func(k string) string {
		if k == "XDG_STATE_HOME" {
			return xdg
		}
		return ""
	}
	longCmd := strings.Repeat("a", 120) + " --flag"
	if _, _, err := SaveSnippet(ClipOptions{Session: "BS-Copy", Getenv: env}, longCmd); err != nil {
		t.Fatal(err)
	}
	msg, err := RunClip(ClipOptions{
		Session: "BS-Copy",
		Action:  ClipCopy,
		Getenv:  env,
		GOOS:    "darwin",
		LookPath: func(bin string) (string, error) {
			if bin == "pbcopy" {
				return "/usr/bin/pbcopy", nil
			}
			return "", errors.New("not found")
		},
		RunClipboard: func(name string, args []string, content string) error {
			capturedName = name
			capturedContent = content
			return nil
		},
	})
	if err != nil {
		t.Fatalf("RunClip(copy): %v", err)
	}
	if capturedName != "pbcopy" || capturedContent != longCmd || !strings.Contains(msg, "pbcopy") {
		t.Fatalf("unexpected copy result: name=%q content=%q msg=%q", capturedName, capturedContent, msg)
	}

	// Fallback to OSC 52 when no clipboard binary exists.
	var out bytes.Buffer
	msg, err = RunClip(ClipOptions{
		Session:  "BS-Copy",
		Action:   ClipCopy,
		Getenv:   env,
		GOOS:     "linux",
		LookPath: notFound,
		Out:      &out,
	})
	if err != nil {
		t.Fatalf("RunClip(osc52): %v", err)
	}
	wantOSC := "\x1b]52;c;" + base64.StdEncoding.EncodeToString([]byte(longCmd)) + "\x07"
	if out.String() != wantOSC {
		t.Fatalf("OSC 52 output = %q, want %q", out.String(), wantOSC)
	}
	if !strings.Contains(msg, "osc52") {
		t.Fatalf("expected osc52 in msg, got %q", msg)
	}
}

func TestRunClipViewInteractive(t *testing.T) {
	t.Parallel()
	xdg := t.TempDir()
	env := func(k string) string {
		if k == "XDG_STATE_HOME" {
			return xdg
		}
		return ""
	}
	cmd := "rex capture -s BS-FlightDeck -b tests --trim"
	if _, _, err := SaveSnippet(ClipOptions{Session: "BS-View", Getenv: env}, cmd); err != nil {
		t.Fatal(err)
	}

	var copied string
	var out bytes.Buffer
	err := RunClipView(ClipOptions{
		Session: "BS-View",
		Getenv:  env,
		GOOS:    "darwin",
		LookPath: func(bin string) (string, error) {
			if bin == "pbcopy" {
				return "/usr/bin/pbcopy", nil
			}
			return "", errors.New("not found")
		},
		RunClipboard: func(name string, args []string, content string) error {
			copied = content
			return nil
		},
		In:  strings.NewReader("cq"),
		Out: &out,
	})
	if err != nil {
		t.Fatalf("RunClipView: %v", err)
	}
	if copied != cmd {
		t.Fatalf("copied = %q, want %q", copied, cmd)
	}
	rendered := out.String()
	for _, want := range []string{
		"COMMAND SNIPPET — BS-View",
		cmd,
		"[c] copy to clipboard",
		"[q] close",
		"Copied to clipboard!",
	} {
		if !strings.Contains(rendered, want) {
			t.Errorf("viewer output missing %q", want)
		}
	}
}

func TestRunClipDrawerOpenToggleClose(t *testing.T) {
	t.Parallel()
	var calls []string
	var newLayerReq bsq.RexNewLayerRequest
	var stateReq bsq.RexSetLayerStateRequest
	var closeReq bsq.RexCloseLayerRequest

	// 1. Open new floating clip drawer when none exists.
	msg, err := RunClipDrawer(ClipOptions{
		Session: "BS-Clip",
		SelfBin: "/usr/local/bin/bsq",
		Workdir: "/tmp/repo",
		Runner: func(session, method string, payload []byte) ([]byte, error) {
			calls = append(calls, method)
			switch method {
			case "session.view":
				return []byte(`{"session_id":"sid-1","active_window_id":"win-1","windows":[{"window_id":"win-1","layers":[]}]}`), nil
			case "session.new_layer":
				if err := json.Unmarshal(payload, &newLayerReq); err != nil {
					t.Fatal(err)
				}
				return []byte(`{"layer_id":"layer-clip-1","block_ids":["blk-1"],"revision":2}`), nil
			default:
				t.Fatalf("unexpected method %s", method)
				return nil, nil
			}
		},
	})
	if err != nil {
		t.Fatalf("RunClipDrawer(open): %v", err)
	}
	if !strings.Contains(msg, "layer-clip-1") || newLayerReq.Layout.Block.Label != "clip:BS-Clip" {
		t.Fatalf("unexpected open result: msg=%q req=%+v", msg, newLayerReq)
	}
	if got := strings.Join(newLayerReq.Layout.Block.Options.Command, " "); got != "/usr/local/bin/bsq clip --view --session BS-Clip" {
		t.Fatalf("unexpected drawer command: %q", got)
	}
	if newLayerReq.Bounds != DefaultClipBounds {
		t.Fatalf("bounds = %v, want %v", newLayerReq.Bounds, DefaultClipBounds)
	}

	// 2. Toggle existing normal drawer -> minimised (never passes focus).
	msg, err = RunClipDrawer(ClipOptions{
		Session: "BS-Clip",
		Runner: func(session, method string, payload []byte) ([]byte, error) {
			switch method {
			case "session.view":
				return []byte(`{"session_id":"sid-1","active_window_id":"win-1","windows":[{"window_id":"win-1","layers":[{"layer_id":"layer-clip-1","kind":"floating","state":"normal","blocks":[{"block_id":"blk-1","label":"clip:BS-Clip"}]}]}]}`), nil
			case "session.set_layer_state":
				if err := json.Unmarshal(payload, &stateReq); err != nil {
					t.Fatal(err)
				}
				return []byte(`{}`), nil
			default:
				t.Fatalf("unexpected method %s", method)
				return nil, nil
			}
		},
	})
	if err != nil {
		t.Fatalf("RunClipDrawer(minimise): %v", err)
	}
	if stateReq.State != "minimized" || stateReq.Focus != nil || !strings.Contains(msg, "Minimised") {
		t.Fatalf("unexpected minimise stateReq=%+v msg=%q", stateReq, msg)
	}

	// 3. Close existing drawer with --close.
	msg, err = RunClipDrawer(ClipOptions{
		Session: "BS-Clip",
		Action:  ClipClose,
		Runner: func(session, method string, payload []byte) ([]byte, error) {
			switch method {
			case "session.view":
				return []byte(`{"session_id":"sid-1","active_window_id":"win-1","windows":[{"window_id":"win-1","layers":[{"layer_id":"layer-clip-1","kind":"floating","state":"minimized","blocks":[{"block_id":"blk-1","label":"clip"}]}]}]}`), nil
			case "session.close_layer":
				if err := json.Unmarshal(payload, &closeReq); err != nil {
					t.Fatal(err)
				}
				return []byte(`{}`), nil
			default:
				t.Fatalf("unexpected method %s", method)
				return nil, nil
			}
		},
	})
	if err != nil {
		t.Fatalf("RunClipDrawer(close): %v", err)
	}
	if closeReq.LayerID != "layer-clip-1" || !strings.Contains(msg, "Closed") {
		t.Fatalf("unexpected close closeReq=%+v msg=%q", closeReq, msg)
	}
}

func TestRunClipLastResponse_ClipboardAndStdout(t *testing.T) {
	t.Parallel()
	brainDir := t.TempDir()
	logsDir := filepath.Join(brainDir, "conv-clip-last", ".system_generated", "logs")
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	ts := time.Now().UTC().Add(-1 * time.Minute).Format(time.RFC3339)
	wantText := "## Plan\n\nRun `go test ./...` without wrapping."
	transcript := strings.Join([]string{
		`{"step_index":0,"source":"SYSTEM_SDK","type":"SYSTEM_MESSAGE","status":"DONE","created_at":"` + ts + `","content":"BSQ_ROLE=orchestrator is ACTIVE (session: BS-ClipLast)"}`,
		`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"` + ts + `","model":"gemini-4-neon-high","content":"## Plan\n\nRun ` + "`go test ./...`" + ` without wrapping."}`,
	}, "\n") + "\n"
	if err := os.WriteFile(filepath.Join(logsDir, "transcript.jsonl"), []byte(transcript), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(logsDir, "transcript_full.jsonl"), []byte(transcript), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. Default clipboard copy path.
	var copiedName, copiedContent string
	msg, err := RunClip(ClipOptions{
		Action:    ClipLastResponse,
		Session:   "BS-ClipLast",
		Backend:   "agy",
		BrainDir:  brainDir,
		ClaudeDir: t.TempDir(),
		GOOS:      "darwin",
		LookPath: func(bin string) (string, error) {
			if bin == "pbcopy" {
				return "/usr/bin/pbcopy", nil
			}
			return "", errors.New("not found")
		},
		RunClipboard: func(name string, args []string, content string) error {
			copiedName = name
			copiedContent = content
			return nil
		},
	})
	if err != nil {
		t.Fatalf("RunClip(last-response): %v", err)
	}
	if copiedName != "pbcopy" {
		t.Errorf("copiedName = %q, want pbcopy", copiedName)
	}
	if copiedContent != wantText {
		t.Errorf("copiedContent = %q, want %q", copiedContent, wantText)
	}
	if !strings.Contains(msg, "BS-ClipLast") || !strings.Contains(msg, "to clipboard") {
		t.Errorf("unexpected confirmation message: %q", msg)
	}

	// 2. --stdout path writes verbatim without invoking clipboard.
	var out bytes.Buffer
	msg, err = RunClip(ClipOptions{
		Action:    ClipLastResponse,
		Session:   "BS-ClipLast",
		Backend:   "agy",
		BrainDir:  brainDir,
		ClaudeDir: t.TempDir(),
		Stdout:    true,
		Out:       &out,
		RunClipboard: func(string, []string, string) error {
			t.Fatal("RunClipboard should not be called when --stdout is set")
			return nil
		},
	})
	if err != nil {
		t.Fatalf("RunClip(last-response --stdout): %v", err)
	}
	if msg != "" {
		t.Errorf("expected empty confirmation message for --stdout, got %q", msg)
	}
	if out.String() != wantText {
		t.Errorf("stdout = %q, want %q", out.String(), wantText)
	}
}

func TestRunClipRemoteHostSetCopyAndLastResponse(t *testing.T) {
	t.Parallel()
	remoteSnippet := "git status && go test ./..."
	remoteLastResp := "Remote assistant response line 1\nLine 2"

	t.Run("remote_set_and_copy_with_latest_fallback", func(t *testing.T) {
		var uploadedStdin string
		var copiedPaths []string
		runner := &mockRexRunner{}
		runner.handler = func(_ context.Context, args []string) ([]byte, error) {
			switch {
			case slices.Contains(args, "cp"):
				src := args[len(args)-2]
				dst := args[len(args)-1]
				if strings.HasPrefix(dst, ":") {
					// Upload (CopyTo) of stdin for SaveSnippet.
					data, err := os.ReadFile(src)
					if err != nil {
						return nil, err
					}
					uploadedStdin = string(data)
					return nil, nil
				}
				// Download (CopyFrom)
				copiedPaths = append(copiedPaths, src)
				if strings.HasSuffix(src, ".out") {
					if strings.Contains(src, "s1") {
						return nil, os.WriteFile(dst, []byte("/home/pi/.local/state/flightdeck/snippets/BS-Pi.txt\n"), 0o600)
					}
					return nil, os.WriteFile(dst, []byte("/home/pi/.local/state/flightdeck/snippets\n"), 0o600)
				}
				if strings.HasSuffix(src, "/BS-Pi.txt") {
					// Simulate missing session file to exercise latest.txt fallback.
					return nil, os.ErrNotExist
				}
				if strings.HasSuffix(src, "/latest.txt") {
					return nil, os.WriteFile(dst, []byte(remoteSnippet), 0o600)
				}
				return nil, os.ErrNotExist
			case slices.Contains(args, "run"):
				script := args[len(args)-1]
				if strings.HasPrefix(script, "rm -f /tmp/bsq-rpc-") {
					return nil, nil
				}
				return []byte("blk_clip_1\n"), nil
			default:
				return nil, nil
			}
		}

		seq := 0
		client := fleet.NewRexRemoteClient(fleet.RexRemoteOptions{
			Config: fleet.RexRemoteConfig{Timeout: time.Second, CPTimeout: time.Second, RunTimeout: time.Second},
			Runner: runner,
			IDGen: func() string {
				seq++
				return "s" + string(rune('0'+seq))
			},
		})

		msg, err := RunClip(ClipOptions{
			Action:       ClipSet,
			Session:      "BS-Pi",
			Host:         "hobby-pi",
			SetValue:     remoteSnippet,
			RemoteClient: client,
		})
		if err != nil {
			t.Fatalf("RunClip(remote set): %v", err)
		}
		if uploadedStdin != remoteSnippet {
			t.Fatalf("uploadedStdin = %q, want %q", uploadedStdin, remoteSnippet)
		}
		if !strings.Contains(msg, "BS-Pi") {
			t.Fatalf("unexpected remote set confirmation: %q", msg)
		}

		var gotCopied string
		msg, err = RunClip(ClipOptions{
			Action:       ClipCopy,
			Session:      "BS-Pi",
			Host:         "hobby-pi",
			RemoteClient: client,
			GOOS:         "darwin",
			LookPath:     func(name string) (string, error) { return "/usr/bin/" + name, nil },
			RunClipboard: func(_ string, _ []string, content string) error {
				gotCopied = content
				return nil
			},
		})
		if err != nil {
			t.Fatalf("RunClip(remote copy): %v", err)
		}
		if gotCopied != remoteSnippet {
			t.Fatalf("gotCopied = %q, want %q", gotCopied, remoteSnippet)
		}
		if !strings.Contains(msg, "pbcopy") {
			t.Fatalf("unexpected remote copy confirmation: %q", msg)
		}
		if !slices.Contains(copiedPaths, ":/home/pi/.local/state/flightdeck/snippets/latest.txt") {
			t.Fatalf("expected latest.txt fallback copy, got %v", copiedPaths)
		}
	})

	t.Run("remote_last_response_auto_resolves_host_from_fleet", func(t *testing.T) {
		var remoteCmd string
		runner := &mockRexRunner{}
		runner.handler = func(_ context.Context, args []string) ([]byte, error) {
			switch {
			case slices.Contains(args, "run"):
				script := args[len(args)-1]
				if strings.HasPrefix(script, "rm -f /tmp/bsq-rpc-") {
					return nil, nil
				}
				remoteCmd = script
				return []byte("blk_lr_1\n"), nil
			case slices.Contains(args, "cp"):
				dst := args[len(args)-1]
				return nil, os.WriteFile(dst, []byte(remoteLastResp), 0o600)
			default:
				return nil, nil
			}
		}

		client := fleet.NewRexRemoteClient(fleet.RexRemoteOptions{
			Config: fleet.RexRemoteConfig{Timeout: time.Second, CPTimeout: time.Second, RunTimeout: time.Second},
			Runner: runner,
			IDGen:  func() string { return "lr1" },
		})

		fleetRunner := &fakeFleetRunner{
			hosts: []string{"hobby-pi"},
			sessions: map[string][]bsq.RexSessionInfo{
				"hobby-pi": {{SessionID: "s-pi", Label: "BS-PiApp"}},
			},
			remoteMeta: map[string]map[string]bsq.SessionMeta{
				"hobby-pi": {
					"BS-PiApp": {Session: "BS-PiApp", Project: "Pi", Role: "orchestrator", Workspace: "/home/pi/app"},
				},
			},
		}

		var gotCopied string
		msg, err := RunClip(ClipOptions{
			Action:       ClipLastResponse,
			Session:      "BS-PiApp",
			Backend:      "agy",
			RemoteClient: client,
			FleetRunner:  fleetRunner,
			StateDir:     t.TempDir(),
			GOOS:         "darwin",
			LookPath:     func(name string) (string, error) { return "/usr/bin/" + name, nil },
			RunClipboard: func(_ string, _ []string, content string) error {
				gotCopied = content
				return nil
			},
		})
		if err != nil {
			t.Fatalf("RunClip(remote last-response): %v", err)
		}
		if gotCopied != remoteLastResp {
			t.Fatalf("gotCopied = %q, want %q", gotCopied, remoteLastResp)
		}
		if !strings.Contains(msg, "hobby-pi") {
			t.Fatalf("expected host in confirmation message, got %q", msg)
		}
		if !strings.Contains(remoteCmd, "bsq clip --last-response --stdout") || !strings.Contains(remoteCmd, "--session 'BS-PiApp'") {
			t.Fatalf("unexpected remote command: %s", remoteCmd)
		}
		if strings.Contains(remoteCmd, "--workdir") {
			t.Fatalf("must not pass local cwd as --workdir when Workdir is empty: %s", remoteCmd)
		}
	})
}
