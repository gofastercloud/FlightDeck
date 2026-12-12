package bsq

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"
)

// RexAPIRunner invokes a Rex server API method with a JSON payload and returns the raw JSON response.
type RexAPIRunner func(session, method string, payload []byte) ([]byte, error)

// RexTerminalFlavor is the Rex block flavor for terminal panes.
const RexTerminalFlavor = "com.superlogical.terminal.shell"

// RexExitOptions configures pane exit behaviour for a Rex terminal block.
type RexExitOptions struct {
	OnCompletion bool `json:"on_completion"`
}

// RexTerminalOptions configures working directory, environment, command, and exit behaviour.
type RexTerminalOptions struct {
	Cwd     string            `json:"cwd,omitempty"`
	Command []string          `json:"command,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	Exit    *RexExitOptions   `json:"exit,omitempty"`
}

// RexBlockSpec describes a single leaf block in a Rex layout tree.
type RexBlockSpec struct {
	Flavor  string             `json:"flavor"`
	Label   string             `json:"label,omitempty"`
	Options RexTerminalOptions `json:"options"`
}

// RexSplitSpec describes a binary split in a Rex layout tree.
type RexSplitSpec struct {
	Direction string         `json:"direction"`
	Ratio     float64        `json:"ratio"`
	Before    *RexLayoutNode `json:"before"`
	After     *RexLayoutNode `json:"after"`
}

// RexLayoutNode represents either a block leaf or a split node in a Rex layout.
type RexLayoutNode struct {
	Block *RexBlockSpec `json:"block,omitempty"`
	Split *RexSplitSpec `json:"split,omitempty"`
}

// RexSessionInfo represents a single session returned by `rex ls --json`.
type RexSessionInfo struct {
	SessionID string `json:"session_id"`
	Label     string `json:"label"`
}

// RexViewResponse is the response from `session.view`.
type RexViewResponse struct {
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

// RexReviewLayer identifies an existing floating layer and its current state.
type RexReviewLayer struct {
	LayerID string
	State   string
}

// RexNewLayerRequest is the request payload for `session.new_layer`.
type RexNewLayerRequest struct {
	SessionID string        `json:"session_id,omitempty"`
	WindowID  string        `json:"window_id"`
	Bounds    [4]float64    `json:"bounds"`
	Focus     bool          `json:"focus"`
	Layout    RexLayoutNode `json:"layout"`
}

// RexNewLayerResponse is the response payload from `session.new_layer`.
type RexNewLayerResponse struct {
	LayerID  string   `json:"layer_id"`
	BlockIDs []string `json:"block_ids"`
	Revision int      `json:"revision"`
}

// RexSetLayerStateRequest is the request payload for `session.set_layer_state`.
type RexSetLayerStateRequest struct {
	SessionID string `json:"session_id,omitempty"`
	LayerID   string `json:"layer_id"`
	State     string `json:"state"`
	Focus     *bool  `json:"focus,omitempty"`
}

// RexCloseLayerRequest is the request payload for `session.close_layer`.
type RexCloseLayerRequest struct {
	SessionID string `json:"session_id,omitempty"`
	LayerID   string `json:"layer_id"`
}

// DefaultRexAPIRunner executes `rex api call` against the local Rex server.
func DefaultRexAPIRunner(session, method string, payload []byte) ([]byte, error) {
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

// FormatRexCmdErr formats a Rex CLI error using its trimmed output when non-empty.
func FormatRexCmdErr(err error, out []byte) error {
	if msg := strings.TrimSpace(string(out)); msg != "" {
		return fmt.Errorf("%s", msg)
	}
	return err
}

func callRexAPI(runner RexAPIRunner, session, method string, req any) ([]byte, error) {
	payload, err := json.Marshal(req)
	if err != nil {
		return nil, fmt.Errorf("marshal %s request: %w", method, err)
	}
	return runner(session, method, payload)
}

// CallSetLayerState invokes `session.set_layer_state` on runner.
func CallSetLayerState(runner RexAPIRunner, session, sid, layerID, state string, focus *bool) error {
	_, err := callRexAPI(runner, session, "session.set_layer_state", RexSetLayerStateRequest{
		SessionID: sid, LayerID: layerID, State: state, Focus: focus,
	})
	return err
}

// CallCloseLayer invokes `session.close_layer` on runner.
func CallCloseLayer(runner RexAPIRunner, session, sid, layerID string) error {
	_, err := callRexAPI(runner, session, "session.close_layer", RexCloseLayerRequest{
		SessionID: sid, LayerID: layerID,
	})
	return err
}

// NewLayerRequest constructs a RexNewLayerRequest for a floating terminal layer.
func NewLayerRequest(sid, windowID string, bounds [4]float64, label, workdir string, command []string, env map[string]string, exitOnCompletion bool) RexNewLayerRequest {
	return RexNewLayerRequest{
		SessionID: sid,
		WindowID:  windowID,
		Bounds:    bounds,
		Focus:     true,
		Layout: RexLayoutNode{
			Block: &RexBlockSpec{
				Flavor: RexTerminalFlavor,
				Label:  label,
				Options: RexTerminalOptions{
					Cwd: workdir, Command: command, Env: env,
					Exit: &RexExitOptions{OnCompletion: exitOnCompletion},
				},
			},
		},
	}
}

// CallNewLayer invokes `session.new_layer` on runner and parses the response.
func CallNewLayer(runner RexAPIRunner, session string, req RexNewLayerRequest) (RexNewLayerResponse, error) {
	rawResp, err := callRexAPI(runner, session, "session.new_layer", req)
	if err != nil {
		return RexNewLayerResponse{}, err
	}
	var resp RexNewLayerResponse
	if err := json.Unmarshal(rawResp, &resp); err != nil || resp.LayerID == "" {
		return RexNewLayerResponse{}, fmt.Errorf("parse session.new_layer response: %s", string(rawResp))
	}
	return resp, nil
}

// ResolveFloatingLayerTarget locates the target window ID and any existing floating layer matching labelPrefix.
func ResolveFloatingLayerTarget(view RexViewResponse, targetWindow, labelPrefix string) (string, *RexReviewLayer) {
	var windowID string
	if targetWindow != "" {
		for _, w := range view.Windows {
			if w.WindowID == targetWindow || (w.Label != "" && w.Label == targetWindow) {
				windowID = w.WindowID
				break
			}
		}
	}
	windowID = cmp.Or(windowID, view.ActiveWindowID)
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
				if blk.Label == labelPrefix || strings.HasPrefix(blk.Label, labelPrefix+":") {
					return windowID, &RexReviewLayer{LayerID: layer.LayerID, State: layer.State}
				}
			}
		}
	}
	return windowID, nil
}

// FloatingDrawerOptions configures ToggleOrOpenFloatingDrawer.
type FloatingDrawerOptions struct {
	RexSession       string
	TargetWindow     string
	LabelPrefix      string
	NewLabel         string
	DrawerDesc       string
	Close            bool
	Bounds           [4]float64
	Workdir          string
	Command          []string
	Env              map[string]string
	ExitOnCompletion bool
}

// ToggleOrOpenFloatingDrawer closes, toggles (minimise/restore), or opens a floating Rex terminal drawer.
func ToggleOrOpenFloatingDrawer(runner RexAPIRunner, opts FloatingDrawerOptions) (string, error) {
	if runner == nil {
		runner = DefaultRexAPIRunner
	}
	viewRaw, err := runner(opts.RexSession, "session.view", []byte("{}"))
	if err != nil {
		return "", err
	}
	var view RexViewResponse
	if err := json.Unmarshal(viewRaw, &view); err != nil {
		return "", fmt.Errorf("parse session.view response: %w", err)
	}
	sid := cmp.Or(view.SessionID, opts.RexSession)
	windowID, existing := ResolveFloatingLayerTarget(view, opts.TargetWindow, opts.LabelPrefix)
	if windowID == "" {
		return "", errors.New("no active window found in Rex session")
	}
	if opts.Close {
		if existing == nil {
			return fmt.Sprintf("No floating %s open.", opts.DrawerDesc), nil
		}
		if err := CallCloseLayer(runner, opts.RexSession, sid, existing.LayerID); err != nil {
			return "", err
		}
		return fmt.Sprintf("Closed floating %s %s.", opts.DrawerDesc, existing.LayerID), nil
	}
	if existing != nil {
		state, action, focus := "minimized", "Minimised", (*bool)(nil)
		if existing.State == "minimized" {
			f := true
			state, action, focus = "normal", "Restored", &f
		}
		if err := CallSetLayerState(runner, opts.RexSession, sid, existing.LayerID, state, focus); err != nil {
			return "", err
		}
		return fmt.Sprintf("%s floating %s %s.", action, opts.DrawerDesc, existing.LayerID), nil
	}
	req := NewLayerRequest(sid, windowID, opts.Bounds, opts.NewLabel, ResolveAbsWorkdir(opts.Workdir), opts.Command, opts.Env, opts.ExitOnCompletion)
	resp, err := CallNewLayer(runner, opts.RexSession, req)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("Opened floating %s %s (%s).", opts.DrawerDesc, resp.LayerID, opts.NewLabel), nil
}

// BuildDashResumeArgv constructs the OSC 7577 resume argv for `bsq dash`.
func BuildDashResumeArgv(bin, session string, backend Backend, brainDir, claudeDir, workdir string, lookback time.Duration, sinceNow bool, interval time.Duration, blinktOn bool, blinktAddr string, quotaInterval time.Duration) []string {
	return []string{"bsq", "dash"}
}

// BuildPRsResumeArgv constructs the OSC 7577 resume argv for `bsq prs`.
func BuildPRsResumeArgv(bin string, interval time.Duration, repos []string) []string {
	return []string{"bsq", "prs"}
}

// BuildIssuesResumeArgv constructs the OSC 7577 resume argv for `bsq issues`.
func BuildIssuesResumeArgv(bin string, poll time.Duration, project string, repos []string, allRepos bool) []string {
	return []string{"bsq", "issues"}
}

// BuildTestsResumeArgv constructs the OSC 7577 resume argv for `bsq tests`.
func BuildTestsResumeArgv(bin, workdir, cmdOverride string, poll, timeout time.Duration) []string {
	return []string{"bsq", "tests"}
}
