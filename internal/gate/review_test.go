package gate

import (
	"encoding/json"
	"errors"
	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"reflect"
	"strings"
	"testing"
	"time"
)

type apiCall struct {
	session string
	method  string
	payload map[string]any
}

func TestRunReviewToggleLifecycle(t *testing.T) {
	t.Parallel()
	var calls []apiCall
	layerState := "" // "", "visible", "minimized"

	runner := func(session, method string, payload []byte) ([]byte, error) {
		var m map[string]any
		if len(payload) > 0 {
			if err := json.Unmarshal(payload, &m); err != nil {
				t.Fatalf("invalid JSON payload for %s: %v", method, err)
			}
		}
		calls = append(calls, apiCall{session: session, method: method, payload: m})

		switch method {
		case "session.view":
			layers := []map[string]any{
				{
					"layer_id": "layer-tiled",
					"kind":     "tiled",
					"blocks":   []map[string]any{{"block_id": "b1", "label": "orchestrator"}},
				},
			}
			if layerState == "visible" {
				layers = append(layers, map[string]any{
					"layer_id": "layer-rev",
					"kind":     "floating",
					"state":    "",
					"blocks":   []map[string]any{{"block_id": "b-rev", "label": "review:pr-42"}},
				})
			} else if layerState == "minimized" {
				layers = append(layers, map[string]any{
					"layer_id": "layer-rev",
					"kind":     "floating",
					"state":    "minimized",
					"blocks":   []map[string]any{{"block_id": "b-rev", "label": "review:pr-42"}},
				})
			}
			return json.Marshal(map[string]any{
				"session_id":       "session:123",
				"active_window_id": "win-1",
				"windows": []map[string]any{
					{"window_id": "win-1", "layers": layers},
				},
			})

		case "session.new_layer":
			layerState = "visible"
			return []byte(`{"layer_id":"layer-rev","block_ids":["b-rev"],"revision":2}`), nil

		case "session.set_layer_state":
			if m["state"] == "minimized" {
				if _, hasFocus := m["focus"]; hasFocus {
					t.Fatalf("CRITICAL: session.set_layer_state with state=minimized must NOT include focus field: %v", m)
				}
				layerState = "minimized"
			} else {
				layerState = "visible"
			}
			return []byte(`{}`), nil

		case "session.close_layer":
			layerState = ""
			return []byte(`{}`), nil
		}
		return nil, errors.New("unexpected method: " + method)
	}

	baseOpts := ReviewOptions{
		Session:  "FD-FlightDeck",
		Workdir:  "/tmp/work",
		Mode:     ReviewModePR,
		PRNumber: 42,
		Runner:   runner,
	}

	// 1. Absent -> create new floating layer.
	msg, err := RunReview(baseOpts)
	if err != nil {
		t.Fatalf("create failed: %v", err)
	}
	if !strings.Contains(msg, "Opened") || !strings.Contains(msg, "layer-rev") {
		t.Fatalf("unexpected open message: %q", msg)
	}
	newCall := calls[len(calls)-1]
	if newCall.method != "session.new_layer" {
		t.Fatalf("expected session.new_layer, got %s", newCall.method)
	}
	if newCall.payload["window_id"] != "win-1" || newCall.payload["focus"] != true {
		t.Fatalf("unexpected new_layer payload: %v", newCall.payload)
	}
	// Verify exit.on_completion: false is explicitly present.
	layout := newCall.payload["layout"].(map[string]any)
	blk := layout["block"].(map[string]any)
	optsMap := blk["options"].(map[string]any)
	exitMap := optsMap["exit"].(map[string]any)
	if exitMap["on_completion"] != false {
		t.Fatalf("expected exit.on_completion=false, got %v", exitMap)
	}

	// 2. Visible -> minimise without focus.
	msg, err = RunReview(baseOpts)
	if err != nil {
		t.Fatalf("minimise failed: %v", err)
	}
	if !strings.Contains(msg, "Minimised") {
		t.Fatalf("unexpected minimise message: %q", msg)
	}
	minCall := calls[len(calls)-1]
	if minCall.method != "session.set_layer_state" || minCall.payload["state"] != "minimized" {
		t.Fatalf("unexpected minimise call: %+v", minCall)
	}

	// 3. Minimised -> restore with focus:true.
	msg, err = RunReview(baseOpts)
	if err != nil {
		t.Fatalf("restore failed: %v", err)
	}
	if !strings.Contains(msg, "Restored") {
		t.Fatalf("unexpected restore message: %q", msg)
	}
	restCall := calls[len(calls)-1]
	if restCall.method != "session.set_layer_state" || restCall.payload["state"] != "normal" || restCall.payload["focus"] != true {
		t.Fatalf("unexpected restore call: %+v", restCall)
	}

	// 4. Replace -> close then create new layer.
	replaceOpts := baseOpts
	replaceOpts.Replace = true
	msg, err = RunReview(replaceOpts)
	if err != nil {
		t.Fatalf("replace failed: %v", err)
	}
	if calls[len(calls)-2].method != "session.close_layer" || calls[len(calls)-1].method != "session.new_layer" {
		t.Fatalf("expected close_layer then new_layer on replace, got %s then %s", calls[len(calls)-2].method, calls[len(calls)-1].method)
	}

	// 5. Close -> closes existing layer.
	closeOpts := baseOpts
	closeOpts.Action = ReviewClose
	msg, err = RunReview(closeOpts)
	if err != nil {
		t.Fatalf("close failed: %v", err)
	}
	if !strings.Contains(msg, "Closed") {
		t.Fatalf("unexpected close message: %q", msg)
	}

	// 6. Close when absent -> idempotent message.
	msg, err = RunReview(closeOpts)
	if err != nil {
		t.Fatalf("idempotent close failed: %v", err)
	}
	if !strings.Contains(msg, "No floating review layer") {
		t.Fatalf("unexpected idempotent close message: %q", msg)
	}
}

func TestRunReviewModes(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		opts      ReviewOptions
		wantLabel string
		wantCmd   []string
	}{
		{
			name:      "pr default",
			opts:      ReviewOptions{Mode: ReviewModePR},
			wantLabel: "review",
			wantCmd:   []string{"gh", "pr", "diff"},
		},
		{
			name:      "pr numbered",
			opts:      ReviewOptions{Mode: ReviewModePR, PRNumber: 19},
			wantLabel: "review:pr-19",
			wantCmd:   []string{"gh", "pr", "diff", "19"},
		},
		{
			name: "git lazygit",
			opts: ReviewOptions{
				Mode:     ReviewModeGit,
				LookPath: func(bin string) (string, error) { return "/opt/homebrew/bin/" + bin, nil },
			},
			wantLabel: "review:git",
			wantCmd:   []string{"lazygit"},
		},
		{
			name: "git fallback",
			opts: ReviewOptions{
				Mode:     ReviewModeGit,
				LookPath: func(string) (string, error) { return "", errors.New("not found") },
			},
			wantLabel: "review:git",
			wantCmd:   []string{"git", "diff", "--stat"},
		},
		{
			name:      "retro claude",
			opts:      ReviewOptions{Mode: ReviewModeRetro, SelfBin: "flightdeck", Backend: bsq.BackendClaude},
			wantLabel: "review:retro",
			wantCmd:   []string{"flightdeck", "retro", "--backend", "claude"},
		},
		{
			name:      "builder",
			opts:      ReviewOptions{Mode: ReviewModeBuilder, Builder: "layout-review-builder"},
			wantLabel: "review:builder-layout-review-builder",
			wantCmd:   []string{"sh", "-c", "git status && git diff --stat"},
		},
		{
			name:      "custom",
			opts:      ReviewOptions{Mode: ReviewModeCustom, CustomCmd: []string{"htop"}},
			wantLabel: "review:custom",
			wantCmd:   []string{"htop"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			lp := tc.opts.LookPath
			if lp == nil {
				lp = func(string) (string, error) { return "", errors.New("not found") }
			}
			label, cmd, err := buildReviewCommand(tc.opts, lp)
			if err != nil {
				t.Fatalf("buildReviewCommand failed: %v", err)
			}
			if label != tc.wantLabel {
				t.Fatalf("label: got %q, want %q", label, tc.wantLabel)
			}
			if !reflect.DeepEqual(cmd, tc.wantCmd) {
				t.Fatalf("cmd: got %v, want %v", cmd, tc.wantCmd)
			}
		})
	}
}

func TestRunReviewValidationErrors(t *testing.T) {
	t.Setenv("BSQ_SESSION", "")
	t.Setenv("FLIGHTDECK_SESSION", "")
	t.Setenv("BUILDER_SESSION", "")
	t.Setenv("REX_BLOCK", "")

	if _, err := RunReview(ReviewOptions{}); err == nil {
		t.Fatalf("expected error when no session is configured")
	} else if !strings.Contains(err.Error(), "no Rex session specified") {
		t.Fatalf("expected no-session error, got: %v", err)
	}

	if _, err := RunReview(ReviewOptions{
		Session: "FD-Test",
		Action:  ReviewAction("bogus"),
	}); err == nil {
		t.Fatalf("expected error for invalid action")
	}

	for _, bad := range [][4]float64{
		{-0.1, 0.1, 0.5, 0.5},
		{0.1, 0.1, 0, 0.5},
		{0.5, 0.1, 0.6, 0.5},
		{0.1, 0.5, 0.5, 0.6},
	} {
		if _, err := RunReview(ReviewOptions{
			Session: "FD-Test",
			Bounds:  bad,
		}); err == nil {
			t.Fatalf("expected bounds error for %v", bad)
		}
	}

	if _, err := RunReview(ReviewOptions{
		Session: "FD-Test",
		Mode:    ReviewMode("unknown"),
		Runner: func(session, method string, payload []byte) ([]byte, error) {
			return []byte(`{"session_id":"s1","active_window_id":"w1","windows":[{"window_id":"w1"}]}`), nil
		},
	}); err == nil {
		t.Fatalf("expected error for unknown mode")
	}
}

func TestRunReviewFallsBackToRexBlock(t *testing.T) {
	t.Setenv("BSQ_SESSION", "")
	t.Setenv("FLIGHTDECK_SESSION", "")
	t.Setenv("BUILDER_SESSION", "")
	t.Setenv("REX_BLOCK", "block:abc-123")

	var gotSessions []string
	runner := func(session, method string, payload []byte) ([]byte, error) {
		gotSessions = append(gotSessions, session)
		switch method {
		case "session.view":
			return []byte(`{"session_id":"session:xyz","active_window_id":"win-1","windows":[{"window_id":"win-1","layers":[]}]}`), nil
		case "session.new_layer":
			return []byte(`{"layer_id":"layer-rev","block_ids":["b-rev"],"revision":1}`), nil
		default:
			return nil, errors.New("unexpected method: " + method)
		}
	}

	msg, err := RunReview(ReviewOptions{
		Mode:   ReviewModePR,
		Runner: runner,
	})
	if err != nil {
		t.Fatalf("RunReview failed: %v", err)
	}
	if !strings.Contains(msg, "layer-rev") {
		t.Fatalf("unexpected message: %q", msg)
	}
	if len(gotSessions) != 2 || gotSessions[0] != "block:abc-123" || gotSessions[1] != "block:abc-123" {
		t.Fatalf("expected runner to receive REX_BLOCK as session, got %v", gotSessions)
	}
}

func TestBuildReviewCommand_CriticAndMQModes(t *testing.T) {
	t.Parallel()
	lookPath := func(string) (string, error) { return "", errors.New("not found") }

	// MQ mode
	label, cmd, err := buildReviewCommand(ReviewOptions{
		Mode:    ReviewModeMQ,
		SelfBin: "/usr/local/bin/flightdeck",
	}, lookPath)
	if err != nil {
		t.Fatalf("ReviewModeMQ failed: %v", err)
	}
	if label != "review:mq" {
		t.Fatalf("ReviewModeMQ label = %q, want review:mq", label)
	}
	if !reflect.DeepEqual(cmd, []string{"/usr/local/bin/flightdeck", "mq", "status"}) {
		t.Fatalf("ReviewModeMQ cmd = %v", cmd)
	}

	// Critic mode when no verdicts exist
	emptyDir := t.TempDir()
	label, cmd, err = buildReviewCommand(ReviewOptions{
		Mode:    ReviewModeCritic,
		Workdir: emptyDir,
	}, lookPath)
	if err != nil {
		t.Fatalf("ReviewModeCritic empty failed: %v", err)
	}
	if label != "review:critic" || len(cmd) != 3 || !strings.Contains(cmd[2], "No critic verdicts found") {
		t.Fatalf("unexpected empty critic cmd: label=%q cmd=%v", label, cmd)
	}

	// Critic mode with multiple verdicts -> picks newest
	now := time.Date(2026, 12, 10, 5, 0, 0, 0, time.UTC)
	older := CriticVerdict{
		SchemaVersion:    VerdictSchemaVersion,
		TaskID:           "builder-1",
		Verdict:          VerdictFail,
		Attempt:          1,
		DiffSHA:          strings.Repeat("a", 40),
		HeadSHA:          "head-1",
		CriticModel:      "gemini-4-neon-high",
		DurationMs:       500,
		EvidenceCommands: []EvidenceCommand{{Command: "go test ./...", ExitCode: 1, Summary: "fail"}},
		BlockingFindings: []BlockingFinding{{Code: FindingCheckFailed, File: "x.go", Line: 10, Message: "boom", Remediation: "fix it"}},
		CreatedAt:        now.Add(-time.Minute),
	}
	newer := CriticVerdict{
		SchemaVersion:    VerdictSchemaVersion,
		TaskID:           "builder-1",
		Verdict:          VerdictPass,
		Attempt:          2,
		DiffSHA:          strings.Repeat("b", 40),
		HeadSHA:          "head-2",
		CriticModel:      "gemini-4-neon-high",
		DurationMs:       800,
		EvidenceCommands: []EvidenceCommand{{Command: "go test ./...", ExitCode: 0, Summary: "ok"}},
		BlockingFindings: []BlockingFinding{},
		AntiFalsification: &AntiFalsificationSummary{
			StaticViolations:    0,
			OwnershipViolations: 0,
			RevertCheckRan:      true,
			RevertCheckPassed:   true,
			RevertCheckOutcome:  RevertOutcomePass,
		},
		CreatedAt: now,
	}
	if err := WriteCriticVerdict(emptyDir, older); err != nil {
		t.Fatalf("WriteCriticVerdict older: %v", err)
	}
	if err := WriteCriticVerdict(emptyDir, newer); err != nil {
		t.Fatalf("WriteCriticVerdict newer: %v", err)
	}

	label, cmd, err = buildReviewCommand(ReviewOptions{
		Mode:    ReviewModeCritic,
		Workdir: emptyDir,
	}, lookPath)
	if err != nil {
		t.Fatalf("ReviewModeCritic failed: %v", err)
	}
	if label != "review:critic" {
		t.Fatalf("label = %q, want review:critic", label)
	}
	if len(cmd) != 3 || !strings.Contains(cmd[2], "CRITIC VERDICT: PASS") || !strings.Contains(cmd[2], "attempt=2") {
		t.Fatalf("expected latest verdict PASS in critic cmd, got %v", cmd)
	}

	// Builder mode with matching verdict -> surfaces verdict alongside git status/diff
	bLabel, bCmd, err := buildReviewCommand(ReviewOptions{
		Mode:    ReviewModeBuilder,
		Builder: "builder-1",
		Workdir: emptyDir,
	}, lookPath)
	if err != nil {
		t.Fatalf("ReviewModeBuilder failed: %v", err)
	}
	if bLabel != "review:builder-builder-1" {
		t.Fatalf("builder label = %q", bLabel)
	}
	if len(bCmd) != 3 || !strings.Contains(bCmd[2], "git status && git diff --stat") || !strings.Contains(bCmd[2], "CRITIC VERDICT: PASS") {
		t.Fatalf("expected builder cmd with critic verdict, got %v", bCmd)
	}

	// Builder mode without verdict -> unchanged command
	bLabel2, bCmd2, err := buildReviewCommand(ReviewOptions{
		Mode:    ReviewModeBuilder,
		Builder: "builder-no-verdict",
		Workdir: emptyDir,
	}, lookPath)
	if err != nil {
		t.Fatalf("ReviewModeBuilder without verdict failed: %v", err)
	}
	if bLabel2 != "review:builder-builder-no-verdict" || !reflect.DeepEqual(bCmd2, []string{"sh", "-c", "git status && git diff --stat"}) {
		t.Fatalf("unexpected builder cmd without verdict: %v", bCmd2)
	}
}

func TestFindReviewTarget_MatchesCriticAndMQ(t *testing.T) {
	t.Parallel()
	for _, lbl := range []string{"review:critic", "review:mq"} {
		view := bsq.RexViewResponse{
			ActiveWindowID: "win-1",
			Windows: []struct {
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
			}{
				{
					WindowID: "win-1",
					Layers: []struct {
						LayerID string     `json:"layer_id"`
						Kind    string     `json:"kind"`
						State   string     `json:"state"`
						Bounds  [4]float64 `json:"bounds"`
						Blocks  []struct {
							BlockID string `json:"block_id"`
							Label   string `json:"label"`
						} `json:"blocks"`
					}{
						{
							LayerID: "layer-float",
							Kind:    "floating",
							State:   "normal",
							Blocks: []struct {
								BlockID string `json:"block_id"`
								Label   string `json:"label"`
							}{{BlockID: "b1", Label: lbl}},
						},
					},
				},
			},
		}
		winID, target := bsq.ResolveFloatingLayerTarget(view, "", "review")
		if winID != "win-1" || target == nil || target.LayerID != "layer-float" {
			t.Fatalf("findReviewTarget(%s) failed: winID=%q target=%+v", lbl, winID, target)
		}
	}
}
