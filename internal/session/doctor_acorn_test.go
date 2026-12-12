package session

import (
	"errors"
	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"strings"
	"testing"
)

func baseAcornDoctorOpts(t *testing.T) DoctorOptions {
	t.Helper()
	return DoctorOptions{
		Home:     t.TempDir(),
		Workdir:  t.TempDir(),
		StateDir: t.TempDir(),
		Backend:  bsq.BackendAgy,
		Getenv:   func(string) string { return "" },
		LookPath: func(name string) (string, error) {
			return "/usr/local/bin/" + name, nil
		},
		RunCmd: func(string, ...string) ([]byte, error) {
			return []byte("ok"), nil
		},
		ProbeHTTP: func(string) bool { return false },
		CheckExecutable: func(string) error {
			return nil
		},
		RunPreToolUseDryRun: func(string, bsq.Backend) ([]byte, error) {
			return []byte(`{"decision":"deny"}`), nil
		},
	}
}

func TestRunDoctorAcornZeroPollution(t *testing.T) {
	t.Parallel()
	opts := baseAcornDoctorOpts(t)
	results := RunDoctor(opts)
	for _, r := range results {
		if strings.HasPrefix(r.Name, "acorn:") || strings.HasPrefix(r.Name, "acorn-bin:") {
			t.Fatalf("expected zero acorn checks when Acorn is unset, got %+v", r)
		}
	}
}

func TestRunDoctorAcornUnknownCartridgeFails(t *testing.T) {
	t.Parallel()
	opts := baseAcornDoctorOpts(t)
	opts.Acorn = "no-such-acorn"
	opts.OrgPackDir = t.TempDir()

	results := RunDoctor(opts)
	var found *CheckResult
	for i := range results {
		if results[i].Name == "acorn:no-such-acorn" {
			found = &results[i]
			break
		}
	}
	if found == nil {
		t.Fatal("expected acorn:no-such-acorn check result")
	}
	if found.Status != CheckFail {
		t.Fatalf("status = %s, want FAIL (detail: %s)", found.Status, found.Detail)
	}
}

func TestRunDoctorAcornChecksBinaries(t *testing.T) {
	t.Parallel()
	orgPackDir := t.TempDir()
	writeUpDoctorTestAcorn(t, orgPackDir, "lean4", `{
		"name": "lean4",
		"version": "1.0.0",
		"artifact_mode": "proof",
		"runtime": {
			"doctor_binaries": [
				{"name": "lake", "required": true, "install": "elan toolchain install stable"},
				{"name": "lean", "required": true, "install": "elan default leanprover/lean4:stable"},
				{"name": "pandoc", "required": false, "install": "brew install pandoc"}
			]
		}
	}`, nil)

	opts := baseAcornDoctorOpts(t)
	opts.Acorn = "lean4"
	opts.OrgPackDir = orgPackDir
	opts.LookPath = func(name string) (string, error) {
		switch name {
		case "lean", "pandoc":
			return "", errors.New("not found")
		default:
			return "/usr/local/bin/" + name, nil
		}
	}

	results := RunDoctor(opts)
	byName := make(map[string]CheckResult, len(results))
	for _, r := range results {
		byName[r.Name] = r
	}

	acornRes, ok := byName["acorn:lean4"]
	if !ok || acornRes.Status != CheckPass {
		t.Fatalf("acorn:lean4 = %+v (ok=%v), want PASS", acornRes, ok)
	}
	if !strings.Contains(acornRes.Detail, "source=org") || !strings.Contains(acornRes.Detail, "artifact_mode=proof") {
		t.Fatalf("unexpected acorn:lean4 detail: %q", acornRes.Detail)
	}

	lakeRes, ok := byName["acorn-bin:lake"]
	if !ok || lakeRes.Status != CheckPass || lakeRes.Detail != "/usr/local/bin/lake" {
		t.Fatalf("acorn-bin:lake = %+v (ok=%v), want PASS /usr/local/bin/lake", lakeRes, ok)
	}

	leanRes, ok := byName["acorn-bin:lean"]
	if !ok || leanRes.Status != CheckFail || !strings.Contains(leanRes.Detail, "elan default leanprover/lean4:stable") {
		t.Fatalf("acorn-bin:lean = %+v (ok=%v), want FAIL with install hint", leanRes, ok)
	}

	pandocRes, ok := byName["acorn-bin:pandoc"]
	if !ok || pandocRes.Status != CheckWarn || !strings.Contains(pandocRes.Detail, "brew install pandoc") {
		t.Fatalf("acorn-bin:pandoc = %+v (ok=%v), want WARN with install hint", pandocRes, ok)
	}
}
