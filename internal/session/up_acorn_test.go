package session

import (
	"encoding/json"
	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type acornTestUpRunner struct {
	createdPayload []byte
}

func (r *acornTestUpRunner) ListSessions() ([]bsq.RexSessionInfo, error) {
	return nil, nil
}

func (r *acornTestUpRunner) SessionView(string) (bsq.RexViewResponse, error) {
	return bsq.RexViewResponse{}, nil
}

func (r *acornTestUpRunner) KillSession(string) error {
	return nil
}

func (r *acornTestUpRunner) APICall(_ string, method string, payload []byte) ([]byte, error) {
	if method == "session.create" {
		r.createdPayload = append([]byte(nil), payload...)
		return []byte(`{"session_id":"sess-acorn-1"}`), nil
	}
	return []byte(`{}`), nil
}

func writeUpDoctorTestAcorn(t *testing.T, orgPackDir, name, manifestJSON string, skillFiles map[string]string) {
	t.Helper()
	root := filepath.Join(orgPackDir, "acorns", name)
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatalf("mkdir acorn root: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "acorn.json"), []byte(manifestJSON), 0o644); err != nil {
		t.Fatalf("write acorn.json: %v", err)
	}
	for rel, content := range skillFiles {
		dst := filepath.Join(root, "skills", rel)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			t.Fatalf("mkdir skill dir: %v", err)
		}
		if err := os.WriteFile(dst, []byte(content), 0o644); err != nil {
			t.Fatalf("write skill file: %v", err)
		}
	}
}

func findBlockEnv(t *testing.T, req RexSessionCreateRequest, label string) map[string]string {
	t.Helper()
	var walk func(n *bsq.RexLayoutNode) (map[string]string, bool)
	walk = func(n *bsq.RexLayoutNode) (map[string]string, bool) {
		if n == nil {
			return nil, false
		}
		if n.Block != nil && n.Block.Label == label {
			return n.Block.Options.Env, true
		}
		if n.Split != nil {
			if env, ok := walk(n.Split.Before); ok {
				return env, true
			}
			if env, ok := walk(n.Split.After); ok {
				return env, true
			}
		}
		return nil, false
	}
	for _, w := range req.InitialWindows {
		layout := w.Layout
		if env, ok := walk(&layout); ok {
			return env
		}
	}
	t.Fatalf("block %q not found in layout", label)
	return nil
}

func TestBuildSessionCreateRequestAcornZeroPollution(t *testing.T) {
	t.Parallel()
	workdir := t.TempDir()
	lease := PortLease{Slot: 1, BasePort: 19000}
	req := BuildSessionCreateRequest(UpOptions{
		PortLease: &lease,
		Getenv:    func(string) string { return "" },
	}, "FD-test", workdir, "bsq", "m-cos", "m-cto", "m-wrk", "", bsq.BackendAgy, bsq.MergePolicyAuto)

	orchEnv := findBlockEnv(t, req, "orchestrator")
	for _, forbidden := range []string{bsq.EnvAcorn, "BSQ_WATCHDOG_ACTIVE_PROCS", bsq.EnvWatchdogActiveProcs} {
		if _, ok := orchEnv[forbidden]; ok {
			t.Fatalf("expected zero-pollution: unexpected %s in orchestrator env: %v", forbidden, orchEnv)
		}
	}
	agentsEnv := findBlockEnv(t, req, "agents")
	for _, forbidden := range []string{bsq.EnvAcorn, "BSQ_WATCHDOG_ACTIVE_PROCS", bsq.EnvWatchdogActiveProcs} {
		if _, ok := agentsEnv[forbidden]; ok {
			t.Fatalf("expected zero-pollution: unexpected %s in agents env: %v", forbidden, agentsEnv)
		}
	}
}

func TestBuildSessionCreateRequestAcornEnvWatchdogAndPort(t *testing.T) {
	t.Parallel()
	orgPackDir := t.TempDir()
	writeUpDoctorTestAcorn(t, orgPackDir, "lean4-proof", `{
		"name": "lean4-proof",
		"version": "1.0.0",
		"artifact_mode": "proof",
		"runtime": {
			"watchdog_active_procs": ["lean", "lake", "Go"],
			"preview_port": true
		}
	}`, nil)

	workdir := t.TempDir()
	lease := PortLease{Slot: 2, BasePort: 19020}
	req := BuildSessionCreateRequest(UpOptions{
		Acorn:      "lean4-proof",
		OrgPackDir: orgPackDir,
		HomeDir:    t.TempDir(),
		PortLease:  &lease,
		Getenv:     func(string) string { return "" },
	}, "FD-test", workdir, "bsq", "m-cos", "m-cto", "m-wrk", "", bsq.BackendAgy, bsq.MergePolicyAuto)

	orchEnv := findBlockEnv(t, req, "orchestrator")
	if orchEnv[bsq.EnvAcorn] != "lean4-proof" {
		t.Fatalf("orchEnv[%s] = %q, want lean4-proof", bsq.EnvAcorn, orchEnv[bsq.EnvAcorn])
	}
	if orchEnv["BSQ_PORT_HTTP"] != "19020" {
		t.Fatalf("orchEnv[BSQ_PORT_HTTP] = %q, want 19020", orchEnv["BSQ_PORT_HTTP"])
	}

	agentsEnv := findBlockEnv(t, req, "agents")
	if agentsEnv[bsq.EnvAcorn] != "lean4-proof" {
		t.Fatalf("agentsEnv[%s] = %q, want lean4-proof", bsq.EnvAcorn, agentsEnv[bsq.EnvAcorn])
	}

	gotProcs := agentsEnv[bsq.EnvWatchdogActiveProcs]
	if !strings.Contains(gotProcs, "go,") || !strings.Contains(gotProcs, ",lean,lake") {
		t.Fatalf("merged watchdog procs = %q, expected defaults + lean,lake", gotProcs)
	}
	goTokens := 0
	for _, tok := range strings.Split(gotProcs, ",") {
		if strings.EqualFold(tok, "go") {
			goTokens++
		}
	}
	if goTokens != 1 {
		t.Fatalf("expected case-insensitive dedup for 'go', got %q", gotProcs)
	}
	if agentsEnv["BSQ_WATCHDOG_ACTIVE_PROCS"] != gotProcs {
		t.Fatalf("agentsEnv[BSQ_WATCHDOG_ACTIVE_PROCS] = %q, want %q", agentsEnv["BSQ_WATCHDOG_ACTIVE_PROCS"], gotProcs)
	}
	if orchEnv["BSQ_WATCHDOG_ACTIVE_PROCS"] != gotProcs {
		t.Fatalf("orchEnv[BSQ_WATCHDOG_ACTIVE_PROCS] = %q, want %q", orchEnv["BSQ_WATCHDOG_ACTIVE_PROCS"], gotProcs)
	}
	if orchEnv[bsq.EnvWatchdogActiveProcs] != gotProcs {
		t.Fatalf("orchEnv[%s] = %q, want %q", bsq.EnvWatchdogActiveProcs, orchEnv[bsq.EnvWatchdogActiveProcs], gotProcs)
	}
}

func TestRunUpWithAcornSyncsSkillsAndFailsOnMissing(t *testing.T) {
	t.Parallel()
	orgPackDir := t.TempDir()
	writeUpDoctorTestAcorn(t, orgPackDir, "proof-kit", `{
		"name": "proof-kit",
		"version": "0.1.0",
		"artifact_mode": "proof",
		"runtime": {
			"watchdog_active_procs": ["coqc"]
		}
	}`, map[string]string{
		"tactics/SKILL.md": "# Tactics Skill\n",
	})

	workdir := t.TempDir()
	home := t.TempDir()
	stateDir := t.TempDir()
	runner := &acornTestUpRunner{}

	err := RunUp(UpOptions{
		Session:    "FD-acorn-missing",
		Workdir:    workdir,
		Backend:    bsq.BackendAgy,
		OrgPackDir: orgPackDir,
		Acorn:      "does-not-exist",
		HomeDir:    home,
		StateDir:   stateDir,
		Runner:     runner,
		LookPath:   func(string) (string, error) { return "/usr/bin/true", nil },
		Getenv:     func(string) string { return "" },
		Stdout:     &strings.Builder{},
		Stderr:     &strings.Builder{},
		InstallBackend: func(string, bsq.Backend) error {
			return nil
		},
	})
	if err == nil {
		t.Fatal("expected RunUp to fail on missing acorn")
	}
	if len(runner.createdPayload) != 0 {
		t.Fatal("expected session.create not to be called on invalid acorn")
	}

	opts := UpOptions{
		Session:    "FD-acorn-ok",
		Workdir:    workdir,
		Backend:    bsq.BackendAgy,
		OrgPackDir: orgPackDir,
		Acorn:      "proof-kit",
		HomeDir:    home,
		StateDir:   stateDir,
		Runner:     runner,
		LookPath:   func(string) (string, error) { return "/usr/bin/true", nil },
		Getenv:     func(string) string { return "" },
		Stdout:     &strings.Builder{},
		Stderr:     &strings.Builder{},
		InstallBackend: func(string, bsq.Backend) error {
			return nil
		},
	}
	if err := RunUp(opts); err != nil {
		t.Fatalf("RunUp with valid acorn: %v", err)
	}
	// Idempotent second skill sync via RunUp with fresh runner.
	runner2 := &acornTestUpRunner{}
	opts.Runner = runner2
	opts.Session = "FD-acorn-ok-2"
	if err := RunUp(opts); err != nil {
		t.Fatalf("second RunUp with valid acorn: %v", err)
	}

	for _, rel := range []string{
		filepath.Join(workdir, ".agents", "skills", "tactics", "SKILL.md"),
		filepath.Join(workdir, ".claude", "skills", "tactics", "SKILL.md"),
	} {
		data, err := os.ReadFile(rel)
		if err != nil {
			t.Fatalf("expected synced skill at %s: %v", rel, err)
		}
		if string(data) != "# Tactics Skill\n" {
			t.Fatalf("unexpected skill content at %s: %q", rel, string(data))
		}
	}

	var req RexSessionCreateRequest
	if err := json.Unmarshal(runner.createdPayload, &req); err != nil {
		t.Fatalf("unmarshal session.create payload: %v", err)
	}
	orchEnv := findBlockEnv(t, req, "orchestrator")
	if orchEnv[bsq.EnvAcorn] != "proof-kit" {
		t.Fatalf("orchEnv[%s] = %q, want proof-kit", bsq.EnvAcorn, orchEnv[bsq.EnvAcorn])
	}
}

func TestRunUp_AcornModelPrecedenceStandaloneAndMember(t *testing.T) {
	t.Parallel()
	globalEnv := func(k string) string {
		switch k {
		case "BSQ_WORKER_MODEL":
			return "gemini-4-hydrogen-medium"
		case "BSQ_CTO_MODEL":
			return "global-cto"
		case "BSQ_COS_MODEL":
			return "global-cos"
		}
		return ""
	}

	t.Run("standalone --acorn threat-model uses Neon worker over global BSQ_WORKER_MODEL", func(t *testing.T) {
		workdir := filepath.Join(t.TempDir(), "repo-standalone")
		if err := os.MkdirAll(workdir, 0o755); err != nil {
			t.Fatal(err)
		}
		runner := &acornTestUpRunner{}
		err := RunUp(UpOptions{
			Standalone: true,
			Session:    "BS-acorn-model-1",
			Workdir:    workdir,
			Acorn:      "threat-model",
			Backend:    bsq.BackendAgy,
			HomeDir:    t.TempDir(),
			StateDir:   t.TempDir(),
			Runner:     runner,
			LookPath:   func(string) (string, error) { return "/usr/bin/true", nil },
			Getenv:     globalEnv,
			Stdout:     &strings.Builder{},
			Stderr:     &strings.Builder{},
			InstallBackend: func(string, bsq.Backend) error {
				return nil
			},
		})
		if err != nil {
			t.Fatalf("RunUp: %v", err)
		}
		var req RexSessionCreateRequest
		if err := json.Unmarshal(runner.createdPayload, &req); err != nil {
			t.Fatalf("unmarshal session.create: %v", err)
		}
		orchEnv := findBlockEnv(t, req, "orchestrator")
		if orchEnv["BSQ_WORKER_MODEL"] != "gemini-4-neon-medium" {
			t.Fatalf("BSQ_WORKER_MODEL = %q, want gemini-4-neon-medium", orchEnv["BSQ_WORKER_MODEL"])
		}
		if orchEnv["BSQ_CTO_MODEL"] != "gemini-4-neon-high" {
			t.Fatalf("BSQ_CTO_MODEL = %q, want gemini-4-neon-high", orchEnv["BSQ_CTO_MODEL"])
		}
		if orchEnv[bsq.EnvCriticModel] != "gemini-4-neon-high" {
			t.Fatalf("%s = %q, want gemini-4-neon-high", bsq.EnvCriticModel, orchEnv[bsq.EnvCriticModel])
		}
		// CoS is omitted on threat-model, so it inherits global BSQ_COS_MODEL.
		if orchEnv["BSQ_COS_MODEL"] != "global-cos" {
			t.Fatalf("BSQ_COS_MODEL = %q, want global-cos", orchEnv["BSQ_COS_MODEL"])
		}
	})

	t.Run("standalone bsq.env beats acorn default and explicit CLI beats both", func(t *testing.T) {
		workdir := filepath.Join(t.TempDir(), "repo-env-override")
		if err := os.MkdirAll(workdir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(workdir, "bsq.env"), []byte("BSQ_WORKER_MODEL=env-worker\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		runner := &acornTestUpRunner{}
		err := RunUp(UpOptions{
			Standalone: true,
			Session:    "BS-acorn-model-2",
			Workdir:    workdir,
			Acorn:      "threat-model",
			CtoModel:   "cli-cto",
			Backend:    bsq.BackendAgy,
			HomeDir:    t.TempDir(),
			StateDir:   t.TempDir(),
			Runner:     runner,
			LookPath:   func(string) (string, error) { return "/usr/bin/true", nil },
			Getenv:     globalEnv,
			Stdout:     &strings.Builder{},
			Stderr:     &strings.Builder{},
			InstallBackend: func(string, bsq.Backend) error {
				return nil
			},
		})
		if err != nil {
			t.Fatalf("RunUp: %v", err)
		}
		var req RexSessionCreateRequest
		if err := json.Unmarshal(runner.createdPayload, &req); err != nil {
			t.Fatalf("unmarshal session.create: %v", err)
		}
		orchEnv := findBlockEnv(t, req, "orchestrator")
		if orchEnv["BSQ_WORKER_MODEL"] != "env-worker" {
			t.Fatalf("BSQ_WORKER_MODEL = %q, want env-worker (bsq.env must beat acorn)", orchEnv["BSQ_WORKER_MODEL"])
		}
		if orchEnv["BSQ_CTO_MODEL"] != "cli-cto" {
			t.Fatalf("BSQ_CTO_MODEL = %q, want cli-cto (CLI must beat acorn & env)", orchEnv["BSQ_CTO_MODEL"])
		}
	})

	t.Run("standalone --backend claude --acorn threat-model gates Gemini defaults and honours --critic-model", func(t *testing.T) {
		workdir := filepath.Join(t.TempDir(), "repo-claude-acorn")
		if err := os.MkdirAll(workdir, 0o755); err != nil {
			t.Fatal(err)
		}
		runner := &acornTestUpRunner{}
		err := RunUp(UpOptions{
			Standalone:  true,
			Session:     "BS-acorn-claude-1",
			Workdir:     workdir,
			Acorn:       "threat-model",
			CriticModel: "opus",
			Backend:     bsq.BackendClaude,
			HomeDir:     t.TempDir(),
			StateDir:    t.TempDir(),
			Runner:      runner,
			LookPath:    func(string) (string, error) { return "/usr/bin/true", nil },
			Getenv:      func(string) string { return "" },
			Stdout:      &strings.Builder{},
			Stderr:      &strings.Builder{},
			InstallBackend: func(string, bsq.Backend) error {
				return nil
			},
		})
		if err != nil {
			t.Fatalf("RunUp: %v", err)
		}
		var req RexSessionCreateRequest
		if err := json.Unmarshal(runner.createdPayload, &req); err != nil {
			t.Fatalf("unmarshal session.create: %v", err)
		}
		orchEnv := findBlockEnv(t, req, "orchestrator")
		if orchEnv["BSQ_COS_MODEL"] != "sonnet" {
			t.Fatalf("BSQ_COS_MODEL = %q, want sonnet", orchEnv["BSQ_COS_MODEL"])
		}
		if orchEnv["BSQ_CTO_MODEL"] != "opus" {
			t.Fatalf("BSQ_CTO_MODEL = %q, want opus", orchEnv["BSQ_CTO_MODEL"])
		}
		if orchEnv["BSQ_WORKER_MODEL"] != "sonnet" {
			t.Fatalf("BSQ_WORKER_MODEL = %q, want sonnet", orchEnv["BSQ_WORKER_MODEL"])
		}
		if orchEnv[bsq.EnvCriticModel] != "opus" {
			t.Fatalf("%s = %q, want opus", bsq.EnvCriticModel, orchEnv[bsq.EnvCriticModel])
		}
	})
}
