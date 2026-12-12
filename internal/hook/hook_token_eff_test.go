package hook

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"github.com/gofastercloud/bordersquirrel/internal/dash"
	"github.com/gofastercloud/bordersquirrel/internal/policy"
)

func TestSessionStart_ImmutableFirstPrefixOrdering(t *testing.T) {
	t.Parallel()
	repo := setupRepomapFixtureRepo(t)
	orgDir := filepath.Join(t.TempDir(), "org-pack")
	writeTestAcornCartridge(t, orgDir, "order-acorn", `{
		"name": "order-acorn",
		"artifact_mode": "code"
	}`, map[string]string{
		"cos":     "CoS static acorn overlay.",
		"pm":      "PM static acorn overlay.",
		"builder": "Builder static acorn overlay.",
	}, "")

	now := time.Date(2026, 12, 12, 1, 0, 0, 0, time.UTC)
	boardsDir := t.TempDir()
	hooksDir := t.TempDir()
	appendBoardMsgAt(t, boardsDir, "proj-order", "BS-PM-proj-order", "BS-Order", "[dispatch] #10 build feature", now)

	briefPath := filepath.Join(t.TempDir(), "reset-briefing.md")
	if err := os.WriteFile(briefPath, []byte("## P0 — Recovery Context\n- Goal: resume cleanly"), 0o640); err != nil {
		t.Fatal(err)
	}

	deps := hookDeps{
		workdir:   repo,
		boardsDir: boardsDir,
		hooksDir:  hooksDir,
		now:       func() time.Time { return now },
		scanBrain: func(dash.ScanOptions) dash.Snapshot {
			return dash.Snapshot{
				Agents: []dash.AgentSummary{
					{Name: "coordinator", Role: "chief", State: dash.StateWorking, LastContextTokens: 190_000},
					{Name: "cto", Role: "cto", State: dash.StateWaiting, LastContextTokens: 155_000},
				},
			}
		},
	}

	// 1. Orchestrator / CoS ordering:
	// [repomapPrefix] -> [static role directive & acornOverlay] -> [--- dynamic session state ---] -> [portAd, unread, ctoNotice, cosNotice, resetBriefing]
	envCoS := map[string]string{
		"BSQ_ROLE":           "orchestrator",
		"BSQ_SESSION":        "BS-Order",
		"BSQ_PROJECT":        "proj-order",
		"BSQ_PORT_BASE":      "20100",
		"BSQ_SCRATCH_DIR":    filepath.Join(t.TempDir(), "scratch"),
		"BSQ_RESET_BRIEFING": briefPath,
		bsq.EnvOrgPackDir:    orgDir,
		bsq.EnvAcorn:         "order-acorn",
	}
	msgCoS := runSessionStartHookForTest(t, `{"cwd":"`+repo+`"}`, envCoS, deps)

	idxRepomap := strings.Index(msgCoS, "# Repository Symbol Map (Immutable Prefix)")
	idxRole := strings.Index(msgCoS, "BSQ_ROLE=orchestrator is ACTIVE")
	idxAcorn := strings.Index(msgCoS, "CoS static acorn overlay.")
	idxDynSep := strings.Index(msgCoS, "--- dynamic session state ---")
	idxPort := strings.Index(msgCoS, "BSQ_PORT_BASE=20100")
	idxUnread := strings.Index(msgCoS, "[dispatch] #10 build feature")
	idxCTO := strings.Index(msgCoS, "PROACTIVE CTO ROTATION RECOMMENDED")
	idxCoS := strings.Index(msgCoS, "COS CONTEXT HANDOVER BOUNDARY")
	idxBrief := strings.Index(msgCoS, "## P0 — Recovery Context")

	for name, idx := range map[string]int{
		"repomap": idxRepomap,
		"role":    idxRole,
		"acorn":   idxAcorn,
		"dynSep":  idxDynSep,
		"port":    idxPort,
		"unread":  idxUnread,
		"cto":     idxCTO,
		"cos":     idxCoS,
		"brief":   idxBrief,
	} {
		if idx < 0 {
			t.Fatalf("missing %s in CoS session-start output:\n%s", name, msgCoS)
		}
	}
	if !(idxRepomap < idxRole && idxRole < idxAcorn && idxAcorn < idxDynSep &&
		idxDynSep < idxPort && idxPort < idxUnread && idxUnread < idxCTO && idxCTO < idxCoS && idxCoS < idxBrief) {
		t.Fatalf("unexpected CoS prefix ordering: repomap=%d role=%d acorn=%d dynSep=%d port=%d unread=%d cto=%d cos=%d brief=%d\n%s",
			idxRepomap, idxRole, idxAcorn, idxDynSep, idxPort, idxUnread, idxCTO, idxCoS, idxBrief, msgCoS)
	}

	// 2. Worker ordering: repomap -> worker acorn -> dynamic sep -> portAd.
	envWorker := map[string]string{
		"BSQ_ROLE":        "orchestrator",
		"BSQ_AGENT_ROLE":  "builder",
		"BSQ_SESSION":     "BS-Order",
		"BSQ_PORT_BASE":   "20120",
		"BSQ_SCRATCH_DIR": filepath.Join(t.TempDir(), "scratch-w"),
		bsq.EnvOrgPackDir: orgDir,
		bsq.EnvAcorn:      "order-acorn",
	}
	msgWorker := runSessionStartHookForTest(t, `{"cwd":"`+repo+`"}`, envWorker, deps)
	wRepomap := strings.Index(msgWorker, "# Repository Symbol Map (Immutable Prefix)")
	wAcorn := strings.Index(msgWorker, "Builder static acorn overlay.")
	wDynSep := strings.Index(msgWorker, "--- dynamic session state ---")
	wPort := strings.Index(msgWorker, "BSQ_PORT_BASE=20120")
	if !(wRepomap >= 0 && wRepomap < wAcorn && wAcorn < wDynSep && wDynSep < wPort) {
		t.Fatalf("unexpected worker prefix ordering: repomap=%d acorn=%d dynSep=%d port=%d\n%s",
			wRepomap, wAcorn, wDynSep, wPort, msgWorker)
	}

	// 3. PM ordering: PM static directive -> dynamic sep -> portAd (PM has no Acorn persona mapping).
	envPM := map[string]string{
		"BSQ_ROLE":        "pm",
		"BSQ_SESSION":     "BS-PM-proj-order",
		"BSQ_PROJECT":     "proj-order",
		"BSQ_PORT_BASE":   "20140",
		bsq.EnvOrgPackDir: orgDir,
		bsq.EnvAcorn:      "order-acorn",
	}
	msgPM := runSessionStartHookForTest(t, `{"cwd":"`+repo+`"}`, envPM, deps)
	pRole := strings.Index(msgPM, "BSQ_ROLE=pm is ACTIVE")
	pDynSep := strings.Index(msgPM, "--- dynamic session state ---")
	pPort := strings.Index(msgPM, "BSQ_PORT_BASE=20140")
	if !(pRole >= 0 && pRole < pDynSep && pDynSep < pPort) {
		t.Fatalf("unexpected PM prefix ordering: role=%d dynSep=%d port=%d\n%s",
			pRole, pDynSep, pPort, msgPM)
	}
}

func TestSessionStart_SuppressesCoSDirectivesForSwarmWorkers(t *testing.T) {
	repo := setupRepomapFixtureRepo(t)
	orgDir := filepath.Join(t.TempDir(), "org-pack")
	writeTestAcornCartridge(t, orgDir, "worker-acorn", `{
		"name": "worker-acorn",
		"artifact_mode": "code"
	}`, map[string]string{
		"cos":     "CoS-ONLY persona instructions.",
		"builder": "Builder-ONLY persona instructions.",
		"cto":     "CTO-ONLY persona instructions.",
		"pm":      "PM-ONLY persona instructions.",
	}, "")

	// Worktree with signed builder grant inheriting BSQ_ROLE=orchestrator.
	wt, keyPath := setupSignedGrantWorktree(t, policy.RoleBuilder, []string{"internal/**"}, nil)

	// Transcript file with swarm_worker marker.
	trFile := filepath.Join(t.TempDir(), "transcript.jsonl")
	if err := os.WriteFile(trFile, []byte(`{"role":"system","content":"<swarm_worker>You are a /swarm worker</swarm_worker>"}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name        string
		payload     string
		extraEnv    map[string]string
		wantAcorn   string
		forbidAcorn string
		wantRepomap bool
		wantPortAd  bool
	}{
		{
			name:    "BSQ_AGENT_ROLE=builder",
			payload: `{"cwd":"` + repo + `"}`,
			extraEnv: map[string]string{
				"BSQ_AGENT_ROLE": "builder",
			},
			wantAcorn:   "Builder-ONLY persona instructions.",
			forbidAcorn: "CoS-ONLY persona instructions.",
			wantRepomap: true,
			wantPortAd:  true,
		},
		{
			name:        "agent_id + agent_type=cto",
			payload:     `{"cwd":"` + repo + `","agent_id":"cto-1","agent_type":"cto"}`,
			wantAcorn:   "CTO-ONLY persona instructions.",
			forbidAcorn: "CoS-ONLY persona instructions.",
			wantRepomap: true,
			wantPortAd:  true,
		},
		{
			name:    "worktree-grant.json builder",
			payload: `{"cwd":"` + wt + `"}`,
			extraEnv: map[string]string{
				bsq.EnvGrantKeyPath: keyPath,
			},
			wantAcorn:   "Builder-ONLY persona instructions.",
			forbidAcorn: "CoS-ONLY persona instructions.",
			wantRepomap: false, // wt is not a git repo with go files
			wantPortAd:  true,
		},
		{
			name:        "transcriptPath swarm_worker marker",
			payload:     `{"cwd":"` + repo + `","transcriptPath":"` + filepath.ToSlash(trFile) + `"}`,
			wantAcorn:   "Builder-ONLY persona instructions.",
			forbidAcorn: "CoS-ONLY persona instructions.",
			wantRepomap: true,
			wantPortAd:  true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := map[string]string{
				"BSQ_ROLE":        "orchestrator",
				"BSQ_SESSION":     "BS-Test",
				"BSQ_PORT_BASE":   "20200",
				bsq.EnvOrgPackDir: orgDir,
				bsq.EnvAcorn:      "worker-acorn",
			}
			for k, v := range tc.extraEnv {
				env[k] = v
			}
			msg := runSessionStartHookForTest(t, tc.payload, env, hookDeps{})
			for _, forbidden := range []string{
				"BSQ_ROLE=orchestrator is ACTIVE",
				"Chief of Staff (CoS)",
				"If you are a /swarm worker",
				tc.forbidAcorn,
			} {
				if strings.Contains(msg, forbidden) {
					t.Errorf("worker session-start must not contain %q:\n%s", forbidden, msg)
				}
			}
			if !strings.Contains(msg, tc.wantAcorn) {
				t.Errorf("expected worker acorn %q in:\n%s", tc.wantAcorn, msg)
			}
			if tc.wantRepomap && !strings.Contains(msg, "# Repository Symbol Map (Immutable Prefix)") {
				t.Errorf("expected repomapPrefix for worker in:\n%s", msg)
			}
			if tc.wantPortAd && !strings.Contains(msg, "BSQ_PORT_BASE=20200") {
				t.Errorf("expected portAd for worker in:\n%s", msg)
			}
		})
	}

	// Orchestrator/CoS (no worker context) still receives full CoS directives + cos overlay.
	msgCoS := runSessionStartHookForTest(t, `{"cwd":"`+repo+`"}`, map[string]string{
		"BSQ_ROLE":        "orchestrator",
		"BSQ_SESSION":     "BS-Test",
		bsq.EnvOrgPackDir: orgDir,
		bsq.EnvAcorn:      "worker-acorn",
	}, hookDeps{})
	if !strings.Contains(msgCoS, "BSQ_ROLE=orchestrator is ACTIVE") || !strings.Contains(msgCoS, "CoS-ONLY persona instructions.") {
		t.Fatalf("expected CoS to still receive full directives and cos overlay:\n%s", msgCoS)
	}

	// PM still receives full PM directives (and never CoS directives).
	msgPM := runSessionStartHookForTest(t, `{"cwd":"`+repo+`"}`, map[string]string{
		"BSQ_ROLE":        "pm",
		"BSQ_SESSION":     "BS-PM-Test",
		"BSQ_PROJECT":     "proj",
		bsq.EnvOrgPackDir: orgDir,
		bsq.EnvAcorn:      "worker-acorn",
	}, hookDeps{})
	if !strings.Contains(msgPM, "BSQ_ROLE=pm is ACTIVE") || strings.Contains(msgPM, "CoS-ONLY persona instructions.") {
		t.Fatalf("expected PM to still receive full directives without CoS overlay:\n%s", msgPM)
	}
}

func TestWorkingHook_SingleScanBrainPerInvocation(t *testing.T) {
	t.Parallel()
	hooksDir := t.TempDir()
	boardsDir := t.TempDir()
	workdir := t.TempDir()
	now := time.Date(2026, 12, 12, 2, 0, 0, 0, time.UTC)

	scanCalls := 0
	deps := hookDeps{
		hooksDir:  hooksDir,
		boardsDir: boardsDir,
		workdir:   workdir,
		now:       func() time.Time { return now },
		scanBrain: func(dash.ScanOptions) dash.Snapshot {
			scanCalls++
			return dash.Snapshot{
				Agents: []dash.AgentSummary{
					{Name: "coordinator", Role: "chief", State: dash.StateWorking, LastContextTokens: 195_000},
					{Name: "cto", Role: "cto", State: dash.StateWaiting, LastContextTokens: 155_000},
				},
			}
		},
	}

	// Orchestrator working hook: both CTO rotation and CoS handover run, but ScanBrain is called at most once.
	resp := runWorkingHookForTest(t, `{"hook_event_name":"PreInvocation"}`, map[string]string{
		"BSQ_ROLE":    "orchestrator",
		"BSQ_SESSION": "BS-SingleScan",
	}, deps)
	if scanCalls != 1 {
		t.Fatalf("expected exactly 1 ScanBrain call on orchestrator working hook, got %d", scanCalls)
	}
	if !strings.Contains(resp["systemMessage"], "CTO CONTEXT WARNING") || !strings.Contains(resp["systemMessage"], "COS CONTEXT HANDOVER BOUNDARY") {
		t.Fatalf("expected both CTO and CoS notices from shared snapshot, got %q", resp["systemMessage"])
	}

	// Non-orchestrator / worker / PM invocations skip ScanBrain completely (0 calls).
	scanCalls = 0
	var outPM bytes.Buffer
	runHookWithDeps("working", strings.NewReader(`{"hook_event_name":"PreInvocation"}`), &outPM, "/dev/null", testEnvMap(map[string]string{
		"BSQ_ROLE":    "pm",
		"BSQ_SESSION": "BS-PM-SingleScan",
	}), deps)
	runHookWithDeps("working", strings.NewReader(`{"hook_event_name":"PreInvocation","agent_id":"builder-1"}`), &outPM, "/dev/null", testEnvMap(map[string]string{
		"BSQ_ROLE":    "orchestrator",
		"BSQ_SESSION": "BS-SingleScan",
	}), deps)
	if scanCalls != 0 {
		t.Fatalf("expected 0 ScanBrain calls for PM and worker working hooks, got %d", scanCalls)
	}
}
