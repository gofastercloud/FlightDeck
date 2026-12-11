package web

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateDocPathSecurityAndArchitecture(t *testing.T) {
	t.Parallel()

	allowed := []string{
		"README.md",
		"docs/guide.md",
		"security/README.md",
		"security/threats/threat-model.yaml",
		"security/dfd/01-system-context.mmd",
		"security/sarif/scan.json",
		"architecture/README.md",
		"architecture/principles.md",
		"architecture/tech-radar.md",
		"architecture/diagrams/c4-containers.mmd",
		"architecture/adrs/0001-record.md",
		"architecture/views/runtime.md",
		"architecture/catalog.yml",
		".bsq/contracts/contract.json",
		".bsq/verdicts/verdict.json",
	}
	for _, p := range allowed {
		got, err := ValidateDocPath(p)
		if err != nil {
			t.Errorf("ValidateDocPath(%q) unexpected error: %v", p, err)
		}
		if got != p {
			t.Errorf("ValidateDocPath(%q) = %q, want %q", p, got, p)
		}
	}

	forbidden := []string{
		"security/secrets.yaml",
		"security/credentials.json",
		"security/private.key",
		"security/cert.pem",
		"architecture/.env.md",
		"security/run.sh",
		"architecture/bin.exe",
		"../security/README.md",
		"security/../.env",
		"/security/README.md",
		"internal/web/server.go",
	}
	for _, p := range forbidden {
		if _, err := ValidateDocPath(p); !errors.Is(err, ErrDocForbidden) {
			t.Errorf("ValidateDocPath(%q) = %v, want ErrDocForbidden", p, err)
		}
	}
}

func TestLocalDocBackendSecurityArchitectureAndCaps(t *testing.T) {
	t.Parallel()

	root := t.TempDir()
	outside := t.TempDir()

	files := map[string]string{
		"README.md":                               "# Root",
		"security/README.md":                      "# Security",
		"security/threats/model.yaml":             "threats: []\n",
		"security/dfd/01-system-context.mmd":      "flowchart LR\n  a --> b\n",
		"security/sarif/scan.json":                "{}\n",
		"security/credentials.json":               `{"secret":"nope"}`,
		"architecture/README.md":                  "# Arch",
		"architecture/diagrams/c4-containers.mmd": "flowchart TD\n  cli --> web\n",
		"architecture/adrs/0001.md":               "# ADR 1",
		"architecture/ignored.txt":                "not whitelisted",
	}
	for rel, content := range files {
		full := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	outsideSecret := filepath.Join(outside, "leak.md")
	if err := os.WriteFile(outsideSecret, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideSecret, filepath.Join(root, "architecture", "escape.md")); err != nil {
		t.Fatal(err)
	}

	oversized := strings.Repeat("x", DefaultMaxDocBytes+10)
	if err := os.WriteFile(filepath.Join(root, "architecture", "huge.md"), []byte(oversized), 0o600); err != nil {
		t.Fatal(err)
	}

	backend := &LocalDocBackend{Resolver: staticWorkspaceResolver{roots: map[string]string{"local:BS-Test": root}}}
	entries, err := backend.ListDocs(context.Background(), "local", "BS-Test", DefaultMaxDocBytes)
	if err != nil {
		t.Fatalf("ListDocs failed: %v", err)
	}

	listed := make(map[string]bool, len(entries))
	for _, e := range entries {
		listed[e.Path] = true
	}

	for _, want := range []string{
		"README.md",
		"security/README.md",
		"security/threats/model.yaml",
		"security/dfd/01-system-context.mmd",
		"security/sarif/scan.json",
		"architecture/README.md",
		"architecture/diagrams/c4-containers.mmd",
		"architecture/adrs/0001.md",
	} {
		if !listed[want] {
			t.Errorf("ListDocs missing %q (got %v)", want, listed)
		}
	}

	for _, denied := range []string{
		"security/credentials.json",
		"architecture/ignored.txt",
		"architecture/escape.md",
	} {
		if listed[denied] {
			t.Errorf("ListDocs unexpectedly included %q", denied)
		}
	}

	if _, err := backend.ReadDoc(context.Background(), "local", "BS-Test", "architecture/escape.md", DefaultMaxDocBytes); !errors.Is(err, ErrDocForbidden) {
		t.Errorf("ReadDoc symlink escape: err = %v, want ErrDocForbidden", err)
	}
	if _, err := backend.ReadDoc(context.Background(), "local", "BS-Test", "architecture/huge.md", DefaultMaxDocBytes); !errors.Is(err, ErrDocTooLarge) {
		t.Errorf("ReadDoc oversized: err = %v, want ErrDocTooLarge", err)
	}
}
