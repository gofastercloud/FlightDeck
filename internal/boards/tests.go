package boards

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"github.com/gofastercloud/bordersquirrel/internal/gate"
	"github.com/gofastercloud/bordersquirrel/internal/rexosc"
)

// RepoFingerprint hashes git HEAD (if present), git status + dirty file mtimes,
// and key root project files so tests trigger even on greenfield repos with no commits.
func RepoFingerprint(workdir string) string {
	h := sha256.New()
	wrote := false

	if head, err := exec.Command("git", "-C", workdir, "rev-parse", "HEAD").Output(); err == nil {
		h.Write(head)
		wrote = true
	}
	if st, err := exec.Command("git", "-C", workdir, "status", "--porcelain").Output(); err == nil {
		h.Write(st)
		wrote = true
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

	// Always hash key project trigger files so greenfield additions wake up the runner.
	for _, rel := range append(bsq.RepoEnvFileNames(), "scripts/test.sh", "Makefile", "go.mod", "pyproject.toml", "package.json") {
		if info, err := os.Stat(filepath.Join(workdir, rel)); err == nil {
			fmt.Fprintf(h, "key:%s:%d:%d:%d\n", rel, info.ModTime().UnixNano(), info.Size(), info.Mode())
			wrote = true
		}
	}

	if !wrote {
		// Non-git empty/greenfield directory fallback: hash top-level entries.
		if entries, err := os.ReadDir(workdir); err == nil {
			for _, e := range entries {
				if info, err := e.Info(); err == nil {
					fmt.Fprintf(h, "dir:%s:%d:%d\n", e.Name(), info.ModTime().UnixNano(), info.Size())
					wrote = true
				}
			}
		}
	}

	if !wrote {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}

// TestResult holds the latest test run state.
type TestResult struct {
	Status   string // PASS, FAIL, TIMEOUT, RUNNING, NONE
	Cmd      string
	LastRun  time.Time
	Duration time.Duration
	Output   string
}

// RenderTestBoard formats the test dashboard screen using the detected terminal size.
func RenderTestBoard(res TestResult, now time.Time) string {
	width, height := detectBoardSize()
	return RenderTestBoardWithSize(res, now, width, height)
}

var testStatusBadges = map[string]string{
	"PASS":    "\033[1;32m● PASS\033[0m",
	"FAIL":    "\033[1;31m● FAIL\033[0m",
	"TIMEOUT": "\033[1;33m▲ TIMEOUT\033[0m",
	"RUNNING": "\033[1;33m◌ RUNNING…\033[0m",
}

// RenderTestBoardWithSize formats the test dashboard screen for a given pane width and height.
// When res.Status is "FAIL", failing "--- FAIL:" and "FAIL\t<pkg>" lines are pinned at the bottom
// so failure names do not scroll off narrow or short panes.
func RenderTestBoardWithSize(res TestResult, now time.Time, width, height int) string {
	if width <= 0 {
		width = 80
	}
	if height <= 0 {
		height = 24
	}
	badge := testStatusBadges[res.Status]
	if badge == "" {
		badge = "\033[1;90m○ NO TEST RUNNER\033[0m"
	}

	clock, ago := "--:--:--", "never"
	if !res.LastRun.IsZero() {
		clock = res.LastRun.Format("15:04:05")
		ago = shortAgo(now, res.LastRun)
	}
	sepWidth := max(10, min(74, width))

	var b strings.Builder
	fmt.Fprintf(&b, "\033[1;36mTESTS\033[0m  %s  •  Last run: %s (%s)  •  %s\n",
		badge, clock, ago, res.Duration.Round(100*time.Millisecond))
	if res.Cmd != "" {
		fmt.Fprintf(&b, "\033[90mcmd: %s  (press r to re-run)\033[0m\n", res.Cmd)
	} else {
		b.WriteString("\033[90mSet BSQ_TEST_CMD or add go.mod / Makefile / pytest\033[0m\n")
	}
	fmt.Fprintf(&b, "\033[90m%s\033[0m\n", strings.Repeat("─", sepWidth))

	maxBodyLines := max(3, height-4)
	if maxBodyLines > 18 && height == 24 {
		maxBodyLines = 18
	}

	if res.Output != "" {
		lines := strings.Split(strings.TrimRight(res.Output, "\n"), "\n")
		var pinned []string
		if res.Status == "FAIL" {
			pinned = extractPinnedFailures(res.Output, max(1, maxBodyLines-1))
		}
		if len(pinned) > 0 {
			if tailBudget := maxBodyLines - 1 - len(pinned); tailBudget > 0 {
				if len(lines) > tailBudget {
					lines = lines[len(lines)-tailBudget:]
				}
				for _, line := range lines {
					b.WriteString(truncateDisplayLine(line, width) + "\n")
				}
			}
			b.WriteString("\033[1;31m── Failures ──\033[0m\n")
			for _, line := range pinned {
				b.WriteString(truncateDisplayLine(line, width) + "\n")
			}
		} else {
			if len(lines) > maxBodyLines {
				lines = lines[len(lines)-maxBodyLines:]
			}
			for _, line := range lines {
				b.WriteString(truncateDisplayLine(line, width) + "\n")
			}
		}
	} else if res.Status == "RUNNING" {
		b.WriteString("Running test suite...\n")
	}
	return b.String()
}

type pinnedFailureItem struct {
	primary   string
	secondary string
}

func extractPinnedFailures(output string, maxLines int) []string {
	if maxLines <= 0 {
		return nil
	}
	rawLines := strings.Split(strings.TrimRight(output, "\n"), "\n")
	var items []pinnedFailureItem
	for i := 0; i < len(rawLines); i++ {
		trimmed := strings.TrimSpace(rawLines[i])
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(trimmed, "--- FAIL:") {
			item := pinnedFailureItem{primary: trimmed}
			if i+1 < len(rawLines) {
				nextRaw := rawLines[i+1]
				nextTrim := strings.TrimSpace(nextRaw)
				isIndented := strings.HasPrefix(nextRaw, " ") || strings.HasPrefix(nextRaw, "\t")
				if isIndented && nextTrim != "" &&
					!strings.HasPrefix(nextTrim, "--- ") &&
					!strings.HasPrefix(nextTrim, "=== ") &&
					!strings.HasPrefix(nextTrim, "FAIL") &&
					!strings.HasPrefix(nextTrim, "PASS") &&
					!strings.HasPrefix(nextTrim, "ok ") {
					item.secondary = "  " + nextTrim
				}
			}
			items = append(items, item)
			continue
		}
		if strings.HasPrefix(trimmed, "FAIL\t") || strings.HasPrefix(trimmed, "FAIL ") {
			items = append(items, pinnedFailureItem{primary: trimmed})
		}
	}
	if len(items) == 0 {
		return nil
	}

	var withSecondary []string
	for _, it := range items {
		withSecondary = append(withSecondary, it.primary)
		if it.secondary != "" {
			withSecondary = append(withSecondary, it.secondary)
		}
	}
	if len(withSecondary) <= maxLines {
		return withSecondary
	}

	primaries := make([]string, 0, len(items))
	for _, it := range items {
		primaries = append(primaries, it.primary)
	}
	if len(primaries) <= maxLines {
		return primaries
	}
	if maxLines == 1 {
		return []string{fmt.Sprintf("... (+%d more failures)", len(primaries))}
	}
	kept := append([]string(nil), primaries[:maxLines-1]...)
	kept = append(kept, fmt.Sprintf("... (+%d more failures)", len(primaries)-(maxLines-1)))
	return kept
}

func truncateDisplayLine(line string, maxWidth int) string {
	if maxWidth <= 0 {
		return line
	}
	if maxWidth == 1 && len([]rune(line)) > 1 {
		return "…"
	}
	return trunc(line, maxWidth)
}

// RunTestBoard runs the auto-updating test pane loop (or once if once=true).
func RunTestBoard(workdir, cmdOverride string, poll, timeout time.Duration, once bool, out io.Writer) int {
	if poll <= 0 {
		poll = 3 * time.Second
	}
	if timeout <= 0 {
		timeout = bsq.DefaultTestTimeout(workdir)
	}

	if !once {
		_, _ = fmt.Fprint(out, "\033[?1049h\033[?25l")
		defer fmt.Fprint(out, "\033[?25h\033[?1049l")
		defer fmt.Fprint(out, rexosc.FormatClear(""))
	}

	var res TestResult
	lastOSC := ""
	draw := func() {
		if !once {
			_, _ = fmt.Fprint(out, "\033[H\033[2J")
		}
		_, _ = fmt.Fprint(out, RenderTestBoard(res, time.Now()))
		if !once {
			if osc := FormatTestStatusOSC(res); osc != "" && osc != lastOSC {
				_, _ = fmt.Fprint(out, osc)
				lastOSC = osc
			}
		}
	}

	execTests := func() {
		cmdStr := bsq.DetectTestCommand(workdir, cmdOverride)
		res.Cmd = cmdStr
		if cmdStr == "" {
			res.Status = "NONE"
			res.Output = ""
			draw()
			return
		}
		if cmdOverride == "" && strings.HasPrefix(cmdStr, "go test") && !gate.HasGoSourceFiles(workdir) {
			res.Status = "NONE"
			res.Output = "no Go files yet\n"
			draw()
			return
		}
		res.Status = "RUNNING"
		draw()

		checkRes := gate.RunCheck(context.Background(), cmdStr, gate.CheckRunOptions{
			Workdir: workdir,
			Timeout: timeout,
		})
		res.Duration = checkRes.Duration
		res.LastRun = time.Now()
		res.Output = checkRes.Output
		if checkRes.TimedOut {
			res.Status = "TIMEOUT"
			res.Output = strings.TrimRight(res.Output, "\n") + fmt.Sprintf("\n[bsq] test command timed out after %s\n", timeout)
		} else if isNoGoPackagesOutput(res.Output) {
			res.Status = "NONE"
		} else if !checkRes.Passed {
			res.Status = "FAIL"
		} else {
			res.Status = "PASS"
		}
		draw()
	}

	lastFP := RepoFingerprint(workdir)
	execTests()
	if once {
		switch res.Status {
		case "TIMEOUT":
			return 124
		case "FAIL":
			return 1
		default:
			return 0
		}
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

// FormatTestStatusOSC formats a TestResult as a Rex OSC 7501 status sequence
// for app=bsq-tests.
func FormatTestStatusOSC(res TestResult) string {
	state, msg := "idle", "no test runner"
	switch res.Status {
	case "RUNNING":
		state, msg = "working", res.Cmd
	case "PASS":
		state, msg = "done", fmt.Sprintf("PASS (%s)", res.Duration.Round(100*time.Millisecond))
	case "TIMEOUT":
		state, msg = "blocked", fmt.Sprintf("TIMEOUT (%s)", res.Duration.Round(100*time.Millisecond))
	case "FAIL":
		state = "error"
		if msg = gate.SummariseTestFailure(res.Output); msg == "" {
			msg = "FAIL"
		}
	}
	return rexosc.FormatStatus(rexosc.StatusRecord{
		State: state,
		App:   "bsq-tests",
		Title: formatTestStatusTitle(res),
		Msg:   msg,
	})
}

func formatTestStatusTitle(res TestResult) string {
	var parts []string
	if !res.LastRun.IsZero() {
		parts = append(parts, "at="+res.LastRun.UTC().Format(time.RFC3339))
	}
	if res.Status == "FAIL" {
		if pkgHint := bsq.SummariseFailingPackages(res.Output); pkgHint != "" {
			parts = append(parts, "fail="+pkgHint)
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return rexosc.SanitiseSingleLine(strings.Join(parts, ";"), 192)
}

func isNoGoPackagesOutput(output string) bool {
	return strings.Contains(output, "no packages to test") ||
		strings.Contains(output, "matched no packages")
}
