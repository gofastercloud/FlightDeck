package bsq

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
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

// DefaultReviewBounds is the default normalised [x, y, w, h] geometry for a
// floating review layer.
var DefaultReviewBounds = [4]float64{0.08, 0.08, 0.84, 0.82}

// RexAPIRunner invokes a Rex server API method with a JSON payload and returns
// the raw JSON response.
type RexAPIRunner func(session, method string, payload []byte) ([]byte, error)

// ReviewOptions configures `flightdeck review`.
type ReviewOptions struct {
	Session   string
	Workdir   string
	SelfBin   string
	Backend   Backend
	Mode      ReviewMode
	PRNumber  int
	Builder   string
	CustomCmd []string
	Action    ReviewAction
	Bounds    [4]float64
	Replace   bool
	Acorn     string
	Runner    RexAPIRunner
	LookPath  func(string) (string, error)
}

type rexViewResponse struct {
	SessionID      string `json:"session_id"`
	ActiveWindowID string `json:"active_window_id"`
	Windows        []struct {
		WindowID       string `json:"window_id"`
		Label          string `json:"label"`
		FocusedBlockID string `json:"focused_block_id"`
		Layers         []struct {
			LayerID string     `json:"layer_id"`
			Kind    string     `json:"kind"`
			State   string     `json:"state"`
			Bounds  [4]float64 `json:"bounds"`
			Blocks  []struct {
				BlockID string `json:"block_id"`
				Label   string `json:"label"`
			} `json:"blocks"`
		} `json:"layers"`
	} `json:"windows"`
}

type rexReviewLayer struct {
	LayerID string
	State   string
}

type rexNewLayerRequest struct {
	SessionID string        `json:"session_id,omitempty"`
	WindowID  string        `json:"window_id"`
	Bounds    [4]float64    `json:"bounds"`
	Focus     bool          `json:"focus"`
	Layout    RexLayoutNode `json:"layout"`
}

type rexNewLayerResponse struct {
	LayerID  string   `json:"layer_id"`
	BlockIDs []string `json:"block_ids"`
	Revision int      `json:"revision"`
}

type rexSetLayerStateRequest struct {
	SessionID string `json:"session_id,omitempty"`
	LayerID   string `json:"layer_id"`
	State     string `json:"state"`
	Focus     *bool  `json:"focus,omitempty"`
}

type rexCloseLayerRequest struct {
	SessionID string `json:"session_id,omitempty"`
	LayerID   string `json:"layer_id"`
}

func defaultRexAPIRunner(session, method string, payload []byte) ([]byte, error) {
	args := []string{"api", "call"}
	if session != "" {
		args = append(args, "-s", session)
	}
	args = append(args, method, "-")

	cmd := exec.Command("rex", args...)
	if len(payload) == 0 {
		payload = []byte("{}")
	}
	cmd.Stdin = bytes.NewReader(payload)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("rex api call %s failed: %w: %s", method, err, strings.TrimSpace(string(out)))
	}
	return out, nil
}

// RunReview creates, toggles, minimises, restores, or closes a floating review
// layer in the target Rex session without disturbing the 4-pane tiled layout.
func RunReview(opts ReviewOptions) (string, error) {
	session := strings.TrimSpace(opts.Session)
	if session == "" {
		session = ResolveSessionEnv(os.Getenv)
	}
	if session == "" {
		session = strings.TrimSpace(os.Getenv("REX_BLOCK"))
	}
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
	if err := validateReviewBounds(bounds); err != nil {
		return "", err
	}

	runner := opts.Runner
	if runner == nil {
		runner = defaultRexAPIRunner
	}
	lookPath := opts.LookPath
	if lookPath == nil {
		lookPath = exec.LookPath
	}

	viewRaw, err := runner(session, "session.view", []byte("{}"))
	if err != nil {
		return "", err
	}
	var view rexViewResponse
	if err := json.Unmarshal(viewRaw, &view); err != nil {
		return "", fmt.Errorf("parse session.view response: %w", err)
	}

	sid := view.SessionID
	if sid == "" {
		sid = session
	}
	windowID, existing := findReviewTarget(view)
	if windowID == "" {
		return "", errors.New("no active window found in Rex session")
	}

	switch action {
	case ReviewClose:
		if existing == nil {
			return "No floating review layer open.", nil
		}
		if err := callCloseLayer(runner, session, sid, existing.LayerID); err != nil {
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
		if err := callSetLayerState(runner, session, sid, existing.LayerID, "minimized", nil); err != nil {
			return "", err
		}
		return fmt.Sprintf("Minimised floating review layer %s.", existing.LayerID), nil

	case ReviewShow:
		if existing != nil && !opts.Replace {
			focus := true
			if err := callSetLayerState(runner, session, sid, existing.LayerID, "normal", &focus); err != nil {
				return "", err
			}
			return fmt.Sprintf("Restored floating review layer %s.", existing.LayerID), nil
		}

	case ReviewToggle:
		if existing != nil && !opts.Replace {
			if existing.State == "minimized" {
				focus := true
				if err := callSetLayerState(runner, session, sid, existing.LayerID, "normal", &focus); err != nil {
					return "", err
				}
				return fmt.Sprintf("Restored floating review layer %s.", existing.LayerID), nil
			}
			if err := callSetLayerState(runner, session, sid, existing.LayerID, "minimized", nil); err != nil {
				return "", err
			}
			return fmt.Sprintf("Minimised floating review layer %s.", existing.LayerID), nil
		}
	}

	// Build the command before closing any existing layer when Replace is set,
	// so invalid options fail before destroying the current layer.
	label, command, err := buildReviewCommand(opts, lookPath)
	if err != nil {
		return "", err
	}

	workdir := strings.TrimSpace(opts.Workdir)
	if workdir == "" {
		if cwd, err := os.Getwd(); err == nil {
			workdir = cwd
		} else {
			workdir = "."
		}
	} else if abs, err := filepath.Abs(workdir); err == nil {
		workdir = abs
	}

	if existing != nil && opts.Replace {
		if err := callCloseLayer(runner, session, sid, existing.LayerID); err != nil {
			return "", err
		}
	}

	var reviewEnv map[string]string
	if acornName := ResolveAcorn(opts.Acorn, workdir, nil); acornName != "" {
		reviewEnv = map[string]string{EnvAcorn: acornName}
	}
	if len(command) > 0 && command[0] == "gh" {
		env, configured, err := GHCommandEnv(context.Background(), GHExecOptions{Workdir: workdir, Role: "critic"})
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

	req := rexNewLayerRequest{
		SessionID: sid,
		WindowID:  windowID,
		Bounds:    bounds,
		Focus:     true,
		Layout: RexLayoutNode{
			Block: &RexBlockSpec{
				Flavor: rexTerminalFlavor,
				Label:  label,
				Options: RexTerminalOptions{
					Cwd:     workdir,
					Command: command,
					Env:     reviewEnv,
					Exit:    &RexExitOptions{OnCompletion: false},
				},
			},
		},
	}
	payload, err := json.Marshal(req)
	if err != nil {
		return "", fmt.Errorf("marshal session.new_layer request: %w", err)
	}
	rawResp, err := runner(session, "session.new_layer", payload)
	if err != nil {
		return "", err
	}
	var resp rexNewLayerResponse
	if err := json.Unmarshal(rawResp, &resp); err != nil || resp.LayerID == "" {
		return "", fmt.Errorf("parse session.new_layer response: %s", string(rawResp))
	}
	return fmt.Sprintf("Opened floating review layer %s (%s).", resp.LayerID, label), nil
}

func validateReviewBounds(b [4]float64) error {
	x, y, w, h := b[0], b[1], b[2], b[3]
	if x < 0 || y < 0 || w <= 0 || h <= 0 || x+w > 1.0+1e-9 || y+h > 1.0+1e-9 {
		return fmt.Errorf("invalid review bounds %v: x,y >= 0, w,h > 0, and x+w, y+h <= 1.0", b)
	}
	return nil
}

func findReviewTarget(view rexViewResponse) (string, *rexReviewLayer) {
	windowID := view.ActiveWindowID
	if windowID == "" && len(view.Windows) > 0 {
		windowID = view.Windows[0].WindowID
	}
	for _, w := range view.Windows {
		if w.WindowID != windowID {
			continue
		}
		for _, layer := range w.Layers {
			if layer.Kind != "floating" {
				continue
			}
			for _, blk := range layer.Blocks {
				if blk.Label == "review" || strings.HasPrefix(blk.Label, "review:") {
					return windowID, &rexReviewLayer{
						LayerID: layer.LayerID,
						State:   layer.State,
					}
				}
			}
		}
	}
	return windowID, nil
}

func callSetLayerState(runner RexAPIRunner, session, sid, layerID, state string, focus *bool) error {
	payload, err := json.Marshal(rexSetLayerStateRequest{
		SessionID: sid,
		LayerID:   layerID,
		State:     state,
		Focus:     focus,
	})
	if err != nil {
		return fmt.Errorf("marshal session.set_layer_state request: %w", err)
	}
	_, err = runner(session, "session.set_layer_state", payload)
	return err
}

func callCloseLayer(runner RexAPIRunner, session, sid, layerID string) error {
	payload, err := json.Marshal(rexCloseLayerRequest{
		SessionID: sid,
		LayerID:   layerID,
	})
	if err != nil {
		return fmt.Errorf("marshal session.close_layer request: %w", err)
	}
	_, err = runner(session, "session.close_layer", payload)
	return err
}

func buildReviewCommand(opts ReviewOptions, lookPath func(string) (string, error)) (label string, command []string, err error) {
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
		backend, err := ResolveBackend(string(opts.Backend))
		if err != nil {
			return "", nil, err
		}
		return "review:retro", []string{resolveSelfBin(opts.SelfBin), "retro", "--backend", string(backend)}, nil

	case ReviewModeBuilder:
		builder := strings.TrimSpace(opts.Builder)
		if builder == "" {
			return "", nil, errors.New("builder mode requires --builder <name>")
		}
		cmdStr := "git status && git diff --stat"
		if wd := resolveReviewWorkdir(opts.Workdir); wd != "" {
			if v, err := LoadLatestCriticVerdict(wd, builder); err == nil {
				summary := FormatCriticVerdictReceipt(v)
				cmdStr = fmt.Sprintf("%s && printf '\\n--- Critic Verdict ---\\n%%s\\n' %s", cmdStr, shellSingleQuote(summary))
			}
		}
		return "review:builder-" + builder, []string{"sh", "-c", cmdStr}, nil

	case ReviewModeCritic:
		wd := resolveReviewWorkdir(opts.Workdir)
		_, verdict, err := FindLatestCriticVerdictFile(wd)
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return "review:critic", []string{"sh", "-c", "printf 'No critic verdicts found in .flightdeck/verdicts/\\n'"}, nil
			}
			return "", nil, err
		}
		receipt := FormatCriticVerdictReceipt(verdict)
		return "review:critic", []string{"sh", "-c", "printf '%s\\n' " + shellSingleQuote(receipt)}, nil

	case ReviewModeMQ:
		return "review:mq", []string{resolveSelfBin(opts.SelfBin), "mq", "status"}, nil

	case ReviewModeCustom:
		if len(opts.CustomCmd) == 0 {
			return "", nil, errors.New("custom mode requires a command")
		}
		return "review:custom", opts.CustomCmd, nil

	default:
		return "", nil, fmt.Errorf("invalid review mode %q: must be pr, git, retro, builder, critic, mq, or custom", mode)
	}
}

func resolveSelfBin(explicit string) string {
	if strings.TrimSpace(explicit) != "" {
		return explicit
	}
	if exe, err := os.Executable(); err == nil {
		return exe
	}
	return "flightdeck"
}

func resolveReviewWorkdir(explicit string) string {
	wd := strings.TrimSpace(explicit)
	if wd == "" {
		if cwd, err := os.Getwd(); err == nil {
			return cwd
		}
		return ""
	}
	if abs, err := filepath.Abs(wd); err == nil {
		return abs
	}
	return wd
}

// FindLatestCriticVerdictFile locates and loads the most recent CriticVerdict
// JSON file under <workdir>/.flightdeck/verdicts/.
func FindLatestCriticVerdictFile(workdir string) (string, CriticVerdict, error) {
	if strings.TrimSpace(workdir) == "" {
		return "", CriticVerdict{}, os.ErrNotExist
	}
	verdictsDir := ResolveRepoStatePath(workdir, "verdicts")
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
		if err := json.Unmarshal(raw, &v); err != nil {
			continue
		}
		if v.TaskID == "" || (v.Verdict != VerdictPass && v.Verdict != VerdictFail) {
			continue
		}
		if !found || isNewerVerdictReceipt(v, fullPath, bestVerdict, bestPath) {
			bestPath = fullPath
			bestVerdict = v
			found = true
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

// FormatCriticVerdictReceipt renders a human-readable summary of a CriticVerdict
// suitable for display inside a floating review pane.
func FormatCriticVerdictReceipt(v CriticVerdict) string {
	var b strings.Builder
	fmt.Fprintf(&b, "CRITIC VERDICT: %s (task=%s attempt=%d)\n", v.Verdict, v.TaskID, v.Attempt)
	if v.CriticModel != "" || v.DurationMs > 0 {
		fmt.Fprintf(&b, "Model: %s  Duration: %dms\n", v.CriticModel, v.DurationMs)
	}
	if v.HeadSHA != "" || v.DiffSHA != "" {
		fmt.Fprintf(&b, "HeadSHA: %s  DiffSHA: %s\n", v.HeadSHA, v.DiffSHA)
	}
	if v.AntiFalsification != nil {
		af := v.AntiFalsification
		fmt.Fprintf(&b, "Anti-Falsification: static=%d ownership=%d revert=%s\n",
			af.StaticViolations, af.OwnershipViolations, af.RevertCheckOutcome)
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
