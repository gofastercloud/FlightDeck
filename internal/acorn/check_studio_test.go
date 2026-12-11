package acorn

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestBuiltinPressAndStudioLoadAndList(t *testing.T) {
	opts := LoadOptions{}

	summaries, err := List(opts)
	if err != nil {
		t.Fatalf("List(builtin) failed: %v", err)
	}

	names := make([]string, 0, len(summaries))
	for _, s := range summaries {
		names = append(names, s.Name)
	}
	for _, want := range []string{"press", "studio"} {
		if !slices.Contains(names, want) {
			t.Fatalf("List(builtin) missing %q; got %v", want, names)
		}
	}

	press, err := Load("press", opts)
	if err != nil {
		t.Fatalf("Load(press) failed: %v", err)
	}
	if press.Manifest.ArtifactMode != ArtifactModeDocument {
		t.Errorf("press ArtifactMode = %q, want %q", press.Manifest.ArtifactMode, ArtifactModeDocument)
	}
	if press.Manifest.Verify.EffectiveRevertCheck(press.Manifest.ArtifactMode) {
		t.Errorf("press EffectiveRevertCheck = true, want false")
	}
	if len(press.Skills) != 1 || press.Skills[0].Name != "editorial-press" {
		t.Errorf("press Skills = %+v, want [editorial-press]", press.Skills)
	}
	for _, role := range ValidPersonaRoles {
		if strings.TrimSpace(press.Personas[role]) == "" {
			t.Errorf("press missing persona %q", role)
		}
	}
	if strings.TrimSpace(press.CriticRubric) == "" {
		t.Errorf("press missing critic-rubric.md")
	}

	studio, err := Load("studio", opts)
	if err != nil {
		t.Fatalf("Load(studio) failed: %v", err)
	}
	if studio.Manifest.ArtifactMode != ArtifactModeDocument {
		t.Errorf("studio ArtifactMode = %q, want %q", studio.Manifest.ArtifactMode, ArtifactModeDocument)
	}
	if !studio.Manifest.Runtime.PreviewPort {
		t.Errorf("studio Runtime.PreviewPort = false, want true")
	}
	if len(studio.Skills) != 1 || studio.Skills[0].Name != "studio-deck" {
		t.Errorf("studio Skills = %+v, want [studio-deck]", studio.Skills)
	}
	for _, role := range ValidPersonaRoles {
		if strings.TrimSpace(studio.Personas[role]) == "" {
			t.Errorf("studio missing persona %q", role)
		}
	}
	if strings.TrimSpace(studio.CriticRubric) == "" {
		t.Errorf("studio missing critic-rubric.md")
	}
}

func TestCheckStudioDensityMissingSlidesDir(t *testing.T) {
	dir := t.TempDir()
	diags, err := CheckStudioDensity(dir)
	if err != nil {
		t.Fatalf("CheckStudioDensity() error = %v, want nil", err)
	}
	if len(diags) != 0 {
		t.Fatalf("CheckStudioDensity() = %v, want nil", diags)
	}
}

func TestCheckStudioDensityPassesWithinBudget(t *testing.T) {
	dir := t.TempDir()
	slidesDir := filepath.Join(dir, "slides")
	if err := os.MkdirAll(slidesDir, 0o755); err != nil {
		t.Fatal(err)
	}

	md := `---
marp: true
theme: corporate
paginate: true
---

<!-- Speaker note: this comment has many extra words that must not be counted toward the slide budget at all -->

# Revenue grew 24% year on year

- [Enterprise tier](https://example.com/very/long/url/that/should/not/count/as/words) drove most net-new ARR
- Churn fell below 3% in Q4
- Gross margin reached 81%
- Self-serve onboarding cut activation time
- Partner channel doubled deal velocity

![ARR chart](https://example.com/assets/arr-chart-2026.svg)

` + "```go\n" + `// Fenced code blocks are ignored even with many lines
func example() {
	for i := 0; i < 100; i++ {
		println("ignored", i)
	}
}
` + "```" + `

---

## Second slide stays concise

1. First ordered takeaway
2. Second ordered takeaway
`
	if err := os.WriteFile(filepath.Join(slidesDir, "01-exec.md"), []byte(md), 0o644); err != nil {
		t.Fatal(err)
	}

	diags, err := CheckStudioDensity(dir)
	if err != nil {
		t.Fatalf("CheckStudioDensity() error = %v", err)
	}
	if len(diags) != 0 {
		t.Fatalf("CheckStudioDensity() = %v, want empty", diags)
	}
}

func TestCheckStudioDensityDetectsBulletAndWordViolations(t *testing.T) {
	dir := t.TempDir()
	slidesDir := filepath.Join(dir, "slides")
	if err := os.MkdirAll(slidesDir, 0o755); err != nil {
		t.Fatal(err)
	}

	md := `---
marp: true
---

# Clean slide

- One
- Two

---

# Too many bullets

- Bullet one
- Bullet two
- Bullet three
- Bullet four
- Bullet five
- Bullet six

---

# Too many words on this slide

This paragraph deliberately packs far too many words onto a single executive slide so that the deterministic density verifier triggers a blocking word count diagnostic. Adding even more filler words here guarantees we exceed forty-five visible words without needing any bullet points at all.
`
	if err := os.WriteFile(filepath.Join(slidesDir, "02-dense.md"), []byte(md), 0o644); err != nil {
		t.Fatal(err)
	}

	diags, err := CheckStudioDensity(dir)
	if err != nil {
		t.Fatalf("CheckStudioDensity() error = %v", err)
	}

	want := []string{
		"slides/02-dense.md:12:1: blocking: slide 2 has 6 bullets (max 5)",
		"slides/02-dense.md:23:1: blocking: slide 3 has 50 words (max 45)",
	}
	if !slices.Equal(diags, want) {
		t.Fatalf("CheckStudioDensity() =\n  %v\nwant:\n  %v", diags, want)
	}
}

func TestCheckStudioDensityRejectsSymlinkEscape(t *testing.T) {
	dir := t.TempDir()
	outside := t.TempDir()
	outsideFile := filepath.Join(outside, "escape.md")
	if err := os.WriteFile(outsideFile, []byte("# Outside\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	slidesDir := filepath.Join(dir, "slides")
	if err := os.MkdirAll(slidesDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(slidesDir, "escape.md")); err != nil {
		t.Skipf("symlinks unsupported (#281): %v", err)
	}

	if _, err := CheckStudioDensity(dir); err == nil {
		t.Fatalf("CheckStudioDensity() succeeded on escaping symlink, want error")
	}
}

func TestCheckStudioOverflowGracefulSkipsAndSSRFGuard(t *testing.T) {
	dir := t.TempDir()

	// Empty previewURL -> graceful skip.
	diags, err := CheckStudioOverflow(dir, "", func(string) (string, error) {
		return "/usr/bin/chromium", nil
	})
	if err != nil || len(diags) != 0 {
		t.Fatalf("empty previewURL got (%v, %v), want (nil, nil)", diags, err)
	}

	// Missing Chromium -> graceful skip.
	diags, err = CheckStudioOverflow(dir, "http://127.0.0.1:8080", func(string) (string, error) {
		return "", errors.New("not found")
	})
	if err != nil || len(diags) != 0 {
		t.Fatalf("missing browser got (%v, %v), want (nil, nil)", diags, err)
	}

	// Non-loopback URL -> SSRF error.
	for _, badURL := range []string{
		"https://example.com/slides",
		"http://169.254.169.254/latest/meta-data/",
		"file:///etc/passwd",
	} {
		if _, err := CheckStudioOverflow(dir, badURL, nil); err == nil {
			t.Errorf("CheckStudioOverflow(%q) = nil error, want SSRF rejection", badURL)
		}
	}
}

func TestCheckStudioOverflowWithMockChromium(t *testing.T) {
	dir := t.TempDir()
	binDir := t.TempDir()

	mockChrome := filepath.Join(binDir, "chromium")
	script := `#!/bin/sh
case "$STUDIO_MOCK_MODE" in
  empty)
    exit 0
    ;;
  overflow)
    echo '<div class="slide" data-overflow="true">overflow</div>'
    exit 0
    ;;
  *)
    echo '<html><body><section>clean</section></body></html>'
    exit 0
    ;;
esac
`
	if err := os.WriteFile(mockChrome, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}

	lookPath := func(name string) (string, error) {
		if name == "chromium" {
			return mockChrome, nil
		}
		return "", errors.New("not found")
	}

	t.Setenv("STUDIO_MOCK_MODE", "clean")
	diags, err := CheckStudioOverflow(dir, "http://localhost:4321", lookPath)
	if err != nil || len(diags) != 0 {
		t.Fatalf("clean DOM got (%v, %v), want (nil, nil)", diags, err)
	}

	t.Setenv("STUDIO_MOCK_MODE", "empty")
	diags, err = CheckStudioOverflow(dir, "http://[::1]:4321", lookPath)
	if err != nil || len(diags) != 1 || !strings.Contains(diags[0], "empty DOM") {
		t.Fatalf("empty DOM got (%v, %v), want 1 empty DOM advisory", diags, err)
	}

	t.Setenv("STUDIO_MOCK_MODE", "overflow")
	diags, err = CheckStudioOverflow(dir, "http://127.0.0.1:4321", lookPath)
	if err != nil || len(diags) != 1 || !strings.Contains(diags[0], "overflow markers") {
		t.Fatalf("overflow DOM got (%v, %v), want 1 overflow advisory", diags, err)
	}
}
