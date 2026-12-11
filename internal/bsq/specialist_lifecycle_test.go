package bsq

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"testing"
	"time"
)

func testSpecialistRoster() TeamRoster {
	return TeamRoster{
		Members: []TeamMember{
			{Name: "app", Dir: "/tmp/app", Mode: TeamMemberModeAlwaysOn},
			{Name: "architect", Dir: "/tmp/app", Acorn: "software-architect", Mode: TeamMemberModeOnDemand},
			{Name: "security", Dir: "/tmp/app", Acorn: "threat-model", Mode: TeamMemberModeOnDemand},
			{Name: "docs", Dir: "/tmp/app", Acorn: "press", Mode: TeamMemberModeOnDemand},
		},
	}
}

func TestSpecialistLifecycleEndToEndPipeline(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	var summoned []string
	var retired []string
	var audited []SpecialistAction

	ctrl := NewSpecialistLifecycleController(SpecialistLifecycleOptions{
		Project: "demo",
		Roster:  testSpecialistRoster(),
		LiveWindows: func(ctx context.Context) ([]string, error) {
			return []string{"pm", "app"}, nil
		},
		Summon: func(ctx context.Context, member TeamMember) error {
			mu.Lock()
			defer mu.Unlock()
			summoned = append(summoned, member.Name)
			return nil
		},
		Retire: func(ctx context.Context, member TeamMember) error {
			mu.Lock()
			defer mu.Unlock()
			retired = append(retired, member.Name)
			return nil
		},
		OnAction: func(action SpecialistAction, err error) {
			if err != nil {
				t.Errorf("unexpected action error: %v", err)
			}
			mu.Lock()
			defer mu.Unlock()
			audited = append(audited, action)
		},
	})

	ctx := context.Background()
	ts := time.Date(2026, 12, 11, 2, 0, 0, 0, time.UTC)

	if snap := ctrl.State(); snap.Stage != StageIdle {
		t.Fatalf("initial stage = %q, want %q", snap.Stage, StageIdle)
	}

	// 1. Trigger pre_minor_release -> summons architect & security.
	actions, err := ctrl.HandleMilestone(ctx, SpecialistTriggerEvent{
		Kind:      MilestonePreMinorRelease,
		Project:   "demo",
		Reason:    "v1.2.0 release gate",
		Timestamp: ts,
	})
	if err != nil {
		t.Fatalf("HandleMilestone(pre_minor_release) error = %v", err)
	}
	if len(actions) != 2 {
		t.Fatalf("len(actions) = %d, want 2", len(actions))
	}
	if snap := ctrl.State(); snap.Stage != StageReviewGate {
		t.Fatalf("stage after pre_minor_release = %q, want %q", snap.Stage, StageReviewGate)
	} else if !slices.Equal(snap.ActiveSpecialists, []string{"architect", "security"}) {
		t.Fatalf("active = %v, want [architect security]", snap.ActiveSpecialists)
	}

	// 2. Architect finishes -> retires architect, stays in StageReviewGate waiting for security.
	actions, err = ctrl.HandleMilestone(ctx, SpecialistTriggerEvent{
		Kind:       MilestoneSpecialistDone,
		Project:    "demo",
		MemberName: "architect",
		Timestamp:  ts.Add(time.Minute),
	})
	if err != nil {
		t.Fatalf("HandleMilestone(architect done) error = %v", err)
	}
	if len(actions) != 1 || actions[0].Kind != ActionRetire || actions[0].Member.Name != "architect" {
		t.Fatalf("unexpected actions on architect done: %+v", actions)
	}
	if snap := ctrl.State(); snap.Stage != StageReviewGate {
		t.Fatalf("stage after architect done = %q, want %q", snap.Stage, StageReviewGate)
	} else if !slices.Equal(snap.ActiveSpecialists, []string{"security"}) {
		t.Fatalf("active = %v, want [security]", snap.ActiveSpecialists)
	}

	// 3. Security finishes -> retires security AND automatically summons docs (press).
	actions, err = ctrl.HandleMilestone(ctx, SpecialistTriggerEvent{
		Kind:       MilestoneSpecialistDone,
		Project:    "demo",
		MemberName: "security",
		Timestamp:  ts.Add(2 * time.Minute),
	})
	if err != nil {
		t.Fatalf("HandleMilestone(security done) error = %v", err)
	}
	if len(actions) != 2 {
		t.Fatalf("len(actions) = %d, want 2 (retire security + summon docs)", len(actions))
	}
	if actions[0].Kind != ActionRetire || actions[0].Member.Name != "security" {
		t.Fatalf("actions[0] = %+v, want retire security", actions[0])
	}
	if actions[1].Kind != ActionSummon || actions[1].Member.Name != "docs" || actions[1].Stage != StageDocumentation {
		t.Fatalf("actions[1] = %+v, want summon docs in StageDocumentation", actions[1])
	}
	if snap := ctrl.State(); snap.Stage != StageDocumentation {
		t.Fatalf("stage after security done = %q, want %q", snap.Stage, StageDocumentation)
	} else if !slices.Equal(snap.ActiveSpecialists, []string{"docs"}) {
		t.Fatalf("active = %v, want [docs]", snap.ActiveSpecialists)
	}

	// 4. Docs finishes -> retires docs and reaches StageCompleted.
	actions, err = ctrl.HandleMilestone(ctx, SpecialistTriggerEvent{
		Kind:       MilestoneSpecialistDone,
		Project:    "demo",
		MemberName: "docs",
		Timestamp:  ts.Add(3 * time.Minute),
	})
	if err != nil {
		t.Fatalf("HandleMilestone(docs done) error = %v", err)
	}
	if len(actions) != 1 || actions[0].Kind != ActionRetire || actions[0].Member.Name != "docs" {
		t.Fatalf("unexpected actions on docs done: %+v", actions)
	}
	if snap := ctrl.State(); snap.Stage != StageCompleted {
		t.Fatalf("stage after docs done = %q, want %q", snap.Stage, StageCompleted)
	} else if len(snap.ActiveSpecialists) != 0 {
		t.Fatalf("active = %v, want empty", snap.ActiveSpecialists)
	}

	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(summoned, []string{"architect", "security", "docs"}) {
		t.Fatalf("summoned = %v, want [architect security docs]", summoned)
	}
	if !slices.Equal(retired, []string{"architect", "security", "docs"}) {
		t.Fatalf("retired = %v, want [architect security docs]", retired)
	}
	if len(audited) != 6 {
		t.Fatalf("len(audited) = %d, want 6", len(audited))
	}
}

func TestSpecialistLifecycleIdempotentSummonWhenAlreadyLive(t *testing.T) {
	t.Parallel()

	var summoned []string
	ctrl := NewSpecialistLifecycleController(SpecialistLifecycleOptions{
		Project: "demo",
		Roster:  testSpecialistRoster(),
		LiveWindows: func(ctx context.Context) ([]string, error) {
			return []string{"pm", "app", "architect"}, nil
		},
		Summon: func(ctx context.Context, member TeamMember) error {
			summoned = append(summoned, member.Name)
			return nil
		},
	})

	actions, err := ctrl.HandleMilestone(context.Background(), SpecialistTriggerEvent{
		Kind:    MilestoneMajorChange,
		Project: "demo",
	})
	if err != nil {
		t.Fatalf("HandleMilestone error = %v", err)
	}
	if len(actions) != 2 {
		t.Fatalf("len(actions) = %d, want 2", len(actions))
	}
	if !actions[0].AlreadyRun || actions[0].Member.Name != "architect" {
		t.Fatalf("actions[0] = %+v, want architect with AlreadyRun=true", actions[0])
	}
	if actions[1].AlreadyRun || actions[1].Member.Name != "security" {
		t.Fatalf("actions[1] = %+v, want security with AlreadyRun=false", actions[1])
	}
	if !slices.Equal(summoned, []string{"security"}) {
		t.Fatalf("summoned = %v, want [security] only", summoned)
	}
	if snap := ctrl.State(); !slices.Equal(snap.ActiveSpecialists, []string{"architect", "security"}) {
		t.Fatalf("active = %v, want [architect security]", snap.ActiveSpecialists)
	}
}

func TestSpecialistLifecycleNeverRetiresAlwaysOnMembers(t *testing.T) {
	t.Parallel()

	var retired []string
	ctrl := NewSpecialistLifecycleController(SpecialistLifecycleOptions{
		Project: "demo",
		Roster:  testSpecialistRoster(),
		Retire: func(ctx context.Context, member TeamMember) error {
			retired = append(retired, member.Name)
			return nil
		},
	})

	actions, err := ctrl.HandleMilestone(context.Background(), SpecialistTriggerEvent{
		Kind:       MilestoneSpecialistDone,
		Project:    "demo",
		MemberName: "app",
	})
	if err != nil {
		t.Fatalf("HandleMilestone error = %v", err)
	}
	if len(actions) != 0 {
		t.Fatalf("len(actions) = %d, want 0 for always_on member", len(actions))
	}
	if len(retired) != 0 {
		t.Fatalf("retired = %v, want empty (always_on must never be retired)", retired)
	}
}

func TestSpecialistLifecycleSkipsStraightToDocumentationWhenNoReviewGateMembers(t *testing.T) {
	t.Parallel()

	var summoned []string
	ctrl := NewSpecialistLifecycleController(SpecialistLifecycleOptions{
		Project: "demo",
		Roster: TeamRoster{
			Members: []TeamMember{
				{Name: "app", Dir: "/tmp/app", Mode: TeamMemberModeAlwaysOn},
				{Name: "docs", Dir: "/tmp/app", Acorn: "press", Mode: TeamMemberModeOnDemand},
			},
		},
		Summon: func(ctx context.Context, member TeamMember) error {
			summoned = append(summoned, member.Name)
			return nil
		},
	})

	actions, err := ctrl.HandleMilestone(context.Background(), SpecialistTriggerEvent{
		Kind:    MilestoneMajorChange,
		Project: "demo",
	})
	if err != nil {
		t.Fatalf("HandleMilestone error = %v", err)
	}
	if len(actions) != 1 || actions[0].Stage != StageDocumentation || actions[0].Member.Name != "docs" {
		t.Fatalf("unexpected actions = %+v", actions)
	}
	if !slices.Equal(summoned, []string{"docs"}) {
		t.Fatalf("summoned = %v, want [docs]", summoned)
	}
	if snap := ctrl.State(); snap.Stage != StageDocumentation {
		t.Fatalf("stage = %q, want %q", snap.Stage, StageDocumentation)
	}
}

func TestSpecialistLifecycleStageResolvedAndProjectFilter(t *testing.T) {
	t.Parallel()

	var retired []string
	var summoned []string
	ctrl := NewSpecialistLifecycleController(SpecialistLifecycleOptions{
		Project: "demo",
		Roster:  testSpecialistRoster(),
		Summon: func(ctx context.Context, member TeamMember) error {
			summoned = append(summoned, member.Name)
			return nil
		},
		Retire: func(ctx context.Context, member TeamMember) error {
			retired = append(retired, member.Name)
			return nil
		},
	})

	// Different project should be ignored.
	actions, err := ctrl.HandleMilestone(context.Background(), SpecialistTriggerEvent{
		Kind:    MilestoneMajorChange,
		Project: "other-project",
	})
	if err != nil {
		t.Fatalf("unexpected error for mismatched project: %v", err)
	}
	if len(actions) != 0 || ctrl.State().Stage != StageIdle {
		t.Fatalf("expected mismatched project event to be ignored, got actions=%v stage=%q", actions, ctrl.State().Stage)
	}

	if _, err := ctrl.HandleMilestone(context.Background(), SpecialistTriggerEvent{
		Kind:    MilestoneMajorChange,
		Project: "demo",
	}); err != nil {
		t.Fatalf("HandleMilestone(major_change) error = %v", err)
	}

	// Resolving StageReviewGate retires both remaining review specialists and summons docs.
	actions, err = ctrl.HandleMilestone(context.Background(), SpecialistTriggerEvent{
		Kind:    MilestoneStageResolved,
		Project: "demo",
	})
	if err != nil {
		t.Fatalf("HandleMilestone(stage_resolved) error = %v", err)
	}
	if len(actions) != 3 {
		t.Fatalf("len(actions) = %d, want 3 (2 retires + 1 summon)", len(actions))
	}
	if !slices.Equal(retired, []string{"architect", "security"}) {
		t.Fatalf("retired = %v, want [architect security]", retired)
	}
	if !slices.Equal(summoned, []string{"architect", "security", "docs"}) {
		t.Fatalf("summoned = %v, want [architect security docs]", summoned)
	}
	if snap := ctrl.State(); snap.Stage != StageDocumentation {
		t.Fatalf("stage = %q, want %q", snap.Stage, StageDocumentation)
	}
}

func TestSpecialistLifecycleRunRexEventLoopUnderRace(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	var summoned []string
	var retired []string
	doneSignal := make(chan struct{})

	ctrl := NewSpecialistLifecycleController(SpecialistLifecycleOptions{
		Project: "demo",
		Roster:  testSpecialistRoster(),
		Summon: func(ctx context.Context, member TeamMember) error {
			mu.Lock()
			summoned = append(summoned, member.Name)
			mu.Unlock()
			return nil
		},
		Retire: func(ctx context.Context, member TeamMember) error {
			mu.Lock()
			retired = append(retired, member.Name)
			mu.Unlock()
			return nil
		},
		OnAction: func(action SpecialistAction, err error) {
			if action.Kind == ActionSummon && action.Member.Name == "docs" {
				select {
				case <-doneSignal:
				default:
					close(doneSignal)
				}
			}
		},
	})

	events := make(chan RexEvent, 8)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	runErrCh := make(chan error, 1)
	go func() {
		runErrCh <- ctrl.Run(ctx, events)
	}()

	events <- RexEvent{
		Kind: RexEventCustom,
		Raw:  json.RawMessage(`{"milestone":"pre_minor_release","project":"demo"}`),
	}
	// External tab closure for architect removes it from active without calling Retire.
	events <- RexEvent{
		Kind: RexEventWindowClosed,
		Raw:  json.RawMessage(`{"label":"architect"}`),
	}
	// Security completes -> advances to StageDocumentation and summons docs.
	events <- RexEvent{
		Kind: RexEventCustom,
		Raw:  json.RawMessage(`{"data":{"milestone":"specialist_done","member":"security","project":"demo"}}`),
	}

	select {
	case <-doneSignal:
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for docs specialist summon")
	}

	// Concurrent State() reads while shutting down must be race-free.
	snap := ctrl.State()
	if snap.Stage != StageDocumentation {
		t.Fatalf("stage = %q, want %q", snap.Stage, StageDocumentation)
	}

	cancel()
	select {
	case err := <-runErrCh:
		if err != context.Canceled {
			t.Fatalf("Run() error = %v, want context.Canceled", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for Run() to exit")
	}

	mu.Lock()
	defer mu.Unlock()
	if !slices.Equal(summoned, []string{"architect", "security", "docs"}) {
		t.Fatalf("summoned = %v, want [architect security docs]", summoned)
	}
	if !slices.Equal(retired, []string{"security"}) {
		t.Fatalf("retired = %v, want [security]", retired)
	}
}
