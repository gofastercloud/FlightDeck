package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gofastercloud/bordersquirrel/internal/policy"
	"github.com/gofastercloud/bordersquirrel/internal/spec"
)

func TestSpecCLILifecycleAndGrantBinding(t *testing.T) {
	tmp := t.TempDir()
	specPath := filepath.Join(tmp, ".bsq", "spec.json")

	// 1. bsq spec init (valid)
	var out, errBuf bytes.Buffer
	code := runSpecCmd([]string{
		"init",
		"--out", specPath,
		"--task", "spec-cli-1",
		"--goal", "Implement deterministic spec CLI",
		"--own", "internal/spec/**",
		"--deny", "internal/repomap/**",
		"--non-goal", "Do not modify repomap",
		"--verify", "go test -race ./internal/spec/...",
		"--interface", "Validate:func Validate(s *Spec, opts ValidateOptions) ValidationReport",
		"--json",
	}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("spec init exit=%d, stderr=%s, stdout=%s", code, errBuf.String(), out.String())
	}

	var initPayload struct {
		Path   string                `json:"path"`
		Spec   spec.Spec             `json:"spec"`
		Report spec.ValidationReport `json:"report"`
	}
	if err := json.Unmarshal(out.Bytes(), &initPayload); err != nil {
		t.Fatalf("unmarshal init json: %v", err)
	}
	if !initPayload.Report.Valid || len(initPayload.Spec.Digest) != 64 {
		t.Fatalf("unexpected init payload: %+v", initPayload)
	}

	// 2. bsq spec check & validate
	for _, sub := range []string{"check", "validate"} {
		out.Reset()
		errBuf.Reset()
		code = runSpecCmd([]string{sub, specPath, "--json"}, &out, &errBuf)
		if code != 0 {
			t.Fatalf("spec %s exit=%d, stderr=%s", sub, code, errBuf.String())
		}
	}

	// 3. bsq spec digest
	out.Reset()
	errBuf.Reset()
	code = runSpecCmd([]string{"digest", specPath}, &out, &errBuf)
	if code != 0 || strings.TrimSpace(out.String()) != initPayload.Spec.Digest {
		t.Fatalf("spec digest exit=%d, out=%q, want %q, err=%s", code, out.String(), initPayload.Spec.Digest, errBuf.String())
	}

	// 4. bsq spec show
	out.Reset()
	errBuf.Reset()
	code = runSpecCmd([]string{"show", specPath}, &out, &errBuf)
	if code != 0 || !strings.Contains(out.String(), "## Pre-Build Spec Contract") {
		t.Fatalf("spec show exit=%d, out=%s, err=%s", code, out.String(), errBuf.String())
	}

	// 5. bsq spec verify-diff (in-scope -> 0, out-of-scope -> 1)
	out.Reset()
	errBuf.Reset()
	code = runSpecCmd([]string{"verify-diff", specPath, "--files", "internal/spec/spec.go"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("spec verify-diff in-scope exit=%d, err=%s", code, errBuf.String())
	}

	out.Reset()
	errBuf.Reset()
	code = runSpecCmd([]string{"verify-diff", specPath, "--files", "internal/repomap/map.go", "--json"}, &out, &errBuf)
	if code != 1 {
		t.Fatalf("spec verify-diff denied exit=%d, want 1", code)
	}

	// 6. bsq spec check missing file -> exit 2
	out.Reset()
	errBuf.Reset()
	code = runSpecCmd([]string{"check", filepath.Join(tmp, "missing.json")}, &out, &errBuf)
	if code != 2 {
		t.Fatalf("spec check missing file exit=%d, want 2", code)
	}

	// 7. bsq grant issue --spec binds task_id, allowed_globs, denied_globs, and spec_digest
	worktree := filepath.Join(tmp, "wt")
	if err := os.MkdirAll(worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	if outGit, err := exec.Command("git", "init", worktree).CombinedOutput(); err != nil {
		t.Fatalf("git init: %v (%s)", err, string(outGit))
	}
	keyPath := filepath.Join(tmp, "grant.key")
	out.Reset()
	errBuf.Reset()
	code = runGrantCmd([]string{
		"issue",
		"--worktree", worktree,
		"--role", "builder",
		"--agent", "spec-gate",
		"--spec", specPath,
		"--deny", "secrets/**",
		"--key", keyPath,
	}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("grant issue --spec exit=%d, err=%s", code, errBuf.String())
	}

	grantFile := filepath.Join(worktree, policy.WorktreeGrantRelPath)
	g, err := readGrantFile(grantFile)
	if err != nil {
		t.Fatalf("readGrantFile: %v", err)
	}
	if g.TaskID != "spec-cli-1" || g.SpecDigest != initPayload.Spec.Digest {
		t.Fatalf("grant did not bind spec fields: %+v", g)
	}
	if len(g.AllowedGlobs) != 1 || g.AllowedGlobs[0] != "internal/spec/**" {
		t.Fatalf("unexpected grant allowed_globs: %+v", g.AllowedGlobs)
	}
	if len(g.DeniedGlobs) != 2 {
		t.Fatalf("expected merged denied_globs, got %+v", g.DeniedGlobs)
	}
}

func TestInvalidSpecFailsClosedInCheckAndGrant(t *testing.T) {
	tmp := t.TempDir()
	badSpec := filepath.Join(tmp, "bad-spec.json")

	var out, errBuf bytes.Buffer
	code := runSpecCmd([]string{
		"init",
		"--out", badSpec,
		"--task", "bad-1",
		"--goal", "",
		"--own", "internal/spec/**",
		"--non-goal", "Do not touch cli",
		"--verify", "go test ./internal/spec/...",
	}, &out, &errBuf)
	if code != 1 {
		t.Fatalf("expected invalid spec init to exit 1, got %d (%s)", code, errBuf.String())
	}

	out.Reset()
	errBuf.Reset()
	code = runSpecCmd([]string{"validate", badSpec}, &out, &errBuf)
	if code != 1 {
		t.Fatalf("expected validate on invalid spec to exit 1, got %d", code)
	}

	worktree := filepath.Join(tmp, "wt-bad")
	if err := os.MkdirAll(worktree, 0o755); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errBuf.Reset()
	code = runGrantCmd([]string{
		"issue",
		"--worktree", worktree,
		"--role", "builder",
		"--agent", "spec-gate",
		"--spec", badSpec,
		"--key", filepath.Join(tmp, "grant.key"),
	}, &out, &errBuf)
	if code != 1 {
		t.Fatalf("expected grant issue --spec with invalid spec to fail closed (exit 1), got %d", code)
	}
}

func TestSpecInitAutoIssuesSignedGrantV2AndGrantV2Flags(t *testing.T) {
	tmp := t.TempDir()
	specPath := filepath.Join(tmp, ".bsq", "spec.json")
	keyPath := filepath.Join(tmp, "grant.key")

	var out, errBuf bytes.Buffer
	code := runSpecCmd([]string{
		"init",
		"--out", specPath,
		"--grant-key", keyPath,
		"--task", "spec-auto-330",
		"--goal", "Auto issue v2 grant on spec init",
		"--own", "internal/policy/**",
		"--non-goal", "Do not touch web",
		"--verify", "go test ./internal/policy/...",
		"--interface", "Evaluate:func Evaluate()",
	}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("spec init exit=%d, err=%s", code, errBuf.String())
	}

	grantFile := filepath.Join(tmp, policy.WorktreeGrantRelPath)
	g, err := readGrantFile(grantFile)
	if err != nil {
		t.Fatalf("expected auto-issued grant at %s: %v", grantFile, err)
	}
	if g.Version != policy.WorktreeGrantVersion2 || g.TaskID != "spec-auto-330" {
		t.Fatalf("unexpected auto-issued grant: %+v", g)
	}

	// Verify grant issue v2 flags.
	wt2 := filepath.Join(tmp, "wt2")
	if err := os.MkdirAll(wt2, 0o755); err != nil {
		t.Fatal(err)
	}
	out.Reset()
	errBuf.Reset()
	code = runGrantCmd([]string{
		"issue",
		"--worktree", wt2,
		"--role", "builder",
		"--task", "task-v2",
		"--agent", "builder-v2",
		"--allow", "pkg/**",
		"--sub", "human:dev@example.com",
		"--aud", "bsq://worktree/2",
		"--allowed-tools", "edit_file,run_command",
		"--allowed-mcp-tools", "mcp__github__get_*",
		"--allowed-binaries", "go,git",
		"--network-policy", "loopback",
		"--syscall-profile", "strict",
		"--key", keyPath,
	}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("grant issue v2 exit=%d, err=%s", code, errBuf.String())
	}
	g2, err := readGrantFile(filepath.Join(wt2, policy.WorktreeGrantRelPath))
	if err != nil {
		t.Fatalf("readGrantFile v2: %v", err)
	}
	if g2.Version != policy.WorktreeGrantVersion2 || g2.Sub != "human:dev@example.com" || len(g2.AllowedBinaries) != 2 {
		t.Fatalf("unexpected v2 grant: %+v", g2)
	}
}
