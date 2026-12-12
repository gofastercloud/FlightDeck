package gate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"github.com/gofastercloud/bordersquirrel/internal/gh"
)

// ReviewAction specifies the lifecycle operation for a floating review layer.
type ReviewAction string

const (
	ReviewToggle   ReviewAction = "toggle"
	ReviewShow     ReviewAction = "show"
	ReviewMinimize ReviewAction = "minimize"
	ReviewClose    ReviewAction = "close"
)

// ReviewMode selects the command launched inside a new floating review layer.
type ReviewMode string

const (
	ReviewModePR      ReviewMode = "pr"
	ReviewModeGit     ReviewMode = "git"
	ReviewModeRetro   ReviewMode = "retro"
	ReviewModeBuilder ReviewMode = "builder"
	ReviewModeCritic  ReviewMode = "critic"
	ReviewModeMQ      ReviewMode = "mq"
	ReviewModeCustom  ReviewMode = "custom"
)

// DefaultReviewBounds is the default normalised [x, y, w, h] geometry for a floating review layer.
var DefaultReviewBounds = [4]float64{0.08, 0.08, 0.84, 0.82}

// ReviewOptions configures `bsq review`.
type ReviewOptions struct {
	Session, Workdir, SelfBin, Builder, Acorn string
	Backend                                   bsq.Backend
	Mode                                      ReviewMode
	PRNumber                                  int
	CustomCmd                                 []string
	Action                                    ReviewAction
	Bounds                                    [4]float64
	Replace                                   bool
	Runner                                    bsq.RexAPIRunner
	LookPath                                  func(string) (string, error)
	StatusRunner                              func(ctx context.Context, opts CriticStatusPostOptions) (CriticStatusResult, error)
}

// RunReview creates, toggles, minimises, restores, or closes a floating review layer.
func RunReview(opts ReviewOptions) (string, error) {
	session := bsq.FirstNonEmpty(strings.TrimSpace(opts.Session), bsq.ResolveSessionEnv(os.Getenv), strings.TrimSpace(os.Getenv("REX_BLOCK")))
	if session == "" {
		return "", errors.New("no Rex session specified: pass --session, set FLIGHTDECK_SESSION, or run inside a Rex pane")
	}
	action := opts.Action
	if action == "" {
		action = ReviewToggle
	}
	switch action {
	case ReviewToggle, ReviewShow, ReviewMinimize, ReviewClose:
	default:
		return "", fmt.Errorf("invalid review action %q: must be toggle, show, minimize, or close", action)
	}
	bounds := opts.Bounds
	if bounds == [4]float64{} {
		bounds = DefaultReviewBounds
	}
	if bounds[0] < 0 || bounds[1] < 0 || bounds[2] <= 0 || bounds[3] <= 0 || bounds[0]+bounds[2] > 1.0+1e-9 || bounds[1]+bounds[3] > 1.0+1e-9 {
		return "", fmt.Errorf("invalid review bounds %v: x,y >= 0, w,h > 0, and x+w, y+h <= 1.0", bounds)
	}
	runner, lookPath := opts.Runner, opts.LookPath
	if runner == nil {
		runner = bsq.DefaultRexAPIRunner
	}
	if lookPath == nil {
		lookPath = exec.LookPath
	}

	viewRaw, err := runner(session, "session.view", []byte("{}"))
	if err != nil {
		return "", err
	}
	var view bsq.RexViewResponse
	if err := json.Unmarshal(viewRaw, &view); err != nil {
		return "", fmt.Errorf("parse session.view response: %w", err)
	}
	sid := bsq.FirstNonEmpty(view.SessionID, session)
	windowID, existing := bsq.ResolveFloatingLayerTarget(view, "", "review")
	if windowID == "" {
		return "", errors.New("no active window found in Rex session")
	}

	setState := func(state string, focus *bool, verb string) (string, error) {
		if err := bsq.CallSetLayerState(runner, session, sid, existing.LayerID, state, focus); err != nil {
			return "", err
		}
		return fmt.Sprintf("%s floating review layer %s.", verb, existing.LayerID), nil
	}
	switch action {
	case ReviewClose:
		if existing == nil {
			return "No floating review layer open.", nil
		}
		if err := bsq.CallCloseLayer(runner, session, sid, existing.LayerID); err != nil {
			return "", err
		}
		return fmt.Sprintf("Closed floating review layer %s.", existing.LayerID), nil
	case ReviewMinimize:
		if existing == nil {
			return "", errors.New("no floating review layer found to minimise")
		}
		if existing.State == "minimized" {
			return fmt.Sprintf("Floating review layer %s is already minimised.", existing.LayerID), nil
		}
		return setState("minimized", nil, "Minimised")
	}
	if existing != nil && !opts.Replace {
		if action == ReviewShow || existing.State == "minimized" {
			focus := true
			return setState("normal", &focus, "Restored")
		}
		return setState("minimized", nil, "Minimised")
	}

	label, command, err := buildReviewCommand(opts, lookPath)
	if err != nil {
		return "", err
	}
	workdir := bsq.ResolveAbsWorkdir(opts.Workdir)
	if existing != nil && opts.Replace {
		if err := bsq.CallCloseLayer(runner, session, sid, existing.LayerID); err != nil {
			return "", err
		}
	}

	var reviewEnv map[string]string
	if acornName := bsq.ResolveAcorn(opts.Acorn, workdir, nil); acornName != "" {
		reviewEnv = map[string]string{bsq.EnvAcorn: acornName}
	}
	if len(command) > 0 && command[0] == "gh" {
		env, configured, err := gh.GHCommandEnv(context.Background(), gh.GHExecOptions{Workdir: workdir, Role: "critic"})
		if err != nil {
			return "", err
		}
		if configured {
			for _, entry := range env {
				if val, ok := strings.CutPrefix(entry, "GH_TOKEN="); ok && val != "" {
					if reviewEnv == nil {
						reviewEnv = make(map[string]string)
					}
					reviewEnv["GH_TOKEN"] = val
					break
				}
			}
		}
	}
	resp, err := bsq.CallNewLayer(runner, session, bsq.NewLayerRequest(sid, windowID, bounds, label, workdir, command, reviewEnv, false))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("Opened floating review layer %s (%s).", resp.LayerID, label), nil
}

func buildReviewCommand(opts ReviewOptions, lookPath func(string) (string, error)) (string, []string, error) {
	mode := opts.Mode
	if mode == "" {
		switch {
		case len(opts.CustomCmd) > 0:
			mode = ReviewModeCustom
		case strings.TrimSpace(opts.Builder) != "":
			mode = ReviewModeBuilder
		default:
			mode = ReviewModePR
		}
	}
	switch mode {
	case ReviewModePR:
		if opts.PRNumber > 0 {
			return fmt.Sprintf("review:pr-%d", opts.PRNumber), []string{"gh", "pr", "diff", strconv.Itoa(opts.PRNumber)}, nil
		}
		return "review", []string{"gh", "pr", "diff"}, nil
	case ReviewModeGit:
		if _, err := lookPath("lazygit"); err == nil {
			return "review:git", []string{"lazygit"}, nil
		}
		return "review:git", []string{"git", "diff", "--stat"}, nil
	case ReviewModeRetro:
		backend, err := bsq.ResolveBackend(string(opts.Backend))
		if err != nil {
			return "", nil, err
		}
		return "review:retro", []string{bsq.ResolveSelfBin(opts.SelfBin), "retro", "--backend", string(backend)}, nil
	case ReviewModeBuilder:
		builder := strings.TrimSpace(opts.Builder)
		if builder == "" {
			return "", nil, errors.New("builder mode requires --builder <name>")
		}
		cmdStr := "git status && git diff --stat"
		if v, err := LoadLatestCriticVerdict(bsq.ResolveAbsWorkdir(opts.Workdir), builder); err == nil {
			cmdStr = fmt.Sprintf("%s && printf '\\n--- Critic Verdict ---\\n%%s\\n' %s", cmdStr, bsq.ShellSingleQuote(FormatCriticVerdictReceipt(v)))
		}
		return "review:builder-" + builder, []string{"sh", "-c", cmdStr}, nil
	case ReviewModeCritic:
		workdir := bsq.ResolveAbsWorkdir(opts.Workdir)
		_, verdict, err := FindLatestCriticVerdictFile(workdir)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return "review:critic", []string{"sh", "-c", "printf 'No critic verdicts found in .bsq/verdicts/\\n'"}, nil
			}
			return "", nil, err
		}
		if strings.TrimSpace(verdict.HeadSHA) != "" {
			_ = postCriticStatusBestEffort(context.Background(), CriticStatusPostOptions{
				Workdir: workdir,
				HeadSHA: verdict.HeadSHA,
				Verdict: verdict,
			}, opts.StatusRunner)
		}
		return "review:critic", []string{"sh", "-c", "printf '%s\\n' " + bsq.ShellSingleQuote(FormatCriticVerdictReceipt(verdict))}, nil
	case ReviewModeMQ:
		return "review:mq", []string{bsq.ResolveSelfBin(opts.SelfBin), "mq", "status"}, nil
	case ReviewModeCustom:
		if len(opts.CustomCmd) == 0 {
			return "", nil, errors.New("custom mode requires a command")
		}
		return "review:custom", opts.CustomCmd, nil
	default:
		return "", nil, fmt.Errorf("invalid review mode %q: must be pr, git, retro, builder, critic, mq, or custom", mode)
	}
}

// FindLatestCriticVerdictFile locates and loads the most recent CriticVerdict JSON file under .bsq/verdicts/.
func FindLatestCriticVerdictFile(workdir string) (string, CriticVerdict, error) {
	if strings.TrimSpace(workdir) == "" {
		return "", CriticVerdict{}, os.ErrNotExist
	}
	verdictsDir := bsq.ResolveRepoStatePath(workdir, "verdicts")
	entries, err := os.ReadDir(verdictsDir)
	if err != nil {
		return "", CriticVerdict{}, err
	}
	var bestPath string
	var bestVerdict CriticVerdict
	found := false
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		fullPath := filepath.Join(verdictsDir, entry.Name())
		raw, err := os.ReadFile(fullPath)
		if err != nil {
			continue
		}
		var v CriticVerdict
		if err := json.Unmarshal(raw, &v); err != nil || v.TaskID == "" || (v.Verdict != VerdictPass && v.Verdict != VerdictFail) {
			continue
		}
		if !found || isNewerVerdictReceipt(v, fullPath, bestVerdict, bestPath) {
			bestPath, bestVerdict, found = fullPath, v, true
		}
	}
	if !found {
		return "", CriticVerdict{}, os.ErrNotExist
	}
	return bestPath, bestVerdict, nil
}

func isNewerVerdictReceipt(cand CriticVerdict, candPath string, curr CriticVerdict, currPath string) bool {
	if !cand.CreatedAt.Equal(curr.CreatedAt) {
		return cand.CreatedAt.After(curr.CreatedAt)
	}
	if cand.Attempt != curr.Attempt {
		return cand.Attempt > curr.Attempt
	}
	return candPath > currPath
}

// FormatCriticVerdictReceipt renders a human-readable summary of a CriticVerdict.
func FormatCriticVerdictReceipt(v CriticVerdict) string {
	var b strings.Builder
	fmt.Fprintf(&b, "CRITIC VERDICT: %s (task=%s attempt=%d)\n", v.Verdict, v.TaskID, v.Attempt)
	if v.CriticModel != "" || v.DurationMs > 0 {
		fmt.Fprintf(&b, "Model: %s  Duration: %dms\n", v.CriticModel, v.DurationMs)
	}
	if v.HeadSHA != "" || v.DiffSHA != "" {
		fmt.Fprintf(&b, "HeadSHA: %s  DiffSHA: %s\n", v.HeadSHA, v.DiffSHA)
	}
	if af := v.AntiFalsification; af != nil {
		fmt.Fprintf(&b, "Anti-Falsification: static=%d ownership=%d revert=%s\n", af.StaticViolations, af.OwnershipViolations, af.RevertCheckOutcome)
	}
	if len(v.EvidenceCommands) > 0 {
		b.WriteString("\nEvidence Commands:\n")
		for _, ec := range v.EvidenceCommands {
			fmt.Fprintf(&b, "  [exit %d] %s (%dms) — %s\n", ec.ExitCode, ec.Command, ec.DurationMs, ec.Summary)
		}
	}
	if len(v.BlockingFindings) > 0 {
		b.WriteString("\nBlocking Findings:\n")
		for _, bf := range v.BlockingFindings {
			fmt.Fprintf(&b, "  [%s] %s:%d: %s\n", bf.Code, bf.File, bf.Line, bf.Message)
			if bf.Remediation != "" {
				fmt.Fprintf(&b, "    Fix: %s\n", bf.Remediation)
			}
		}
	}
	return strings.TrimRight(b.String(), "\n")
}
