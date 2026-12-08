package flightdeck

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// DetectTestCommand picks the right test command for workdir.
func DetectTestCommand(workdir, override string) string {
	if strings.TrimSpace(override) != "" {
		return strings.TrimSpace(override)
	}
	exists := func(rel string) bool {
		_, err := os.Stat(filepath.Join(workdir, rel))
		return err == nil
	}
	if exists("go.mod") {
		return "go test ./..."
	}
	if info, err := os.Stat(filepath.Join(workdir, "scripts/test.sh")); err == nil && info.Mode()&0o111 != 0 {
		return "./scripts/test.sh"
	}
	if data, err := os.ReadFile(filepath.Join(workdir, "Makefile")); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			if strings.HasPrefix(strings.TrimSpace(line), "test:") {
				return "make test"
			}
		}
	}
	if exists("pyproject.toml") || exists("pytest.ini") || exists("conftest.py") {
		if _, err := exec.LookPath("uv"); err == nil {
			return "uv run pytest"
		}
		return "pytest"
	}
	if data, err := os.ReadFile(filepath.Join(workdir, "package.json")); err == nil {
		var pkg struct {
			Scripts map[string]string `json:"scripts"`
		}
		if json.Unmarshal(data, &pkg) == nil && pkg.Scripts["test"] != "" {
			return "npm test"
		}
	}
	return ""
}

// RepoFingerprint hashes git HEAD + status + dirty file mtimes so tests only re-run on real edits.
func RepoFingerprint(workdir string) string {
	h := sha256.New()
	headCmd := exec.Command("git", "-C", workdir, "rev-parse", "HEAD")
	if head, err := headCmd.Output(); err == nil {
		h.Write(head)
		stCmd := exec.Command("git", "-C", workdir, "status", "--porcelain")
		if st, err := stCmd.Output(); err == nil {
			h.Write(st)
			for _, line := range strings.Split(strings.TrimSpace(string(st)), "\n") {
				fields := strings.Fields(line)
				if len(fields) == 0 {
					continue
				}
				rel := fields[len(fields)-1]
				if info, err := os.Stat(filepath.Join(workdir, rel)); err == nil {
					fmt.Fprintf(h, "%s:%d:%d\n", rel, info.ModTime().UnixNano(), info.Size())
				}
			}
		}
		return hex.EncodeToString(h.Sum(nil))
	}
	return ""
}

// TestResult holds the latest test run state.
type TestResult struct {
	Status   string // PASS, FAIL, RUNNING, NONE
	Cmd      string
	LastRun  time.Time
	Duration time.Duration
	Output   string
}

// RenderTestBoard formats the test dashboard screen.
func RenderTestBoard(res TestResult, now time.Time) string {
	var badge string
	switch res.Status {
	case "PASS":
		badge = "\033[1;32m● PASS\033[0m"
	case "FAIL":
		badge = "\033[1;31m● FAIL\033[0m"
	case "RUNNING":
		badge = "\033[1;33m◌ RUNNING…\033[0m"
	default:
		badge = "\033[1;90m○ NO TEST RUNNER\033[0m"
	}

	clock := "--:--:--"
	ago := "never"
	if !res.LastRun.IsZero() {
		clock = res.LastRun.Format("15:04:05")
		ago = shortAgo(now, res.LastRun)
	}

	var b strings.Builder
	fmt.Fprintf(&b, "\033[1;36mTESTS\033[0m  %s  •  Last run: %s (%s)  •  %s\n",
		badge, clock, ago, res.Duration.Round(100*time.Millisecond))
	if res.Cmd != "" {
		fmt.Fprintf(&b, "\033[90mcmd: %s  (press r to re-run)\033[0m\n", res.Cmd)
	} else {
		b.WriteString("\033[90mSet FLIGHTDECK_TEST_CMD or add go.mod / Makefile / pytest\033[0m\n")
	}
	b.WriteString("\033[90m──────────────────────────────────────────────────────────────────────────\033[0m\n")

	if res.Output != "" {
		lines := strings.Split(strings.TrimRight(res.Output, "\n"), "\n")
		if len(lines) > 18 {
			lines = lines[len(lines)-18:]
		}
		b.WriteString(strings.Join(lines, "\n") + "\n")
	} else if res.Status == "RUNNING" {
		b.WriteString("Running test suite...\n")
	}
	return b.String()
}

// RunTestBoard runs the auto-updating test pane loop (or once if once=true).
func RunTestBoard(workdir, cmdOverride string, poll time.Duration, once bool, out io.Writer) int {
	if poll <= 0 {
		poll = 3 * time.Second
	}

	var res TestResult
	draw := func() {
		if !once {
			_, _ = fmt.Fprint(out, "\033[H\033[2J")
		}
		_, _ = fmt.Fprint(out, RenderTestBoard(res, time.Now()))
	}

	execTests := func() {
		cmdStr := DetectTestCommand(workdir, cmdOverride)
		res.Cmd = cmdStr
		if cmdStr == "" {
			res.Status = "NONE"
			res.Output = ""
			draw()
			return
		}
		res.Status = "RUNNING"
		draw()

		start := time.Now()
		c := exec.Command("bash", "-lc", cmdStr)
		c.Dir = workdir
		raw, err := c.CombinedOutput()
		res.Duration = time.Since(start)
		res.LastRun = time.Now()
		res.Output = string(raw)
		if err != nil {
			res.Status = "FAIL"
		} else {
			res.Status = "PASS"
		}
		draw()
	}

	lastFP := RepoFingerprint(workdir)
	execTests()
	if once {
		if res.Status == "FAIL" {
			return 1
		}
		return 0
	}

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)
	keyCh := startKeyReader()
	ticker := time.NewTicker(poll)
	defer ticker.Stop()
	lastDraw := time.Now()

	for {
		select {
		case <-sigCh:
			return 0
		case k := <-keyCh:
			if k == 'r' || k == 'R' {
				lastFP = RepoFingerprint(workdir)
				execTests()
				lastDraw = time.Now()
			}
		case <-ticker.C:
			fp := RepoFingerprint(workdir)
			if fp != "" && fp != lastFP {
				lastFP = fp
				execTests()
				lastDraw = time.Now()
				continue
			}
			if time.Since(lastDraw) >= 15*time.Second {
				draw()
				lastDraw = time.Now()
			}
		}
	}
}
