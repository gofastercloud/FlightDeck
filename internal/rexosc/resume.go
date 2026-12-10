// Package rexosc formats and emits Rex OSC 7577 Program Resume records.
package rexosc

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	osc7577Prefix = "\033]7577;"
	osc7577Suffix = "\033\\"
	maxArgvLen    = 64
	maxSeqBytes   = 2048
	tokenEnvVar   = "OSC7577_TOKEN"
)

// ResumeRecord describes a live process to be resumed by Rex across restarts.
type ResumeRecord struct {
	PID  int
	Time time.Time
	Argv []string
	Cwd  string
}

// BorderSquirrelResumeTrustLua is the canonical Rex configuration snippet for
// trusting BorderSquirrel utility panes (`dash`, `fleet`, `issues`, `prs`, and `tests`)
// under `resume.trust.bordersquirrel`. It refuses `--once` and keeps only the
// explicit flags emitted by BorderSquirrel's resume argv builders.
const BorderSquirrelResumeTrustLua = `rex.set("resume.trust.bordersquirrel", {
  command = { "bsq", { "dash", "fleet", "issues", "prs", "tests" } },
  flags = {
    ["--session"] = { "keep", values = 1 },
    ["--project"] = { "keep", values = 1 },
    ["--backend"] = { "keep", values = 1 },
    ["--brain"] = { "keep", values = 1 },
    ["--claude-dir"] = { "keep", values = 1 },
    ["--workdir"] = { "keep", values = 1 },
    ["--lookback"] = { "keep", values = 1 },
    ["--since-now"] = { "keep", values = "optional" },
    ["--interval"] = { "keep", values = 1 },
    ["--blinkt"] = { "keep", values = "optional" },
    ["--blinkt-addr"] = { "keep", values = 1 },
    ["--quota-interval"] = { "keep", values = 1 },
    ["--yolo"] = { "keep", values = "optional" },
    ["--repo"] = { "keep", values = 1 },
    ["--all-repos"] = { "keep", values = "optional" },
    ["--limit"] = { "keep", values = 1 },
    ["--cmd"] = { "keep", values = 1 },
    ["--poll"] = { "keep", values = 1 },
    ["--timeout"] = { "keep", values = 1 },
    ["--once"] = "refuse",
  },
})
`

// FlightDeckResumeTrustLua is the legacy Rex configuration snippet for
// trusting FlightDeck utility panes (`dash`, `prs`, and `tests`) under
// `resume.trust.flightdeck`. Kept for backwards compatibility.
const FlightDeckResumeTrustLua = `rex.set("resume.trust.flightdeck", {
  command = { "flightdeck", { "dash", "issues", "prs", "tests" } },
  flags = {
    ["--session"] = { "keep", values = 1 },
    ["--project"] = { "keep", values = 1 },
    ["--backend"] = { "keep", values = 1 },
    ["--brain"] = { "keep", values = 1 },
    ["--claude-dir"] = { "keep", values = 1 },
    ["--workdir"] = { "keep", values = 1 },
    ["--lookback"] = { "keep", values = 1 },
    ["--since-now"] = { "keep", values = "optional" },
    ["--interval"] = { "keep", values = 1 },
    ["--blinkt"] = { "keep", values = "optional" },
    ["--blinkt-addr"] = { "keep", values = 1 },
    ["--quota-interval"] = { "keep", values = 1 },
    ["--yolo"] = { "keep", values = "optional" },
    ["--repo"] = { "keep", values = 1 },
    ["--all-repos"] = { "keep", values = "optional" },
    ["--limit"] = { "keep", values = 1 },
    ["--cmd"] = { "keep", values = 1 },
    ["--poll"] = { "keep", values = 1 },
    ["--timeout"] = { "keep", values = 1 },
    ["--once"] = "refuse",
  },
})
`

// FormatResume encodes a signed OSC 7577 Program Resume escape sequence.
// If token is empty, it returns ("", nil) to indicate Program Resume is disabled.
func FormatResume(r ResumeRecord, token string) (string, error) {
	if token == "" {
		return "", nil
	}
	if r.PID <= 0 {
		return "", fmt.Errorf("rexosc: pid must be > 0, got %d", r.PID)
	}
	unixSec := r.Time.Unix()
	if r.Time.IsZero() || unixSec <= 0 {
		return "", fmt.Errorf("rexosc: time must be > 0, got %d", unixSec)
	}
	if len(r.Argv) == 0 {
		return "", errors.New("rexosc: argv must have at least 1 element")
	}
	if len(r.Argv) > maxArgvLen {
		return "", fmt.Errorf("rexosc: argv exceeds %d elements (%d)", maxArgvLen, len(r.Argv))
	}

	encodedArgs := make([]string, len(r.Argv))
	for i, arg := range r.Argv {
		if err := validateText(fmt.Sprintf("argv[%d]", i), arg); err != nil {
			return "", err
		}
		encodedArgs[i] = base64.StdEncoding.EncodeToString([]byte(arg))
	}

	arg0 := r.Argv[0]
	if arg0 == "" {
		return "", errors.New("rexosc: argv[0] must not be empty")
	}
	if !filepath.IsAbs(arg0) {
		if strings.ContainsAny(arg0, "/\\") || strings.HasPrefix(arg0, "-") {
			return "", fmt.Errorf("rexosc: argv[0] %q must be a bare command name or absolute path", arg0)
		}
	}

	body := fmt.Sprintf("pid=%d:time=%d:argv=%s", r.PID, unixSec, strings.Join(encodedArgs, ","))
	if r.Cwd != "" {
		if err := validateText("cwd", r.Cwd); err != nil {
			return "", err
		}
		if !filepath.IsAbs(r.Cwd) {
			return "", fmt.Errorf("rexosc: cwd %q must be an absolute path", r.Cwd)
		}
		body += ":cwd=" + base64.StdEncoding.EncodeToString([]byte(r.Cwd))
	}

	seq := signBody(body, token)
	if len(seq) > maxSeqBytes {
		return "", fmt.Errorf("rexosc: resume sequence length %d exceeds %d bytes", len(seq), maxSeqBytes)
	}
	return seq, nil
}

// FormatResumeClear encodes a signed OSC 7577 clear sequence.
// If token is empty, it returns ("", nil).
func FormatResumeClear(pid int, ts time.Time, token string) (string, error) {
	if token == "" {
		return "", nil
	}
	if pid <= 0 {
		return "", fmt.Errorf("rexosc: pid must be > 0, got %d", pid)
	}
	unixSec := ts.Unix()
	if ts.IsZero() || unixSec <= 0 {
		return "", fmt.Errorf("rexosc: time must be > 0, got %d", unixSec)
	}

	body := fmt.Sprintf("pid=%d:time=%d:clear=1", pid, unixSec)
	return signBody(body, token), nil
}

// ConsumeResumeToken reads OSC7577_TOKEN from the environment and immediately
// unsets it so child processes do not inherit the signing token.
func ConsumeResumeToken() string {
	token := os.Getenv(tokenEnvVar)
	if token != "" {
		_ = os.Unsetenv(tokenEnvVar)
	}
	return token
}

// ResolveExecutable returns the absolute path to the current flightdeck binary,
// falling back to "flightdeck" if it cannot be resolved.
func ResolveExecutable() string {
	exe, err := os.Executable()
	if err == nil && filepath.IsAbs(exe) {
		return exe
	}
	return "flightdeck"
}

// EmitResume formats and writes an OSC 7577 resume sequence for the current
// process to w. It is a no-op if token is empty or w is nil.
func EmitResume(w io.Writer, token string, argv []string, cwd string) error {
	if token == "" || w == nil {
		return nil
	}
	seq, err := FormatResume(ResumeRecord{
		PID:  os.Getpid(),
		Time: time.Now(),
		Argv: argv,
		Cwd:  cwd,
	}, token)
	if err != nil || seq == "" {
		return err
	}
	_, err = io.WriteString(w, seq)
	return err
}

// EmitResumeClear formats and writes an OSC 7577 clear sequence for the
// current process to w. It is a no-op if token is empty or w is nil.
func EmitResumeClear(w io.Writer, token string) error {
	if token == "" || w == nil {
		return nil
	}
	seq, err := FormatResumeClear(os.Getpid(), time.Now(), token)
	if err != nil || seq == "" {
		return err
	}
	_, err = io.WriteString(w, seq)
	return err
}

func signBody(body, token string) string {
	sum := sha256.Sum256([]byte(body + ":" + token))
	mac := hex.EncodeToString(sum[:])
	return osc7577Prefix + body + ":mac=" + mac + osc7577Suffix
}

func validateText(label, s string) error {
	if !utf8.ValidString(s) {
		return fmt.Errorf("rexosc: %s is not valid UTF-8", label)
	}
	for _, ch := range s {
		if ch <= 0x1F || ch == 0x7F || (ch >= 0x80 && ch <= 0x9F) {
			return fmt.Errorf("rexosc: %s contains control character U+%04X", label, ch)
		}
	}
	return nil
}
