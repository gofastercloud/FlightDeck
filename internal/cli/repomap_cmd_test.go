package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gofastercloud/bordersquirrel/internal/repomap"
)

func TestRunRepomapCmd_JSONPrefixAndOut(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "main.go")
	if err := os.WriteFile(src, []byte("package main\n\nfunc Hello(name string) string { return name }\n"), 0o644); err != nil {
		t.Fatalf("write main.go: %v", err)
	}

	var stdout, stderr bytes.Buffer
	code := runRepomapCmd([]string{dir, "--json"}, &stdout, &stderr, nil)
	if code != 0 {
		t.Fatalf("exit=%d stderr=%s", code, stderr.String())
	}

	var got repomap.Result
	if err := json.Unmarshal(stdout.Bytes(), &got); err != nil {
		t.Fatalf("unmarshal json: %v\nraw:\n%s", err, stdout.String())
	}
	if got.Version != repomap.SchemaVersion {
		t.Fatalf("version=%d, want %d", got.Version, repomap.SchemaVersion)
	}
	if got.PrefixHash == "" || got.FileCount != 1 || got.SymbolCount != 1 {
		t.Fatalf("unexpected json summary: %+v", got)
	}
	if !strings.Contains(got.Rendered, "func Hello(name string) string") {
		t.Fatalf("missing Hello in rendered: %s", got.Rendered)
	}

	// Test --prefix and --out
	outPath := filepath.Join(t.TempDir(), "sub", "prefix.md")
	stdout.Reset()
	stderr.Reset()
	code = runRepomapCmd([]string{"--prefix", "--lang", "go", "--budget", "500", "--out", outPath, dir}, &stdout, &stderr, nil)
	if code != 0 {
		t.Fatalf("prefix --out exit=%d stderr=%s", code, stderr.String())
	}
	if stdout.Len() != 0 {
		t.Fatalf("expected empty stdout when --out is set, got %q", stdout.String())
	}
	raw, err := os.ReadFile(outPath)
	if err != nil {
		t.Fatalf("read outPath: %v", err)
	}
	if !strings.HasPrefix(string(raw), "# Repository Symbol Map (Immutable Prefix)\n") {
		t.Fatalf("missing prefix header in out file:\n%s", string(raw))
	}
}

func TestRunRepomapCmd_InvalidArgs(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := runRepomapCmd([]string{"dir1", "dir2"}, &stdout, &stderr, nil)
	if code != 2 {
		t.Fatalf("expected exit 2 for extra positional args, got %d", code)
	}
}
