package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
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

	// 2. bsq spec check
	out.Reset()
	errBuf.Reset()
	code = runSpecCmd([]string{"check", specPath, "--json"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("spec check exit=%d, stderr=%s", code, errBuf.String())
	}

	// 3. bsq spec show
	out.Reset()
	errBuf.Reset()
	code = runSpecCmd([]string{"show", specPath}, &out, &errBuf)
	if code != 0 || !strings.Contains(out.String(), "## Pre-Build Spec Contract") {
		t.Fatalf("spec show exit=%d, out=%s, err=%s", code, out.String(), errBuf.String())
	}

	// 4. bsq spec verify-diff (in-scope -> 0, out-of-scope -> 1)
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

	// 5. bsq spec check missing file -> exit 2
	out.Reset()
	errBuf.Reset()
	code = runSpecCmd([]string{"check", filepath.Join(tmp, "missing.json")}, &out, &errBuf)
	if code != 2 {
		t.Fatalf("spec check missing file exit=%d, want 2", code)
	}

	// 6. bsq grant issue --spec binds task_id, allowed_globs, denied_globs, and spec_digest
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

	grantFile := filepath.Join(worktree, bsq.WorktreeGrantRelPath)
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

func TestSpecCheckStrictAndInvalidSpecFailClosedGrant(t *testing.T) {
	tmp := t.TempDir()
	specPath := filepath.Join(tmp, "advisory-spec.json")

	// Spec with advisory finding (weasel term in goal)
	var out, errBuf bytes.Buffer
	code := runSpecCmd([]string{
		"init",
		"--out", specPath,
		"--task", "adv-1",
		"--goal", "Clean up handler logic etc.",
		"--own", "internal/spec/**",
		"--non-goal", "Do not touch cli",
		"--verify", "go test ./internal/spec/...",
	}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("expected non-strict init to succeed with advisory, got %d (%s)", code, errBuf.String())
	}

	out.Reset()
	errBuf.Reset()
	code = runSpecCmd([]string{"check", specPath, "--strict"}, &out, &errBuf)
	if code != 1 {
		t.Fatalf("expected strict check to fail with exit 1, got %d", code)
	}

	// Blocking spec must fail closed in grant issue --spec
	badSpec := filepath.Join(tmp, "bad-spec.json")
	_ = runSpecCmd([]string{
		"init",
		"--out", badSpec,
		"--task", "bad-1",
		"--goal", "Implement TBD",
		"--own", "internal/spec/**",
		"--non-goal", "Do not touch cli",
		"--verify", "go test ./internal/spec/...",
	}, &out, &errBuf)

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
