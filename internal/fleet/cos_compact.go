package fleet

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
)

const (
	// EnvCoSHardCtx configures the hard CoS context token ceiling that triggers
	// a full `bsq reset orchestrator` instead of `/compact`. Defaults to 2x BSQ_COS_WARN_CTX.
	EnvCoSHardCtx = "BSQ_COS_HARD_CTX"

	// DefaultCoSCompactCooldown suppresses repeated compaction/reset injections for the same session.
	DefaultCoSCompactCooldown = 10 * time.Minute
)

// ResolveCoSHardCtx resolves the hard CoS context ceiling, defaulting to 2x warnCtx.
func ResolveCoSHardCtx(workdir string, warnCtx int64, getenv func(string) string) int64 {
	if warnCtx <= 0 {
		warnCtx = bsq.ResolveCoSWarnCtx(0, workdir, getenv)
	}
	fallback := warnCtx * 2
	val := bsq.ResolveInt64Config(0, workdir, EnvCoSHardCtx, fallback, getenv)
	if val <= 0 {
		return fallback
	}
	return val
}

// CoSCompactAction identifies the proactive hygiene action taken for a member CoS.
type CoSCompactAction string

const (
	CoSActionCompact CoSCompactAction = "compact"
	CoSActionReset   CoSCompactAction = "reset"
)

// CoSCompactActionRecord describes one proactive compaction or reset action.
type CoSCompactActionRecord struct {
	Session       string           `json:"session"`
	Host          string           `json:"host"`
	Action        CoSCompactAction `json:"action"`
	ContextTokens int64            `json:"context_tokens"`
	WarnThreshold int64            `json:"warn_threshold"`
	HardThreshold int64            `json:"hard_threshold"`
}

// CoSCompactOptions configures SweepCoSCompaction.
type CoSCompactOptions struct {
	Project           string
	StateDir          string
	LocalOnly         bool
	Report            *FleetReport
	Runner            FleetRunner
	Getenv            func(string) string
	Now               func() time.Time
	Cooldown          time.Duration
	ResetOrchestrator func(ctx context.Context, s FleetSession) error
}

// CoSCompactResult summarises one proactive CoS compaction sweep.
type CoSCompactResult struct {
	Checked   int                      `json:"checked"`
	Compacted int                      `json:"compacted"`
	Reset     int                      `json:"reset"`
	Skipped   int                      `json:"skipped"`
	Actions   []CoSCompactActionRecord `json:"actions,omitempty"`
	Errors    []string                 `json:"errors,omitempty"`
}

type cosCompactCooldownState struct {
	LastActionAt time.Time        `json:"last_action_at"`
	LastAction   CoSCompactAction `json:"last_action"`
	LastTokens   int64            `json:"last_tokens"`
}

type cosCompactClaimResult struct {
	Claimed   bool
	HadPrev   bool
	PrevState cosCompactCooldownState
	Path      string
	Now       time.Time
	Action    CoSCompactAction
	Tokens    int64
}

func isCoSStraightEdge(s FleetSession) bool {
	return isSessionStateSafeToWake(s.State) && s.ActiveWorkers == 0
}

func cosCompactStatePath(stateDir, project, session string) (string, error) {
	session = strings.TrimSpace(session)
	if session == "" {
		return "", errors.New("cos compact cooldown requires non-empty session")
	}
	if strings.Contains(session, "..") || strings.ContainsAny(session, "/\\") {
		return "", fmt.Errorf("invalid session name %q for cos compact cooldown", session)
	}
	proj := cmp.Or(strings.TrimSpace(project), "_default")
	if strings.Contains(proj, "..") || strings.ContainsAny(proj, "/\\") {
		return "", fmt.Errorf("invalid project name %q for cos compact cooldown", proj)
	}
	return filepath.Join(stateDir, "cos-compact", bsq.SanitiseSessionName(proj), bsq.SanitiseSessionName(session)+".json"), nil
}

func tryClaimCoSCompactLocked(stateDir, project, session string, action CoSCompactAction, tokens int64, now time.Time, cooldown time.Duration) (cosCompactClaimResult, error) {
	path, err := cosCompactStatePath(cmp.Or(strings.TrimSpace(stateDir), bsq.StateRootDir(os.Getenv)), project, session)
	if err != nil {
		return cosCompactClaimResult{}, err
	}
	if now.IsZero() {
		now = time.Now()
	}
	now = now.UTC()
	cooldown = cmp.Or(cooldown, DefaultCoSCompactCooldown)

	var res cosCompactClaimResult
	err = withFleetWakeLock(path, func() error {
		var prev cosCompactCooldownState
		var hadPrev bool
		if raw, readErr := os.ReadFile(path); readErr == nil {
			if json.Unmarshal(raw, &prev) == nil && !prev.LastActionAt.IsZero() {
				hadPrev = true
				if now.Sub(prev.LastActionAt) < cooldown {
					return nil
				}
			}
		} else if !errors.Is(readErr, fs.ErrNotExist) {
			return fmt.Errorf("read cos compact state: %w", readErr)
		}
		next := cosCompactCooldownState{LastActionAt: now, LastAction: action, LastTokens: tokens}
		if err := bsq.WriteJSONAtomic(path, next, 0o644); err != nil {
			return err
		}
		res = cosCompactClaimResult{
			Claimed: true, HadPrev: hadPrev, PrevState: prev,
			Path: path, Now: now, Action: action, Tokens: tokens,
		}
		return nil
	})
	return res, err
}

func rollbackCoSCompactClaim(claim cosCompactClaimResult) {
	if !claim.Claimed || strings.TrimSpace(claim.Path) == "" {
		return
	}
	_ = withFleetWakeLock(claim.Path, func() error {
		var cur cosCompactCooldownState
		if raw, err := os.ReadFile(claim.Path); err != nil || json.Unmarshal(raw, &cur) != nil || !cur.LastActionAt.Equal(claim.Now) || cur.LastAction != claim.Action {
			return nil
		}
		if claim.HadPrev {
			return bsq.WriteJSONAtomic(claim.Path, claim.PrevState, 0o644)
		}
		if err := os.Remove(claim.Path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	})
}

func defaultResetOrchestrator(ctx context.Context, s FleetSession) error {
	if s.Host != "" && s.Host != "local" {
		return fmt.Errorf("remote orchestrator reset not supported for host %q", s.Host)
	}
	exe, err := os.Executable()
	if err != nil || strings.TrimSpace(exe) == "" {
		exe = "bsq"
	}
	args := []string{"reset", "--session", s.RexSession()}
	if win := strings.TrimSpace(s.WindowID); win != "" {
		args = append(args, "--window", win)
	}
	args = append(args, "orchestrator")
	cmd := exec.CommandContext(ctx, exe, args...)
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%s: %w", strings.TrimSpace(string(out)), err)
	}
	return nil
}

// SweepCoSCompaction proactively triggers `/compact` (or `bsq reset orchestrator` past
// the hard ceiling) for member CoS sessions that exceed BSQ_COS_WARN_CTX and are at a
// straight edge (idle/waiting, 0 active workers, and clean prompt).
func SweepCoSCompaction(ctx context.Context, opts CoSCompactOptions) (CoSCompactResult, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	var result CoSCompactResult
	getenv := bsq.ResolveGetenv(opts.Getenv)
	now := time.Now().UTC()
	if opts.Now != nil {
		now = opts.Now().UTC()
	}
	runner := cmp.Or[FleetRunner](opts.Runner, &rexFleetRunner{})
	cooldown := cmp.Or(opts.Cooldown, DefaultCoSCompactCooldown)
	stateDir := cmp.Or(strings.TrimSpace(opts.StateDir), bsq.StateRootDir(getenv))
	resetFn := opts.ResetOrchestrator
	if resetFn == nil {
		resetFn = defaultResetOrchestrator
	}

	var report FleetReport
	if opts.Report != nil {
		report = *opts.Report
	} else {
		report = DiscoverFleet(FleetOptions{Project: opts.Project, LocalOnly: opts.LocalOnly, Runner: runner, StateDir: opts.StateDir})
	}
	if err := report.LocalError(); err != nil {
		return result, err
	}

	for _, s := range report.Sessions {
		if strings.EqualFold(strings.TrimSpace(s.Role), "pm") {
			result.Skipped++
			continue
		}
		if opts.Project != "" && !strings.EqualFold(strings.TrimSpace(s.Project), opts.Project) {
			result.Skipped++
			continue
		}
		if s.CoSContextTokens <= 0 || !isCoSStraightEdge(s) {
			result.Skipped++
			continue
		}
		workdir := "."
		if s.Host == "local" && strings.TrimSpace(s.Workspace) != "" {
			workdir = strings.TrimSpace(s.Workspace)
		}
		warnCtx := cmp.Or(s.CoSWarnCtx, bsq.ResolveCoSWarnCtx(0, workdir, getenv))
		if warnCtx <= 0 || s.CoSContextTokens < warnCtx {
			result.Skipped++
			continue
		}
		hardCtx := ResolveCoSHardCtx(workdir, warnCtx, getenv)
		result.Checked++

		rexSession := s.RexSession()
		blockTarget := resolveOrchestratorBlockTarget(runner, s, rexSession)
		if !isOrchestratorPromptReady(runner, s, rexSession, blockTarget) {
			result.Skipped++
			continue
		}

		action := CoSActionCompact
		if hardCtx > 0 && s.CoSContextTokens >= hardCtx {
			action = CoSActionReset
		}

		claim, err := tryClaimCoSCompactLocked(stateDir, s.Project, s.Session, action, s.CoSContextTokens, now, cooldown)
		if err != nil {
			if bsq.IsPermissionError(err) {
				return result, err
			}
			result.Errors = append(result.Errors, fmt.Sprintf("%s: %v", s.Session, err))
			continue
		}
		if !claim.Claimed {
			result.Skipped++
			continue
		}

		var execErr error
		if action == CoSActionReset {
			execErr = resetFn(ctx, s)
		} else {
			execErr = runner.SendToBlock(s.Host, rexSession, blockTarget, "/compact")
		}
		if execErr != nil {
			rollbackCoSCompactClaim(claim)
			result.Errors = append(result.Errors, fmt.Sprintf("%s: %v", s.Session, execErr))
			continue
		}

		rec := CoSCompactActionRecord{
			Session:       s.Session,
			Host:          s.Host,
			Action:        action,
			ContextTokens: s.CoSContextTokens,
			WarnThreshold: warnCtx,
			HardThreshold: hardCtx,
		}
		result.Actions = append(result.Actions, rec)
		if action == CoSActionReset {
			result.Reset++
		} else {
			result.Compacted++
		}
	}
	return result, nil
}
