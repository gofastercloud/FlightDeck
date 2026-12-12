package hook

import (
	"os"
	"path/filepath"
	"testing"
)

func writeTestAcornCartridge(t *testing.T, baseDir, name, manifestJSON string, personas map[string]string, rubric string) string {
	t.Helper()
	dir := filepath.Join(baseDir, "acorns", name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "acorn.json"), []byte(manifestJSON), 0o644); err != nil {
		t.Fatal(err)
	}
	if len(personas) > 0 {
		pDir := filepath.Join(dir, "personas")
		if err := os.MkdirAll(pDir, 0o755); err != nil {
			t.Fatal(err)
		}
		for role, content := range personas {
			if err := os.WriteFile(filepath.Join(pDir, role+".md"), []byte(content), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	if rubric != "" {
		if err := os.WriteFile(filepath.Join(dir, "critic-rubric.md"), []byte(rubric), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}
