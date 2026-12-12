package policy

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
)

func testBuilderGrant(wt string) *WorktreeGrant {
	return &WorktreeGrant{
		Role:         RoleBuilder,
		WorktreeRoot: wt,
		AllowedGlobs: []string{"internal/**"},
	}
}

func TestEnforcementGuards_RoleSeparationAndCriticMergeGate(t *testing.T) {
	wt := t.TempDir()

	// Builders and Critics can never run gh pr merge or bsq gh pr merge.
	for _, role := range []string{RoleBuilder, RoleCritic} {
		for _, cmd := range []string{"gh pr merge 42 --squash", "bsq gh pr merge 42 --squash"} {
			req := PolicyRequest{
				Role:     role,
				Grant:    testBuilderGrant(wt),
				Cwd:      wt,
				ToolName: "run_command",
				Args:     map[string]any{"CommandLine": cmd},
			}
			if role == RoleCritic {
				req.Grant = nil
			}
			if dec := EvaluatePolicy(req); dec.Allowed {
				t.Fatalf("role %s must not be allowed to run %q", role, cmd)
			}
		}
	}

	// RoleCTO: blocked when bsq/critic status is failure or pending or required-missing.
	for _, tc := range []struct {
		name string
		req  PolicyRequest
		want bool
	}{
		{
			name: "critic failure blocks merge",
			req: PolicyRequest{
				Role:         RoleCTO,
				Cwd:          wt,
				MergePolicy:  string(bsq.MergePolicyAuto),
				CriticStatus: "failure",
				ToolName:     "run_command",
				Args:         map[string]any{"CommandLine": "bsq gh pr merge 42 --squash"},
			},
			want: false,
		},
		{
			name: "critic pending blocks merge",
			req: PolicyRequest{
				Role:         RoleCTO,
				Cwd:          wt,
				MergePolicy:  string(bsq.MergePolicyAuto),
				CriticStatus: "pending",
				ToolName:     "run_command",
				Args:         map[string]any{"CommandLine": "gh pr merge 42 --squash"},
			},
			want: false,
		},
		{
			name: "require critic status missing blocks merge",
			req: PolicyRequest{
				Role:                RoleCTO,
				Cwd:                 wt,
				MergePolicy:         string(bsq.MergePolicyAuto),
				RequireCriticStatus: true,
				ToolName:            "run_command",
				Args:                map[string]any{"CommandLine": "gh pr merge 42 --squash"},
			},
			want: false,
		},
		{
			name: "head_sha mismatch blocks merge",
			req: PolicyRequest{
				Role:          RoleCTO,
				Cwd:           wt,
				MergePolicy:   string(bsq.MergePolicyAuto),
				CriticStatus:  "success",
				CriticHeadSHA: "aaaa1111",
				PRHeadSHA:     "bbbb2222",
				ToolName:      "run_command",
				Args:          map[string]any{"CommandLine": "gh pr merge 42 --squash"},
			},
			want: false,
		},
		{
			name: "critic success and matching sha allows merge",
			req: PolicyRequest{
				Role:          RoleCTO,
				Cwd:           wt,
				MergePolicy:   string(bsq.MergePolicyAuto),
				CriticStatus:  "success",
				CriticHeadSHA: "aaaa1111",
				PRHeadSHA:     "aaaa1111",
				ToolName:      "run_command",
				Args:          map[string]any{"CommandLine": "bsq gh pr merge 42 --squash"},
			},
			want: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dec := EvaluatePolicy(tc.req)
			if dec.Allowed != tc.want {
				t.Fatalf("got Allowed=%v (%s), want %v", dec.Allowed, dec.Reason, tc.want)
			}
		})
	}

	// Local FAIL verdict receipt in .bsq/verdicts/ blocks gh pr merge for that PR.
	verdictsDir := bsq.ResolveRepoStatePath(wt, "verdicts")
	if err := os.MkdirAll(verdictsDir, 0o755); err != nil {
		t.Fatalf("mkdir verdicts: %v", err)
	}
	if err := os.WriteFile(filepath.Join(verdictsDir, "pr-77-attempt-1.json"), []byte(`{"verdict":"FAIL"}`), 0o644); err != nil {
		t.Fatalf("write verdict: %v", err)
	}
	dec := EvaluatePolicy(PolicyRequest{
		Role:        RoleCTO,
		Cwd:         wt,
		MergePolicy: string(bsq.MergePolicyAuto),
		ToolName:    "run_command",
		Args:        map[string]any{"CommandLine": "gh pr merge 77 --squash"},
	})
	if dec.Allowed {
		t.Fatal("expected local FAIL verdict for PR #77 to block gh pr merge")
	}

	// Prefix isolation: pr-376-attempt-1.json (FAIL) must NOT block PR #37.
	if err := os.WriteFile(filepath.Join(verdictsDir, "pr-376-attempt-1.json"), []byte(`{"verdict":"FAIL"}`), 0o644); err != nil {
		t.Fatalf("write pr-376 verdict: %v", err)
	}
	if dec := EvaluatePolicy(PolicyRequest{
		Role:        RoleCTO,
		Cwd:         wt,
		MergePolicy: string(bsq.MergePolicyAuto),
		ToolName:    "run_command",
		Args:        map[string]any{"CommandLine": "gh pr merge 37 --squash"},
	}); !dec.Allowed {
		t.Fatalf("PR #37 must not be blocked by pr-376 verdict: %s", dec.Reason)
	}

	// Integer attempt ordering: attempt-10 (PASS) beats attempt-2 (FAIL).
	if err := os.WriteFile(filepath.Join(verdictsDir, "pr-37-attempt-2.json"), []byte(`{"verdict":"FAIL"}`), 0o644); err != nil {
		t.Fatalf("write pr-37 attempt 2: %v", err)
	}
	if err := os.WriteFile(filepath.Join(verdictsDir, "pr-37-attempt-10.json"), []byte(`{"verdict":"PASS"}`), 0o644); err != nil {
		t.Fatalf("write pr-37 attempt 10: %v", err)
	}
	if dec := EvaluatePolicy(PolicyRequest{
		Role:        RoleCTO,
		Cwd:         wt,
		MergePolicy: string(bsq.MergePolicyAuto),
		ToolName:    "run_command",
		Args:        map[string]any{"CommandLine": "gh pr merge 37 --squash"},
	}); !dec.Allowed {
		t.Fatalf("expected attempt-10 PASS to supersede attempt-2 FAIL for PR #37, got: %s", dec.Reason)
	}
}

func TestEnforcementGuards_CTOLeanGuard(t *testing.T) {
	wt := t.TempDir()
	denied := []struct {
		cmd          string
		wantRedirect string
	}{
		{"gh pr diff 42", "bsq review --mode critic"},
		{"bsq gh pr diff 42", "bsq review --mode critic"},
		{"git diff main..HEAD", "bsq review --mode critic"},
		{"go test ./...", "qa-builder"},
		{"make test", "qa-builder"},
	}
	for _, tc := range denied {
		dec := EvaluatePolicy(PolicyRequest{
			Role:     RoleCTO,
			Cwd:      wt,
			ToolName: "run_command",
			Args:     map[string]any{"CommandLine": tc.cmd},
		})
		if dec.Allowed {
			t.Fatalf("expected CTO command %q to be denied", tc.cmd)
		}
		if !strings.Contains(dec.Reason, tc.wantRedirect) {
			t.Fatalf("expected CTO denial for %q to mention %q, got %q", tc.cmd, tc.wantRedirect, dec.Reason)
		}
	}

	// Allowed lean CTO commands.
	for _, cmd := range []string{"bsq review --mode critic", "bsq review land 42", "git status"} {
		dec := EvaluatePolicy(PolicyRequest{
			Role:     RoleCTO,
			Cwd:      wt,
			ToolName: "run_command",
			Args:     map[string]any{"CommandLine": cmd},
		})
		if !dec.Allowed {
			t.Fatalf("expected CTO command %q to be allowed, got %s", cmd, dec.Reason)
		}
	}
}

func TestEnforcementGuards_ParallelBuilderCap(t *testing.T) {
	wt := t.TempDir()

	// At cap (2 active, max 2): spawning a builder is denied.
	dec := EvaluatePolicy(PolicyRequest{
		Role:                RoleCTO,
		Cwd:                 wt,
		ToolName:            "swarm",
		Args:                map[string]any{"action": "add", "name": "builder-3"},
		ActiveBuilders:      2,
		MaxParallelBuilders: 2,
	})
	if dec.Allowed {
		t.Fatal("expected builder spawn at cap 2/2 to be denied")
	}

	// Below cap (1 active, max 2): spawning a single builder is allowed.
	dec = EvaluatePolicy(PolicyRequest{
		Role:                RoleCTO,
		Cwd:                 wt,
		ToolName:            "swarm",
		Args:                map[string]any{"action": "add", "name": "builder-2"},
		ActiveBuilders:      1,
		MaxParallelBuilders: 2,
	})
	if !dec.Allowed {
		t.Fatalf("expected builder spawn below cap 1/2 to be allowed, got %s", dec.Reason)
	}

	// Batch spawn exceeding cap (1 active + 3 tasks > 2): denied.
	dec = EvaluatePolicy(PolicyRequest{
		Role:                RoleCTO,
		Cwd:                 wt,
		ToolName:            "swarm",
		Args:                map[string]any{"action": "add", "name": "builder", "tasks": []any{"a", "b", "c"}},
		ActiveBuilders:      1,
		MaxParallelBuilders: 2,
	})
	if dec.Allowed {
		t.Fatal("expected sharded builder spawn exceeding cap to be denied")
	}

	// Critics are not counted as builders and remain allowed at builder cap.
	dec = EvaluatePolicy(PolicyRequest{
		Role:                RoleCTO,
		Cwd:                 wt,
		ToolName:            "swarm",
		Args:                map[string]any{"action": "add", "name": "critic-1"},
		ActiveBuilders:      2,
		MaxParallelBuilders: 2,
	})
	if !dec.Allowed {
		t.Fatalf("expected critic spawn at builder cap to be allowed, got %s", dec.Reason)
	}
}

func TestEnforcementGuards_DeleteBranchAndPRSize(t *testing.T) {
	wt := t.TempDir()

	for _, cmd := range []string{
		"gh pr merge 42 --squash --delete-branch",
		"bsq gh pr merge 42 --squash -d",
		"gh pr merge 42 --delete-branch=true",
	} {
		dec := EvaluatePolicy(PolicyRequest{
			Role:        RoleCTO,
			Cwd:         wt,
			MergePolicy: string(bsq.MergePolicyAuto),
			ToolName:    "run_command",
			Args:        map[string]any{"CommandLine": cmd},
		})
		if dec.Allowed {
			t.Fatalf("expected %q to be denied (--delete-branch worktree protection)", cmd)
		}
	}

	// Oversized PR blocked unless AllowLargePR is set.
	dec := EvaluatePolicy(PolicyRequest{
		Role:       RoleBuilder,
		Grant:      testBuilderGrant(wt),
		Cwd:        wt,
		ToolName:   "run_command",
		Args:       map[string]any{"CommandLine": `bsq gh pr create --title "feat: big" --body "test"`},
		PRLines:    650,
		MaxPRLines: 500,
	})
	if dec.Allowed {
		t.Fatal("expected oversized PR (650 > 500) to be denied")
	}

	dec = EvaluatePolicy(PolicyRequest{
		Role:         RoleBuilder,
		Grant:        testBuilderGrant(wt),
		Cwd:          wt,
		ToolName:     "run_command",
		Args:         map[string]any{"CommandLine": `bsq gh pr create --title "feat: big" --body "test"`},
		PRLines:      650,
		MaxPRLines:   500,
		AllowLargePR: true,
	})
	if !dec.Allowed {
		t.Fatalf("expected oversized PR with AllowLargePR=true to be allowed, got %s", dec.Reason)
	}
}

func TestEnforcementGuards_BuilderEfficiencyNudge(t *testing.T) {
	wt := t.TempDir()
	grant := testBuilderGrant(wt)

	denied := []struct {
		cmd          string
		wantRedirect string
	}{
		{"grep -rn EvaluatePolicy .", "bsq lsp"},
		{"grep -R foo", "bsq lsp"},
		{"find . -name '*.go'", "bsq repomap"},
		{"cat internal/policy/policy.go", "read_file"},
	}
	for _, tc := range denied {
		dec := EvaluatePolicy(PolicyRequest{
			Role:     RoleBuilder,
			Grant:    grant,
			Cwd:      wt,
			ToolName: "run_command",
			Args:     map[string]any{"CommandLine": tc.cmd},
		})
		if dec.Allowed {
			t.Fatalf("expected builder command %q to be denied", tc.cmd)
		}
		if !strings.Contains(dec.Reason, tc.wantRedirect) {
			t.Fatalf("expected builder denial for %q to mention %q, got %q", tc.cmd, tc.wantRedirect, dec.Reason)
		}
	}

	// Allowed: bounded find -maxdepth 1, targeted grep without -r, cat heredoc to owned path.
	allowed := []string{
		"find internal/policy -maxdepth 1 -name '*.go'",
		"grep -n EvaluatePolicy internal/policy/policy.go",
		"cat <<'EOF' > internal/policy/note.txt\nhello\nEOF",
	}
	for _, cmd := range allowed {
		dec := EvaluatePolicy(PolicyRequest{
			Role:     RoleBuilder,
			Grant:    grant,
			Cwd:      wt,
			ToolName: "run_command",
			Args:     map[string]any{"CommandLine": cmd},
		})
		if !dec.Allowed {
			t.Fatalf("expected builder command %q to be allowed, got %s", cmd, dec.Reason)
		}
	}
}

func TestEnforcementGuards_PublicRepoPrivacyFailClosed(t *testing.T) {
	wt := t.TempDir()
	xdgCfg := t.TempDir()
	projectsDir := filepath.Join(xdgCfg, "bsq", "projects")
	if err := os.MkdirAll(projectsDir, 0o755); err != nil {
		t.Fatalf("mkdir projects: %v", err)
	}
	envContent := "BSQ_PRIVATE_REPOS=acme/secret-internal-repo\nBSQ_REPOS=acme/public-repo,acme/other-private-repo\n"
	if err := os.WriteFile(filepath.Join(projectsDir, "alpha.env"), []byte(envContent), 0o644); err != nil {
		t.Fatalf("write project env: %v", err)
	}

	grant := testBuilderGrant(wt)
	leaks := []struct {
		name string
		cmd  string
	}{
		{"users path", `bsq gh pr create --title "fix: bug" --body "see /Users/alice/work/file.go"`},
		{"home path", `gh issue create -R acme/public-repo --title "bug" --body "found in /home/bob/src"`},
		{"local hostname", `gh pr comment 12 --body "tested on my-laptop.local"`},
		{"personal hostname", `gh pr create --title "fix" --body "ran on build-box-01"`},
		{"sibling private repo from env", `bsq gh issue create -R acme/public-repo --title "sync" --body "mirrors acme/secret-internal-repo"`},
		{"sibling repo from BSQ_REPOS", `gh pr create -R acme/public-repo --title "sync" --body "see acme/other-private-repo#5"`},
	}
	for _, tc := range leaks {
		t.Run(tc.name, func(t *testing.T) {
			dec := EvaluatePolicy(PolicyRequest{
				Role:              RoleBuilder,
				Grant:             grant,
				Cwd:               wt,
				XDGConfigHome:     xdgCfg,
				PersonalHostnames: []string{"build-box-01"},
				ToolName:          "run_command",
				Args:              map[string]any{"CommandLine": tc.cmd},
			})
			if dec.Allowed {
				t.Fatalf("expected privacy guardrail to block %q", tc.cmd)
			}
		})
	}

	// Known private repo bypasses public-repo leak block.
	dec := EvaluatePolicy(PolicyRequest{
		Role:              RoleBuilder,
		Grant:             grant,
		Cwd:               wt,
		XDGConfigHome:     xdgCfg,
		TargetRepoPrivate: true,
		ToolName:          "run_command",
		Args:              map[string]any{"CommandLine": `bsq gh pr create --title "fix" --body "path /Users/alice/work"`},
	})
	if !dec.Allowed {
		t.Fatalf("expected private repo target to allow local context, got %s", dec.Reason)
	}

	// Clean public repo payload is allowed.
	dec = EvaluatePolicy(PolicyRequest{
		Role:              RoleBuilder,
		Grant:             grant,
		Cwd:               wt,
		XDGConfigHome:     xdgCfg,
		PersonalHostnames: []string{"build-box-01"},
		ToolName:          "run_command",
		Args:              map[string]any{"CommandLine": `bsq gh pr create -R acme/public-repo --title "fix: guard" --body "Adds unit tests."`},
	})
	if !dec.Allowed {
		t.Fatalf("expected clean public PR create to be allowed, got %s", dec.Reason)
	}

	// --body-file=<path> and -F=<path> (= attached forms) are scanned for leaks.
	leakBody := filepath.Join(wt, "body.md")
	if err := os.WriteFile(leakBody, []byte("debug log from /Users/alice/work/repo"), 0o644); err != nil {
		t.Fatalf("write leak body file: %v", err)
	}
	for _, flag := range []string{"--body-file=" + leakBody, "-F=" + leakBody} {
		dec := EvaluatePolicy(PolicyRequest{
			Role:     RoleBuilder,
			Grant:    grant,
			Cwd:      wt,
			ToolName: "run_command",
			Args:     map[string]any{"CommandLine": `gh pr create -R acme/public-repo --title "fix: file" ` + flag},
		})
		if dec.Allowed {
			t.Fatalf("expected privacy guardrail to block %s", flag)
		}
	}
}

func TestEnforcementGuards_LatencyUnder15ms(t *testing.T) {
	wt := t.TempDir()
	grant := testBuilderGrant(wt)
	req := PolicyRequest{
		Role:              RoleBuilder,
		Grant:             grant,
		Cwd:               wt,
		ToolName:          "run_command",
		Args:              map[string]any{"CommandLine": `bsq gh pr create -R acme/public-repo --title "fix: fast" --body "clean payload"`},
		PrivateRepos:      []string{"acme/secret-internal-repo"},
		PersonalHostnames: []string{"build-box-01"},
		PRLines:           120,
		MaxPRLines:        500,
	}
	act := NormaliseToolCall(req.ToolName, req.Args)
	prog, err := LexShell(act.Command)
	if err != nil {
		t.Fatalf("LexShell: %v", err)
	}
	start := time.Now()
	const iterations = 100
	for i := 0; i < iterations; i++ {
		if dec := evaluateEnforcementGuards(req, act, &prog); !dec.Allowed {
			t.Fatalf("unexpected denial: %s", dec.Reason)
		}
	}
	avg := time.Since(start) / iterations
	if avg > 15*time.Millisecond {
		t.Fatalf("average enforcement guard latency %v exceeds 15ms budget", avg)
	}
}
