package flightdeck

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/gofastercloud/FlightDeck/internal/dash"
)

type hookPayload struct {
	TerminationReason     string `json:"terminationReason"`
	Error                 string `json:"error"`
	ConversationID        string `json:"conversationId"`
	ArtifactDirectoryPath string `json:"artifactDirectoryPath"`
	ToolCall              struct {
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
	if env("FLIGHTDECK_ROLE") != "orchestrator" {
		_, _ = fmt.Fprintln(out, "{}")
		return
	}
	var p hookPayload
	if err := json.Unmarshal(raw, &p); err != nil {
		_, _ = fmt.Fprintln(out, "{}")
		return
	}

	// Allow writes inside the conversation's artifact directory (plans, retro reports, swarm plan.json).
	if targetPath, _ := p.ToolCall.Args["Path"].(string); targetPath != "" && p.ArtifactDirectoryPath != "" {
		cleanTarget := filepath.Clean(targetPath)
		cleanArt := filepath.Clean(p.ArtifactDirectoryPath)
		if cleanTarget == cleanArt || strings.HasPrefix(cleanTarget, cleanArt+string(filepath.Separator)) {
			_, _ = fmt.Fprintln(out, "{}")
			return
		}
	}

	// Allow CTO and Builder /swarm workers (and subagents) to edit repository code.
	brainDir := ""
	if p.ArtifactDirectoryPath != "" {
		brainDir = filepath.Dir(filepath.Clean(p.ArtifactDirectoryPath))
	}
	if brainDir == "" {
		brainDir = dash.DefaultBrainDir()
	}
	if p.ConversationID != "" && dash.IsWorkerConversation(brainDir, p.ConversationID) {
		_, _ = fmt.Fprintln(out, "{}")
		return
	}

	ctoModel := strings.TrimSpace(env("FLIGHTDECK_CTO_MODEL"))
	if ctoModel == "" {
		ctoModel = "gemini-4-neon-high"
	}
	resp := map[string]string{
		"decision": "deny",
		"reason": fmt.Sprintf(
			"FlightDeck Chief of Staff must not edit repository files directly. Delegate implementation to your persistent CTO worker via swarm (action: \"add\", name: \"cto\", model: %q) or post on the swarm board.",
			ctoModel,
		),
	}
	enc, _ := json.Marshal(resp)
	_, _ = fmt.Fprintln(out, string(enc))
}
