package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gofastercloud/bordersquirrel/internal/standards"
)

func TestStandardsHelpExitsZero(t *testing.T) {
	cases := [][]string{
		{"standards", "-h"},
		{"standards", "--help"},
		{"standards", "help"},
		{"standards", "init", "-h"},
		{"standards", "init", "--help"},
		{"standards", "analyze", "-h"},
		{"standards", "analyze", "--help"},
		{"standards", "show", "-h"},
		{"standards", "show", "--help"},
	}
	for _, argv := range cases {
		var out, errBuf bytes.Buffer
		code := runStandardsCmd(argv[1:], &out, &errBuf)
		if code != 0 {
			t.Fatalf("%v exited %d (stderr: %s)", argv, code, errBuf.String())
		}
	}
}

func TestStandardsAnalyzeInitShowCLI(t *testing.T) {
	workdir := t.TempDir()
	orgDir := t.TempDir()

	if err := os.WriteFile(filepath.Join(workdir, "go.mod"), []byte("module example.com/cli\n\ngo 1.24\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workdir, "hugo.toml"), []byte("title = 'Docs'\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(workdir, "content"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(workdir, "content", "post.md"), []byte("---\ntitle: Hello\n---\n\n# Hello\n\nWe analyse behaviour.\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(orgDir, "standards.md"), []byte("Org coding invariant"), 0o644); err != nil {
		t.Fatal(err)
	}

	// 1. analyze --json
	var out, errBuf bytes.Buffer
	code := runStandardsCmd([]string{"analyze", "--workdir", workdir, "--json"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("analyze failed (%d): %s", code, errBuf.String())
	}
	var rep standards.Report
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatalf("decode analyze json: %v", err)
	}
	if len(rep.EffectiveModes) != 2 {
		t.Fatalf("expected 2 effective modes, got %v", rep.EffectiveModes)
	}

	// 2. init --dry-run
	out.Reset()
	errBuf.Reset()
	code = runStandardsCmd([]string{"init", "--workdir", workdir, "--dry-run", "--with-linters", "--with-vale"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("init --dry-run failed (%d): %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "[dry-run] .bsq/standards.md") {
		t.Fatalf("expected dry-run output, got:\n%s", out.String())
	}

	// 3. init --stdout
	out.Reset()
	errBuf.Reset()
	code = runStandardsCmd([]string{"init", "--workdir", workdir, "--mode", "code", "--stdout"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("init --stdout failed (%d): %s", code, errBuf.String())
	}
	if !strings.Contains(out.String(), "Repository Coding Standards") {
		t.Fatalf("expected stdout standards content, got:\n%s", out.String())
	}

	// 4. init write
	out.Reset()
	errBuf.Reset()
	code = runStandardsCmd([]string{"init", "--workdir", workdir, "--with-linters", "--with-vale"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("init failed (%d): %s", code, errBuf.String())
	}

	// 5. init no-clobber without --force
	out.Reset()
	errBuf.Reset()
	code = runStandardsCmd([]string{"init", "--workdir", workdir}, &out, &errBuf)
	if code == 0 {
		t.Fatal("expected init without --force to fail when files exist")
	}

	// 6. init --force
	out.Reset()
	errBuf.Reset()
	code = runStandardsCmd([]string{"init", "--workdir", workdir, "--force"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("init --force failed (%d): %s", code, errBuf.String())
	}

	// 7. show --org-pack --json
	out.Reset()
	errBuf.Reset()
	code = runStandardsCmd([]string{"show", "--mode", "code", "--workdir", workdir, "--org-pack", orgDir, "--json"}, &out, &errBuf)
	if code != 0 {
		t.Fatalf("show failed (%d): %s", code, errBuf.String())
	}
	var resolved standards.Resolved
	if err := json.Unmarshal(out.Bytes(), &resolved); err != nil {
		t.Fatalf("decode show json: %v", err)
	}
	if len(resolved.Layers) < 2 || resolved.Layers[0].Tier != standards.TierOrg || resolved.Layers[1].Tier != standards.TierRepo {
		t.Fatalf("expected org > repo layers, got %+v", resolved.Layers)
	}
}
