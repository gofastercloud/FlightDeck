package policy

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
)

func TestPolicyNormaliseToolCallDualAdapter(t *testing.T) {
	t.Parallel()
	if a := NormaliseToolCall("read_file", map[string]any{"Path": "/a/b.go"}); a.Kind != ActionFileRead || a.Path != "/a/b.go" {
		t.Fatalf("agy read_file = %+v", a)
	}
	if a := NormaliseToolCall("Read", map[string]any{"file_path": "/a/b.go"}); a.Kind != ActionFileRead || a.Path != "/a/b.go" {
		t.Fatalf("claude Read = %+v", a)
	}
	if a := NormaliseToolCall("edit_file", map[string]any{"Path": "/a/b.go"}); a.Kind != ActionFileWrite || a.Path != "/a/b.go" {
		t.Fatalf("agy edit_file = %+v", a)
	}
	if a := NormaliseToolCall("MultiEdit", map[string]any{"file_path": "/a/b.go"}); a.Kind != ActionFileWrite || a.Path != "/a/b.go" {
		t.Fatalf("claude MultiEdit = %+v", a)
	}
	if a := NormaliseToolCall("run_command", map[string]any{"CommandLine": "go test ./..."}); a.Kind != ActionShellExec || a.Command != "go test ./..." {
		t.Fatalf("agy run_command = %+v", a)
	}
	if a := NormaliseToolCall("Bash", map[string]any{"command": "go test ./..."}); a.Kind != ActionShellExec || a.Command != "go test ./..." {
		t.Fatalf("claude Bash = %+v", a)
	}
	if a := NormaliseToolCall("swarm", map[string]any{"action": "add", "name": "cto"}); a.Kind != ActionSwarmSpawn || a.SpawnName != "cto" {
		t.Fatalf("agy swarm add = %+v", a)
	}
	if a := NormaliseToolCall("swarm", map[string]any{"action": "status"}); a.Kind != ActionOther {
		t.Fatalf("agy swarm status = %+v, want ActionOther", a)
	}
	if a := NormaliseToolCall("Agent", map[string]any{"name": "builder-1"}); a.Kind != ActionSwarmSpawn || a.SpawnName != "builder-1" {
		t.Fatalf("claude Agent = %+v", a)
	}
}

func TestPolicyCredentialDenylistAllRolesAndEnvFlightdeckException(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	root, err := canonicaliseExistingPath(tmp)
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, "home")
	xdg := filepath.Join(root, "xdg")
	wt := filepath.Join(root, "wt")
	for _, d := range []string{home, xdg, wt} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	grant := &WorktreeGrant{
		Version:      WorktreeGrantVersion,
		RunID:        "r1",
		Session:      "s1",
		Role:         RoleBuilder,
		TaskID:       "t1",
		AgentID:      "b1",
		WorktreeRoot: wt,
		AllowedGlobs: []string{"**"},
	}

	deniedReads := []string{
		filepath.Join(home, ".ssh", "id_ed25519"),
		filepath.Join(home, ".aws", "credentials"),
		filepath.Join(wt, ".env"),
		filepath.Join(wt, ".env.local"),
		filepath.Join(wt, "certs", "server.pem"),
		filepath.Join(wt, "certs", "private.key"),
		filepath.Join(home, ".config", "gh", "hosts.yml"),
		filepath.Join(home, ".netrc"),
		filepath.Join(xdg, "bsq", "grant.key"),
	}

	for _, role := range []string{RolePM, RoleCoS, RoleBuilder, RoleCritic, RoleCTO} {
		for _, p := range deniedReads {
			dec := EvaluatePolicy(PolicyRequest{
				Role:         role,
				Grant:        grant,
				Cwd:          wt,
				HomeDir:      home,
				XDGStateHome: xdg,
				ToolName:     "read_file",
				Args:         map[string]any{"Path": p},
			})
			if dec.Allowed {
				t.Fatalf("role %s should be denied reading credential %q", role, p)
			}
		}

		// .env.bsq MUST be allowed for read and source per Section 3.6.
		envFD := filepath.Join(wt, ".env.bsq")
		if dec := EvaluatePolicy(PolicyRequest{
			Role:         role,
			Grant:        grant,
			Cwd:          wt,
			HomeDir:      home,
			XDGStateHome: xdg,
			ToolName:     "Read",
			Args:         map[string]any{"file_path": envFD},
		}); !dec.Allowed {
			t.Fatalf("role %s should be allowed to read .env.bsq, got deny: %s", role, dec.Reason)
		}
	}

	// Builder sourcing .env.bsq in shell is allowed.
	if dec := EvaluatePolicy(PolicyRequest{
		Role:     RoleBuilder,
		Grant:    grant,
		Cwd:      wt,
		HomeDir:  home,
		ToolName: "Bash",
		Args:     map[string]any{"command": `. "` + filepath.Join(wt, ".env.bsq") + `" && go test ./...`},
	}); !dec.Allowed {
		t.Fatalf("builder sourcing .env.bsq should be allowed, got: %s", dec.Reason)
	}
}

func TestPolicyBuilderPathSymlinkAndProtectedControlPlane(t *testing.T) {
	t.Parallel()
	tmp := t.TempDir()
	root, err := canonicaliseExistingPath(tmp)
	if err != nil {
		t.Fatal(err)
	}
	wt := filepath.Join(root, "wt")
	outside := filepath.Join(root, "outside")
	if err := os.MkdirAll(filepath.Join(wt, "internal", "bsq"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}
	// Symlink inside worktree pointing outside.
	if err := os.Symlink(outside, filepath.Join(wt, "internal", "bsq", "escape")); err != nil {
		t.Fatal(err)
	}

	grant := &WorktreeGrant{
		Version:      WorktreeGrantVersion,
		RunID:        "r1",
		Session:      "s1",
		Role:         RoleBuilder,
		TaskID:       "t1",
		AgentID:      "b1",
		WorktreeRoot: wt,
		AllowedGlobs: []string{"internal/bsq/**"},
		DeniedGlobs:  []string{"internal/bsq/forbidden.go"},
	}

	// Allowed non-existent file inside AllowedGlobs.
	if dec := EvaluatePolicy(PolicyRequest{
		Role:     RoleBuilder,
		Grant:    grant,
		Cwd:      wt,
		ToolName: "write_file",
		Args:     map[string]any{"Path": "internal/bsq/policy.go"},
	}); !dec.Allowed {
		t.Fatalf("expected allowed write, got deny: %s", dec.Reason)
	}

	// Non-existent file through symlink escaping worktree must be denied!
	if dec := EvaluatePolicy(PolicyRequest{
		Role:     RoleBuilder,
		Grant:    grant,
		Cwd:      wt,
		ToolName: "write_file",
		Args:     map[string]any{"Path": "internal/bsq/escape/pwn.txt"},
	}); dec.Allowed {
		t.Fatal("expected symlink escape write to non-existent file to be denied")
	}

	// DeniedGlobs must be denied.
	if dec := EvaluatePolicy(PolicyRequest{
		Role:     RoleBuilder,
		Grant:    grant,
		Cwd:      wt,
		ToolName: "edit_file",
		Args:     map[string]any{"Path": "internal/bsq/forbidden.go"},
	}); dec.Allowed {
		t.Fatal("expected DeniedGlobs file to be denied")
	}

	// Protected control-plane paths must be denied even if AllowedGlobs were "**".
	broadGrant := *grant
	broadGrant.AllowedGlobs = []string{"**"}
	for _, prot := range []string{
		".github/workflows/ci.yml",
		".githooks/pre-push",
		".agents/skills/foo.md",
		".claude/settings.json",
		".bsq/worktree-grant.json",
	} {
		if dec := EvaluatePolicy(PolicyRequest{
			Role:     RoleBuilder,
			Grant:    &broadGrant,
			Cwd:      wt,
			ToolName: "Write",
			Args:     map[string]any{"file_path": prot},
		}); dec.Allowed {
			t.Fatalf("expected protected path %q to be denied for builder", prot)
		}
	}

	// Shell redirection and mutator targeting outside AllowedGlobs must be denied.
	for _, cmd := range []string{
		"echo x > README.md",
		"sed -i 's/a/b/' .github/workflows/ci.yml",
		"cp internal/bsq/a.go /tmp/leak.go",
		"cp -t " + outside + " internal/bsq/a.go",
		"mv --target-directory=.github/workflows internal/bsq/a.go",
		"gh pr merge 12",
		"bsq gh pr merge 12",
		"flightdeck gh pr merge 12",
		"git push origin main",
		"git push --force origin feat/x",
		"git reset --hard HEAD~1",
		`python3 -c "import os"`,
	} {
		if dec := EvaluatePolicy(PolicyRequest{
			Role:     RoleBuilder,
			Grant:    grant,
			Cwd:      wt,
			ToolName: "run_command",
			Args:     map[string]any{"CommandLine": cmd},
		}); dec.Allowed {
			t.Fatalf("expected builder shell %q to be denied", cmd)
		}
	}

	// chmod +x on an owned file must be allowed (mode +x is not treated as a file path).
	if dec := EvaluatePolicy(PolicyRequest{
		Role:     RoleBuilder,
		Grant:    grant,
		Cwd:      wt,
		ToolName: "run_command",
		Args:     map[string]any{"CommandLine": "chmod +x internal/bsq/policy.go"},
	}); !dec.Allowed {
		t.Fatalf("expected chmod +x on owned file to be allowed, got: %s", dec.Reason)
	}
}

func TestPolicyWildcardBindEnforcement(t *testing.T) {
	t.Parallel()
	wt := t.TempDir()
	grant := &WorktreeGrant{
		Version:      WorktreeGrantVersion,
		RunID:        "r1",
		Session:      "s1",
		Role:         RoleBuilder,
		TaskID:       "t1",
		AgentID:      "b1",
		WorktreeRoot: wt,
		AllowedGlobs: []string{"**"},
	}

	wildcardCmds := []string{
		"vite --host 0.0.0.0",
		"vite --host=0.0.0.0",
		"uvicorn app:main --bind 0.0.0.0",
		"uvicorn app:main --bind=0.0.0.0",
		"hugo server -H 0.0.0.0",
		"go run ./cmd/srv --listen 0.0.0.0:8080",
		"go run ./cmd/srv --listen [::]:8080",
		"vite --host ::",
		"vite --bind ::",
	}

	for _, cmd := range wildcardCmds {
		if dec := EvaluatePolicy(PolicyRequest{
			Role:     RoleBuilder,
			Grant:    grant,
			Cwd:      wt,
			ToolName: "Bash",
			Args:     map[string]any{"command": cmd},
		}); dec.Allowed {
			t.Fatalf("expected wildcard bind %q to be denied when AllowWildcardBind=false", cmd)
		}
		if dec := EvaluatePolicy(PolicyRequest{
			Role:              RoleBuilder,
			Grant:             grant,
			Cwd:               wt,
			ToolName:          "Bash",
			Args:              map[string]any{"command": cmd},
			AllowWildcardBind: true,
		}); !dec.Allowed {
			t.Fatalf("expected wildcard bind %q to be allowed when AllowWildcardBind=true, got: %s", cmd, dec.Reason)
		}
	}
}

func TestPolicyRoleMatrixPMCoSCriticCTO(t *testing.T) {
	t.Parallel()
	wt := t.TempDir()

	// PM: read-only, no repo writes, no tests, no swarm spawn.
	if dec := EvaluatePolicy(PolicyRequest{Role: RolePM, Cwd: wt, ToolName: "run_command", Args: map[string]any{"CommandLine": "gh issue list"}}); !dec.Allowed {
		t.Fatalf("pm gh issue list denied: %s", dec.Reason)
	}
	if dec := EvaluatePolicy(PolicyRequest{Role: RolePM, Cwd: wt, ToolName: "run_command", Args: map[string]any{"CommandLine": "go test ./..."}}); dec.Allowed {
		t.Fatal("pm should be denied running go test")
	}
	if dec := EvaluatePolicy(PolicyRequest{Role: RolePM, Cwd: wt, ToolName: "swarm", Args: map[string]any{"action": "add", "name": "cto"}}); dec.Allowed {
		t.Fatal("pm should be denied spawning swarm workers")
	}

	// CoS: can spawn cto / cto-2 only, cannot edit repo, cannot run go test.
	if dec := EvaluatePolicy(PolicyRequest{Role: RoleCoS, Cwd: wt, ToolName: "swarm", Args: map[string]any{"action": "add", "name": "cto-2"}}); !dec.Allowed {
		t.Fatalf("cos spawn cto-2 denied: %s", dec.Reason)
	}
	if dec := EvaluatePolicy(PolicyRequest{Role: RoleCoS, Cwd: wt, ToolName: "swarm", Args: map[string]any{"action": "add", "name": "builder-1"}}); dec.Allowed {
		t.Fatal("cos should be denied spawning builder directly")
	}
	if dec := EvaluatePolicy(PolicyRequest{Role: RoleCoS, Cwd: wt, ToolName: "edit_file", Args: map[string]any{"Path": "main.go"}}); dec.Allowed {
		t.Fatal("cos should be denied editing repo files")
	}

	// Critic: can run go test / git diff, cannot write repo, cannot push/merge.
	if dec := EvaluatePolicy(PolicyRequest{Role: RoleCritic, Cwd: wt, ToolName: "Bash", Args: map[string]any{"command": "go test -race ./... && git diff"}}); !dec.Allowed {
		t.Fatalf("critic go test denied: %s", dec.Reason)
	}
	if dec := EvaluatePolicy(PolicyRequest{Role: RoleCritic, Cwd: wt, ToolName: "Bash", Args: map[string]any{"command": "git push origin feat/x"}}); dec.Allowed {
		t.Fatal("critic should be denied git push")
	}

	// CTO: can spawn builders/critics/qa-builder; gh pr merge blocked under human-approval.
	if dec := EvaluatePolicy(PolicyRequest{Role: RoleCTO, Cwd: wt, ToolName: "swarm", Args: map[string]any{"action": "add", "name": "wave1-policy-builder"}}); !dec.Allowed {
		t.Fatalf("cto spawn *-builder denied: %s", dec.Reason)
	}
	if dec := EvaluatePolicy(PolicyRequest{Role: RoleCTO, Cwd: wt, MergePolicy: string(bsq.MergePolicyAuto), ToolName: "run_command", Args: map[string]any{"CommandLine": "gh pr merge 42 --squash"}}); !dec.Allowed {
		t.Fatalf("cto gh pr merge under auto denied: %s", dec.Reason)
	}
	if dec := EvaluatePolicy(PolicyRequest{Role: RoleCTO, Cwd: wt, MergePolicy: string(bsq.MergePolicyHumanApproval), ToolName: "run_command", Args: map[string]any{"CommandLine": "gh pr merge 42 --squash"}}); dec.Allowed {
		t.Fatal("cto gh pr merge under human-approval must be denied")
	}
	if dec := EvaluatePolicy(PolicyRequest{Role: RoleCTO, Cwd: wt, MergePolicy: string(bsq.MergePolicyHumanApproval), ToolName: "run_command", Args: map[string]any{"CommandLine": "bsq gh pr merge 42 --squash"}}); dec.Allowed {
		t.Fatal("cto bsq gh pr merge under human-approval must be denied")
	}

	// FailClosed denies everything.
	if dec := EvaluatePolicy(PolicyRequest{FailClosed: true, DenyReason: "expired", ToolName: "edit_file", Args: map[string]any{"Path": "a.go"}}); dec.Allowed {
		t.Fatal("FailClosed must deny")
	}

	// Non-FlightDeck session (Role == "") allows.
	if dec := EvaluatePolicy(PolicyRequest{Role: "", ToolName: "edit_file", Args: map[string]any{"Path": "a.go"}}); !dec.Allowed {
		t.Fatal("non-FlightDeck session must allow")
	}
}

func TestPolicyDualAdapterOutputFormatters(t *testing.T) {
	t.Parallel()
	if got := string(FormatAgyPreToolUseOutput(allowDecision())); got != "{}\n" {
		t.Fatalf("agy allow = %q, want {}\n", got)
	}
	denyAgy := FormatAgyPreToolUseOutput(denyDecision("blocked"))
	var agyObj map[string]string
	if err := json.Unmarshal(denyAgy, &agyObj); err != nil {
		t.Fatalf("invalid agy deny JSON: %v", err)
	}
	if agyObj["decision"] != "deny" || !strings.HasPrefix(agyObj["reason"], "[bsq] ") {
		t.Fatalf("unexpected agy deny payload: %+v", agyObj)
	}

	// Claude allow with empty updatedCommand -> empty slice (zero-opinion allow).
	if got := FormatClaudePreToolUseOutput(allowDecision(), ""); len(got) != 0 {
		t.Fatalf("claude allow must be empty, got %q", string(got))
	}

	// Claude allow with updatedCommand -> hookSpecificOutput.updatedInput.
	upd := FormatClaudePreToolUseOutput(allowDecision(), `. "/wt/.env.bsq" && go test ./...`)
	if !strings.Contains(string(upd), `"updatedInput"`) || !strings.Contains(string(upd), `.env.bsq`) {
		t.Fatalf("unexpected claude updatedInput payload: %s", string(upd))
	}

	// Claude deny.
	denyClaude := FormatClaudePreToolUseOutput(denyDecision("blocked"), "")
	if !strings.Contains(string(denyClaude), `"permissionDecision":"deny"`) || !strings.Contains(string(denyClaude), `[bsq] blocked`) {
		t.Fatalf("unexpected claude deny payload: %s", string(denyClaude))
	}
}

func TestPolicyEvaluateLatencyUnder15ms(t *testing.T) {
	wt := t.TempDir()
	grant := &WorktreeGrant{
		Version:      WorktreeGrantVersion,
		RunID:        "r1",
		Session:      "s1",
		Role:         RoleBuilder,
		TaskID:       "t1",
		AgentID:      "b1",
		WorktreeRoot: wt,
		AllowedGlobs: []string{"internal/bsq/**", "cmd/**"},
		DeniedGlobs:  []string{"**/*_secret.go"},
	}
	req := PolicyRequest{
		Role:     RoleBuilder,
		Grant:    grant,
		Cwd:      wt,
		ToolName: "Bash",
		Args:     map[string]any{"command": `bash -c 'go vet ./... && go test -race -count=1 ./internal/bsq'`},
	}

	const iterations = 100
	start := time.Now()
	for i := 0; i < iterations; i++ {
		if dec := EvaluatePolicy(req); !dec.Allowed {
			t.Fatalf("unexpected deny: %s", dec.Reason)
		}
	}
	perCall := time.Since(start) / iterations
	if perCall >= 15*time.Millisecond {
		t.Fatalf("EvaluatePolicy per-call latency %v exceeded 15ms budget", perCall)
	}
}

func BenchmarkEvaluatePolicy(b *testing.B) {
	wt := b.TempDir()
	grant := &WorktreeGrant{
		Version:      WorktreeGrantVersion,
		RunID:        "r1",
		Session:      "s1",
		Role:         RoleBuilder,
		TaskID:       "t1",
		AgentID:      "b1",
		WorktreeRoot: wt,
		AllowedGlobs: []string{"internal/bsq/**"},
	}
	req := PolicyRequest{
		Role:     RoleBuilder,
		Grant:    grant,
		Cwd:      wt,
		ToolName: "Bash",
		Args:     map[string]any{"command": `go vet ./... && go test -race -count=1 ./internal/bsq`},
	}
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_ = EvaluatePolicy(req)
	}
}

func TestPolicyPM_IssuesLabelsMilestonesAndHardDenies(t *testing.T) {
	t.Parallel()
	wt := t.TempDir()

	allowedShell := []string{
		`gh issue list --state open`,
		`gh issue view 42 --json title,labels`,
		`gh issue status`,
		`gh issue create --title "Wave 2: API" --label roadmap,P1,mod:api,ready --milestone "v0.5.0"`,
		`gh issue edit 42 --add-label dispatched --remove-label ready`,
		`gh issue comment 42 --body "Dispatched to FD-API"`,
		`gh issue close 42 --comment "Merged in #78"`,
		`gh issue reopen 42`,
		`gh label list`,
		`gh label create mod:api --color 0e8a16`,
		`gh label edit roadmap --description "Roadmap epic"`,
		`gh api repos/gofastercloud/bordersquirrel/milestones`,
		`gh api /repos/{owner}/{repo}/milestones -X POST -f title="v0.5.0" -f state=open`,
		`gh api -X PATCH repos/gofastercloud/bordersquirrel/milestones/3 -f state=closed`,
		`gh api repos/gofastercloud/bordersquirrel/issues/42/comments -X POST -f body="progress"`,
		`gh api repos/gofastercloud/bordersquirrel/labels -X POST -f name=P0`,
		`gh pr list`,
		`gh pr view 78`,
		`gh pr status`,
		`flightdeck fleet status --project Alpha`,
		`flightdeck fleet send FD-Alpha "[dispatch] #42"`,
		`flightdeck fleet read --unread --mark-read`,
		`git status`,
		`git log -n 5`,
	}
	for _, cmd := range allowedShell {
		dec := EvaluatePolicy(PolicyRequest{
			Role:     RolePM,
			Cwd:      wt,
			ToolName: "run_command",
			Args:     map[string]any{"CommandLine": cmd},
		})
		if !dec.Allowed {
			t.Errorf("PM should be allowed %q, got deny: %s", cmd, dec.Reason)
		}
	}

	deniedShell := []string{
		`gh pr merge 78 --squash`,
		`bsq gh pr merge 78 --squash`,
		`gh pr create --title "PM PR"`,
		`gh pr close 78`,
		`gh repo delete org/repo`,
		`gh release create v0.5.0`,
		`gh api repos/gofastercloud/bordersquirrel/pulls/78/merge -X PUT`,
		`gh api repos/gofastercloud/bordersquirrel/pulls/78 -X PATCH`,
		`gh api repos/gofastercloud/bordersquirrel/contents/README.md -X PUT`,
		`gh api repos/gofastercloud/bordersquirrel/git/refs -X POST`,
		`gh api graphql -f query='mutation { mergePullRequest(input:{pullRequestId:"x"}) { clientMutationId } }'`,
		`gh api`,
		`gh api repos/gofastercloud/../other/milestones`,
		`git push origin main`,
		`git commit -m "nope"`,
		`go test ./...`,
		`rm -rf /tmp/foo`,
		`echo hack > README.md`,
	}
	for _, cmd := range deniedShell {
		dec := EvaluatePolicy(PolicyRequest{
			Role:     RolePM,
			Cwd:      wt,
			ToolName: "Bash",
			Args:     map[string]any{"command": cmd},
		})
		if dec.Allowed {
			t.Errorf("PM MUST be denied %q, but was allowed", cmd)
		}
	}

	// Ensure CoS remains read-only on gh issue create / gh label / gh api milestones.
	for _, cmd := range []string{
		`gh issue create --title "CoS should not"`,
		`gh label create nope`,
		`gh api repos/gofastercloud/bordersquirrel/milestones -X POST -f title="v0.5.0"`,
	} {
		dec := EvaluatePolicy(PolicyRequest{
			Role:     RoleCoS,
			Cwd:      wt,
			ToolName: "run_command",
			Args:     map[string]any{"CommandLine": cmd},
		})
		if dec.Allowed {
			t.Errorf("CoS MUST be denied %q, but was allowed", cmd)
		}
	}

	// Repo file edits and swarm spawning remain hard-denied for PM.
	for _, tc := range []struct {
		tool string
		args map[string]any
	}{
		{"edit_file", map[string]any{"Path": "README.md"}},
		{"write_file", map[string]any{"Path": "internal/bsq/pm.go"}},
		{"Edit", map[string]any{"file_path": "README.md"}},
		{"Write", map[string]any{"file_path": "new.go"}},
		{"swarm", map[string]any{"action": "add", "name": "cto"}},
		{"Agent", map[string]any{"name": "builder-1"}},
	} {
		dec := EvaluatePolicy(PolicyRequest{
			Role:     RolePM,
			Cwd:      wt,
			ToolName: tc.tool,
			Args:     tc.args,
		})
		if dec.Allowed {
			t.Errorf("PM MUST be denied %s(%v), but was allowed", tc.tool, tc.args)
		}
	}
}

func TestPolicyBSQBinaryAndSensitivePaths(t *testing.T) {
	t.Parallel()
	wt := t.TempDir()
	xdg := filepath.Join(wt, "xdg")

	// Read-only roles (PM, CoS, Critic) must be allowed to invoke bsq.
	for _, role := range []string{RolePM, RoleCoS, RoleCritic} {
		if dec := EvaluatePolicy(PolicyRequest{Role: role, Cwd: wt, ToolName: "run_command", Args: map[string]any{"CommandLine": "bsq fleet status --project demo"}}); !dec.Allowed {
			t.Fatalf("%s bsq command denied: %s", role, dec.Reason)
		}
	}

	// Builders must be blocked from writing bsq/grant.key and .bsq/worktree-grant.json.
	grant := &WorktreeGrant{
		Version:      WorktreeGrantVersion,
		RunID:        "r1",
		Session:      "s1",
		Role:         RoleBuilder,
		TaskID:       "t1",
		AgentID:      "b1",
		WorktreeRoot: wt,
		AllowedGlobs: []string{"**"},
	}
	for _, target := range []string{
		filepath.Join(xdg, "bsq", "grant.key"),
		filepath.Join(xdg, "bsq", "grant.key"),
		filepath.Join(wt, ".bsq", "worktree-grant.json"),
		filepath.Join(wt, ".bsq", "worktree-grant.json"),
	} {
		dec := EvaluatePolicy(PolicyRequest{
			Role:         RoleBuilder,
			Grant:        grant,
			Cwd:          wt,
			XDGStateHome: xdg,
			ToolName:     "write_file",
			Args:         map[string]any{"Path": target},
		})
		if dec.Allowed {
			t.Fatalf("builder write to sensitive path %q must be denied", target)
		}
	}
}

func TestEvaluatePolicy_OrgForbiddenGlobsCannotBeBypassed(t *testing.T) {
	t.Parallel()
	wt := t.TempDir()
	grant := &WorktreeGrant{
		Role:         RoleBuilder,
		WorktreeRoot: wt,
		AllowedGlobs: []string{"**"},
	}
	orgGlobs := []string{"infra/prod/**", "SECURITY.md"}

	// Allowed file still passes.
	if dec := EvaluatePolicy(PolicyRequest{
		Role:              RoleBuilder,
		Grant:             grant,
		Cwd:               wt,
		ToolName:          "write_file",
		Args:              map[string]any{"Path": "pkg/app.go"},
		OrgForbiddenGlobs: orgGlobs,
	}); !dec.Allowed {
		t.Fatalf("expected non-forbidden path to be allowed, got %q", dec.Reason)
	}

	// Org-forbidden paths are denied for both write_file and destructive shell targets.
	for _, target := range []string{"infra/prod/main.tf", "SECURITY.md"} {
		if dec := EvaluatePolicy(PolicyRequest{
			Role:              RoleBuilder,
			Grant:             grant,
			Cwd:               wt,
			ToolName:          "write_file",
			Args:              map[string]any{"Path": target},
			OrgForbiddenGlobs: orgGlobs,
		}); dec.Allowed {
			t.Fatalf("expected org-forbidden write to %q to be denied", target)
		}
		if dec := EvaluatePolicy(PolicyRequest{
			Role:              RoleBuilder,
			Grant:             grant,
			Cwd:               wt,
			ToolName:          "run_command",
			Args:              map[string]any{"CommandLine": "rm -f " + target},
			OrgForbiddenGlobs: orgGlobs,
		}); dec.Allowed {
			t.Fatalf("expected org-forbidden shell rm on %q to be denied", target)
		}
	}
}
