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
	if env("FLIGHTDECK_ROLE") != "orchestrator" {
		_, _ = fmt.Fprintln(out, "{}")
		return
	}
	var p hookPayload
	if err := json.Unmarshal(raw, &p); err != nil {
		_, _ = fmt.Fprintln(out, "{}")
		return
	}

	convID := strings.TrimSpace(p.ConversationID)
	if convID == "" {
		convID = strings.TrimSpace(p.ConversationIDSnake)
	}
	artDir := strings.TrimSpace(p.ArtifactDirectoryPath)
	if artDir == "" {
		artDir = strings.TrimSpace(p.ArtifactDirectorySnake)
	}
	trPath := strings.TrimSpace(p.TranscriptPath)
	if trPath == "" {
		trPath = strings.TrimSpace(p.TranscriptPathSnake)
	}

	// Allow writes inside the conversation's artifact directory (plans, retro reports, swarm plan.json).
	if targetPath, _ := p.ToolCall.Args["Path"].(string); targetPath != "" && artDir != "" {
		cleanTarget := filepath.Clean(targetPath)
		cleanArt := filepath.Clean(artDir)
		if cleanTarget == cleanArt || strings.HasPrefix(cleanTarget, cleanArt+string(filepath.Separator)) {
			_, _ = fmt.Fprintln(out, "{}")
			return
		}
	}

	// Gather all candidate brain directories (handles both <brain>/<id> and <brain>/<id>/artifacts,
	// plus both antigravity-cli and antigravity brain roots).
	seenDirs := map[string]bool{}
	var brainDirs []string
	addDir := func(d string) {
		d = strings.TrimSpace(d)
		if d == "" || d == "." || d == string(filepath.Separator) {
			return
		}
		d = filepath.Clean(d)
		if !seenDirs[d] {
			seenDirs[d] = true
			brainDirs = append(brainDirs, d)
		}
	}
	if artDir != "" {
		addDir(filepath.Dir(artDir))
		addDir(filepath.Dir(filepath.Dir(artDir)))
	}
	if trPath != "" {
		// e.g. <brain>/<convID>/.system_generated/logs/transcript.jsonl
		if idx := strings.Index(trPath, "/brain/"); idx >= 0 {
			addDir(trPath[:idx+len("/brain")])
			rest := trPath[idx+len("/brain/"):]
			if slash := strings.IndexByte(rest, '/'); slash > 0 && convID == "" {
				convID = rest[:slash]
			}
		}
	}
	addDir(dash.DefaultBrainDir())
	if home, err := os.UserHomeDir(); err == nil {
		addDir(filepath.Join(home, ".gemini", "antigravity-cli", "brain"))
		addDir(filepath.Join(home, ".gemini", "antigravity", "brain"))
	}

	// Fail open if we cannot identify the conversation, or if it belongs to a CTO/Builder worker.
	if convID == "" {
		_, _ = fmt.Fprintln(out, "{}")
		return
	}
	for _, bd := range brainDirs {
		if dash.IsWorkerConversation(bd, convID) {
			_, _ = fmt.Fprintln(out, "{}")
			return
		}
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
