package boards

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestExtractPinnedFailures(t *testing.T) {
	output := strings.Join([]string{
		"=== RUN   TestAlpha",
		"--- FAIL: TestAlpha (0.01s)",
		"    alpha_test.go:12: expected true, got false",
		"    alpha_test.go:13: extra context",
		"=== RUN   TestBeta",
		"--- PASS: TestBeta (0.00s)",
		"FAIL",
		"FAIL\texample.com/pkg/a\t0.120s",
	}, "\n")

	t.Run("includes primary and immediate error line when space allows", func(t *testing.T) {
		got := extractPinnedFailures(output, 10)
		want := []string{
			"--- FAIL: TestAlpha (0.01s)",
			"  alpha_test.go:12: expected true, got false",
			"FAIL\texample.com/pkg/a\t0.120s",
		}
		if strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Fatalf("got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	})

	t.Run("drops secondary lines before capping primary lines", func(t *testing.T) {
		got := extractPinnedFailures(output, 2)
		want := []string{
			"--- FAIL: TestAlpha (0.01s)",
			"FAIL\texample.com/pkg/a\t0.120s",
		}
		if strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Fatalf("got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	})

	t.Run("caps with more failures indicator on tiny panes", func(t *testing.T) {
		var lines []string
		for i := 1; i <= 6; i++ {
			lines = append(lines, fmt.Sprintf("--- FAIL: TestCase%d (0.00s)", i))
		}
		lines = append(lines, "FAIL\texample.com/pkg/many\t0.500s")
		got := extractPinnedFailures(strings.Join(lines, "\n"), 4)
		want := []string{
			"--- FAIL: TestCase1 (0.00s)",
			"--- FAIL: TestCase2 (0.00s)",
			"--- FAIL: TestCase3 (0.00s)",
			"... (+4 more failures)",
		}
		if strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Fatalf("got:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	})
}

func TestRenderTestBoard_PinningShortAndNarrowPanes(t *testing.T) {
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)

	// Simulate an early failure followed by 40 passing lines that would normally scroll it off.
	var outLines []string
	outLines = append(outLines,
		"=== RUN   TestEarlyFailureWithAVeryLongNameThatExceedsFortyColumns",
		"--- FAIL: TestEarlyFailureWithAVeryLongNameThatExceedsFortyColumns (0.02s)",
		"    early_test.go:42: boom in narrow pane",
		"FAIL\tgithub.com/gofastercloud/bordersquirrel/internal/bsq\t0.250s",
	)
	for i := 0; i < 40; i++ {
		outLines = append(outLines, fmt.Sprintf("ok  \texample.com/ok/pkg%02d\t0.001s", i))
	}

	rendered := RenderTestBoardWithSize(TestResult{
		Status:   "FAIL",
		Cmd:      "make test",
		LastRun:  now.Add(-5 * time.Second),
		Duration: 1500 * time.Millisecond,
		Output:   strings.Join(outLines, "\n"),
	}, now, 40, 12)

	if !strings.Contains(rendered, "\033[1;31m● FAIL\033[0m") {
		t.Fatalf("expected FAIL badge in output:\n%s", rendered)
	}
	if !strings.Contains(rendered, "── Failures ──") {
		t.Fatalf("expected Failures footer in output:\n%s", rendered)
	}
	if !strings.Contains(rendered, "--- FAIL: TestEarlyFailure") {
		t.Fatalf("expected pinned early failure name in short pane:\n%s", rendered)
	}
	if !strings.Contains(rendered, "FAIL\tgithub.com/gofastercloud/") {
		t.Fatalf("expected pinned package summary in short pane:\n%s", rendered)
	}

	// Verify footer is at the bottom and no body/pinned line exceeds 40 runes.
	lines := strings.Split(strings.TrimRight(rendered, "\n"), "\n")
	if len(lines) > 12 {
		t.Fatalf("expected rendered lines <= 12 for height=12, got %d:\n%s", len(lines), rendered)
	}
	lastLine := lines[len(lines)-1]
	if !strings.Contains(lastLine, "FAIL\t") {
		t.Fatalf("expected package FAIL summary pinned at bottom, got %q", lastLine)
	}
	for i, line := range lines[3:] { // check body + pinned lines against width=40
		if strings.Contains(line, "\033[") {
			continue
		}
		if len([]rune(line)) > 40 {
			t.Fatalf("line %d exceeds width 40 (%d runes): %q", i+3, len([]rune(line)), line)
		}
	}
}

func TestRenderTestBoard_PassingRunHasNoFailureFooter(t *testing.T) {
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	rendered := RenderTestBoardWithSize(TestResult{
		Status:   "PASS",
		Cmd:      "go test ./...",
		LastRun:  now.Add(-2 * time.Second),
		Duration: 800 * time.Millisecond,
		Output:   "ok  \texample.com/a\t0.100s\nok  \texample.com/b\t0.200s\n",
	}, now, 80, 24)

	if !strings.Contains(rendered, "\033[1;32m● PASS\033[0m") {
		t.Fatalf("expected PASS badge:\n%s", rendered)
	}
	if strings.Contains(rendered, "── Failures ──") {
		t.Fatalf("did not expect Failures footer on PASS:\n%s", rendered)
	}
	if !strings.Contains(rendered, "ok  \texample.com/b") {
		t.Fatalf("expected test output in PASS view:\n%s", rendered)
	}
}

func TestRenderTestBoard_MultiPackageFailuresAndEnvSize(t *testing.T) {
	t.Setenv("COLUMNS", "60")
	t.Setenv("LINES", "14")
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)

	output := strings.Join([]string{
		"--- FAIL: TestPkgAOne (0.01s)",
		"    a_test.go:10: err A",
		"FAIL",
		"FAIL\texample.com/mod/pkgA\t0.05s",
		"ok  \texample.com/mod/pkgOK\t0.02s",
		"--- FAIL: TestPkgBTwo (0.03s)",
		"    b_test.go:22: err B",
		"FAIL",
		"FAIL\texample.com/mod/pkgB\t0.07s",
	}, "\n")

	rendered := RenderTestBoard(TestResult{
		Status:   "FAIL",
		Cmd:      "make test",
		LastRun:  now.Add(-1 * time.Second),
		Duration: 300 * time.Millisecond,
		Output:   output,
	}, now)

	for _, want := range []string{
		"── Failures ──",
		"--- FAIL: TestPkgAOne (0.01s)",
		"FAIL\texample.com/mod/pkgA\t0.05s",
		"--- FAIL: TestPkgBTwo (0.03s)",
		"FAIL\texample.com/mod/pkgB\t0.07s",
	} {
		if !strings.Contains(rendered, want) {
			t.Fatalf("missing %q in multi-package output:\n%s", want, rendered)
		}
	}
}
