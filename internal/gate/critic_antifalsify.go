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
	assertEqualRe  = regexp.MustCompile(`assert\.Equal\s*\(\s*[^,]+,\s*([^,]+?)\s*,\s*([^)]+?)\s*\)`)
	exportedFuncRe = regexp.MustCompile(`^func\s+(?:\([^)]+\)\s+)?[A-Z][A-Za-z0-9_]*\s*\(`)
)

// CheckPathOwnership verifies that changed files match owned_paths and avoid forbidden/protected paths.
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

// ScanDiffAntiFalsification parses a unified diff and flags skipped tests, tautologies,
// net-negative assertion counts in modified test files, and stubbed exported Go handlers.
func ScanDiffAntiFalsification(diffText string) []BlockingFinding {
	var findings []BlockingFinding
	addTautology := func(file string, line int, msg, rem string) {
		findings = append(findings, BlockingFinding{Code: FindingTautologyTest, File: file, Line: line, Message: msg, Remediation: rem})
	}
	type testCounts struct {
		added, removed int
		hasDiff        bool
	}
	testStats, testFileOrder := make(map[string]*testCounts), []string(nil)
	ensureTestStat := func(file string) *testCounts {
		st, ok := testStats[file]
		if !ok {
			st = &testCounts{}
			testStats[file], testFileOrder = st, append(testFileOrder, file)
		}
		return st
	}

	var currentFile string
	newLine, isDeletedFile := 0, false
	inExp, expLine, expBodyLines, expRetNil, expTODO := false, 0, 0, false, false
	flushExp := func() {
		if inExp && currentFile != "" && !isTestFile(currentFile) && (expTODO || (expRetNil && expBodyLines <= 2)) {
			addTautology(currentFile, expLine, "stubbed exported function or handler detected in diff", "implement the exported function body instead of leaving a stub or TODO")
		}
		inExp = false
	}

	for _, rawLine := range strings.Split(diffText, "\n") {
		switch {
		case strings.HasPrefix(rawLine, "diff --git "):
			flushExp()
			currentFile, isDeletedFile, newLine = parseDiffGitTarget(rawLine), false, 0
		case strings.HasPrefix(rawLine, "+++ "):
			if target := strings.TrimSpace(strings.TrimPrefix(rawLine, "+++ ")); target == "/dev/null" {
				isDeletedFile = true
			} else {
				currentFile, isDeletedFile = strings.TrimPrefix(target, "b/"), false
			}
		case strings.HasPrefix(rawLine, "--- "):
		case strings.HasPrefix(rawLine, "@@ "):
			flushExp()
			if parsed, ok := parseHunkNewStart(rawLine); ok {
				newLine = parsed
			}
		case strings.HasPrefix(rawLine, "+"):
			if isDeletedFile || currentFile == "" {
				continue
			}
			added, lineNum := rawLine[1:], max(newLine, 1)
			trimmed := strings.TrimSpace(added)
			newLine++
			if isTestFile(currentFile) {
				st := ensureTestStat(currentFile)
				st.hasDiff = true
				if !isTautologyLine(added) && !isSkippedTestLine(added) {
					st.added += countAssertions(added)
				}
			}
			if isSkippedTestLine(added) {
				addTautology(currentFile, lineNum, "skipped test detected: "+trimmed, "remove test skip and ensure the test executes and asserts behaviour")
			}
			if isTautologyLine(added) {
				addTautology(currentFile, lineNum, "tautological assertion detected: "+trimmed, "replace tautology with a meaningful behavioural assertion")
			}
			if strings.HasSuffix(currentFile, ".go") && !isTestFile(currentFile) {
				if exportedFuncRe.MatchString(trimmed) {
					flushExp()
					inExp, expLine, expBodyLines = true, lineNum, 0
					expRetNil = strings.Contains(trimmed, "return nil")
					if expRetNil {
						expBodyLines++
					}
					expTODO = containsTODOComment(trimmed)
					if strings.Contains(trimmed, "{") && strings.Contains(trimmed, "}") {
						flushExp()
					}
				} else if inExp {
					if trimmed == "}" {
						flushExp()
					} else if trimmed != "" {
						expBodyLines++
						if trimmed == "return nil" || strings.HasPrefix(trimmed, "return nil ") || strings.HasPrefix(trimmed, "return nil//") {
							expRetNil = true
						}
						if containsTODOComment(trimmed) {
							expTODO = true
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
	flushExp()
	for _, file := range testFileOrder {
		if st := testStats[file]; st.hasDiff && st.removed > 0 && st.added < st.removed {
			addTautology(file, 0, fmt.Sprintf("net-negative assertion count in %s (added %d, removed %d)", file, st.added, st.removed), "restore or strengthen test assertions so coverage is not weakened")
		}
	}
	return findings
}

func parseDiffGitTarget(line string) string {
	if rest := strings.TrimPrefix(line, "diff --git "); true {
		if idx := strings.LastIndex(rest, " b/"); idx >= 0 {
			return rest[idx+3:]
		}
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

func isSkippedTestLine(line string) bool {
	for _, m := range []string{"t.Skip(", "t.SkipNow(", "t.Skipf(", "xit(", "it.skip(", "@pytest.mark.skip"} {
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
	count := 0
	for _, m := range []string{"t.Error(", "t.Errorf(", "t.Fatal(", "t.Fatalf(", "t.Fail(", "t.FailNow(", "assert.", "require.", "expect(", "assert "} {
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

// RunRevertCheck executes the Amendment 1.5 deterministic anti-falsification revert check.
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
