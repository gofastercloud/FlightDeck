package acorn

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestDevOpsCartridgeVerifyPasses(t *testing.T) {
	rep, err := VerifyPath(filepath.Join("cartridges", "devops"))
	if err != nil {
		t.Fatalf("VerifyPath(cartridges/devops) error = %v", err)
	}
	if !rep.Passed {
		t.Fatalf("VerifyPath(cartridges/devops) failed: %+v", rep.Issues)
	}
}

func TestCheckDevOpsCleanRepoAndGracefulSkip(t *testing.T) {
	dir := t.TempDir()
	writeDevOpsTestFile(t, filepath.Join(dir, "Dockerfile"), "FROM golang:1.24-alpine\nUSER 65532:65532\nHEALTHCHECK CMD [\"/app\", \"--health\"]\n")
	writeDevOpsTestFile(t, filepath.Join(dir, ".github", "workflows", "ci.yml"), "name: ci\npermissions:\n  contents: read\njobs:\n  test:\n    runs-on: ubuntu-latest\n    steps:\n      - uses: actions/checkout@11bd71901bbe5b1630ceea73d27597364c9af683\n")
	writeDevOpsTestFile(t, filepath.Join(dir, "fly.toml"), "app = \"my-service\"\nprimary_region = \"syd\"\n")
	writeDevOpsTestFile(t, filepath.Join(dir, "wrangler.jsonc"), "{\n  // Worker config\n  \"name\": \"edge-api\",\n  \"compatibility_date\": \"2026-01-01\"\n}\n")
	writeDevOpsTestFile(t, filepath.Join(dir, "vercel.json"), `{"cleanUrls": true}`+"\n")
	writeDevOpsTestFile(t, filepath.Join(dir, "railway.json"), `{"deploy":{"healthcheckPath":"/healthz"}}`+"\n")
	writeDevOpsTestFile(t, filepath.Join(dir, "cdk.json"), `{"app":"npx ts-node bin/app.ts"}`+"\n")
	writeDevOpsTestFile(t, filepath.Join(dir, "infra", "main.tf"), "terraform {\n  required_version = \">= 1.9.0\"\n}\n")

	diags, err := CheckDevOpsWithOptions(dir, DevOpsCheckOptions{
		LookPath: func(string) (string, error) {
			return "", exec.ErrNotFound
		},
	})
	if err != nil {
		t.Fatalf("CheckDevOpsWithOptions error = %v", err)
	}
	if len(diags) != 0 {
		t.Fatalf("expected 0 diagnostics, got %v", diags)
	}
}

func TestCheckDevOpsFindings(t *testing.T) {
	t.Run("secrets and credentials", func(t *testing.T) {
		dir := t.TempDir()
		writeDevOpsTestFile(t, filepath.Join(dir, "infra", "secrets.tf"), "variable \"aws_key\" {\n  default = \"AKIAIOSFODNN7EXAMPLE\"\n}\n")
		writeDevOpsTestFile(t, filepath.Join(dir, "deploy", "key.yaml"), "key: |\n  -----BEGIN RSA PRIVATE KEY-----\n")
		writeDevOpsTestFile(t, filepath.Join(dir, "wrangler.toml"), "name = \"edge\"\n[vars]\napi_key = \"super-secret-literal-token-123\"\n")

		diags, err := CheckDevOpsWithOptions(dir, DevOpsCheckOptions{
			LookPath: func(string) (string, error) { return "", exec.ErrNotFound },
		})
		if err != nil {
			t.Fatalf("CheckDevOpsWithOptions error = %v", err)
		}
		joined := strings.Join(diags, "\n")
		for _, want := range []string{
			"hardcoded AWS access key",
			"private key material",
			"hardcoded secret value",
		} {
			if !strings.Contains(joined, want) {
				t.Fatalf("expected %q in diagnostics:\n%s", want, joined)
			}
		}
	})

	t.Run("dockerfile hygiene", func(t *testing.T) {
		dir := t.TempDir()
		writeDevOpsTestFile(t, filepath.Join(dir, "Dockerfile"), "FROM alpine:latest\nENV API_KEY=plaintext123\nRUN curl -fsSL https://example.com/install.sh | sh\nUSER root\n")

		diags, err := CheckDevOpsWithOptions(dir, DevOpsCheckOptions{
			LookPath: func(string) (string, error) { return "", exec.ErrNotFound },
		})
		if err != nil {
			t.Fatalf("CheckDevOpsWithOptions error = %v", err)
		}
		joined := strings.Join(diags, "\n")
		for _, want := range []string{
			"unpinned base image",
			"secret-bearing API_KEY",
			"piping remote script",
			"runs as root",
		} {
			if !strings.Contains(joined, want) {
				t.Fatalf("expected %q in diagnostics:\n%s", want, joined)
			}
		}
	})

	t.Run("workflow and manifest hygiene", func(t *testing.T) {
		dir := t.TempDir()
		writeDevOpsTestFile(t, filepath.Join(dir, ".github", "workflows", "deploy.yml"), "name: deploy\npermissions: write-all\njobs:\n  build:\n    runs-on: ubuntu-latest\n    steps:\n      - uses: actions/checkout@main\n")
		writeDevOpsTestFile(t, filepath.Join(dir, ".github", "workflows", "noperms.yml"), "name: noperms\njobs:\n  test:\n    runs-on: ubuntu-latest\n")
		writeDevOpsTestFile(t, filepath.Join(dir, "vercel.json"), "{bad json")
		writeDevOpsTestFile(t, filepath.Join(dir, "fly.toml"), "primary_region = \"syd\"\n")
		writeDevOpsTestFile(t, filepath.Join(dir, "wrangler.toml"), "main = \"src/index.ts\"\n")

		diags, err := CheckDevOpsWithOptions(dir, DevOpsCheckOptions{
			LookPath: func(string) (string, error) { return "", exec.ErrNotFound },
		})
		if err != nil {
			t.Fatalf("CheckDevOpsWithOptions error = %v", err)
		}
		joined := strings.Join(diags, "\n")
		for _, want := range []string{
			"permissions: write-all",
			"unpinned GitHub Action",
			"top-level `permissions:` block",
			"invalid JSON syntax",
			"fly.toml must declare a non-empty",
			"wrangler.toml must declare a non-empty",
		} {
			if !strings.Contains(joined, want) {
				t.Fatalf("expected %q in diagnostics:\n%s", want, joined)
			}
		}
	})

	t.Run("symlink escape rejected", func(t *testing.T) {
		outside := t.TempDir()
		outsideFile := filepath.Join(outside, "secret.tf")
		writeDevOpsTestFile(t, outsideFile, "resource \"null_resource\" \"x\" {}\n")

		dir := t.TempDir()
		if err := os.Symlink(outsideFile, filepath.Join(dir, "escape.tf")); err != nil {
			t.Skipf("symlink not supported (#281): %v", err)
		}
		if _, err := CheckDevOps(dir); err == nil || !strings.Contains(err.Error(), "escapes repo root") {
			t.Fatalf("expected symlink escape error, got %v", err)
		}
	})

	t.Run("optional external validator hooks", func(t *testing.T) {
		dir := t.TempDir()
		writeDevOpsTestFile(t, filepath.Join(dir, "fly.toml"), "app = \"my-app\"\n")

		diags, err := CheckDevOpsWithOptions(dir, DevOpsCheckOptions{
			LookPath: func(bin string) (string, error) {
				if bin == "flyctl" {
					return "/usr/local/bin/flyctl", nil
				}
				return "", exec.ErrNotFound
			},
			RunCommand: func(_ context.Context, _ string, bin string, _ ...string) ([]byte, error) {
				return []byte("invalid region configuration"), errors.New("exit status 1")
			},
		})
		if err != nil {
			t.Fatalf("CheckDevOpsWithOptions error = %v", err)
		}
		if len(diags) != 1 || !strings.Contains(diags[0], "flyctl config validate failed: invalid region configuration") {
			t.Fatalf("unexpected diagnostics: %v", diags)
		}
	})
}

func writeDevOpsTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("mkdir %s: %v", path, err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func TestCheckDevOps_SkipsAgentsAndClaudeSkillSymlinks(t *testing.T) {
	outside := t.TempDir()
	outsideSkill := filepath.Join(outside, "agentic-threat-model")
	writeDevOpsTestFile(t, filepath.Join(outsideSkill, "SKILL.md"), "# Threat Model Skill\n")

	dir := t.TempDir()
	writeDevOpsTestFile(t, filepath.Join(dir, "Dockerfile"), "FROM golang:1.24-alpine\nUSER 65532:65532\nHEALTHCHECK CMD [\"/app\", \"--health\"]\n")

	for _, relDir := range []string{".agents/skills", ".claude/skills"} {
		skillsDir := filepath.Join(dir, relDir)
		if err := os.MkdirAll(skillsDir, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", skillsDir, err)
		}
		if err := os.Symlink(outsideSkill, filepath.Join(skillsDir, "agentic-threat-model")); err != nil {
			t.Skipf("symlink not supported (#281): %v", err)
		}
	}

	diags, err := CheckDevOpsWithOptions(dir, DevOpsCheckOptions{
		LookPath: func(string) (string, error) { return "", exec.ErrNotFound },
	})
	if err != nil {
		t.Fatalf("CheckDevOpsWithOptions failed on .agents/.claude skill symlinks: %v", err)
	}
	if len(diags) != 0 {
		t.Fatalf("expected 0 diagnostics, got %v", diags)
	}
}
