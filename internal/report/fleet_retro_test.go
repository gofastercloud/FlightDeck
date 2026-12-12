package report

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"github.com/gofastercloud/bordersquirrel/internal/fleet"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

type fakeFleetRetroRunner struct {
	reports map[string]RetroReport
	errs    map[string]error
	calls   []string
}

func (f *fakeFleetRetroRunner) CollectRemoteRetro(host, session, workdir, backend string, last int) (RetroReport, error) {
	key := host + "/" + session
	f.calls = append(f.calls, key)
	if err := f.errs[key]; err != nil {
		return RetroReport{}, err
	}
	if rep, ok := f.reports[key]; ok {
		return rep, nil
	}
	return RetroReport{}, nil
}

func TestCollectFleetRetro_RequiresProject(t *testing.T) {
	_, err := CollectFleetRetro(FleetRetroOptions{})
	if err == nil || !strings.Contains(err.Error(), "project is required") {
		t.Fatalf("expected project required error, got %v", err)
	}
}

func TestCollectFleetRetro_LocalRemotePMAndBoardTelemetry(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	stateDir := t.TempDir()
	brainDir := t.TempDir()
	claudeDir := t.TempDir()
	repoCore := filepath.Join(t.TempDir(), "core")
	repoUI := filepath.Join(t.TempDir(), "ui")
	now := time.Now().UTC().Truncate(time.Second)

	// Local sessions: PM (sharing repoCore) + CoS (BS-Core on repoCore).
	if err := bsq.WriteSessionMetaToDir(stateDir, bsq.SessionMeta{
		Session:   "BS-PM-Alpha",
		Project:   "Alpha",
		Role:      "pm",
		Workspace: repoCore,
		Backend:   "agy",
		UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := bsq.WriteSessionMetaToDir(stateDir, bsq.SessionMeta{
		Session:   "BS-Core",
		Project:   "Alpha",
		Role:      "orchestrator",
		Workspace: repoCore,
		Backend:   "agy",
		UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	// Local swarm under brainDir touching repoCore.
	writeSwarmFixture(t, brainDir, "coord-core", `{
  "title": "Core Epic",
  "members": {
    "coordinator": {"conversation_id": "coord-core", "role": "coordinator", "workspace_mode": "inherit"},
    "cto": {"conversation_id": "cto-core-conv", "role": "worker", "applied_model": "gemini-4-neon-high", "added_by": "coordinator"},
    "builder-1": {"conversation_id": "b1-core-conv", "role": "worker", "workspace_mode": "share", "workspace": "`+filepath.ToSlash(repoCore)+`", "added_by": "cto"}
  }
}`, "", now)
	writeTranscriptFixture(t, brainDir, "cto-core-conv", `{"type":"PLANNER_RESPONSE","status":"DONE","input_tokens":1000,"cache_read_tokens":9000,"output_tokens":300,"tool_calls":[{"name":"swarm","args":{}}]}`, now)
	writeTranscriptFixture(t, brainDir, "b1-core-conv", `{"type":"PLANNER_RESPONSE","status":"DONE","input_tokens":2000,"cache_read_tokens":18000,"output_tokens":500,"tool_calls":[{"name":"edit_file","args":{}},{"name":"run_command","args":{}}]}`, now)

	// Fleet Board messages for Alpha.
	if _, err := bsq.AppendFleetMessage("Alpha", "BS-PM-Alpha", "BS-Core", "Dispatch issue #1"); err != nil {
		t.Fatal(err)
	}
	if _, err := bsq.AppendFleetMessage("Alpha", "BS-Core", "BS-PM-Alpha", "[status] on_track"); err != nil {
		t.Fatal(err)
	}
	if _, err := bsq.AppendFleetMessage("Alpha", "BS-UI", "BS-PM-Alpha", "[blocked] waiting on API"); err != nil {
		t.Fatal(err)
	}
	if _, err := bsq.AppendFleetMessage("Alpha", "BS-Core", "BS-PM-Alpha", "[done] PR #12 merged"); err != nil {
		t.Fatal(err)
	}

	runner := &fakeFleetRunner{
		hosts: []string{"mac-studio", "offline-box"},
		sessions: map[string][]bsq.RexSessionInfo{
			"local": {
				{SessionID: "s-pm", Label: "BS-PM-Alpha"},
				{SessionID: "s-core", Label: "BS-Core"},
			},
			"mac-studio": {
				{SessionID: "s-ui", Label: "BS-UI"},
			},
		},
		sessionErr: map[string]error{
			"offline-box": errors.New("dial tcp timeout"),
		},
		remoteMeta: map[string]map[string]bsq.SessionMeta{
			"mac-studio": {
				"BS-UI": {
					Session:   "BS-UI",
					Project:   "Alpha",
					Role:      "orchestrator",
					Workspace: repoUI,
					Backend:   "claude",
				},
			},
		},
	}

	retroRunner := &fakeFleetRetroRunner{
		reports: map[string]RetroReport{
			"mac-studio/BS-UI": {
				GeneratedAt: now,
				Backend:     "claude",
				Workdir:     repoUI,
				Swarms: []RetroSwarm{
					{
						CoordConvID: "ui-team",
						UpdatedAt:   now,
						Agents: []RetroAgent{
							{
								Name:            "cto-2",
								Role:            "cto",
								Tools:           4,
								InputTokens:     5000,
								CacheReadTokens: 15000,
								PeakContext:     20000,
								Errors:          1,
								Compactions:     1,
								Flags:           []string{"high-errors"},
							},
						},
					},
				},
			},
		},
	}

	report, err := CollectFleetRetro(FleetRetroOptions{
		Project:     "Alpha",
		Last:        3,
		Runner:      runner,
		RetroRunner: retroRunner,
		StateDir:    stateDir,
		BrainDir:    brainDir,
		ClaudeDir:   claudeDir,
	})
	if err != nil {
		t.Fatalf("CollectFleetRetro error: %v", err)
	}

	if report.Project != "Alpha" || report.Last != 3 {
		t.Fatalf("unexpected header: %+v", report)
	}
	if len(report.Sessions) != 3 {
		t.Fatalf("expected 3 sessions, got %d: %+v", len(report.Sessions), report.Sessions)
	}

	bySess := map[string]FleetRetroSession{}
	for _, s := range report.Sessions {
		bySess[s.Session] = s
	}

	// Pure PM must have 0 swarms/tools even though it shares repoCore with BS-Core.
	pm := bySess["BS-PM-Alpha"]
	if pm.Role != "pm" || pm.SwarmCount != 0 || pm.Tools != 0 {
		t.Fatalf("PM session should have 0 swarms/tools (no sibling duplication): %+v", pm)
	}

	core := bySess["BS-Core"]
	if core.SwarmCount != 1 || core.Tools != 3 || core.CachePct != 90 || core.PeakCTOCtx != 10000 {
		t.Fatalf("unexpected BS-Core metrics: %+v", core)
	}

	ui := bySess["BS-UI"]
	if ui.Host != "mac-studio" || ui.SwarmCount != 1 || ui.Tools != 4 || ui.Errors != 1 || ui.Compactions != 1 || ui.CachePct != 75 || ui.PeakCTOCtx != 20000 {
		t.Fatalf("unexpected BS-UI metrics: %+v", ui)
	}

	// Rollup totals: 3 sessions, 2 swarms, 7 tools, 1 error, 1 compaction, peak CTO 20000, cache (27000+15000)/(30000+20000)=84%.
	r := report.Rollup
	if r.TotalSessions != 3 || r.TotalSwarms != 2 || r.TotalTools != 7 || r.TotalErrors != 1 || r.TotalCompactions != 1 || r.PeakCTOContext != 20000 || r.CachePct != 84 {
		t.Fatalf("unexpected rollup: %+v", r)
	}

	// Fleet Board telemetry.
	b := report.Board
	if b.TotalMessages != 4 || b.PMDispatches != 1 || b.StatusCount != 1 || b.BlockedCount != 1 || b.DoneCount != 1 || b.UnreadForPM != 3 {
		t.Fatalf("unexpected board telemetry: %+v", b)
	}

	// Unreachable host recorded.
	if len(report.UnreachableHosts) != 1 || report.UnreachableHosts[0].Host != "offline-box" {
		t.Fatalf("expected offline-box unreachable, got %+v", report.UnreachableHosts)
	}

	// Verify RenderFleetRetro output.
	md := RenderFleetRetro(report)
	for _, want := range []string{
		"## FLEET RETRO — Alpha",
		"3 sessions | 2 swarms | 7 tools | 1 errors | 84% cache | peak CTO ctx 20k | 1 compactions",
		"| BS-PM-Alpha | local | pm | 0 | 0 | 0 | 0% | 0 | 0 | - |",
		"| BS-Core | local | orchestrator | 1 | 3 | 0 | 90% | 10k | 0 | - |",
		"| BS-UI | mac-studio | orchestrator | 1 | 4 | 1 | 75% | 20k | 1 | high-errors |",
		"Total: 4 msgs | PM dispatches: 1 | [done]: 1 | [status]: 1 | [blocked]/[escalate]: 1 | Unread (PM): 3",
		"### Notable Anomalies & Role-Adherence Flags",
		"`BS-UI` (mac-studio): high-errors",
		"### Unreachable Hosts",
		"`offline-box`: dial tcp timeout",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("RenderFleetRetro missing %q:\n%s", want, md)
		}
	}

	// Verify JSON round-trip.
	raw, err := json.Marshal(report)
	if err != nil {
		t.Fatalf("json.Marshal(FleetRetroReport): %v", err)
	}
	var decoded FleetRetroReport
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("json.Unmarshal(FleetRetroReport): %v", err)
	}
	if decoded.Project != report.Project || len(decoded.Sessions) != 3 || decoded.Board.TotalMessages != 4 {
		t.Fatalf("JSON round-trip mismatch: %+v", decoded)
	}
}

func TestCollectFleetRetro_RemoteErrorDegradesGracefully(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	runner := &fakeFleetRunner{
		hosts: []string{"mac-mini"},
		sessions: map[string][]bsq.RexSessionInfo{
			"mac-mini": {{SessionID: "s-api", Label: "BS-API"}},
		},
		remoteMeta: map[string]map[string]bsq.SessionMeta{
			"mac-mini": {
				"BS-API": {Session: "BS-API", Project: "Beta", Role: "orchestrator", Workspace: "/srv/api"},
			},
		},
	}
	retroRunner := &fakeFleetRetroRunner{
		errs: map[string]error{
			"mac-mini/BS-API": errors.New("rex cp failed"),
		},
	}

	report, err := CollectFleetRetro(FleetRetroOptions{
		Project:     "Beta",
		Runner:      runner,
		RetroRunner: retroRunner,
		StateDir:    t.TempDir(),
		BrainDir:    t.TempDir(),
		ClaudeDir:   t.TempDir(),
	})
	if err != nil {
		t.Fatalf("expected graceful degradation, got error: %v", err)
	}
	if len(report.Sessions) != 1 || !strings.Contains(report.Sessions[0].Error, "rex cp failed") {
		t.Fatalf("expected session error recorded, got %+v", report.Sessions)
	}
	md := RenderFleetRetro(report)
	if !strings.Contains(md, "retro collection failed: rex cp failed") {
		t.Errorf("expected error in anomalies section:\n%s", md)
	}
}

func TestCollectFleetRetro_PMSharedWorkdirNoFalsePositiveAndFlagsActualPMSwarm(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	stateDir := t.TempDir()
	brainDir := t.TempDir()
	claudeDir := t.TempDir()
	sharedWorkdir := filepath.Join(t.TempDir(), "phasorlock")
	now := time.Now().UTC().Truncate(time.Second)

	for _, meta := range []bsq.SessionMeta{
		{
			Session:   "BS-PM-phasorlock",
			Project:   "phasorlock",
			Role:      "pm",
			Workspace: sharedWorkdir,
			Backend:   "agy",
			UpdatedAt: now,
		},
		{
			Session:   "BS-phasorlock",
			Project:   "phasorlock",
			Role:      "orchestrator",
			Workspace: sharedWorkdir,
			Backend:   "agy",
			UpdatedAt: now,
		},
	} {
		if err := bsq.WriteSessionMetaToDir(stateDir, meta); err != nil {
			t.Fatal(err)
		}
	}

	// Sibling orchestrator BS-phasorlock has a completed/active swarm in sharedWorkdir.
	writeSwarmFixture(t, brainDir, "coord-orch", `{
  "title": "Phasorlock Core",
  "members": {
    "coordinator": {"conversation_id": "coord-orch", "role": "coordinator", "workspace_mode": "inherit"},
    "cto": {"conversation_id": "cto-orch", "role": "worker", "applied_model": "gemini-4-neon-high", "workspace": "`+filepath.ToSlash(sharedWorkdir)+`", "added_by": "coordinator"}
  }
}`, "", now)
	writeTranscriptFixture(t, brainDir, "coord-orch", `{"type":"SYSTEM_MESSAGE","content":"BSQ_ROLE=orchestrator is ACTIVE (session: BS-phasorlock, project: phasorlock, CTO model: gemini-4-neon-high)"}`, now)
	writeTranscriptFixture(t, brainDir, "cto-orch", `{"type":"PLANNER_RESPONSE","status":"DONE","input_tokens":500,"cache_read_tokens":4500,"output_tokens":100,"tool_calls":[{"name":"read_file","args":{"Path":"`+filepath.ToSlash(sharedWorkdir)+`/README.md"}}]}`, now)

	runner := &fakeFleetRunner{
		sessions: map[string][]bsq.RexSessionInfo{
			"local": {
				{SessionID: "s-pm", Label: "BS-PM-phasorlock"},
				{SessionID: "s-orch", Label: "BS-phasorlock"},
			},
		},
	}

	report, err := CollectFleetRetro(FleetRetroOptions{
		Project:   "phasorlock",
		Last:      5,
		LocalOnly: true,
		Runner:    runner,
		StateDir:  stateDir,
		BrainDir:  brainDir,
		ClaudeDir: claudeDir,
	})
	if err != nil {
		t.Fatalf("CollectFleetRetro error: %v", err)
	}

	bySess := map[string]FleetRetroSession{}
	for _, s := range report.Sessions {
		bySess[s.Session] = s
	}

	pm := bySess["BS-PM-phasorlock"]
	if len(pm.Flags) != 0 {
		t.Fatalf("expected ZERO flags on BS-PM-phasorlock sharing workdir with BS-phasorlock, got %v", pm.Flags)
	}
	orch := bySess["BS-phasorlock"]
	if orch.SwarmCount != 1 {
		t.Fatalf("expected BS-phasorlock to keep its 1 swarm, got %d", orch.SwarmCount)
	}

	// Now simulate the PM session actually violating its boundary by spawning a worker.
	writeSwarmFixture(t, brainDir, "coord-pm", `{
  "title": "PM Violation",
  "members": {
    "coordinator": {"conversation_id": "coord-pm", "role": "coordinator", "workspace_mode": "inherit"},
    "rogue-builder": {"conversation_id": "pm-worker", "role": "worker", "workspace": "`+filepath.ToSlash(sharedWorkdir)+`", "added_by": "coordinator"}
  }
}`, "", now)
	writeTranscriptFixture(t, brainDir, "coord-pm", `{"type":"SYSTEM_MESSAGE","content":"BSQ_ROLE=pm is ACTIVE (session: BS-PM-phasorlock, project: phasorlock)"}`, now)
	writeTranscriptFixture(t, brainDir, "pm-worker", `{"type":"PLANNER_RESPONSE","status":"DONE","tool_calls":[]}`, now)

	report2, err := CollectFleetRetro(FleetRetroOptions{
		Project:   "phasorlock",
		Last:      5,
		LocalOnly: true,
		Runner:    runner,
		StateDir:  stateDir,
		BrainDir:  brainDir,
		ClaudeDir: claudeDir,
	})
	if err != nil {
		t.Fatalf("CollectFleetRetro (violation) error: %v", err)
	}

	bySess2 := map[string]FleetRetroSession{}
	for _, s := range report2.Sessions {
		bySess2[s.Session] = s
	}
	pm2 := bySess2["BS-PM-phasorlock"]
	hasFlag := false
	for _, fl := range pm2.Flags {
		if fl == "pm-spawned-workers" {
			hasFlag = true
			break
		}
	}
	if !hasFlag {
		t.Fatalf("expected pm-spawned-workers flag when PM actually spawned a worker, got %v", pm2.Flags)
	}
	// Sibling orchestrator must not inherit the PM's swarm either.
	orch2 := bySess2["BS-phasorlock"]
	if orch2.SwarmCount != 1 {
		t.Fatalf("expected BS-phasorlock to still have 1 swarm, got %d", orch2.SwarmCount)
	}
}

func TestFleetRetroInheritReadOnlyVsReadWrite(t *testing.T) {
	stateDir := t.TempDir()
	brainDir := t.TempDir()
	claudeDir := t.TempDir()
	t.Setenv("BSQ_STATE_DIR", stateDir)

	now := time.Now()
	repoRO := "/repo/gridmap"
	repoRW := "/repo/core"

	// Session 1: BS-gridmap has ONLY a read-only inherit worker (qa-verifier).
	writeSwarmFixture(t, brainDir, "coord-grid", `{
  "title": "Gridmap QA",
  "members": {
    "coordinator": {"conversation_id": "coord-grid", "role": "coordinator", "workspace_mode": "inherit"},
    "cto": {"conversation_id": "cto-grid", "role": "cto", "workspace_mode": "inherit", "added_by": "coordinator"},
    "qa-verifier": {"conversation_id": "qa-grid", "role": "worker", "workspace_mode": "inherit", "workspace": "`+filepath.ToSlash(repoRO)+`", "added_by": "cto"}
  }
}`, "", now)
	writeTranscriptFixture(t, brainDir, "coord-grid", `{"type":"PLANNER_RESPONSE","status":"DONE","input_tokens":1000,"cache_read_tokens":9000,"output_tokens":100}`, now)
	writeTranscriptFixture(t, brainDir, "cto-grid", `{"type":"PLANNER_RESPONSE","status":"DONE","input_tokens":1000,"cache_read_tokens":9000,"output_tokens":100}`, now)
	writeTranscriptFixture(t, brainDir, "qa-grid", `{"type":"PLANNER_RESPONSE","status":"DONE","input_tokens":1000,"cache_read_tokens":9000,"output_tokens":100,"tool_calls":[{"name":"read_file","args":{"Path":"\"`+filepath.ToSlash(filepath.Join(repoRO, "main.go"))+`\""}},{"name":"run_command","args":{}}]}`, now)

	// Session 2: BS-core has a write-active inherit worker (rogue-editor) and a read-only inherit worker (qa-core).
	writeSwarmFixture(t, brainDir, "coord-core", `{
  "title": "Core Build",
  "members": {
    "coordinator": {"conversation_id": "coord-core", "role": "coordinator", "workspace_mode": "inherit"},
    "cto": {"conversation_id": "cto-core", "role": "cto", "workspace_mode": "inherit", "added_by": "coordinator"},
    "qa-core": {"conversation_id": "qa-core", "role": "worker", "workspace_mode": "inherit", "workspace": "`+filepath.ToSlash(repoRW)+`", "added_by": "cto"},
    "rogue-editor": {"conversation_id": "rogue-core", "role": "worker", "workspace_mode": "inherit", "workspace": "`+filepath.ToSlash(repoRW)+`", "added_by": "cto"}
  }
}`, "", now)
	writeTranscriptFixture(t, brainDir, "coord-core", `{"type":"PLANNER_RESPONSE","status":"DONE","input_tokens":1000,"cache_read_tokens":9000,"output_tokens":100}`, now)
	writeTranscriptFixture(t, brainDir, "cto-core", `{"type":"PLANNER_RESPONSE","status":"DONE","input_tokens":1000,"cache_read_tokens":9000,"output_tokens":100}`, now)
	writeTranscriptFixture(t, brainDir, "qa-core", `{"type":"PLANNER_RESPONSE","status":"DONE","input_tokens":1000,"cache_read_tokens":9000,"output_tokens":100,"tool_calls":[{"name":"read_file","args":{"Path":"\"`+filepath.ToSlash(filepath.Join(repoRW, "lib.go"))+`\""}}]}`, now)
	writeTranscriptFixture(t, brainDir, "rogue-core", `{"type":"PLANNER_RESPONSE","status":"DONE","input_tokens":1000,"cache_read_tokens":9000,"output_tokens":100,"tool_calls":[{"name":"edit_file","args":{"Path":"\"`+filepath.ToSlash(filepath.Join(repoRW, "lib.go"))+`\""}}]}`, now)

	if err := bsq.WriteSessionMetaToDir(stateDir, bsq.SessionMeta{
		Session:   "BS-gridmap",
		Project:   "Beta",
		Role:      "orchestrator",
		Workspace: repoRO,
		Backend:   "agy",
		UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := bsq.WriteSessionMetaToDir(stateDir, bsq.SessionMeta{
		Session:   "BS-core",
		Project:   "Beta",
		Role:      "orchestrator",
		Workspace: repoRW,
		Backend:   "agy",
		UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	runner := &fakeFleetRunner{
		sessions: map[string][]bsq.RexSessionInfo{
			"local": {
				{SessionID: "s-grid", Label: "BS-gridmap"},
				{SessionID: "s-core", Label: "BS-core"},
			},
		},
	}

	report, err := CollectFleetRetro(FleetRetroOptions{
		Project:   "Beta",
		Last:      3,
		LocalOnly: true,
		Runner:    runner,
		StateDir:  stateDir,
		BrainDir:  brainDir,
		ClaudeDir: claudeDir,
	})
	if err != nil {
		t.Fatalf("CollectFleetRetro error: %v", err)
	}

	if strings.Join(report.Rollup.Flags, ",") != "inherit(rw)" {
		t.Fatalf("expected rollup flags [inherit(rw)], got %v", report.Rollup.Flags)
	}

	bySess := map[string]FleetRetroSession{}
	for _, s := range report.Sessions {
		bySess[s.Session] = s
	}

	grid := bySess["BS-gridmap"]
	if len(grid.Flags) != 0 {
		t.Errorf("BS-gridmap should have zero anomaly flags, got %v", grid.Flags)
	}
	if strings.Join(grid.ReadOnlyInherit, ",") != "qa-verifier" {
		t.Errorf("BS-gridmap expected read_only_inherit=[qa-verifier], got %v", grid.ReadOnlyInherit)
	}

	core := bySess["BS-core"]
	if strings.Join(core.Flags, ",") != "inherit(rw)" {
		t.Errorf("BS-core expected flags=[inherit(rw)], got %v", core.Flags)
	}
	if strings.Join(core.ReadOnlyInherit, ",") != "qa-core" {
		t.Errorf("BS-core expected read_only_inherit=[qa-core], got %v", core.ReadOnlyInherit)
	}

	defaultMD := RenderFleetRetro(report)
	if !strings.Contains(defaultMD, "- `BS-core` (local): inherit(rw)") {
		t.Errorf("default fleet retro should flag BS-core inherit(rw):\n%s", defaultMD)
	}
	if strings.Contains(defaultMD, "BS-gridmap` (local):") || strings.Contains(defaultMD, "qa-verifier") || strings.Contains(defaultMD, "Read-Only Inherited Workers") {
		t.Errorf("default fleet retro must omit read-only inherit workers:\n%s", defaultMD)
	}

	verboseMD := RenderFleetRetroWithOptions(report, FleetRetroRenderOptions{Verbose: true})
	for _, want := range []string{
		"### Read-Only Inherited Workers (Informational)",
		"- `BS-gridmap` (local): qa-verifier",
		"- `BS-core` (local): qa-core",
	} {
		if !strings.Contains(verboseMD, want) {
			t.Errorf("verbose fleet retro missing %q:\n%s", want, verboseMD)
		}
	}
}

func TestFormatAndParseRetroStream(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	want := RetroReport{
		GeneratedAt: now,
		Backend:     "agy",
		Workdir:     "/srv/repo",
		Swarms: []RetroSwarm{
			{
				CoordConvID: "conv-1",
				Title:       "Wave 1",
				UpdatedAt:   now,
				BoardHead:   12,
				Agents: []RetroAgent{
					{Name: "cto", Role: "cto", Tools: 5, InputTokens: 1000, CacheReadTokens: 4000, PeakContext: 5000},
				},
			},
			{
				CoordConvID: "conv-2",
				Title:       "Wave 2",
				UpdatedAt:   now,
				BoardHead:   4,
			},
		},
	}

	var buf bytes.Buffer
	if err := FormatRetroJSONL(want, &buf); err != nil {
		t.Fatalf("FormatRetroJSONL: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("expected 3 JSONL lines (summary + 2 swarms), got %d:\n%s", len(lines), buf.String())
	}

	got, err := ParseRetroStream(&buf)
	if err != nil {
		t.Fatalf("ParseRetroStream(JSONL): %v", err)
	}
	if !got.GeneratedAt.Equal(want.GeneratedAt) || got.Backend != want.Backend || got.Workdir != want.Workdir {
		t.Fatalf("metadata mismatch: got %+v, want %+v", got, want)
	}
	if len(got.Swarms) != 2 || got.Swarms[0].CoordConvID != "conv-1" || got.Swarms[1].CoordConvID != "conv-2" {
		t.Fatalf("swarms mismatch: %+v", got.Swarms)
	}

	// Empty swarms JSONL (single summary line) must still parse cleanly.
	var emptyBuf bytes.Buffer
	if err := FormatRetroJSONL(RetroReport{GeneratedAt: now, Backend: "claude"}, &emptyBuf); err != nil {
		t.Fatalf("FormatRetroJSONL(empty): %v", err)
	}
	gotEmpty, err := ParseRetroStream(&emptyBuf)
	if err != nil {
		t.Fatalf("ParseRetroStream(empty JSONL): %v", err)
	}
	if gotEmpty.Backend != "claude" || len(gotEmpty.Swarms) != 0 {
		t.Fatalf("unexpected empty JSONL parse: %+v", gotEmpty)
	}

	// Backwards-compatible single-JSON RetroReport (compact and pretty-printed).
	compactJSON, err := json.Marshal(want)
	if err != nil {
		t.Fatal(err)
	}
	gotCompact, err := ParseRetroStream(bytes.NewReader(compactJSON))
	if err != nil {
		t.Fatalf("ParseRetroStream(compact JSON): %v", err)
	}
	if len(gotCompact.Swarms) != 2 || gotCompact.Swarms[0].Title != "Wave 1" {
		t.Fatalf("compact JSON parse mismatch: %+v", gotCompact)
	}

	prettyJSON, err := json.MarshalIndent(want, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	gotPretty, err := ParseRetroStream(bytes.NewReader(prettyJSON))
	if err != nil {
		t.Fatalf("ParseRetroStream(pretty JSON): %v", err)
	}
	if len(gotPretty.Swarms) != 2 || gotPretty.Swarms[1].Title != "Wave 2" {
		t.Fatalf("pretty JSON parse mismatch: %+v", gotPretty)
	}
}

func TestCollectRemoteRetro_JSONLAndFallbackAndCleanup(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	expectedReport := RetroReport{
		GeneratedAt: now,
		Backend:     "agy",
		Workdir:     "/srv/app",
		Swarms: []RetroSwarm{
			{
				CoordConvID: "remote-conv-1",
				Title:       "Remote Epic",
				UpdatedAt:   now,
				Agents:      []RetroAgent{{Name: "cto", Role: "cto", Tools: 7}},
			},
		},
	}

	t.Run("jsonl_happy_path_no_leaked_tmp", func(t *testing.T) {
		var jsonl bytes.Buffer
		if err := FormatRetroJSONL(expectedReport, &jsonl); err != nil {
			t.Fatal(err)
		}

		var cleanupSeen bool
		var sawLeakedTmp bool
		runner := &mockRexRunner{}
		runner.handler = func(_ context.Context, args []string) ([]byte, error) {
			switch {
			case slices.Contains(args, "run"):
				script := args[len(args)-1]
				if strings.Contains(script, "flightdeck-retro-") {
					sawLeakedTmp = true
				}
				if strings.Contains(script, "rm -f /tmp/bsq-rpc-retro1.") {
					cleanupSeen = true
					return nil, nil
				}
				if !strings.Contains(script, "--jsonl") {
					t.Fatalf("expected --jsonl in remote command, got: %s", script)
				}
				return []byte("blk_retro_1\n"), nil
			case slices.Contains(args, "cp"):
				dst := args[len(args)-1]
				if err := os.WriteFile(dst, jsonl.Bytes(), 0o600); err != nil {
					return nil, err
				}
				return nil, nil
			default:
				return nil, nil
			}
		}

		client := fleet.NewRexRemoteClient(fleet.RexRemoteOptions{
			Config: fleet.RexRemoteConfig{Timeout: time.Second, CPTimeout: time.Second, RunTimeout: time.Second},
			Runner: runner,
			IDGen:  func() string { return "retro1" },
		})
		got, err := collectRemoteRetroWithClient(client, "hobby-pi", "BS-App", "/srv/app", "agy", 3)
		if err != nil {
			t.Fatalf("collectRemoteRetroWithClient: %v", err)
		}
		if sawLeakedTmp {
			t.Fatal("must not use legacy /tmp/flightdeck-retro-*.json temp files")
		}
		if !cleanupSeen {
			t.Fatal("expected best-effort rm -f /tmp/bsq-rpc-retro1.* cleanup")
		}
		if len(got.Swarms) != 1 || got.Swarms[0].CoordConvID != "remote-conv-1" {
			t.Fatalf("unexpected remote report: %+v", got)
		}
	})

	t.Run("fallback_to_json_for_older_remote_binary", func(t *testing.T) {
		legacyJSON, err := json.Marshal(expectedReport)
		if err != nil {
			t.Fatal(err)
		}

		seq := 0
		var commands []string
		runner := &mockRexRunner{}
		runner.handler = func(_ context.Context, args []string) ([]byte, error) {
			switch {
			case slices.Contains(args, "run"):
				script := args[len(args)-1]
				if strings.HasPrefix(script, "rm -f /tmp/bsq-rpc-") {
					return nil, nil
				}
				commands = append(commands, script)
				if strings.Contains(script, "--jsonl") {
					return nil, mockExitError{code: 2, msg: "exit status 2"}
				}
				return []byte("blk_retro_2\n"), nil
			case slices.Contains(args, "cp"):
				src := args[len(args)-2]
				dst := args[len(args)-1]
				if strings.HasSuffix(src, ".err") {
					return nil, os.WriteFile(dst, []byte("unknown flag: --jsonl\n"), 0o600)
				}
				if strings.HasSuffix(src, ".out") && strings.Contains(src, "r2") {
					return nil, os.WriteFile(dst, legacyJSON, 0o600)
				}
				return nil, os.ErrNotExist
			default:
				return nil, nil
			}
		}

		client := fleet.NewRexRemoteClient(fleet.RexRemoteOptions{
			Config: fleet.RexRemoteConfig{Timeout: time.Second, CPTimeout: time.Second, RunTimeout: time.Second},
			Runner: runner,
			IDGen: func() string {
				seq++
				if seq == 1 {
					return "r1"
				}
				return "r2"
			},
		})
		got, err := collectRemoteRetroWithClient(client, "hobby-pi", "BS-App", "/srv/app", "agy", 2)
		if err != nil {
			t.Fatalf("expected --json fallback to succeed, got: %v", err)
		}
		if len(commands) != 2 || !strings.Contains(commands[0], "--jsonl") || !strings.Contains(commands[1], "--json") {
			t.Fatalf("expected --jsonl followed by --json fallback, got: %v", commands)
		}
		if len(got.Swarms) != 1 || got.Swarms[0].CoordConvID != "remote-conv-1" {
			t.Fatalf("unexpected fallback report: %+v", got)
		}
	})
}

func TestCollectFleetRetro_RemotePMRoleAdherenceViaRemoteClient(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	now := time.Now().UTC().Truncate(time.Second)

	pmViolationReport := RetroReport{
		GeneratedAt: now,
		Backend:     "agy",
		Swarms: []RetroSwarm{
			{
				CoordConvID: "pm-bad-swarm",
				UpdatedAt:   now,
				Agents: []RetroAgent{
					{Name: "coordinator", Role: "chief"},
					{Name: "sneaky-builder", Role: "worker", Tools: 3},
				},
			},
		},
	}
	var payload bytes.Buffer
	if err := FormatRetroJSONL(pmViolationReport, &payload); err != nil {
		t.Fatal(err)
	}

	rexRunner := &mockRexRunner{}
	rexRunner.handler = func(_ context.Context, args []string) ([]byte, error) {
		switch {
		case slices.Contains(args, "run"):
			script := args[len(args)-1]
			if strings.Contains(script, "rm -f /tmp/bsq-rpc-") {
				return nil, nil
			}
			if !strings.Contains(script, "--all") {
				t.Fatalf("expected remote PM check to pass --all, got: %s", script)
			}
			return []byte("blk_pm_1\n"), nil
		case slices.Contains(args, "cp"):
			dst := args[len(args)-1]
			return nil, os.WriteFile(dst, payload.Bytes(), 0o600)
		default:
			return nil, nil
		}
	}

	fleetRunner := &fakeFleetRunner{
		hosts: []string{"hobby-pi"},
		sessions: map[string][]bsq.RexSessionInfo{
			"hobby-pi": {{SessionID: "s-pm", Label: "BS-PM-Gamma"}},
		},
		remoteMeta: map[string]map[string]bsq.SessionMeta{
			"hobby-pi": {
				"BS-PM-Gamma": {
					Session:   "BS-PM-Gamma",
					Project:   "Gamma",
					Role:      "pm",
					Workspace: "/srv/gamma",
					Backend:   "agy",
				},
			},
		},
	}

	report, err := CollectFleetRetro(FleetRetroOptions{
		Project: "Gamma",
		Last:    3,
		Runner:  fleetRunner,
		RemoteClient: fleet.NewRexRemoteClient(fleet.RexRemoteOptions{
			Config: fleet.RexRemoteConfig{Timeout: time.Second, CPTimeout: time.Second, RunTimeout: time.Second},
			Runner: rexRunner,
			IDGen:  func() string { return "pm1" },
		}),
		StateDir:  t.TempDir(),
		BrainDir:  t.TempDir(),
		ClaudeDir: t.TempDir(),
	})
	if err != nil {
		t.Fatalf("CollectFleetRetro: %v", err)
	}
	if len(report.Sessions) != 1 {
		t.Fatalf("expected 1 session, got %+v", report.Sessions)
	}
	if !slices.Contains(report.Sessions[0].Flags, "pm-spawned-workers") {
		t.Fatalf("expected remote PM to be flagged pm-spawned-workers, got flags=%v", report.Sessions[0].Flags)
	}
}

func TestBuildRemoteRetroCommand_UsesBsqBinary(t *testing.T) {
	cmd := buildRemoteRetroCommand("/srv/app", "agy", 5, true)
	if !strings.HasPrefix(cmd, "bsq retro ") {
		t.Fatalf("expected bsq retro prefix, got %q", cmd)
	}
	if strings.Contains(cmd, "flightdeck") {
		t.Fatalf("must not invoke legacy flightdeck binary, got %q", cmd)
	}
}
