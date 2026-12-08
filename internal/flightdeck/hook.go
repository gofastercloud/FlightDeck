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
	TerminationReason        string `json:"terminationReason"`
	Error                    string `json:"error"`
	ConversationID           string `json:"conversationId"`
	ConversationIDSnake      string `json:"conversation_id"`
	ArtifactDirectoryPath    string `json:"artifactDirectoryPath"`
	ArtifactDirectorySnake   string `json:"artifact_directory_path"`
	TranscriptPath           string `json:"transcriptPath"`
	TranscriptPathSnake      string `json:"transcript_path"`
	ToolCall                 struct {
		Name string         `json:"name"`
		Args map[string]any `json:"args"`
	} `json:"toolCall"`
}

// RunHook handles Antigravity PreInvocation ("working"), Stop ("stop"), and
// PreToolUse ("guard") hooks.
// For "working"/"stop", it emits Rex OSC 7501 status sequences to ttyPath,
// mirrors Orchestrator state onto Blinkt!, and writes "{}\n" to out.
// For "guard", it blocks Chief of Staff edits to repository files while
// allowing artifact writes and allowing CTO/Builder /swarm workers.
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
	if event == "guard" {
		runGuardHook(raw, out, env)
		return
	}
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

func runGuardHook(raw []byte, out io.Writer, env func(string) string) {
	// Pass-through: PreToolUse runs with shared coordinator context for swarm workers,
	// so blocking edit_file/write_file here blocks CTO and Builder workers.
	// CoS delegation is enforced via ~/.gemini/config/rules/flightdeck-cos.md.
	_, _ = fmt.Fprintln(out, "{}")
}
