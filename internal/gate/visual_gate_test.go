package gate

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/gofastercloud/bordersquirrel/internal/acorn"
)

func TestIsUIPathAndDetectUIFiles(t *testing.T) {
	t.Parallel()
	uiPaths := []string{
		"index.html",
		"site/index.html",
		"internal/web/app.go",
		"templates/layout.tmpl",
		"src/components/Button.tsx",
		"styles/main.css",
		"src/Page.svelte",
		"src/App.vue",
		"src/Hero.astro",
	}
	for _, p := range uiPaths {
		if !IsUIPath(p) {
			t.Errorf("IsUIPath(%q) = false, want true", p)
		}
	}

	nonUIPaths := []string{
		"internal/bsq/verify_land.go",
		"README.md",
		"Makefile",
		"go.mod",
	}
	for _, p := range nonUIPaths {
		if IsUIPath(p) {
			t.Errorf("IsUIPath(%q) = true, want false", p)
		}
	}

	all := append(append([]string{}, nonUIPaths...), "site/styles.css", "web/index.html")
	got := DetectUIFiles(all)
	want := []string{"site/styles.css", "web/index.html"}
	if !slices.Equal(got, want) {
		t.Errorf("DetectUIFiles = %v, want %v", got, want)
	}
}

func TestResolveVisualMode(t *testing.T) {
	t.Parallel()
	cases := []struct {
		in      string
		want    string
		wantErr bool
	}{
		{"", "auto", false},
		{"auto", "auto", false},
		{"on", "on", false},
		{"true", "on", false},
		{"off", "off", false},
		{"false", "off", false},
		{"invalid", "", true},
	}
	for _, tc := range cases {
		got, err := ResolveVisualMode(tc.in)
		if (err != nil) != tc.wantErr {
			t.Errorf("ResolveVisualMode(%q) err=%v, wantErr=%v", tc.in, err, tc.wantErr)
			continue
		}
		if got != tc.want {
			t.Errorf("ResolveVisualMode(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestDefaultRunVisualGate_StaticBlockingAndAdvisory(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	// Bad HTML triggers BLOCKING missing-viewport-meta.
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("<html><body><p>Hi</p></body></html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := DefaultRunVisualGate(context.Background(), VisualGateOptions{
		Workdir:  dir,
		PRNumber: 264,
		LookPath: func(string) (string, error) { return "", os.ErrNotExist },
	})
	if err != nil {
		t.Fatalf("DefaultRunVisualGate error = %v", err)
	}
	if res.Passed || res.Status != "failed" || len(res.Blocking) == 0 {
		t.Fatalf("expected failed visual gate on missing viewport meta, got %+v", res)
	}

	// Fix viewport meta, keep advisory outline: none without :focus-visible.
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte(`<!doctype html><html><head><meta name="viewport" content="width=device-width,initial-scale=1"></head><body><p>Hi</p></body></html>`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "app.css"), []byte("a { outline: none; }\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	passRes, err := DefaultRunVisualGate(context.Background(), VisualGateOptions{
		Workdir:  dir,
		PRNumber: 264,
		LookPath: func(string) (string, error) { return "", os.ErrNotExist },
	})
	if err != nil {
		t.Fatalf("DefaultRunVisualGate pass case error = %v", err)
	}
	if !passRes.Passed || passRes.Status != "passed" || len(passRes.Advisories) != 1 {
		t.Fatalf("expected passed visual gate with 1 advisory, got %+v", passRes)
	}
}

func TestVerifyAndLand_VisualGateAutoTriggerAndModes(t *testing.T) {
	t.Parallel()
	newOpts := func(dir string, files []PRChangedFile, visualMode string, gh *fakeVerifyLandGH, gateCalled *bool, gateRes VisualGateResult) VerifyAndLandOptions {
		return VerifyAndLandOptions{
			Workdir:    dir,
			PRNumber:   264,
			VisualMode: visualMode,
			Getenv:     func(string) string { return "" },
			ViewPR: func(_ context.Context, _ string, pr int) (PRMetadata, error) {
				return PRMetadata{
					Number:      pr,
					Title:       "feat: ui update",
					HeadRefName: "feat/ui-update",
					HeadRefOid:  "feedface1234",
					BaseRefName: "main",
					State:       "OPEN",
					Files:       files,
				}, nil
			},
			RunCritic: func(_ context.Context, opts CriticRunOptions) (CriticRunResult, error) {
				return CriticRunResult{
					Verdict: CriticVerdict{Verdict: VerdictPass, HeadSHA: opts.HeadRef},
				}, nil
			},
			RunVisualGate: func(_ context.Context, _ VisualGateOptions) (VisualGateResult, error) {
				*gateCalled = true
				return gateRes, nil
			},
			Git: fakeVerifyLandGit{},
			GH:  gh,
			CheckRunner: func(_ context.Context, _ []string, _ CheckRunOptions) ([]CheckRunResult, bool) {
				return []CheckRunResult{{Command: "go test ./...", Passed: true}}, true
			},
		}
	}

	t.Run("non-UI PR in auto mode skips visual gate", func(t *testing.T) {
		dir := t.TempDir()
		gh := &fakeVerifyLandGH{ciStatus: MQGHChecksPassed}
		called := false
		opts := newOpts(dir, []PRChangedFile{{Path: "internal/bsq/cli.go"}}, "auto", gh, &called, VisualGateResult{})
		receipt, err := RunVerifyAndLand(context.Background(), opts)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if called {
			t.Fatalf("visual gate should not run for non-UI PR in auto mode")
		}
		if !receipt.Merged || receipt.VisualStatus != "" {
			t.Fatalf("unexpected receipt: %+v", receipt)
		}
	})

	t.Run("UI PR in auto mode with blocking visual finding fails and does not merge", func(t *testing.T) {
		dir := t.TempDir()
		gh := &fakeVerifyLandGH{ciStatus: MQGHChecksPassed}
		called := false
		opts := newOpts(dir, []PRChangedFile{{Path: "site/index.html"}}, "", gh, &called, VisualGateResult{
			Status: "failed",
			Passed: false,
			Blocking: []acorn.VerifierFinding{
				{Severity: acorn.SeverityBlocking, File: "mobile-390x844", Line: 1, Rule: "horizontal-overflow", Message: "overflow"},
			},
			Artifacts: []string{".bsq/visual-review/pr-264/mobile-390x844.png"},
		})
		receipt, err := RunVerifyAndLand(context.Background(), opts)
		if err == nil {
			t.Fatalf("expected error on blocking visual finding")
		}
		if !called {
			t.Fatalf("expected visual gate to run on UI PR")
		}
		if receipt.Status != "failed" || receipt.Stage != "visual" || receipt.VisualStatus != "failed" || receipt.Merged {
			t.Fatalf("unexpected receipt: %+v", receipt)
		}
		if len(gh.mergeCalls) != 0 {
			t.Fatalf("expected 0 merge calls on visual failure, got %d", len(gh.mergeCalls))
		}
		if len(receipt.VisualBlocking) != 1 || len(receipt.VisualArtifacts) != 1 {
			t.Fatalf("expected blocking findings and artifacts in receipt, got %+v", receipt)
		}
	})

	t.Run("UI PR with visual=off suppresses gate", func(t *testing.T) {
		dir := t.TempDir()
		gh := &fakeVerifyLandGH{ciStatus: MQGHChecksPassed}
		called := false
		opts := newOpts(dir, []PRChangedFile{{Path: "site/index.html"}}, "off", gh, &called, VisualGateResult{})
		receipt, err := RunVerifyAndLand(context.Background(), opts)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if called {
			t.Fatalf("visual gate should be suppressed when VisualMode=off")
		}
		if !receipt.Merged {
			t.Fatalf("expected merge when visual=off, got %+v", receipt)
		}
	})

	t.Run("non-UI PR with visual=on runs gate and logs advisories and skip reason", func(t *testing.T) {
		dir := t.TempDir()
		gh := &fakeVerifyLandGH{ciStatus: MQGHChecksPassed}
		called := false
		opts := newOpts(dir, []PRChangedFile{{Path: "README.md"}}, "on", gh, &called, VisualGateResult{
			Status:     "passed",
			Passed:     true,
			Skipped:    true,
			SkipReason: "playwright Python package not installed",
			Advisories: []acorn.VerifierFinding{
				{Severity: acorn.SeverityAdvisory, File: "app.css", Line: 4, Rule: "outline-none-no-focus-visible", Message: "missing :focus-visible"},
			},
			Artifacts: []string{".bsq/visual-review/pr-264/desktop-1440x900.png"},
		})
		receipt, err := RunVerifyAndLand(context.Background(), opts)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !called {
			t.Fatalf("expected visual gate to run when VisualMode=on")
		}
		if !receipt.Merged || receipt.VisualStatus != "passed" || !receipt.VisualSkipped || len(receipt.VisualAdvisories) != 1 || len(receipt.VisualArtifacts) != 1 {
			t.Fatalf("unexpected receipt: %+v", receipt)
		}
		yamlOut, fmtErr := FormatVerifyAndLandReceipt(receipt, "yaml")
		if fmtErr != nil {
			t.Fatalf("FormatVerifyAndLandReceipt error = %v", fmtErr)
		}
		for _, want := range []string{"visual_status: passed", "visual_skipped: true", "visual_skip_reason:", "visual_advisories:", "visual_artifacts:"} {
			if !strings.Contains(yamlOut, want) {
				t.Errorf("YAML receipt missing %q:\n%s", want, yamlOut)
			}
		}
	})
}
