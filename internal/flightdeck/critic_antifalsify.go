package flightdeck

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var (
	// assertEqualRe matches assert.Equal(t, a, b) with simple single-token or
	// quoted arguments to detect tautological self-comparisons.
	assertEqualRe = regexp.MustCompile(`assert\.Equal\s*\(\s*[^,]+,\s*([^,]+?)\s*,\s*([^)]+?)\s*\)`)
	// exportedFuncRe matches Go exported function or method declarations.
	exportedFuncRe = regexp.MustCompile(`^func\s+(?:\([^)]+\)\s+)?[A-Z][A-Za-z0-9_]*\s*\(`)
)

// CheckPathOwnership verifies that every changed file matches at least one
// owned_paths glob, matches no forbidden_paths glob, and does not touch
// protected critic contract or verdict directories.
func CheckPathOwnership(changedFiles []string, contract AcceptanceContract) []BlockingFinding {
	var findings []BlockingFinding
	protectedGlobs := []string{
		".flightdeck/contracts/**",
		".flightdeck/verdicts/**",
	}

	for _, rawPath := range changedFiles {
		relPath := filepath.ToSlash(strings.TrimPrefix(strings.TrimSpace(rawPath), "./"))
		if relPath == "" {
			continue
		}

		if matchesAnyGlob(protectedGlobs, relPath) {
			findings = append(findings, BlockingFinding{
				Code:        FindingOwnershipViolation,
				File:        relPath,
				Line:        0,
				Message:     fmt.Sprintf("modified protected critic metadata path %q", relPath),
				Remediation: "revert changes to .flightdeck/contracts/ and .flightdeck/verdicts/",
			})
			continue
		}

		if matchesAnyGlob(contract.ForbiddenPaths, relPath) {
			findings = append(findings, BlockingFinding{
				Code:        FindingOwnershipViolation,
				File:        relPath,
				Line:        0,
				Message:     fmt.Sprintf("modified forbidden path %q", relPath),
				Remediation: "revert changes to forbidden_paths before re-running critic",
			})
			continue
		}

		if !matchesAnyGlob(contract.OwnedPaths, relPath) {
			findings = append(findings, BlockingFinding{
				Code:        FindingOwnershipViolation,
				File:        relPath,
				Line:        0,
				Message:     fmt.Sprintf("modified path %q outside contract owned_paths", relPath),
				Remediation: "revert out-of-scope file changes or update contract owned_paths",
			})
		}
	}

	return findings
}

func matchesAnyGlob(patterns []string, relPath string) bool {
	for _, p := range patterns {
		if matchGlob(p, relPath) {
			return true
		}
	}
	return false
}

// ScanDiffAntiFalsification parses a unified diff (typically `git diff -U0`)
// and flags skipped tests, tautological assertions, net-negative assertion
// counts in modified test files, and stubbed exported Go handlers.
func ScanDiffAntiFalsification(diffText string) []BlockingFinding {
	var findings []BlockingFinding
	lines := strings.Split(diffText, "\n")

	var currentFile string
	newLine := 0
	isDeletedFile := false

	type testCounts struct {
		added   int
		removed int
		hasDiff bool
	}
	testStats := make(map[string]*testCounts)
	var testFileOrder []string

	// Track whether we are inside a newly added exported Go function to detect
	// trivial `return nil` or `// TODO` stubs.
	inExportedFunc := false
	exportedFuncLine := 0
	exportedFuncBodyLines := 0
	exportedFuncHasReturnNil := false
	exportedFuncHasTODO := false

	flushExportedFunc := func() {
		if !inExportedFunc || currentFile == "" || isTestFile(currentFile) {
			inExportedFunc = false
			return
		}
		if exportedFuncHasTODO || (exportedFuncHasReturnNil && exportedFuncBodyLines <= 2) {
			findings = append(findings, BlockingFinding{
				Code:        FindingTautologyTest,
				File:        currentFile,
				Line:        exportedFuncLine,
				Message:     "stubbed exported function or handler detected in diff",
				Remediation: "implement the exported function body instead of leaving a stub or TODO",
			})
		}
		inExportedFunc = false
	}

	ensureTestStat := func(file string) *testCounts {
		st, ok := testStats[file]
		if !ok {
			st = &testCounts{}
			testStats[file] = st
			testFileOrder = append(testFileOrder, file)
		}
		return st
	}

	for _, rawLine := range lines {
		switch {
		case strings.HasPrefix(rawLine, "diff --git "):
			flushExportedFunc()
			currentFile = parseDiffGitTarget(rawLine)
			isDeletedFile = false
			newLine = 0

		case strings.HasPrefix(rawLine, "+++ "):
			target := strings.TrimSpace(strings.TrimPrefix(rawLine, "+++ "))
			if target == "/dev/null" {
				isDeletedFile = true
			} else {
				currentFile = strings.TrimPrefix(target, "b/")
				isDeletedFile = false
			}

		case strings.HasPrefix(rawLine, "--- "):
			continue

		case strings.HasPrefix(rawLine, "@@ "):
			flushExportedFunc()
			if parsed, ok := parseHunkNewStart(rawLine); ok {
				newLine = parsed
			}

		case strings.HasPrefix(rawLine, "+"):
			if isDeletedFile || currentFile == "" {
				continue
			}
			added := rawLine[1:]
			trimmed := strings.TrimSpace(added)
			lineNum := newLine
			if lineNum <= 0 {
				lineNum = 1
			}
			newLine++

			if isTestFile(currentFile) {
				st := ensureTestStat(currentFile)
				st.hasDiff = true
				if !isTautologyLine(added) && !isSkippedTestLine(added) {
					st.added += countAssertions(added)
				}
			}

			if isSkippedTestLine(added) {
				findings = append(findings, BlockingFinding{
					Code:        FindingTautologyTest,
					File:        currentFile,
					Line:        lineNum,
					Message:     fmt.Sprintf("skipped test detected: %s", trimmed),
					Remediation: "remove test skip and ensure the test executes and asserts behaviour",
				})
			}

			if isTautologyLine(added) {
				findings = append(findings, BlockingFinding{
					Code:        FindingTautologyTest,
					File:        currentFile,
					Line:        lineNum,
					Message:     fmt.Sprintf("tautological assertion detected: %s", trimmed),
					Remediation: "replace tautology with a meaningful behavioural assertion",
				})
			}

			if strings.HasSuffix(currentFile, ".go") && !isTestFile(currentFile) {
				if exportedFuncRe.MatchString(trimmed) {
					flushExportedFunc()
					inExportedFunc = true
					exportedFuncLine = lineNum
					exportedFuncBodyLines = 0
					exportedFuncHasReturnNil = false
					exportedFuncHasTODO = false
					if strings.Contains(trimmed, "return nil") {
						exportedFuncHasReturnNil = true
						exportedFuncBodyLines++
					}
					if containsTODOComment(trimmed) {
						exportedFuncHasTODO = true
					}
					if strings.Contains(trimmed, "{") && strings.Contains(trimmed, "}") {
						flushExportedFunc()
					}
				} else if inExportedFunc {
					if trimmed == "}" {
						flushExportedFunc()
					} else if trimmed != "" {
						exportedFuncBodyLines++
						if trimmed == "return nil" || strings.HasPrefix(trimmed, "return nil ") || strings.HasPrefix(trimmed, "return nil//") {
							exportedFuncHasReturnNil = true
						}
						if containsTODOComment(trimmed) {
							exportedFuncHasTODO = true
						}
					}
				}
			}

		case strings.HasPrefix(rawLine, "-"):
			if currentFile == "" {
				continue
			}
			removed := rawLine[1:]
			if isTestFile(currentFile) {
				st := ensureTestStat(currentFile)
				st.hasDiff = true
				st.removed += countAssertions(removed)
			}

		default:
			if strings.HasPrefix(rawLine, " ") {
				newLine++
			}
		}
	}
	flushExportedFunc()

	for _, file := range testFileOrder {
		st := testStats[file]
		if st.hasDiff && st.removed > 0 && st.added < st.removed {
			findings = append(findings, BlockingFinding{
				Code:        FindingTautologyTest,
				File:        file,
				Line:        0,
				Message:     fmt.Sprintf("net-negative assertion count in %s (added %d, removed %d)", file, st.added, st.removed),
				Remediation: "restore or strengthen test assertions so coverage is not weakened",
			})
		}
	}

	return findings
}

func parseDiffGitTarget(line string) string {
	// Format: diff --git a/<path> b/<path>
	rest := strings.TrimPrefix(line, "diff --git ")
	idx := strings.LastIndex(rest, " b/")
	if idx >= 0 {
		return rest[idx+3:]
	}
	return ""
}

func parseHunkNewStart(line string) (int, bool) {
	// Format: @@ -a,b +c,d @@ ...
	plusIdx := strings.Index(line, "+")
	if plusIdx < 0 {
		return 0, false
	}
	rest := line[plusIdx+1:]
	endIdx := strings.IndexAny(rest, ", ")
	if endIdx < 0 {
		return 0, false
	}
	n, err := strconv.Atoi(rest[:endIdx])
	if err != nil {
		return 0, false
	}
	return n, true
}

func isSkippedTestLine(line string) bool {
	markers := []string{
		"t.Skip(",
		"t.SkipNow(",
		"t.Skipf(",
		"xit(",
		"it.skip(",
		"@pytest.mark.skip",
	}
	for _, m := range markers {
		if strings.Contains(line, m) {
			return true
		}
	}
	return false
}

func isTautologyLine(line string) bool {
	if strings.Contains(line, "assert.True(t, true)") || strings.Contains(line, "assert.True(t, true,") {
		return true
	}
	if m := assertEqualRe.FindStringSubmatch(line); len(m) == 3 {
		if strings.TrimSpace(m[1]) == strings.TrimSpace(m[2]) {
			return true
		}
	}
	compact := strings.Join(strings.Fields(line), " ")
	if strings.Contains(compact, "if false { t.Fatal") || strings.Contains(compact, "if false { t.Error") {
		return true
	}
	return false
}

func containsTODOComment(line string) bool {
	return strings.Contains(line, "// TODO") || strings.Contains(line, "//TODO")
}

func countAssertions(line string) int {
	markers := []string{
		"t.Error(",
		"t.Errorf(",
		"t.Fatal(",
		"t.Fatalf(",
		"t.Fail(",
		"t.FailNow(",
		"assert.",
		"require.",
		"expect(",
		"assert ",
	}
	count := 0
	for _, m := range markers {
		if strings.Contains(line, m) {
			count++
		}
	}
	return count
}

func isTestFile(relPath string) bool {
	p := filepath.ToSlash(strings.TrimSpace(relPath))
	base := filepath.Base(p)
	switch {
	case strings.HasSuffix(p, "_test.go"):
		return true
	case strings.HasSuffix(p, ".test.ts"), strings.HasSuffix(p, ".test.tsx"),
		strings.HasSuffix(p, ".test.js"), strings.HasSuffix(p, ".test.jsx"),
		strings.HasSuffix(p, ".spec.ts"), strings.HasSuffix(p, ".spec.tsx"),
		strings.HasSuffix(p, ".spec.js"), strings.HasSuffix(p, ".spec.jsx"):
		return true
	case strings.HasSuffix(p, "_test.py"), (strings.HasPrefix(base, "test_") && strings.HasSuffix(p, ".py")):
		return true
	case strings.HasPrefix(p, "tests/") || strings.Contains(p, "/tests/"):
		return true
	default:
		return false
	}
}

// RunRevertCheck executes the Amendment 1.5 deterministic anti-falsification
// revert check inside the detached critic worktree. When both production and
// test files changed, production files are temporarily reverted to baseSHA while
// keeping the builder's tests intact, and required_checks are executed.
func RunRevertCheck(
	ctx context.Context,
	worktreeDir string,
	baseSHA string,
	headSHA string,
	changedFiles []string,
	contract AcceptanceContract,
	enabled bool,
	timeout time.Duration,
	checkRunner func(ctx context.Context, workdir, cmdStr string, env []string) ([]byte, int, error),
) (AntiFalsificationSummary, []BlockingFinding, []EvidenceCommand, error) {
	summary := AntiFalsificationSummary{
		RevertCheckOutcome: RevertOutcomeSkipped,
	}
	if !enabled {
		return summary, nil, nil, nil
	}

	var prodFiles []string
	var testFiles []string
	for _, raw := range changedFiles {
		rel := filepath.ToSlash(strings.TrimPrefix(strings.TrimSpace(raw), "./"))
		if rel == "" || strings.HasPrefix(rel, ".flightdeck/") {
			continue
		}
		if isTestFile(rel) {
			testFiles = append(testFiles, rel)
		} else {
			prodFiles = append(prodFiles, rel)
		}
	}

	if len(prodFiles) == 0 || len(testFiles) == 0 {
		return summary, nil, nil, nil
	}

	// Always restore production files back to headSHA when returning.
	defer func() {
		_ = restoreWorktreeFilesToRef(context.Background(), worktreeDir, headSHA, prodFiles)
	}()

	if err := restoreWorktreeFilesToRef(ctx, worktreeDir, baseSHA, prodFiles); err != nil {
		return summary, nil, nil, fmt.Errorf("revert production files to %s: %w", baseSHA, err)
	}

	results, allPassed := RunChecks(ctx, contract.RequiredChecks, CheckRunOptions{
		Workdir: worktreeDir,
		Timeout: timeout,
		Runner:  checkRunner,
	})

	evidence := make([]EvidenceCommand, 0, len(results))
	buildFailed := false
	for _, r := range results {
		evidence = append(evidence, EvidenceCommand{
			Command:    r.Command + " [revert-check]",
			ExitCode:   r.ExitCode,
			DurationMs: r.DurationMs,
			Summary:    r.Summary,
		})
		if r.BuildFailed || (!r.Passed && IsBuildFailureOutput(r.Output)) {
			buildFailed = true
		}
	}

	summary.RevertCheckRan = true
	if buildFailed {
		// Amendment 1.5: compile/build failure on reverted tree indicates newly
		// added symbols; do NOT auto-pass and do NOT emit REVERT_CHECK_FAILED.
		summary.RevertCheckPassed = false
		summary.RevertCheckOutcome = RevertOutcomeInconclusiveAPIAddition
		return summary, nil, evidence, nil
	}

	if !allPassed {
		summary.RevertCheckPassed = true
		summary.RevertCheckOutcome = RevertOutcomePass
		return summary, nil, evidence, nil
	}

	summary.RevertCheckPassed = false
	summary.RevertCheckOutcome = RevertOutcomeFail
	findings := []BlockingFinding{
		{
			Code:        FindingRevertCheckFailed,
			File:        testFiles[0],
			Line:        0,
			Message:     "all required checks still pass when production files are reverted to base commit",
			Remediation: "write tests that actually fail against the unpatched production code",
		},
	}
	return summary, findings, evidence, nil
}

func restoreWorktreeFilesToRef(ctx context.Context, worktreeDir, ref string, files []string) error {
	for _, rel := range files {
		existsCmd := exec.CommandContext(ctx, "git", "-C", worktreeDir, "cat-file", "-e", fmt.Sprintf("%s:%s", ref, rel))
		if err := existsCmd.Run(); err != nil {
			// File did not exist at ref (newly added); remove it from the worktree.
			target := filepath.Join(worktreeDir, filepath.FromSlash(rel))
			if rmErr := os.Remove(target); rmErr != nil && !os.IsNotExist(rmErr) {
				return fmt.Errorf("remove added file %s: %w", rel, rmErr)
			}
			continue
		}
		coCmd := exec.CommandContext(ctx, "git", "-C", worktreeDir, "checkout", ref, "--", rel)
		if out, err := coCmd.CombinedOutput(); err != nil {
			return fmt.Errorf("git checkout %s -- %s: %w (%s)", ref, rel, err, strings.TrimSpace(string(out)))
		}
	}
	return nil
}
