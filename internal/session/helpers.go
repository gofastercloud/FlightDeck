package session

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
)

func defaultStr(v, fallback string) string {
	if s := strings.TrimSpace(v); s != "" {
		return s
	}
	return fallback
}

func resolveHomeDir(explicit string) string {
	if h := strings.TrimSpace(explicit); h != "" {
		return h
	}
	h, _ := os.UserHomeDir()
	return strings.TrimSpace(h)
}

func resolveWorkdir(explicit string) string {
	if w := strings.TrimSpace(explicit); w != "" {
		return w
	}
	w, _ := os.Getwd()
	return w
}

func resolveStateDir(explicit string) string {
	return defaultStr(explicit, bsq.SessionMetaDir())
}

func resolveSelfBin(explicit string) string {
	if s := strings.TrimSpace(explicit); s != "" {
		return s
	}
	if exe, err := os.Executable(); err == nil && exe != "" {
		return exe
	}
	return "bsq"
}

func resolveSelfBinEvalSymlinks(explicit, home string) string {
	bin := strings.TrimSpace(explicit)
	if bin == "" {
		if exe, err := os.Executable(); err == nil && exe != "" {
			bin = exe
		}
	}
	if bin != "" {
		if resolved, err := filepath.EvalSymlinks(bin); err == nil && resolved != "" {
			return resolved
		}
		return bin
	}
	return filepath.Join(home, ".local", "bin", "bsq")
}

func setNonEmpty(m map[string]string, key, val string) {
	if val != "" {
		m[key] = val
	}
}

func writeRuleFile(dir, filename, content string) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	p := filepath.Join(dir, filename)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		return "", err
	}
	return p, nil
}

func sanitiseIdentifier(raw, fallback string) string {
	var b strings.Builder
	for _, r := range raw {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-' {
			b.WriteRune(r)
		}
	}
	if s := b.String(); s != "" {
		return s
	}
	return fallback
}

func rexRun(ctx context.Context, args ...string) error {
	cmd := exec.Command("rex", args...)
	if ctx != nil {
		cmd = exec.CommandContext(ctx, "rex", args...)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("rex %s failed: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

func rexAPICallJSON(runner UpRunner, session, method string, body any) ([]byte, error) {
	payload, err := json.Marshal(body)
	if err != nil {
		return nil, fmt.Errorf("marshal %s request: %w", method, err)
	}
	out, err := runner.APICall(session, method, payload)
	if err != nil {
		return nil, fmt.Errorf("rex %s failed: %w", method, err)
	}
	return out, nil
}

func rexAutostartAPICall(session, method string, payload []byte) ([]byte, error) {
	args := []string{"--autostart=false"}
	if strings.TrimSpace(session) != "" {
		args = append(args, "-s", session)
	}
	args = append(args, "api", "call", method, "-")
	cmd := exec.Command("rex", args...)
	cmd.Stdin = bytes.NewReader(payload)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil, bsq.FormatRexCmdErr(err, out)
	}
	return out, nil
}

func defaultGitOutput(workdir string, args ...string) (string, error) {
	cmdArgs := make([]string, 0, len(args)+2)
	if strings.TrimSpace(workdir) != "" {
		cmdArgs = append(cmdArgs, "-C", workdir)
	}
	cmdArgs = append(cmdArgs, args...)
	out, err := exec.Command("git", cmdArgs...).CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return string(out), nil
}

func validateSessionPathSafe(session string) error {
	s := strings.TrimSpace(session)
	if s == "" {
		return errors.New("session name is required")
	}
	if strings.ContainsAny(s, `/\`) || s == "." || s == ".." {
		return fmt.Errorf("invalid session name %q: must not contain path separators or traversal segments", session)
	}
	return nil
}
