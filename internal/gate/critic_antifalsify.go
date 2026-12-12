package gate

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

	"github.com/gofastercloud/bordersquirrel/internal/policy"
)

var (
	// assertEqualRe matches assert.Equal(t, a, b) to detect tautological self-comparisons.
	assertEqualRe  = regexp.MustCompile(`assert\.Equal\s*\(\s*[^,]+,\s*([^,]+?)\s*,\s*([^)]+?)\s*\)`)
	exportedFuncRe = regexp.MustCompile(`^func\s+(?:\([^)]+\)\s+)?[A-Z][A-Za-z0-9_]*\s*\(`)
)

// CheckPathOwnership verifies that every changed file matches at least one
// owned_paths glob, matches no forbidden_paths glob, and does not touch
// protected critic contract or verdict directories.
func CheckPathOwnership(changedFiles []string, contract AcceptanceContract) []BlockingFinding {
	var findings []BlockingFinding
	protectedGlobs := []string{".bsq/contracts/**", ".bsq/verdicts/**"}
	add := func(file, msg, rem string) {
		findings = append(findings, BlockingFinding{Code: FindingOwnershipViolation, File: file, Message: msg, Remediation: rem})
	}
	for _, rawPath := range changedFiles {
		relPath := filepath.ToSlash(strings.TrimPrefix(strings.TrimSpace(rawPath), "./"))
		if relPath == "" {
			continue
		}
		switch {
		case matchesAnyGlob(protectedGlobs, relPath):
			add(relPath, fmt.Sprintf("modified protected critic metadata path %q", relPath), "revert changes to .bsq/contracts/ and .bsq/verdicts/")
		case matchesAnyGlob(contract.ForbiddenPaths, relPath):
			add(relPath, fmt.Sprintf("modified forbidden path %q", relPath), "revert changes to forbidden_paths before re-running critic")
		case !matchesAnyGlob(contract.OwnedPaths, relPath):
			add(relPath, fmt.Sprintf("modified path %q outside contract owned_paths", relPath), "revert out-of-scope file changes or update contract owned_paths")
		}
	}
	return findings
}

func matchesAnyGlob(patterns []string, relPath string) bool {
	for _, p := range patterns {
		if policy.MatchGlob(p, relPath) {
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
	type testCounts struct {
		added, removed int
		hasDiff        bool
	}
	testStats := make(map[string]*testCounts)
	var testFileOrder []string
	var currentFile string
	newLine, isDeletedFile := 0, false
	inExportedFunc, exportedFuncLine, exportedFuncBodyLines := false, 0, 0
	exportedFuncHasReturnNil, exportedFuncHasTODO := false, false

	flushExportedFunc := func() {
		if inExportedFunc && currentFile != "" && !isTestFile(currentFile) && (exportedFuncHasTODO || (exportedFuncHasReturnNil && exportedFuncBodyLines <= 2)) {
			findings = append(findings, BlockingFinding{
				Code: FindingTautologyTest, File: currentFile, Line: exportedFuncLine,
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

	for _, rawLine := range strings.Split(diffText, "\n") {
		switch {
		case strings.HasPrefix(rawLine, "diff --git "):
			flushExportedFunc()
			currentFile, isDeletedFile, newLine = parseDiffGitTarget(rawLine), false, 0
		case strings.HasPrefix(rawLine, "+++ "):
			target := strings.TrimSpace(strings.TrimPrefix(rawLine, "+++ "))
			if target == "/dev/null" {
				isDeletedFile = true
			} else {
				currentFile, isDeletedFile = strings.TrimPrefix(target, "b/"), false
			}
		case strings.HasPrefix(rawLine, "--- "):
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
			lineNum := max(newLine, 1)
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
					Code: FindingTautologyTest, File: currentFile, Line: lineNum,
					Message:     fmt.Sprintf("skipped test detected: %s", trimmed),
					Remediation: "remove test skip and ensure the test executes and asserts behaviour",
				})
			}
			if isTautologyLine(added) {
				findings = append(findings, BlockingFinding{
					Code: FindingTautologyTest, File: currentFile, Line: lineNum,
					Message:     fmt.Sprintf("tautological assertion detected: %s", trimmed),
					Remediation: "replace tautology with a meaningful behavioural assertion",
				})
			}
			if strings.HasSuffix(currentFile, ".go") && !isTestFile(currentFile) {
				if exportedFuncRe.MatchString(trimmed) {
					flushExportedFunc()
					inExportedFunc, exportedFuncLine, exportedFuncBodyLines = true, lineNum, 0
					exportedFuncHasReturnNil = strings.Contains(trimmed, "return nil")
					if exportedFuncHasReturnNil {
						exportedFuncBodyLines++
					}
					exportedFuncHasTODO = containsTODOComment(trimmed)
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
			if currentFile != "" && isTestFile(currentFile) {
				st := ensureTestStat(currentFile)
				st.hasDiff = true
				st.removed += countAssertions(rawLine[1:])
			}
		default:
			if strings.HasPrefix(rawLine, " ") {
				newLine++
			}
		}
	}
	flushExportedFunc()

	for _, file := range testFileOrder {
		if st := testStats[file]; st.hasDiff && st.removed > 0 && st.added < st.removed {
			findings = append(findings, BlockingFinding{
				Code: FindingTautologyTest, File: file,
				Message:     fmt.Sprintf("net-negative assertion count in %s (added %d, removed %d)", file, st.added, st.removed),
				Remediation: "restore or strengthen test assertions so coverage is not weakened",
			})
		}
	}
	return findings
}

func parseDiffGitTarget(line string) string {
	rest := strings.TrimPrefix(line, "diff --git ")
	if idx := strings.LastIndex(rest, " b/"); idx >= 0 {
		return rest[idx+3:]
	}
	return ""
}

func parseHunkNewStart(line string) (int, bool) {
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
	return n, err == nil
}

func containsAny(s string, markers []string) bool {
	for _, m := range markers {
		if strings.Contains(s, m) {
			return true
		}
	}
	return false
}

func isSkippedTestLine(line string) bool {
	return containsAny(line, []string{"t.Skip(", "t.SkipNow(", "t.Skipf(", "xit(", "it.skip(", "@pytest.mark.skip"})
}

func isTautologyLine(line string) bool {
	if strings.Contains(line, "assert.True(t, true)") || strings.Contains(line, "assert.True(t, true,") {
		return true
	}
	if m := assertEqualRe.FindStringSubmatch(line); len(m) == 3 && strings.TrimSpace(m[1]) == strings.TrimSpace(m[2]) {
		return true
	}
	compact := strings.Join(strings.Fields(line), " ")
	return strings.Contains(compact, "if false { t.Fatal") || strings.Contains(compact, "if false { t.Error")
}

func containsTODOComment(line string) bool {
	return strings.Contains(line, "// TODO") || strings.Contains(line, "//TODO")
}

func countAssertions(line string) int {
	markers := []string{"t.Error(", "t.Errorf(", "t.Fatal(", "t.Fatalf(", "t.Fail(", "t.FailNow(", "assert.", "require.", "expect(", "assert "}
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
	for _, suf := range []string{"_test.go", ".test.ts", ".test.tsx", ".test.js", ".test.jsx", ".spec.ts", ".spec.tsx", ".spec.js", ".spec.jsx", "_test.py"} {
		if strings.HasSuffix(p, suf) {
			return true
		}
	}
	return (strings.HasPrefix(base, "test_") && strings.HasSuffix(p, ".py")) || strings.HasPrefix(p, "tests/") || strings.Contains(p, "/tests/")
}

// RunRevertCheck executes the Amendment 1.5 deterministic anti-falsification
// revert check inside the detached critic worktree. When both production and
// test files changed, production files are temporarily reverted to baseSHA while
// keeping the builder's tests intact, and required_checks are executed.
func RunRevertCheck(
	ctx context.Context,
	worktreeDir, baseSHA, headSHA string,
	changedFiles []string,
	contract AcceptanceContract,
	enabled bool,
	timeout time.Duration,
	checkRunner func(ctx context.Context, workdir, cmdStr string, env []string) ([]byte, int, error),
) (AntiFalsificationSummary, []BlockingFinding, []EvidenceCommand, error) {
	summary := AntiFalsificationSummary{RevertCheckOutcome: RevertOutcomeSkipped}
	if !enabled {
		return summary, nil, nil, nil
	}
	var prodFiles, testFiles []string
	for _, raw := range changedFiles {
		rel := filepath.ToSlash(strings.TrimPrefix(strings.TrimSpace(raw), "./"))
		if rel == "" || strings.HasPrefix(rel, ".bsq/") {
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
	defer func() { _ = restoreWorktreeFilesToRef(context.Background(), worktreeDir, headSHA, prodFiles) }()
	if err := restoreWorktreeFilesToRef(ctx, worktreeDir, baseSHA, prodFiles); err != nil {
		return summary, nil, nil, fmt.Errorf("revert production files to %s: %w", baseSHA, err)
	}

	results, allPassed := RunChecks(ctx, contract.RequiredChecks, CheckRunOptions{Workdir: worktreeDir, Timeout: timeout, Runner: checkRunner})
	evidence := make([]EvidenceCommand, 0, len(results))
	buildFailed := false
	for _, r := range results {
		evidence = append(evidence, EvidenceCommand{Command: r.Command + " [revert-check]", ExitCode: r.ExitCode, DurationMs: r.DurationMs, Summary: r.Summary})
		if r.BuildFailed || (!r.Passed && IsBuildFailureOutput(r.Output)) {
			buildFailed = true
		}
	}
	summary.RevertCheckRan = true
	if buildFailed {
		// Amendment 1.5: compile/build failure on reverted tree indicates newly added symbols.
		summary.RevertCheckOutcome = RevertOutcomeInconclusiveAPIAddition
		return summary, nil, evidence, nil
	}
	if !allPassed {
		summary.RevertCheckPassed, summary.RevertCheckOutcome = true, RevertOutcomePass
		return summary, nil, evidence, nil
	}
	summary.RevertCheckOutcome = RevertOutcomeFail
	return summary, []BlockingFinding{{
		Code: FindingRevertCheckFailed, File: testFiles[0],
		Message:     "all required checks still pass when production files are reverted to base commit",
		Remediation: "write tests that actually fail against the unpatched production code",
	}}, evidence, nil
}

func restoreWorktreeFilesToRef(ctx context.Context, worktreeDir, ref string, files []string) error {
	for _, rel := range files {
		if err := exec.CommandContext(ctx, "git", "-C", worktreeDir, "cat-file", "-e", fmt.Sprintf("%s:%s", ref, rel)).Run(); err != nil {
			target := filepath.Join(worktreeDir, filepath.FromSlash(rel))
			if rmErr := os.Remove(target); rmErr != nil && !os.IsNotExist(rmErr) {
				return fmt.Errorf("remove added file %s: %w", rel, rmErr)
			}
			continue
		}
		if out, err := exec.CommandContext(ctx, "git", "-C", worktreeDir, "checkout", ref, "--", rel).CombinedOutput(); err != nil {
			return fmt.Errorf("git checkout %s -- %s: %w (%s)", ref, rel, err, strings.TrimSpace(string(out)))
		}
	}
	return nil
}
