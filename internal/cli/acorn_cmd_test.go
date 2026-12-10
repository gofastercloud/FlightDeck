package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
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
