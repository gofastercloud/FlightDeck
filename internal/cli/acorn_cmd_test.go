package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gofastercloud/bordersquirrel/internal/acorn"
)

func setupTestAcornOrgPack(t *testing.T) string {
	t.Helper()
	orgPack := t.TempDir()
	root := filepath.Join(orgPack, "acorns", "lean4-proof")
	if err := os.MkdirAll(filepath.Join(root, "personas"), 0o755); err != nil {
		t.Fatalf("mkdir personas: %v", err)
	}
	if err := os.MkdirAll(filepath.Join(root, "skills", "tactics"), 0o755); err != nil {
		t.Fatalf("mkdir skills: %v", err)
	}
	manifest := `{
		"name": "lean4-proof",
		"version": "1.2.0",
		"description": "Formal Lean 4 proof engineering",
		"artifact_mode": "proof",
		"grant_defaults": {
			"allowed_write_globs": ["*.lean", "lakefile.lean"],
			"locked_globs": ["lake-manifest.json"],
			"allow_web_research": false
		},
		"verify": {
			"revert_check": false,
			"layer1_commands": [
				{"name": "lake-build", "command": "lake", "args": ["build"]}
			]
		},
		"runtime": {
			"watchdog_active_procs": ["lean", "lake"],
			"preview_port": false,
			"doctor_binaries": [
				{"name": "lake", "required": true, "install": "elan toolchain install stable"}
			]
		}
	}`
	if err := os.WriteFile(filepath.Join(root, "acorn.json"), []byte(manifest), 0o644); err != nil {
		t.Fatalf("write acorn.json: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "personas", "builder.md"), []byte("# Builder\n"), 0o644); err != nil {
		t.Fatalf("write persona: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "skills", "tactics", "SKILL.md"), []byte("# Tactics\n"), 0o644); err != nil {
		t.Fatalf("write skill: %v", err)
	}
	return orgPack
}

func TestRunAcornCmdListAndShow(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	orgPack := setupTestAcornOrgPack(t)

	t.Run("list text", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		code := runAcornCmd([]string{"list", "--org-pack", orgPack}, &out, &errBuf)
		if code != 0 {
			t.Fatalf("code = %d, stderr = %s", code, errBuf.String())
		}
		got := out.String()
		if !strings.Contains(got, "lean4-proof") || !strings.Contains(got, "1.2.0") || !strings.Contains(got, "proof") {
			t.Fatalf("unexpected list output:\n%s", got)
		}
	})

	t.Run("list json", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		code := runAcornCmd([]string{"list", "--json", "--org-pack", orgPack}, &out, &errBuf)
		if code != 0 {
			t.Fatalf("code = %d, stderr = %s", code, errBuf.String())
		}
		var views []acornSummaryView
		if err := json.Unmarshal(out.Bytes(), &views); err != nil {
			t.Fatalf("unmarshal json: %v\n%s", err, out.String())
		}
		var found bool
		for _, v := range views {
			if v.Name == "lean4-proof" && v.Version == "1.2.0" && v.Source == "org" {
				found = true
			}
		}
		if !found {
			t.Fatalf("expected lean4-proof in json list: %+v", views)
		}
	})

	t.Run("show text", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		code := runAcornCmd([]string{"show", "--org-pack", orgPack, "lean4-proof"}, &out, &errBuf)
		if code != 0 {
			t.Fatalf("code = %d, stderr = %s", code, errBuf.String())
		}
		got := out.String()
		for _, want := range []string{
			"Name:          lean4-proof",
			"Version:       1.2.0",
			"Source:        org",
			"Artifact Mode: proof",
			"Personas:      builder",
			"Skills:        tactics",
			"revert_check=false",
			"lake-build: lake build",
			"watchdog_active_procs=lean, lake",
			"lake (required, install: elan toolchain install stable)",
		} {
			if !strings.Contains(got, want) {
				t.Fatalf("show output missing %q:\n%s", want, got)
			}
		}
	})

	t.Run("show json", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		code := runAcornCmd([]string{"show", "--json", "--org-pack", orgPack, "lean4-proof"}, &out, &errBuf)
		if code != 0 {
			t.Fatalf("code = %d, stderr = %s", code, errBuf.String())
		}
		var view acornDetailView
		if err := json.Unmarshal(out.Bytes(), &view); err != nil {
			t.Fatalf("unmarshal json: %v\n%s", err, out.String())
		}
		if view.Name != "lean4-proof" || view.RevertCheck || len(view.Personas) != 1 || len(view.Skills) != 1 {
			t.Fatalf("unexpected show json: %+v", view)
		}
	})
}

func TestRunAcornCmdErrors(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())

	cases := []struct {
		name     string
		args     []string
		wantCode int
	}{
		{name: "no args", args: nil, wantCode: 2},
		{name: "unknown subcommand", args: []string{"bogus"}, wantCode: 2},
		{name: "show missing name", args: []string{"show"}, wantCode: 2},
		{name: "show unknown cartridge", args: []string{"show", "does-not-exist"}, wantCode: 1},
		{name: "check missing name", args: []string{"check"}, wantCode: 2},
		{name: "check unknown name", args: []string{"check", "bogus"}, wantCode: 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out, errBuf bytes.Buffer
			code := runAcornCmd(tc.args, &out, &errBuf)
			if code != tc.wantCode {
				t.Fatalf("code = %d, want %d (stderr: %s)", code, tc.wantCode, errBuf.String())
			}
		})
	}
}

func TestRunAcornCmdCheck(t *testing.T) {
	t.Run("threat-model pass", func(t *testing.T) {
		dir := t.TempDir()
		secDir := filepath.Join(dir, "security")
		if err := os.MkdirAll(secDir, 0o755); err != nil {
			t.Fatalf("mkdir security: %v", err)
		}
		if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\nfunc main() {}\n"), 0o644); err != nil {
			t.Fatalf("write main.go: %v", err)
		}
		if err := os.WriteFile(filepath.Join(secDir, "threat-model.md"), []byte("See `main.go:1-2` and ATT&CK: T1190.\n"), 0o644); err != nil {
			t.Fatalf("write threat-model.md: %v", err)
		}

		var out, errBuf bytes.Buffer
		code := runAcornCmd([]string{"check", "threat-model", dir}, &out, &errBuf)
		if code != 0 {
			t.Fatalf("code = %d, want 0 (stdout: %s, stderr: %s)", code, out.String(), errBuf.String())
		}
	})

	t.Run("threat-model fail", func(t *testing.T) {
		dir := t.TempDir()
		secDir := filepath.Join(dir, "security")
		if err := os.MkdirAll(secDir, 0o755); err != nil {
			t.Fatalf("mkdir security: %v", err)
		}
		if err := os.WriteFile(filepath.Join(secDir, "threat-model.md"), []byte("Broken `missing.go:10` and ATT&CK: BADID.\n"), 0o644); err != nil {
			t.Fatalf("write threat-model.md: %v", err)
		}

		var out, errBuf bytes.Buffer
		code := runAcornCmd([]string{"check", "threat-model", dir}, &out, &errBuf)
		if code != 1 {
			t.Fatalf("code = %d, want 1 (stdout: %s, stderr: %s)", code, out.String(), errBuf.String())
		}
		if !strings.Contains(out.String(), "security/threat-model.md:1:1: blocking:") {
			t.Fatalf("expected diagnostic on stdout, got:\n%s", out.String())
		}
	})

	t.Run("studio-density pass", func(t *testing.T) {
		dir := t.TempDir()
		slidesDir := filepath.Join(dir, "slides")
		if err := os.MkdirAll(slidesDir, 0o755); err != nil {
			t.Fatalf("mkdir slides: %v", err)
		}
		if err := os.WriteFile(filepath.Join(slidesDir, "01-intro.md"), []byte("# Intro\n\n- Crisp point one\n- Crisp point two\n"), 0o644); err != nil {
			t.Fatalf("write slide: %v", err)
		}

		var out, errBuf bytes.Buffer
		code := runAcornCmd([]string{"check", "studio-density", dir}, &out, &errBuf)
		if code != 0 {
			t.Fatalf("code = %d, want 0 (stdout: %s, stderr: %s)", code, out.String(), errBuf.String())
		}
	})

	t.Run("studio-density fail", func(t *testing.T) {
		dir := t.TempDir()
		slidesDir := filepath.Join(dir, "slides")
		if err := os.MkdirAll(slidesDir, 0o755); err != nil {
			t.Fatalf("mkdir slides: %v", err)
		}
		content := "# Crowded\n\n- One\n- Two\n- Three\n- Four\n- Five\n- Six\n"
		if err := os.WriteFile(filepath.Join(slidesDir, "01-crowded.md"), []byte(content), 0o644); err != nil {
			t.Fatalf("write slide: %v", err)
		}

		var out, errBuf bytes.Buffer
		code := runAcornCmd([]string{"check", "studio-density", dir}, &out, &errBuf)
		if code != 1 {
			t.Fatalf("code = %d, want 1 (stdout: %s, stderr: %s)", code, out.String(), errBuf.String())
		}
		if !strings.Contains(out.String(), "slides/01-crowded.md:") || !strings.Contains(out.String(), "blocking:") {
			t.Fatalf("expected density diagnostic on stdout, got:\n%s", out.String())
		}
	})

	t.Run("studio-overflow graceful skip without url", func(t *testing.T) {
		t.Setenv("BSQ_PORT_HTTP", "")
		t.Setenv("FLIGHTDECK_PORT_HTTP", "")
		dir := t.TempDir()

		var out, errBuf bytes.Buffer
		code := runAcornCmd([]string{"check", "studio-overflow", dir}, &out, &errBuf)
		if code != 0 {
			t.Fatalf("code = %d, want 0 (stdout: %s, stderr: %s)", code, out.String(), errBuf.String())
		}
	})

	t.Run("studio-overflow rejects non-loopback url", func(t *testing.T) {
		dir := t.TempDir()
		var out, errBuf bytes.Buffer
		code := runAcornCmd([]string{"check", "studio-overflow", "--url", "https://example.com:8080", dir}, &out, &errBuf)
		if code != 1 {
			t.Fatalf("code = %d, want 1 (stdout: %s, stderr: %s)", code, out.String(), errBuf.String())
		}
		if !strings.Contains(errBuf.String(), "loopback") {
			t.Fatalf("expected loopback error on stderr, got:\n%s", errBuf.String())
		}
	})

	t.Run("help exits 0 on acorn subcommands", func(t *testing.T) {
		for _, args := range [][]string{
			{"--help"},
			{"list", "--help"},
			{"show", "--help"},
			{"check", "--help"},
		} {
			var out, errBuf bytes.Buffer
			code := runAcornCmd(args, &out, &errBuf)
			if code != 0 {
				t.Errorf("runAcornCmd(%v) = %d, want 0 (stderr: %s)", args, code, errBuf.String())
			}
		}
	})

	t.Run("hostmaster pass and advisory", func(t *testing.T) {
		dir := t.TempDir()
		postsDir := filepath.Join(dir, "posts")
		if err := os.MkdirAll(postsDir, 0o755); err != nil {
			t.Fatal(err)
		}
		post := "---\ntitle: \"Draft Post\"\ndate: 2026-12-10\ndraft: true\n---\n\n# Draft Post\n"
		if err := os.WriteFile(filepath.Join(postsDir, "draft.md"), []byte(post), 0o644); err != nil {
			t.Fatal(err)
		}

		var out, errBuf bytes.Buffer
		code := runAcornCmd([]string{"check", "hostmaster", dir}, &out, &errBuf)
		if code != 0 {
			t.Fatalf("code = %d, want 0 (stdout: %s, stderr: %s)", code, out.String(), errBuf.String())
		}
		if !strings.Contains(out.String(), "advisory: [draft-post]") {
			t.Fatalf("expected advisory line on stdout, got:\n%s", out.String())
		}
	})

	t.Run("hostmaster fail and json", func(t *testing.T) {
		dir := t.TempDir()
		contentDir := filepath.Join(dir, "content")
		if err := os.MkdirAll(contentDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(contentDir, "bad.md"), []byte("# Missing Frontmatter\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		var out, errBuf bytes.Buffer
		code := runAcornCmd([]string{"check", "hostmaster", "--json", dir}, &out, &errBuf)
		if code != 1 {
			t.Fatalf("code = %d, want 1 (stdout: %s, stderr: %s)", code, out.String(), errBuf.String())
		}
		var report acorn.HostmasterCheckReport
		if err := json.Unmarshal(out.Bytes(), &report); err != nil {
			t.Fatalf("unmarshal json: %v\n%s", err, out.String())
		}
		if report.Passed || report.FilesChecked != 1 || len(report.Findings) == 0 {
			t.Fatalf("unexpected report: %+v", report)
		}
	})

	t.Run("web-agency help exits 0", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		code := runAcornCmd([]string{"check", "web-agency", "--help"}, &out, &errBuf)
		if code != 0 {
			t.Fatalf("code = %d, want 0 (stderr: %s)", code, errBuf.String())
		}
	})

	t.Run("web-agency pass and json", func(t *testing.T) {
		dir := t.TempDir()
		html := "<!DOCTYPE html><html lang=\"en\"><head><meta name=\"viewport\" content=\"width=device-width, initial-scale=1\"><title>Test</title></head><body><main><h1>Hi</h1></main></body></html>"
		if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte(html), 0o644); err != nil {
			t.Fatal(err)
		}

		var out, errBuf bytes.Buffer
		code := runAcornCmd([]string{"check", "web-agency", "--json", dir}, &out, &errBuf)
		if code != 0 {
			t.Fatalf("code = %d, want 0 (stdout: %s, stderr: %s)", code, out.String(), errBuf.String())
		}
		var report acorn.WebAgencyCheckReport
		if err := json.Unmarshal(out.Bytes(), &report); err != nil {
			t.Fatalf("unmarshal json: %v\n%s", err, out.String())
		}
		if !report.Passed || report.FilesChecked != 1 {
			t.Fatalf("unexpected report: %+v", report)
		}
	})

	t.Run("web-agency fail and ssrf guard", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "bad.html"), []byte("<html><body><img src=\"x.png\"></body></html>"), 0o644); err != nil {
			t.Fatal(err)
		}

		var out, errBuf bytes.Buffer
		code := runAcornCmd([]string{"check", "web-agency", dir}, &out, &errBuf)
		if code != 1 {
			t.Fatalf("code = %d, want 1", code)
		}
		if !strings.Contains(out.String(), "blocking:") {
			t.Fatalf("expected blocking diagnostic, got:\n%s", out.String())
		}

		var out2, errBuf2 bytes.Buffer
		code2 := runAcornCmd([]string{"check", "web-agency", "--url", "https://example.com", dir}, &out2, &errBuf2)
		if code2 != 1 {
			t.Fatalf("expected SSRF rejection code 1, got %d", code2)
		}
		if !strings.Contains(errBuf2.String(), "loopback") {
			t.Fatalf("expected loopback error, got:\n%s", errBuf2.String())
		}
	})
}
