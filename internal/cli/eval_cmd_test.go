package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gofastercloud/bordersquirrel/internal/eval"
	"github.com/gofastercloud/bordersquirrel/internal/telemetry"
)

func TestRunEvalCmd_JSONAndText(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := runEvalCmd([]string{"--json"}, "v1.2.3", &stdout, &stderr)
	if code != 0 {
		t.Fatalf("exit=%d stderr=%s", code, stderr.String())
	}

	var got eval.Report
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal json: %v\nraw:\n%s", err, stdout.String())
	}
	if got.SchemaVersion != eval.SchemaVersion {
		t.Fatalf("schema_version=%d, want %d", got.SchemaVersion, eval.SchemaVersion)
	}
	if got.Version != "v1.2.3" || got.GeneratedAt == "" {
		t.Fatalf("unexpected header: version=%q generated_at=%q", got.Version, got.GeneratedAt)
	}
	if len(got.Tasks) != 5 {
		t.Fatalf("tasks=%d, want 5", len(got.Tasks))
	}
	if got.Summary.PassedTasks != 5 || got.Summary.TotalTasks != 5 {
		t.Fatalf("unexpected summary: %+v", got.Summary)
	}

	// Default human-readable table output.
	stdout.Reset()
	stderr.Reset()
	code = runEvalCmd(nil, "v1.2.3", &stdout, &stderr)
	if code != 0 {
		t.Fatalf("text exit=%d stderr=%s", code, stderr.String())
	}
	out := stdout.String()
	for _, want := range []string{"repomap-prefix", "lsp-navigation", "transcript-rollup", "critic-gate", "acorn-governance", "5 / 5"} {
		if !strings.Contains(out, want) {
			t.Fatalf("text output missing %q:\n%s", want, out)
		}
	}
}

func TestRunEvalCmd_SaveAndBaselineRoundTrip(t *testing.T) {
	savePath := filepath.Join(t.TempDir(), "out", "baseline.json")

	var stdout, stderr bytes.Buffer
	code := runEvalCmd([]string{"--save", savePath, "--json"}, "v1.0.0", &stdout, &stderr)
	if code != 0 {
		t.Fatalf("save exit=%d stderr=%s", code, stderr.String())
	}

	// Modify saved baseline slightly to verify exact delta computation.
	raw, err := os.ReadFile(savePath)
	if err != nil {
		t.Fatalf("read saved baseline: %v", err)
	}
	var saved eval.Report
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatalf("unmarshal saved baseline: %v", err)
	}
	saved.Summary.TokensPerPR += 500
	saved.Summary.CacheHitPct -= 5
	if err := eval.SaveReport(savePath, saved); err != nil {
		t.Fatalf("rewrite baseline: %v", err)
	}

	stdout.Reset()
	stderr.Reset()
	code = runEvalCmd([]string{"--baseline", savePath, "--json"}, "v1.1.0", &stdout, &stderr)
	if code != 0 {
		t.Fatalf("baseline exit=%d stderr=%s", code, stderr.String())
	}

	var cur eval.Report
	if err := json.Unmarshal(stdout.Bytes(), &cur); err != nil {
		t.Fatalf("unmarshal current: %v", err)
	}
	if cur.Delta == nil {
		t.Fatal("expected non-nil delta")
	}
	if cur.Delta.TokensPerPR != -500 {
		t.Fatalf("delta TokensPerPR=%.2f, want -500", cur.Delta.TokensPerPR)
	}
	if cur.Delta.CacheHitPct != 5 {
		t.Fatalf("delta CacheHitPct=%.2f, want 5", cur.Delta.CacheHitPct)
	}
}

func TestRunEvalCmd_TaskFilterAndErrors(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := runEvalCmd([]string{"--task", "critic-gate", "--json"}, "v1.0.0", &stdout, &stderr)
	if code != 0 {
		t.Fatalf("single task exit=%d stderr=%s", code, stderr.String())
	}
	var got eval.Report
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	if len(got.Tasks) != 1 || got.Tasks[0].ID != "critic-gate" {
		t.Fatalf("unexpected filtered tasks: %+v", got.Tasks)
	}

	cases := [][]string{
		{"--task", "unknown-task"},
		{"--no-such-flag"},
		{"extra-positional"},
		{"--baseline", filepath.Join(t.TempDir(), "missing.json")},
	}
	for _, args := range cases {
		stdout.Reset()
		stderr.Reset()
		if c := runEvalCmd(args, "v1.0.0", &stdout, &stderr); c == 0 {
			t.Fatalf("expected non-zero exit for args %v", args)
		}
	}
}

func TestRunEvalCmd_SaveBaselineAndCompareGate(t *testing.T) {
	basePath := filepath.Join(t.TempDir(), ".bsq", "eval-baseline.json")

	var stdout, stderr bytes.Buffer
	code := runEvalCmd([]string{"--save-baseline", basePath, "--branch", "main", "--json"}, "v1.3.0", &stdout, &stderr)
	if code != 0 {
		t.Fatalf("save-baseline exit=%d stderr=%s", code, stderr.String())
	}

	snap, err := telemetry.LoadBaselineSnapshot(basePath)
	if err != nil {
		t.Fatalf("LoadBaselineSnapshot: %v", err)
	}
	if snap.Release != "v1.3.0" || snap.Branch != "main" || snap.EvalSummary == nil {
		t.Fatalf("unexpected saved baseline snapshot: %+v", snap)
	}

	// Compare with identical metrics -> pass, no regression.
	stdout.Reset()
	stderr.Reset()
	code = runEvalCmd([]string{"--compare", basePath, "--fail-on-regression"}, "v1.4.0", &stdout, &stderr)
	if code != 0 {
		t.Fatalf("compare identical exit=%d stderr=%s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "Regressions: none detected") {
		t.Fatalf("expected clean compare output, got:\n%s", stdout.String())
	}

	// Simulate a baseline with much lower token burn and higher cache hit so current regresses.
	snap.EvalSummary.TokensPerPR = 1000
	snap.EvalSummary.CacheHitPct = 99.0
	if err := telemetry.SaveBaselineSnapshot(basePath, snap); err != nil {
		t.Fatalf("rewrite baseline snapshot: %v", err)
	}

	stdout.Reset()
	stderr.Reset()
	code = runEvalCmd([]string{"--compare=" + basePath, "--fail-on-regression", "--json"}, "v1.4.0", &stdout, &stderr)
	if code != 1 {
		t.Fatalf("expected exit 1 on regression with --fail-on-regression, got %d", code)
	}
	var got eval.Report
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal regression json: %v", err)
	}
	if got.BaselineDiff == nil || !got.BaselineDiff.HasRegression {
		t.Fatalf("expected BaselineDiff.HasRegression=true, got %+v", got.BaselineDiff)
	}
}
