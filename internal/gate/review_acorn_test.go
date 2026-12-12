package gate

import (
	"encoding/json"
	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"testing"
)

func TestRunReviewAcornEnvPropagationAndZeroPollution(t *testing.T) {
	t.Setenv(bsq.EnvAcorn, "")
	t.Setenv("FLIGHTDECK_ACORN", "")

	runCase := func(t *testing.T, acornName string) map[string]string {
		t.Helper()
		var newLayerPayload []byte
		runner := func(_ string, method string, payload []byte) ([]byte, error) {
			switch method {
			case "session.view":
				return []byte(`{"session_id":"sess-1","active_window_id":"win-1","windows":[{"window_id":"win-1","label":"main","focused_block_id":"blk-1"}]}`), nil
			case "session.new_layer":
				newLayerPayload = append([]byte(nil), payload...)
				return []byte(`{"layer_id":"layer-1","block_ids":["blk-2"],"revision":2}`), nil
			default:
				return []byte(`{}`), nil
			}
		}

		_, err := RunReview(ReviewOptions{
			Session:  "FD-review-acorn",
			Workdir:  t.TempDir(),
			Mode:     ReviewModeCritic,
			Action:   ReviewShow,
			Acorn:    acornName,
			Runner:   runner,
			LookPath: func(string) (string, error) { return "/usr/bin/true", nil },
		})
		if err != nil {
			t.Fatalf("RunReview(acorn=%q): %v", acornName, err)
		}

		var req bsq.RexNewLayerRequest
		if err := json.Unmarshal(newLayerPayload, &req); err != nil {
			t.Fatalf("unmarshal session.new_layer: %v", err)
		}
		if req.Layout.Block == nil {
			t.Fatal("expected block in session.new_layer layout")
		}
		return req.Layout.Block.Options.Env
	}

	t.Run("zero pollution when empty", func(t *testing.T) {
		env := runCase(t, "")
		if len(env) != 0 {
			t.Fatalf("expected empty env when Acorn is unset, got %v", env)
		}
	})

	t.Run("propagates BSQ_ACORN when set", func(t *testing.T) {
		env := runCase(t, "lean4-proof")
		if env[bsq.EnvAcorn] != "lean4-proof" {
			t.Fatalf("env[%s] = %q, want lean4-proof", bsq.EnvAcorn, env[bsq.EnvAcorn])
		}
	})
}
