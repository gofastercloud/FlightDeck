package bsq

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
	"sync"
	"time"
)

// MilestoneKind identifies workflow milestones that trigger on-demand specialist
// orchestration across a project's codified team roster.
type MilestoneKind string

const (
	MilestoneMajorChange     MilestoneKind = "major_change"
	MilestonePreMinorRelease MilestoneKind = "pre_minor_release"
	MilestoneStageResolved   MilestoneKind = "stage_resolved"
	MilestoneSpecialistDone  MilestoneKind = "specialist_done"
)

// SpecialistStage represents the current gate in the on-demand specialist
// lifecycle state machine.
type SpecialistStage string

const (
	StageIdle          SpecialistStage = "idle"
	StageReviewGate    SpecialistStage = "review_gate"   // Architect (software-architect) & Security (threat-model)
	StageDocumentation SpecialistStage = "documentation" // Documentation (press)
	StageCompleted     SpecialistStage = "completed"
)

const (
	acornRoleArchitect         = "architect"
	acornRoleSecurity          = "security"
	acornRoleSoftwareArchitect = "software-architect"
	acornRoleThreatModel       = "threat-model"
	acornRolePress             = "press"
	acornRoleTechnicalWriter   = "technical-writer"
)

// SpecialistTriggerEvent describes a milestone or specialist-completion event
// fed into SpecialistLifecycleController.HandleMilestone.
type SpecialistTriggerEvent struct {
	Kind       MilestoneKind `json:"kind"`
	Project    string        `json:"project"`
	MemberName string        `json:"member_name,omitempty"` // for MilestoneSpecialistDone
	Reason     string        `json:"reason,omitempty"`
	Timestamp  time.Time     `json:"timestamp"`
}

// SpecialistActionKind classifies an action taken by the lifecycle controller.
type SpecialistActionKind string

const (
	ActionSummon SpecialistActionKind = "summon"
	ActionRetire SpecialistActionKind = "retire"
)

// SpecialistAction records a single summon or retire decision executed by
// SpecialistLifecycleController.
type SpecialistAction struct {
	Kind       SpecialistActionKind `json:"kind"`
	Member     TeamMember           `json:"member"`
	Stage      SpecialistStage      `json:"stage"`
	Reason     string               `json:"reason,omitempty"`
	AlreadyRun bool                 `json:"already_run,omitempty"`
}

// SpecialistLifecycleOptions configures a SpecialistLifecycleController.
type SpecialistLifecycleOptions struct {
	Project     string
	Roster      TeamRoster
	LiveWindows func(ctx context.Context) ([]string, error)        // inspects live PM session tabs
	Summon      func(ctx context.Context, member TeamMember) error // e.g. bsq up --member <name>
	Retire      func(ctx context.Context, member TeamMember) error // cleanly closes/retires idle specialist tab
	OnAction    func(action SpecialistAction, err error)           // observability / audit hook
}

// SpecialistLifecycleSnapshot is a thread-safe point-in-time view of the
// controller's state.
type SpecialistLifecycleSnapshot struct {
	Project              string          `json:"project"`
	Stage                SpecialistStage `json:"stage"`
	ActiveSpecialists    []string        `json:"active_specialists"`
	CompletedSpecialists []string        `json:"completed_specialists"`
	LastMilestone        MilestoneKind   `json:"last_milestone,omitempty"`
	LastTransition       time.Time       `json:"last_transition,omitempty"`
}

// SpecialistLifecycleController orchestrates mode=on_demand specialist tabs
// through staged review and documentation gates in response to workflow
// milestones and Rex events.
type SpecialistLifecycleController struct {
	opts SpecialistLifecycleOptions

	opMu sync.Mutex // serialises milestone/event transitions and external callbacks

	mu             sync.RWMutex
	stage          SpecialistStage
	active         map[string]TeamMember // lower(name) -> member currently active in stage
	completed      map[string]TeamMember // lower(name) -> member completed in current milestone
	lastMilestone  MilestoneKind
	lastTransition time.Time
}

// NewSpecialistLifecycleController constructs a controller initialised in
// StageIdle for the provided project roster and hooks.
func NewSpecialistLifecycleController(opts SpecialistLifecycleOptions) *SpecialistLifecycleController {
	return &SpecialistLifecycleController{
		opts:      opts,
		stage:     StageIdle,
		active:    make(map[string]TeamMember),
		completed: make(map[string]TeamMember),
	}
}

// State returns a thread-safe snapshot of the controller's current stage,
// active specialists, and completed specialists.
func (c *SpecialistLifecycleController) State() SpecialistLifecycleSnapshot {
	c.mu.RLock()
	defer c.mu.RUnlock()

	activeNames := make([]string, 0, len(c.active))
	for _, m := range c.active {
		activeNames = append(activeNames, m.Name)
	}
	sort.Strings(activeNames)

	completedNames := make([]string, 0, len(c.completed))
	for _, m := range c.completed {
		completedNames = append(completedNames, m.Name)
	}
	sort.Strings(completedNames)

	return SpecialistLifecycleSnapshot{
		Project:              c.opts.Project,
		Stage:                c.stage,
		ActiveSpecialists:    activeNames,
		CompletedSpecialists: completedNames,
		LastMilestone:        c.lastMilestone,
		LastTransition:       c.lastTransition,
	}
}

// HandleMilestone processes a workflow milestone or specialist-completion event,
// advancing the staged gate state machine and summoning or retiring on_demand
// specialists as required.
func (c *SpecialistLifecycleController) HandleMilestone(ctx context.Context, ev SpecialistTriggerEvent) ([]SpecialistAction, error) {
	if c.opts.Project != "" && strings.TrimSpace(ev.Project) != "" &&
		!strings.EqualFold(strings.TrimSpace(ev.Project), strings.TrimSpace(c.opts.Project)) {
		return nil, nil
	}

	c.opMu.Lock()
	defer c.opMu.Unlock()

	ts := ev.Timestamp
	if ts.IsZero() {
		ts = time.Now()
	}

	switch ev.Kind {
	case MilestoneMajorChange, MilestonePreMinorRelease:
		return c.handleStartMilestone(ctx, ev.Kind, ev.Reason, ts)
	case MilestoneSpecialistDone:
		return c.handleSpecialistDone(ctx, ev.MemberName, ev.Reason, ts)
	case MilestoneStageResolved:
		return c.handleStageResolved(ctx, ev.Reason, ts)
	default:
		return nil, fmt.Errorf("unknown milestone kind %q", ev.Kind)
	}
}

// HandleRexEvent translates RexEvent lifecycle notifications (custom milestone
// payloads and external window closures) into controller state updates.
func (c *SpecialistLifecycleController) HandleRexEvent(ctx context.Context, ev RexEvent) ([]SpecialistAction, error) {
	switch ev.Kind {
	case RexEventWindowClosed:
		c.handleWindowClosed(ev)
		return nil, nil
	case RexEventCustom:
		trigger, ok := parseMilestoneFromRexEvent(ev)
		if !ok {
			return nil, nil
		}
		return c.HandleMilestone(ctx, trigger)
	default:
		// Also inspect custom milestone payloads even if RawType mapped differently.
		if trigger, ok := parseMilestoneFromRexEvent(ev); ok {
			return c.HandleMilestone(ctx, trigger)
		}
		return nil, nil
	}
}

// Run consumes events from events until ctx is cancelled or the channel closes.
func (c *SpecialistLifecycleController) Run(ctx context.Context, events <-chan RexEvent) error {
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case ev, ok := <-events:
			if !ok {
				return nil
			}
			_, _ = c.HandleRexEvent(ctx, ev)
		}
	}
}

func (c *SpecialistLifecycleController) handleStartMilestone(
	ctx context.Context,
	kind MilestoneKind,
	reason string,
	ts time.Time,
) ([]SpecialistAction, error) {
	c.resetTrackingLocked(kind, ts)

	reviewMembers := c.stageMembers(StageReviewGate)
	if len(reviewMembers) > 0 {
		c.setStageLocked(StageReviewGate, kind, ts)
		return c.summonMembers(ctx, StageReviewGate, reviewMembers, reason)
	}

	docMembers := c.stageMembers(StageDocumentation)
	if len(docMembers) > 0 {
		c.setStageLocked(StageDocumentation, kind, ts)
		return c.summonMembers(ctx, StageDocumentation, docMembers, reason)
	}

	c.setStageLocked(StageCompleted, kind, ts)
	return nil, nil
}

func (c *SpecialistLifecycleController) handleSpecialistDone(
	ctx context.Context,
	memberName string,
	reason string,
	ts time.Time,
) ([]SpecialistAction, error) {
	member, ok := c.opts.Roster.LookupMember(memberName)
	if !ok {
		return nil, nil
	}
	// Safety invariant: never retire always_on members.
	if member.EffectiveMode() != TeamMemberModeOnDemand {
		return nil, nil
	}

	c.mu.RLock()
	currentStage := c.stage
	c.mu.RUnlock()

	var actions []SpecialistAction
	retireAction, err := c.retireMember(ctx, currentStage, member, reason)
	actions = append(actions, retireAction)
	if err != nil {
		return actions, err
	}

	key := normaliseMemberKey(member.Name)
	c.mu.Lock()
	delete(c.active, key)
	c.completed[key] = member
	c.lastMilestone = MilestoneSpecialistDone
	c.lastTransition = ts
	c.mu.Unlock()

	if c.isStageComplete(currentStage) {
		nextActions, nextErr := c.advanceAfterStage(ctx, currentStage, reason, ts)
		actions = append(actions, nextActions...)
		if nextErr != nil {
			return actions, nextErr
		}
	}

	return actions, nil
}

func (c *SpecialistLifecycleController) handleStageResolved(
	ctx context.Context,
	reason string,
	ts time.Time,
) ([]SpecialistAction, error) {
	c.mu.RLock()
	currentStage := c.stage
	remaining := make([]TeamMember, 0, len(c.active))
	for _, m := range c.active {
		if m.EffectiveMode() == TeamMemberModeOnDemand {
			remaining = append(remaining, m)
		}
	}
	c.mu.RUnlock()

	if currentStage == StageIdle || currentStage == StageCompleted {
		return nil, nil
	}

	sort.Slice(remaining, func(i, j int) bool {
		return remaining[i].Name < remaining[j].Name
	})

	var actions []SpecialistAction
	for _, m := range remaining {
		act, err := c.retireMember(ctx, currentStage, m, reason)
		actions = append(actions, act)
		if err != nil {
			return actions, err
		}
		key := normaliseMemberKey(m.Name)
		c.mu.Lock()
		delete(c.active, key)
		c.completed[key] = m
		c.mu.Unlock()
	}

	nextActions, err := c.advanceAfterStage(ctx, currentStage, reason, ts)
	actions = append(actions, nextActions...)
	return actions, err
}

func (c *SpecialistLifecycleController) advanceAfterStage(
	ctx context.Context,
	completedStage SpecialistStage,
	reason string,
	ts time.Time,
) ([]SpecialistAction, error) {
	switch completedStage {
	case StageReviewGate:
		docMembers := c.stageMembers(StageDocumentation)
		if len(docMembers) > 0 {
			c.setStageLocked(StageDocumentation, MilestoneStageResolved, ts)
			return c.summonMembers(ctx, StageDocumentation, docMembers, reason)
		}
		c.completeMilestoneLocked(ts)
		return nil, nil
	case StageDocumentation:
		c.completeMilestoneLocked(ts)
		return nil, nil
	default:
		return nil, nil
	}
}

func (c *SpecialistLifecycleController) summonMembers(
	ctx context.Context,
	stage SpecialistStage,
	members []TeamMember,
	reason string,
) ([]SpecialistAction, error) {
	var liveLabels []string
	if c.opts.LiveWindows != nil {
		var err error
		liveLabels, err = c.opts.LiveWindows(ctx)
		if err != nil {
			return nil, fmt.Errorf("inspect live windows: %w", err)
		}
	}

	actions := make([]SpecialistAction, 0, len(members))
	for _, m := range members {
		planned, alreadyLive, err := PlanMemberSummon(c.opts.Roster, m.Name, liveLabels)
		if err != nil {
			return actions, err
		}
		if planned.EffectiveMode() != TeamMemberModeOnDemand {
			continue
		}

		action := SpecialistAction{
			Kind:       ActionSummon,
			Member:     planned,
			Stage:      stage,
			Reason:     reason,
			AlreadyRun: alreadyLive,
		}

		var summonErr error
		if !alreadyLive && c.opts.Summon != nil {
			summonErr = c.opts.Summon(ctx, planned)
		}
		c.notifyAction(action, summonErr)
		actions = append(actions, action)
		if summonErr != nil {
			return actions, summonErr
		}

		c.mu.Lock()
		c.active[normaliseMemberKey(planned.Name)] = planned
		c.mu.Unlock()
	}

	return actions, nil
}

func (c *SpecialistLifecycleController) retireMember(
	ctx context.Context,
	stage SpecialistStage,
	member TeamMember,
	reason string,
) (SpecialistAction, error) {
	action := SpecialistAction{
		Kind:   ActionRetire,
		Member: member,
		Stage:  stage,
		Reason: reason,
	}

	var err error
	if c.opts.Retire != nil {
		err = c.opts.Retire(ctx, member)
	}
	c.notifyAction(action, err)
	return action, err
}

func (c *SpecialistLifecycleController) notifyAction(action SpecialistAction, err error) {
	if c.opts.OnAction != nil {
		c.opts.OnAction(action, err)
	}
}

func (c *SpecialistLifecycleController) stageMembers(stage SpecialistStage) []TeamMember {
	var out []TeamMember
	for _, m := range c.opts.Roster.Members {
		if m.EffectiveMode() != TeamMemberModeOnDemand {
			continue
		}
		if memberMatchesStage(m, stage) {
			out = append(out, m)
		}
	}
	return out
}

func (c *SpecialistLifecycleController) isStageComplete(stage SpecialistStage) bool {
	stageMembers := c.stageMembers(stage)
	c.mu.RLock()
	defer c.mu.RUnlock()

	if len(c.active) > 0 {
		return false
	}
	for _, m := range stageMembers {
		if _, done := c.completed[normaliseMemberKey(m.Name)]; !done {
			return false
		}
	}
	return true
}

func (c *SpecialistLifecycleController) resetTrackingLocked(kind MilestoneKind, ts time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.active = make(map[string]TeamMember)
	c.completed = make(map[string]TeamMember)
	c.lastMilestone = kind
	c.lastTransition = ts
}

func (c *SpecialistLifecycleController) setStageLocked(stage SpecialistStage, kind MilestoneKind, ts time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stage = stage
	if kind != "" {
		c.lastMilestone = kind
	}
	c.lastTransition = ts
}

func (c *SpecialistLifecycleController) completeMilestoneLocked(ts time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.stage = StageCompleted
	c.active = make(map[string]TeamMember)
	c.lastTransition = ts
}

func (c *SpecialistLifecycleController) handleWindowClosed(ev RexEvent) {
	candidates := extractClosedWindowCandidates(ev)
	if len(candidates) == 0 {
		return
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	for _, cand := range candidates {
		key := normaliseMemberKey(cand)
		if key == "" {
			continue
		}
		if m, ok := c.active[key]; ok && m.EffectiveMode() == TeamMemberModeOnDemand {
			delete(c.active, key)
			c.completed[key] = m
		}
	}
}

func memberMatchesStage(m TeamMember, stage SpecialistStage) bool {
	role := strings.ToLower(strings.TrimSpace(m.Acorn))
	switch stage {
	case StageReviewGate:
		return role == acornRoleArchitect || role == acornRoleSecurity ||
			role == acornRoleSoftwareArchitect || role == acornRoleThreatModel
	case StageDocumentation:
		return role == acornRolePress || role == acornRoleTechnicalWriter
	default:
		return false
	}
}

func normaliseMemberKey(name string) string {
	return strings.ToLower(strings.TrimSpace(name))
}

func parseMilestoneFromRexEvent(ev RexEvent) (SpecialistTriggerEvent, bool) {
	if len(ev.Raw) == 0 {
		return SpecialistTriggerEvent{}, false
	}

	var rawMap map[string]json.RawMessage
	if err := json.Unmarshal(ev.Raw, &rawMap); err != nil {
		return SpecialistTriggerEvent{}, false
	}

	milestoneStr := firstJSONString(rawMap, "milestone", "milestone_kind")
	project := firstJSONString(rawMap, "project")
	member := firstJSONString(rawMap, "member", "member_name")
	reason := firstJSONString(rawMap, "reason")

	for _, nestedKey := range []string{"data", "payload", "params"} {
		if nestedRaw, ok := rawMap[nestedKey]; ok {
			var nested map[string]json.RawMessage
			if err := json.Unmarshal(nestedRaw, &nested); err == nil {
				if milestoneStr == "" {
					milestoneStr = firstJSONString(nested, "milestone", "milestone_kind")
				}
				if project == "" {
					project = firstJSONString(nested, "project")
				}
				if member == "" {
					member = firstJSONString(nested, "member", "member_name")
				}
				if reason == "" {
					reason = firstJSONString(nested, "reason")
				}
			}
		}
	}

	kind, ok := normaliseMilestoneKind(milestoneStr)
	if !ok {
		return SpecialistTriggerEvent{}, false
	}

	ts := ev.Timestamp
	if ts.IsZero() {
		ts = time.Now()
	}

	return SpecialistTriggerEvent{
		Kind:       kind,
		Project:    project,
		MemberName: member,
		Reason:     reason,
		Timestamp:  ts,
	}, true
}

func normaliseMilestoneKind(raw string) (MilestoneKind, bool) {
	norm := strings.ToLower(strings.TrimSpace(raw))
	norm = strings.ReplaceAll(norm, "-", "_")
	switch MilestoneKind(norm) {
	case MilestoneMajorChange:
		return MilestoneMajorChange, true
	case MilestonePreMinorRelease:
		return MilestonePreMinorRelease, true
	case MilestoneStageResolved:
		return MilestoneStageResolved, true
	case MilestoneSpecialistDone:
		return MilestoneSpecialistDone, true
	default:
		return "", false
	}
}

func extractClosedWindowCandidates(ev RexEvent) []string {
	var out []string
	if w := strings.TrimSpace(ev.WindowID); w != "" {
		out = append(out, w)
	}
	if len(ev.Raw) == 0 {
		return out
	}

	var rawMap map[string]json.RawMessage
	if err := json.Unmarshal(ev.Raw, &rawMap); err != nil {
		return out
	}
	for _, key := range []string{"label", "window_label", "member", "member_name", "name"} {
		if val := firstJSONString(rawMap, key); val != "" {
			out = append(out, val)
		}
	}
	for _, nestedKey := range []string{"data", "payload", "params"} {
		if nestedRaw, ok := rawMap[nestedKey]; ok {
			var nested map[string]json.RawMessage
			if err := json.Unmarshal(nestedRaw, &nested); err == nil {
				for _, key := range []string{"label", "window_label", "member", "member_name", "name"} {
					if val := firstJSONString(nested, key); val != "" {
						out = append(out, val)
					}
				}
			}
		}
	}
	return out
}

// SpecialistCommandRunner executes an external CLI command and returns its
// combined output. Injectable for deterministic unit tests.
type SpecialistCommandRunner func(ctx context.Context, name string, args ...string) ([]byte, error)

// RexSpecialistLifecycleOptions configures concrete Rex/bsq production hooks
// for SpecialistLifecycleController.
type RexSpecialistLifecycleOptions struct {
	Project  string
	Roster   TeamRoster
	Session  string                  // optional override; defaults to PMSessionName(Project) ("BS-PM-<project>")
	RexBin   string                  // defaults to "rex"
	BsqBin   string                  // defaults to os.Executable() (falling back to "bsq")
	Runner   SpecialistCommandRunner // defaults to exec.CommandContext(...).CombinedOutput()
	OnAction func(action SpecialistAction, err error)
}

// DefaultSpecialistLifecycleHooks wires SpecialistLifecycleOptions to live Rex
// session inspection (`session.view`), on-demand summon (`bsq up --member <name>`),
// and tab retirement (`rex window close`).
func DefaultSpecialistLifecycleHooks(opts RexSpecialistLifecycleOptions) SpecialistLifecycleOptions {
	project := strings.TrimSpace(opts.Project)
	session := strings.TrimSpace(opts.Session)
	if session == "" {
		session = PMSessionName(project)
	}
	rexBin := strings.TrimSpace(opts.RexBin)
	if rexBin == "" {
		rexBin = "rex"
	}
	bsqBin := strings.TrimSpace(opts.BsqBin)
	if bsqBin == "" {
		if exe, err := os.Executable(); err == nil && strings.TrimSpace(exe) != "" {
			bsqBin = exe
		} else {
			bsqBin = "bsq"
		}
	}
	runner := opts.Runner
	if runner == nil {
		runner = func(ctx context.Context, name string, args ...string) ([]byte, error) {
			return exec.CommandContext(ctx, name, args...).CombinedOutput()
		}
	}

	fetchView := func(ctx context.Context) (rexViewResponse, error) {
		if session == "" {
			return rexViewResponse{}, fmt.Errorf("specialist lifecycle: project or session is required")
		}
		out, err := runner(ctx, rexBin, "--autostart=false", "-s", session, "api", "call", "session.view", "{}")
		if err != nil {
			return rexViewResponse{}, fmt.Errorf("%s session.view %s failed: %w: %s", rexBin, session, err, strings.TrimSpace(string(out)))
		}
		var view rexViewResponse
		if err := json.Unmarshal(out, &view); err != nil {
			return rexViewResponse{}, fmt.Errorf("parse session.view: %w", err)
		}
		return view, nil
	}

	return SpecialistLifecycleOptions{
		Project:  project,
		Roster:   opts.Roster,
		OnAction: opts.OnAction,
		LiveWindows: func(ctx context.Context) ([]string, error) {
			view, err := fetchView(ctx)
			if err != nil {
				return nil, err
			}
			return liveWindowLabelsFromView(view), nil
		},
		Summon: func(ctx context.Context, member TeamMember) error {
			name := strings.TrimSpace(member.Name)
			if name == "" {
				return fmt.Errorf("specialist lifecycle: member name is required")
			}
			args := []string{"up", "--member", name}
			if project != "" {
				args = append(args, "--project", project)
			}
			out, err := runner(ctx, bsqBin, args...)
			if err != nil {
				return fmt.Errorf("%s up --member %s failed: %w: %s", bsqBin, name, err, strings.TrimSpace(string(out)))
			}
			return nil
		},
		Retire: func(ctx context.Context, member TeamMember) error {
			name := strings.TrimSpace(member.Name)
			if name == "" {
				return fmt.Errorf("specialist lifecycle: member name is required")
			}
			view, err := fetchView(ctx)
			if err != nil {
				return err
			}
			var windowID string
			for _, w := range view.Windows {
				if strings.EqualFold(strings.TrimSpace(w.Label), name) {
					windowID = strings.TrimSpace(w.WindowID)
					break
				}
			}
			if windowID == "" {
				return nil
			}
			out, err := runner(ctx, rexBin, "--autostart=false", "window", "close", "-s", session, windowID)
			if err != nil {
				return fmt.Errorf("%s window close %s failed: %w: %s", rexBin, windowID, err, strings.TrimSpace(string(out)))
			}
			return nil
		},
	}
}

// NewRexSpecialistLifecycleController constructs a SpecialistLifecycleController
// wired to production Rex/bsq summon, live-window inspection, and retire hooks.
func NewRexSpecialistLifecycleController(opts RexSpecialistLifecycleOptions) *SpecialistLifecycleController {
	return NewSpecialistLifecycleController(DefaultSpecialistLifecycleHooks(opts))
}
