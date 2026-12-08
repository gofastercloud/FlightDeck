package flightdeck

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/gofastercloud/FlightDeck/internal/dash"
)

type hookPayload struct {
	TerminationReason string `json:"terminationReason"`
	Error             string `json:"error"`
}

// RunHook handles Antigravity PreInvocation ("working") and Stop ("stop") hooks.
// It emits Rex OSC 7501 status sequences to ttyPath (default "/dev/tty"),
// mirrors Orchestrator state onto Blinkt! when running inside a FlightDeck
// orchestrator pane, and always writes "{}\n" to out.
func RunHook(event string, stdin io.Reader, out io.Writer, ttyPath string, env func(string) string) {
	if event == "" {
		event = "working"
	}
	if env == nil {
		env = os.Getenv
	}
	if ttyPath == "" {
		ttyPath = "/dev/tty"
	}

	raw, _ := io.ReadAll(io.LimitReader(stdin, 1<<20))
	state := deriveHookState(event, raw)

	// Emit OSC 7501 to /dev/tty if writable.
	if f, err := os.OpenFile(ttyPath, os.O_WRONLY|os.O_APPEND, 0); err == nil {
		_, _ = fmt.Fprintf(f, "\033]7501;state=%s:app=agy\033\\", state)
		_ = f.Close()
	}

	// Mirror FlightDeck Orchestrator state onto Blinkt! if inside an orchestrator pane.
	if env("FLIGHTDECK_ROLE") == "orchestrator" && strings.TrimSpace(env("FLIGHTDECK_SESSION")) != "" {
		c := dash.NewBlinktClient(env("BLINKT_ADDR"), env("FLIGHTDECK_SESSION"))
		c.Reachable = true // single fast POST/DELETE with 800ms timeout; fails silently if absent
		switch state {
		case "working":
			c.SetOrchestrator("pulse", "blue", 2.0, 20, 300, "working")
		case "done":
			c.SetOrchestrator("flash", "red", 0.6, 50, 300, "needs-response")
		case "error":
			c.SetOrchestrator("flash", "red", 0.35, 60, 300, "error")
		case "idle":
			c.ClearOrchestrator()
		}
	}

	_, _ = fmt.Fprintln(out, "{}")
}

func deriveHookState(event string, raw []byte) string {
	if event != "stop" {
		return "working"
	}
	var p hookPayload
	_ = json.Unmarshal(raw, &p)

	if p.TerminationReason == "USER_CANCELED" {
		return "idle"
	}
	if strings.TrimSpace(p.Error) != "" {
		return "error"
	}
	switch p.TerminationReason {
	case "", "null", "NO_TOOL_CALL", "INJECTED_RESPONSE", "TERMINAL_STEP_TYPE", "model_stop":
		return "done"
	default:
		return "error"
	}
}
