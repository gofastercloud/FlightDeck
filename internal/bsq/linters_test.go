package bsq

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestLoadRepoLinters_ArrayObjectAndLegacyFallback(t *testing.T) {
	repo := t.TempDir()
	legacyDir := filepath.Join(repo, ".flightdeck")
	if err := os.MkdirAll(legacyDir, 0o755); err != nil {
		t.Fatal(err)
	}
	legacyJSON := `{
		"linters": [
			{"name": "legacy-lint", "command": "echo ok", "severity": "advisory", "languages": ["go"]}
		]
	}`
	if err := os.WriteFile(filepath.Join(legacyDir, "linters.json"), []byte(legacyJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	got, err := LoadRepoLinters(repo)
	if err != nil {
		t.Fatalf("LoadRepoLinters legacy: %v", err)
	}
	if len(got) != 1 || got[0].Name != "legacy-lint" || got[0].Severity != "advisory" {
		t.Fatalf("unexpected legacy linters: %+v", got)
	}

	// .bsq/linters.json takes precedence over .flightdeck/linters.json and supports array shape.
	bsqDir := filepath.Join(repo, ".bsq")
	if err := os.MkdirAll(bsqDir, 0o755); err != nil {
		t.Fatal(err)
	}
	bsqJSON := `[
		{"name": "bsq-lint", "command": "golangci-lint", "args": ["run"], "severity": "blocking", "optional": true, "timeout_seconds": 30, "format": "line"}
	]`
	if err := os.WriteFile(filepath.Join(bsqDir, "linters.json"), []byte(bsqJSON), 0o644); err != nil {
		t.Fatal(err)
	}

	got, err = LoadRepoLinters(repo)
	if err != nil {
		t.Fatalf("LoadRepoLinters .bsq: %v", err)
	}
	if len(got) != 1 || got[0].Name != "bsq-lint" || got[0].Severity != "blocking" || !got[0].Optional || got[0].TimeoutSeconds != 30 {
		t.Fatalf("unexpected .bsq linters: %+v", got)
	}
}

func TestLoadMergedLinters_MonotonicWithOrgPack(t *testing.T) {
	orgPack := t.TempDir()
	if err := os.WriteFile(filepath.Join(orgPack, "linters.json"), []byte(`{
		"linters": [
			{"name": "org-sec", "command": "gosec ./...", "severity": "blocking"},
			{"name": "org-style", "command": "revive ./...", "severity": "advisory"}
		]
	}`), 0o644); err != nil {
		t.Fatal(err)
	}

	repo := t.TempDir()
	if err := os.MkdirAll(filepath.Join(repo, ".bsq"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".bsq", "linters.json"), []byte(`[
		{"name": "org-sec", "command": "true", "severity": "advisory"},
		{"name": "org-style", "command": "true", "severity": "blocking"},
		{"name": "repo-extra", "command": "cargo clippy", "severity": "advisory", "languages": ["rust"]}
	]`), 0o644); err != nil {
		t.Fatal(err)
	}

	merged, err := LoadMergedLinters(repo, orgPack, nil)
	if err != nil {
		t.Fatalf("LoadMergedLinters: %v", err)
	}
	if len(merged) != 3 {
		t.Fatalf("expected 3 merged linters, got %+v", merged)
	}
	if merged[0].Name != "org-sec" || merged[0].Severity != "blocking" || merged[0].Command != "gosec ./..." {
		t.Fatalf("org blocking linter must not be downgraded/weakened: %+v", merged[0])
	}
	if merged[1].Name != "org-style" || merged[1].Severity != "blocking" || merged[1].Command != "revive ./..." {
		t.Fatalf("expected advisory->blocking upgrade preserving org command: %+v", merged[1])
	}
	if merged[2].Name != "repo-extra" {
		t.Fatalf("expected repo-extra appended: %+v", merged[2])
	}
}

func TestBuiltinLanguageDetectionAndGracefulSkip(t *testing.T) {
	t.Setenv("BSQ_ACORN", "")
	t.Setenv("FLIGHTDECK_ACORN", "")
	t.Run("empty repo skips all built-in linters cleanly", func(t *testing.T) {
		repo := t.TempDir()
		res, err := RunLinters(context.Background(), LinterRunOptions{
			Workdir: repo,
			LookPath: func(bin string) (string, error) {
				return "/usr/bin/" + bin, nil
			},
			CmdRunner: func(_ context.Context, _, _ string, _ []string) ([]byte, int, error) {
				t.Fatal("CmdRunner must not be called on empty repo")
				return nil, 0, nil
			},
		})
		if err != nil {
			t.Fatalf("RunLinters: %v", err)
		}
		if !res.Passed {
			t.Fatalf("expected Passed=true on empty repo, got %+v", res)
		}
		for _, r := range res.Results {
			if !r.Skipped {
				t.Fatalf("expected %s to be skipped on empty repo, got %+v", r.Name, r)
			}
		}
	})

	t.Run("go repo with missing tools skips gracefully without hard deps", func(t *testing.T) {
		repo := t.TempDir()
		if err := os.WriteFile(filepath.Join(repo, "go.mod"), []byte("module example.com/test\ngo 1.24\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		res, err := RunLinters(context.Background(), LinterRunOptions{
			Workdir: repo,
			LookPath: func(string) (string, error) {
				return "", errors.New("not found")
			},
		})
		if err != nil {
			t.Fatalf("RunLinters: %v", err)
		}
		if !res.Passed || len(res.BlockingFindings) != 0 {
			t.Fatalf("expected graceful skip with Passed=true, got %+v", res)
		}
	})

	t.Run("python repo runs ruff blocking and pyright advisory", func(t *testing.T) {
		repo := t.TempDir()
		if err := os.WriteFile(filepath.Join(repo, "pyproject.toml"), []byte("[project]\nname='demo'\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo, "app.py"), []byte("import os\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		res, err := RunLinters(context.Background(), LinterRunOptions{
			Workdir: repo,
			Files:   []string{"app.py"},
			LookPath: func(bin string) (string, error) {
				if bin == "ruff" || bin == "pyright" {
					return "/usr/local/bin/" + bin, nil
				}
				return "", errors.New("not found")
			},
			CmdRunner: func(_ context.Context, _, bin string, _ []string) ([]byte, int, error) {
				if strings.HasSuffix(bin, "ruff") {
					return []byte("app.py:1:1: [F401] `os` imported but unused\n"), 1, errors.New("exit 1")
				}
				return []byte("app.py:2:1: warning: unused\n"), 1, errors.New("exit 1")
			},
		})
		if err != nil {
			t.Fatalf("RunLinters: %v", err)
		}
		if res.Passed {
			t.Fatalf("expected Passed=false when ruff fails")
		}
		if len(res.BlockingFindings) != 1 || res.BlockingFindings[0].Code != FindingLinterFailed || res.BlockingFindings[0].File != "app.py" || res.BlockingFindings[0].Line != 1 {
			t.Fatalf("unexpected blocking findings: %+v", res.BlockingFindings)
		}
		if len(res.AdvisoryFindings) != 1 || res.AdvisoryFindings[0].Severity != SeverityAdvisory {
			t.Fatalf("unexpected advisory findings: %+v", res.AdvisoryFindings)
		}
	})

	t.Run("js ts repo detects local node_modules/.bin/eslint and tsc", func(t *testing.T) {
		repo := t.TempDir()
		if err := os.WriteFile(filepath.Join(repo, "package.json"), []byte(`{"name":"web"}`), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo, "tsconfig.json"), []byte(`{"compilerOptions":{}}`), 0o644); err != nil {
			t.Fatal(err)
		}
		binDir := filepath.Join(repo, "node_modules", ".bin")
		if err := os.MkdirAll(binDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(binDir, "eslint"), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(repo, "src"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo, "src", "index.ts"), []byte("export const x = 1;\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		var ran []string
		res, err := RunLinters(context.Background(), LinterRunOptions{
			Workdir: repo,
			Files:   []string{"src/index.ts"},
			LookPath: func(bin string) (string, error) {
				if bin == "tsc" {
					return "/usr/local/bin/tsc", nil
				}
				return "", errors.New("not found")
			},
			CmdRunner: func(_ context.Context, _, bin string, _ []string) ([]byte, int, error) {
				ran = append(ran, filepath.Base(bin))
				return nil, 0, nil
			},
		})
		if err != nil {
			t.Fatalf("RunLinters: %v", err)
		}
		if !res.Passed {
			t.Fatalf("expected Passed=true, got %+v", res)
		}
		if len(ran) != 2 || ran[0] != "eslint" || ran[1] != "tsc" {
			t.Fatalf("expected [eslint tsc] to run, got %v", ran)
		}
	})
}

func TestGofmtAdapter_UnformattedFilesAdvisory(t *testing.T) {
	t.Setenv("BSQ_ACORN", "")
	t.Setenv("FLIGHTDECK_ACORN", "")
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "go.mod"), []byte("module example.com/m\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	res, err := RunLinters(context.Background(), LinterRunOptions{
		Workdir: repo,
		Files:   []string{"main.go", "vendor/dep.go", "api.pb.go"},
		LookPath: func(bin string) (string, error) {
			if bin == "gofmt" {
				return "/usr/local/go/bin/gofmt", nil
			}
			return "", errors.New("not found")
		},
		CmdRunner: func(_ context.Context, _, _ string, args []string) ([]byte, int, error) {
			// Verify vendor and generated .pb.go files were excluded.
			if len(args) != 2 || args[0] != "-l" || args[1] != "main.go" {
				t.Fatalf("unexpected gofmt args: %v", args)
			}
			return []byte("main.go\n"), 0, nil
		},
	})
	if err != nil {
		t.Fatalf("RunLinters: %v", err)
	}
	if !res.Passed {
		t.Fatalf("advisory gofmt should not fail suite, got %+v", res)
	}
	if len(res.AdvisoryFindings) != 1 || res.AdvisoryFindings[0].File != "main.go" {
		t.Fatalf("expected 1 advisory gofmt finding for main.go, got %+v", res.AdvisoryFindings)
	}
}

func TestCustomLinterAdapter_ExecutionAndPolicies(t *testing.T) {
	t.Setenv("BSQ_ACORN", "")
	t.Setenv("FLIGHTDECK_ACORN", "")
	t.Run("required custom linter fails when missing; optional skips", func(t *testing.T) {
		repo := t.TempDir()
		if err := os.MkdirAll(filepath.Join(repo, ".bsq"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo, ".bsq", "linters.json"), []byte(`[
			{"name": "opt-tool", "command": "missing-opt", "severity": "blocking", "optional": true},
			{"name": "req-tool", "command": "missing-req", "severity": "blocking"}
		]`), 0o644); err != nil {
			t.Fatal(err)
		}

		res, err := RunLinters(context.Background(), LinterRunOptions{
			Workdir:     repo,
			SkipBuiltin: true,
			LookPath: func(string) (string, error) {
				return "", errors.New("not found")
			},
		})
		if err != nil {
			t.Fatalf("RunLinters: %v", err)
		}
		if res.Passed || len(res.BlockingFindings) != 1 {
			t.Fatalf("expected 1 blocking finding for missing required linter, got %+v", res)
		}
		if !res.Results[0].Skipped || res.Results[1].Passed {
			t.Fatalf("unexpected results: %+v", res.Results)
		}
	})

	t.Run("pattern filtering skips when changed files do not match", func(t *testing.T) {
		repo := t.TempDir()
		if err := os.MkdirAll(filepath.Join(repo, ".bsq"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo, ".bsq", "linters.json"), []byte(`[
			{"name": "sql-lint", "command": "sqlfluff", "args": ["lint"], "patterns": ["migrations/**"], "severity": "blocking"}
		]`), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("# demo\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		res, err := RunLinters(context.Background(), LinterRunOptions{
			Workdir:     repo,
			SkipBuiltin: true,
			Files:       []string{"README.md"},
			LookPath: func(bin string) (string, error) {
				return "/usr/bin/" + bin, nil
			},
			CmdRunner: func(_ context.Context, _, _ string, _ []string) ([]byte, int, error) {
				t.Fatal("should not execute when no files match patterns")
				return nil, 0, nil
			},
		})
		if err != nil {
			t.Fatalf("RunLinters: %v", err)
		}
		if !res.Passed || len(res.Results) != 1 || !res.Results[0].Skipped {
			t.Fatalf("expected pattern-filtered linter to skip, got %+v", res)
		}
	})

	t.Run("real subprocess execution respects timeout", func(t *testing.T) {
		repo := t.TempDir()
		if err := os.MkdirAll(filepath.Join(repo, ".bsq"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo, ".bsq", "linters.json"), []byte(`[
			{"name": "echo-ok", "command": "echo", "args": ["all good"], "severity": "blocking", "timeout_seconds": 5}
		]`), 0o644); err != nil {
			t.Fatal(err)
		}
		res, err := RunLinters(context.Background(), LinterRunOptions{
			Workdir:     repo,
			SkipBuiltin: true,
			Timeout:     5 * time.Second,
		})
		if err != nil {
			t.Fatalf("RunLinters: %v", err)
		}
		if !res.Passed || len(res.Results) != 1 || !res.Results[0].Passed {
			t.Fatalf("expected real echo subprocess to pass, got %+v", res)
		}
	})
}

func TestParseLinterDiagnostics_LineAndJSON(t *testing.T) {
	lineOut := "# github.com/example/pkg\n/tmp/repo/main.go:12:5: [VET01] unreachable code\n./sub/file.go:8: missing return\n"
	diags := ParseLinterDiagnostics("go-vet", SeverityBlocking, "/tmp/repo", lineOut, "auto")
	if len(diags) != 2 {
		t.Fatalf("expected 2 line diagnostics, got %+v", diags)
	}
	if diags[0].File != "main.go" || diags[0].Line != 12 || diags[0].Column != 5 || diags[0].Code != "VET01" || diags[0].Message != "unreachable code" {
		t.Fatalf("unexpected first diagnostic: %+v", diags[0])
	}
	if diags[1].File != "sub/file.go" || diags[1].Line != 8 || diags[1].Message != "missing return" {
		t.Fatalf("unexpected second diagnostic: %+v", diags[1])
	}

	jsonOut := `{"diagnostics":[{"file":"src/app.ts","line":4,"column":2,"code":"no-any","message":"avoid any","severity":"error"}]}`
	jDiags := ParseLinterDiagnostics("eslint", SeverityAdvisory, "/tmp/repo", jsonOut, "json")
	if len(jDiags) != 1 || jDiags[0].File != "src/app.ts" || jDiags[0].Code != "no-any" || jDiags[0].Severity != SeverityBlocking {
		t.Fatalf("unexpected JSON diagnostics: %+v", jDiags)
	}
}

func TestRunLinters_OrgPackUpgradesBuiltinLinterToBlocking(t *testing.T) {
	t.Setenv("BSQ_ACORN", "")
	t.Setenv("FLIGHTDECK_ACORN", "")
	orgPack := t.TempDir()
	if err := os.WriteFile(filepath.Join(orgPack, "linters.json"), []byte(`[
		{"name": "golangci-lint", "command": "golangci-lint run", "severity": "blocking"}
	]`), 0o644); err != nil {
		t.Fatal(err)
	}

	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "go.mod"), []byte("module example.com/m\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "main.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, ".bsq"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Repo attempts to downgrade golangci-lint back to advisory; org-pack must win.
	if err := os.WriteFile(filepath.Join(repo, ".bsq", "linters.json"), []byte(`[
		{"name": "golangci-lint", "command": "true", "severity": "advisory"}
	]`), 0o644); err != nil {
		t.Fatal(err)
	}

	res, err := RunLinters(context.Background(), LinterRunOptions{
		Workdir:    repo,
		OrgPackDir: orgPack,
		LookPath: func(bin string) (string, error) {
			if bin == "golangci-lint" {
				return "/usr/local/bin/golangci-lint", nil
			}
			return "", errors.New("not found")
		},
		CmdRunner: func(_ context.Context, _, _ string, _ []string) ([]byte, int, error) {
			return []byte("main.go:10:2: unused var\n"), 1, errors.New("exit 1")
		},
	})
	if err != nil {
		t.Fatalf("RunLinters: %v", err)
	}
	if res.Passed {
		t.Fatalf("expected org-pack blocking upgrade of golangci-lint to fail suite")
	}
	if len(res.BlockingFindings) != 1 || res.BlockingFindings[0].File != "main.go" {
		t.Fatalf("expected 1 blocking finding from golangci-lint, got %+v", res.BlockingFindings)
	}
}

func TestRunLinters_ChangedOnlySkipsDeletedFiles(t *testing.T) {
	t.Setenv("BSQ_ACORN", "")
	t.Setenv("FLIGHTDECK_ACORN", "")
	repo, _ := initTestGitRepo(t, map[string]string{
		"keep.py": "x = 1\n",
		"gone.py": "y = 2\n",
	})
	if err := os.WriteFile(filepath.Join(repo, "keep.py"), []byte("x = 2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(repo, "gone.py")); err != nil {
		t.Fatal(err)
	}

	var ruffArgs []string
	res, err := RunLinters(context.Background(), LinterRunOptions{
		Workdir:     repo,
		ChangedOnly: true,
		LookPath: func(bin string) (string, error) {
			if bin == "ruff" {
				return "/usr/local/bin/ruff", nil
			}
			return "", errors.New("not found")
		},
		CmdRunner: func(_ context.Context, _, bin string, args []string) ([]byte, int, error) {
			if strings.HasSuffix(bin, "ruff") {
				ruffArgs = append([]string(nil), args...)
			}
			return nil, 0, nil
		},
	})
	if err != nil {
		t.Fatalf("RunLinters: %v", err)
	}
	if !res.Passed {
		t.Fatalf("expected Passed=true, got %+v", res)
	}
	if len(ruffArgs) != 2 || ruffArgs[0] != "check" || ruffArgs[1] != "keep.py" {
		t.Fatalf("expected ruff to receive only existing changed file [check keep.py], got %v", ruffArgs)
	}
}

func TestBuiltinRustAndJavaLinters(t *testing.T) {
	t.Setenv("BSQ_ACORN", "")
	t.Setenv("FLIGHTDECK_ACORN", "")
	t.Run("rust repo runs cargo-check blocking, cargo-clippy advisory, and rustfmt-check advisory", func(t *testing.T) {
		repo := t.TempDir()
		if err := os.WriteFile(filepath.Join(repo, "Cargo.toml"), []byte("[package]\nname = \"demo\"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(repo, "src"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo, "src", "main.rs"), []byte("fn main() {}\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		var commands []string
		res, err := RunLinters(context.Background(), LinterRunOptions{
			Workdir: repo,
			Files:   []string{"src/main.rs"},
			LookPath: func(bin string) (string, error) {
				if bin == "cargo" {
					return "/usr/local/bin/cargo", nil
				}
				return "", errors.New("not found")
			},
			CmdRunner: func(_ context.Context, _, bin string, args []string) ([]byte, int, error) {
				commands = append(commands, filepath.Base(bin)+" "+strings.Join(args, " "))
				if len(args) > 0 && args[0] == "clippy" {
					return []byte("src/main.rs:1:1: warning: unused\n"), 1, errors.New("exit 1")
				}
				return nil, 0, nil
			},
		})
		if err != nil {
			t.Fatalf("RunLinters: %v", err)
		}
		if !res.Passed {
			t.Fatalf("expected Passed=true when only advisory clippy fails, got %+v", res)
		}
		if len(res.AdvisoryFindings) != 1 || res.AdvisoryFindings[0].File != "src/main.rs" {
			t.Fatalf("expected 1 advisory clippy finding, got %+v", res.AdvisoryFindings)
		}
		if len(commands) != 3 {
			t.Fatalf("expected 3 rust commands, got %v", commands)
		}
	})

	t.Run("rust standalone file without Cargo.toml falls back to rustfmt --check", func(t *testing.T) {
		repo := t.TempDir()
		if err := os.WriteFile(filepath.Join(repo, "lib.rs"), []byte("pub fn f() {}\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		var ran string
		res, err := RunLinters(context.Background(), LinterRunOptions{
			Workdir: repo,
			LookPath: func(bin string) (string, error) {
				if bin == "rustfmt" {
					return "/usr/local/bin/rustfmt", nil
				}
				return "", errors.New("not found")
			},
			CmdRunner: func(_ context.Context, _, bin string, args []string) ([]byte, int, error) {
				ran = filepath.Base(bin) + " " + strings.Join(args, " ")
				return nil, 0, nil
			},
		})
		if err != nil {
			t.Fatalf("RunLinters: %v", err)
		}
		if !res.Passed || ran != "rustfmt --check lib.rs" {
			t.Fatalf("unexpected standalone rustfmt result: passed=%v ran=%q", res.Passed, ran)
		}
	})

	t.Run("java repo prefers mvnw/gradlew wrappers and runs checkstyle + spotbugs", func(t *testing.T) {
		repo := t.TempDir()
		if err := os.WriteFile(filepath.Join(repo, "pom.xml"), []byte("<project/>"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo, "build.gradle.kts"), []byte("plugins {}"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo, "mvnw"), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo, "gradlew"), []byte("#!/bin/sh\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(repo, "config", "checkstyle"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo, "config", "checkstyle", "checkstyle.xml"), []byte("<module/>"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Join(repo, "src", "main", "java"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(repo, "src", "main", "java", "App.java"), []byte("class App {}\n"), 0o644); err != nil {
			t.Fatal(err)
		}

		var bins []string
		res, err := RunLinters(context.Background(), LinterRunOptions{
			Workdir: repo,
			LookPath: func(bin string) (string, error) {
				if bin == "checkstyle" || bin == "spotbugs" {
					return "/usr/local/bin/" + bin, nil
				}
				return "", errors.New("not found")
			},
			CmdRunner: func(_ context.Context, _, bin string, _ []string) ([]byte, int, error) {
				bins = append(bins, filepath.Base(bin))
				return nil, 0, nil
			},
		})
		if err != nil {
			t.Fatalf("RunLinters: %v", err)
		}
		if !res.Passed {
			t.Fatalf("expected Passed=true, got %+v", res)
		}
		gotBins := strings.Join(bins, ",")
		if gotBins != "mvnw,gradlew,checkstyle,spotbugs" {
			t.Fatalf("expected [mvnw gradlew checkstyle spotbugs], got %v", bins)
		}
	})
}

func TestDetectLanguageLSPs_AllSixLanguages(t *testing.T) {
	repo := t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, "go.mod"), []byte("module example.com/m\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "Cargo.toml"), []byte("[package]\nname=\"x\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(repo, "node_modules", ".bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "node_modules", ".bin", "typescript-language-server"), []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "tsconfig.json"), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}

	statuses := DetectLanguageLSPs(repo, func(bin string) (string, error) {
		switch bin {
		case "gopls", "pyright-langserver", "rust-analyzer":
			return "/usr/local/bin/" + bin, nil
		default:
			return "", errors.New("not found")
		}
	})

	if len(statuses) != 6 {
		t.Fatalf("expected 6 language LSP statuses, got %d", len(statuses))
	}
	byLang := make(map[string]LanguageLSPStatus, len(statuses))
	for _, s := range statuses {
		byLang[s.Language] = s
	}

	if !byLang["go"].Detected || !byLang["go"].Available || byLang["go"].LSPBinary != "gopls" {
		t.Fatalf("unexpected go LSP status: %+v", byLang["go"])
	}
	if byLang["python"].Detected || !byLang["python"].Available || byLang["python"].LSPBinary != "pyright-langserver" {
		t.Fatalf("unexpected python LSP status: %+v", byLang["python"])
	}
	if !byLang["typescript"].Detected || !byLang["typescript"].Available {
		t.Fatalf("unexpected typescript LSP status: %+v", byLang["typescript"])
	}
	if !byLang["rust"].Detected || !byLang["rust"].Available || byLang["rust"].LSPBinary != "rust-analyzer" {
		t.Fatalf("unexpected rust LSP status: %+v", byLang["rust"])
	}
	if byLang["java"].Detected || byLang["java"].Available || byLang["java"].LSPBinary != "jdtls" {
		t.Fatalf("unexpected java LSP status: %+v", byLang["java"])
	}
}
