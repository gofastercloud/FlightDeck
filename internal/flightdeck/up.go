package flightdeck

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// UpOptions configures `flightdeck up`.
type UpOptions struct {
	Session     string
	Workdir     string
	Repos       []string
	CosModel    string
	CtoModel    string
	WorkerModel string
	TestCmd     string
	BlinktAddr  string
	SelfBin     string
}

// DeriveSessionName computes FD-<repo> when session is empty.
func DeriveSessionName(explicit, workdir string, repos []string) string {
	if strings.TrimSpace(explicit) != "" {
		return strings.TrimSpace(explicit)
	}
	base := filepath.Base(workdir)
	if len(repos) > 0 {
		parts := strings.Split(repos[0], "/")
		base = parts[len(parts)-1]
	}
	var b strings.Builder
	for _, r := range base {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '.' || r == '_' || r == '-' {
			b.WriteRune(r)
		}
	}
	name := b.String()
	if name == "" {
		name = "workspace"
	}
	return "FD-" + name
}

// RunUp idempotently launches the 4-pane Chief of Staff Rex workspace:
//   Left  (45%): orchestrator (Chief of Staff, Neon)
//   Right (55%): agents (50%, flightdeck dash) / prs (25%, flightdeck prs) / tests (25%, flightdeck tests)
func RunUp(opts UpOptions) error {
	for _, bin := range []string{"rex", "agy"} {
		if _, err := exec.LookPath(bin); err != nil {
			return fmt.Errorf("required binary %q not found in PATH", bin)
		}
	}

	absDir, err := filepath.Abs(opts.Workdir)
	if err != nil {
		return err
	}
	if info, err := os.Stat(absDir); err != nil || !info.IsDir() {
		return fmt.Errorf("working directory does not exist: %s", absDir)
	}

	session := DeriveSessionName(opts.Session, absDir, opts.Repos)
	if exists, _ := rexSessionExists(session); exists {
		fmt.Printf("Rex session %q already exists. Attach in Rex or kill it with: rex kill %s\n", session, session)
		return nil
	}

	selfBin := opts.SelfBin
	if selfBin == "" {
		if exe, err := os.Executable(); err == nil {
			selfBin = exe
		} else {
			selfBin = "flightdeck"
		}
	}

	cosModel := opts.CosModel
	if cosModel == "" {
		cosModel = "Gemini 4 Neon (Medium)"
	}
	ctoModel := opts.CtoModel
	if ctoModel == "" {
		ctoModel = "gemini-4-neon-high"
	}
	workerModel := opts.WorkerModel
	if workerModel == "" {
		workerModel = "gemini-4-hydrogen-medium"
	}

	// 1. Left Pane (45%): Chief of Staff (fast interactive orchestrator)
	newArgs := []string{
		"new", session,
		"--window", session,
		"--cwd", absDir,
		"--json",
		"--env", "FLIGHTDECK_SESSION=" + session,
		"--env", "FLIGHTDECK_ROLE=orchestrator",
		"--env", "FLIGHTDECK_COS_MODEL=" + cosModel,
		"--env", "FLIGHTDECK_CTO_MODEL=" + ctoModel,
		"--env", "FLIGHTDECK_WORKER_MODEL=" + workerModel,
	}
	if opts.BlinktAddr != "" {
		newArgs = append(newArgs, "--env", "BLINKT_ADDR="+opts.BlinktAddr)
	}
	newArgs = append(newArgs, "--", "agy", "--model", cosModel)

	newOut, err := exec.Command("rex", newArgs...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("rex new failed: %w: %s", err, strings.TrimSpace(string(newOut)))
	}
	var newResp struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(newOut, &newResp); err != nil || newResp.SessionID == "" {
		return fmt.Errorf("failed to parse rex new output: %s", string(newOut))
	}
	sid := newResp.SessionID

	// 2. Top-Right Pane (55% width): Go Agent Dashboard + Blinkt! driver
	dashArgs := []string{
		"split", "-s", sid, "--split=right", "--ratio", "55",
		"--label", "agents", "--cwd", absDir, "--focus=false", "--json",
		"--", selfBin, "dash", "--session", session, "--since-now", "--blinkt",
	}
	if opts.BlinktAddr != "" {
		dashArgs = append(dashArgs, "--blinkt-addr", opts.BlinktAddr)
	}
	splitOut, err := exec.Command("rex", dashArgs...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("rex split agents failed: %w: %s", err, strings.TrimSpace(string(splitOut)))
	}
	var splitResp struct {
		AnchorID      string   `json:"anchor_id"`
		AnchorBlockID string   `json:"anchor_block_id"`
		BlockIDs      []string `json:"block_ids"`
	}
	if err := json.Unmarshal(splitOut, &splitResp); err != nil || len(splitResp.BlockIDs) == 0 {
		return fmt.Errorf("failed to parse rex split output: %s", string(splitOut))
	}
	anchorID := splitResp.AnchorID
	if anchorID == "" {
		anchorID = splitResp.AnchorBlockID
	}
	agentsID := splitResp.BlockIDs[0]

	if anchorID != "" {
		_ = exec.Command("rex", "block", "rename", "-s", sid, anchorID, "orchestrator").Run()
	}

	// 3. Middle-Right Pane (50% of right column): Clickable PR Board
	prsArgs := []string{
		"split", "-s", sid, "-b", agentsID, "--split=below", "--ratio", "50",
		"--label", "prs", "--cwd", absDir, "--focus=false", "--json",
		"--", selfBin, "prs",
	}
	prsArgs = append(prsArgs, opts.Repos...)
	prsOut, err := exec.Command("rex", prsArgs...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("rex split prs failed: %w: %s", err, strings.TrimSpace(string(prsOut)))
	}
	var prsResp struct {
		BlockIDs []string `json:"block_ids"`
	}
	if err := json.Unmarshal(prsOut, &prsResp); err != nil || len(prsResp.BlockIDs) == 0 {
		return fmt.Errorf("failed to parse rex split prs output: %s", string(prsOut))
	}
	prsID := prsResp.BlockIDs[0]

	// 4. Bottom-Right Pane (50% of lower-right = 25% of right column): Live Test Board
	testArgs := []string{
		"split", "-s", sid, "-b", prsID, "--split=below", "--ratio", "50",
		"--label", "tests", "--cwd", absDir, "--focus=false",
	}
	if opts.TestCmd != "" {
		testArgs = append(testArgs, "--env", "FLIGHTDECK_TEST_CMD="+opts.TestCmd)
	}
	testArgs = append(testArgs, "--", selfBin, "tests", absDir)
	if out, err := exec.Command("rex", testArgs...).CombinedOutput(); err != nil {
		return fmt.Errorf("rex split tests failed: %w: %s", err, strings.TrimSpace(string(out)))
	}

	fmt.Printf("Session %q (%s) ready: [orchestrator | agents / prs / tests]\n", session, sid)
	return nil
}

// RunList lists active FlightDeck (FD-*) Rex sessions.
func RunList() error {
	out, err := exec.Command("rex", "--autostart=false", "ls", "--json").Output()
	if err != nil {
		return errors.New("could not query rex sessions (is rex server running?)")
	}
	var resp struct {
		Sessions []struct {
			SessionID string `json:"session_id"`
			Label     string `json:"label"`
		} `json:"sessions"`
	}
	if err := json.Unmarshal(out, &resp); err != nil {
		return err
	}
	found := 0
	for _, s := range resp.Sessions {
		if strings.HasPrefix(s.Label, "FD-") || s.Label == "builder" {
			fmt.Printf("%-20s %s\n", s.Label, s.SessionID)
			found++
		}
	}
	if found == 0 {
		fmt.Println("No active FlightDeck sessions.")
	}
	return nil
}

// RunInstall non-destructively registers `flightdeck hook` in ~/.gemini/config/hooks.json
// and bridges the Rex skill into ~/.gemini/config/skills/rex.
func RunInstall(selfBin string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	if selfBin == "" {
		selfBin = filepath.Join(home, ".local", "bin", "flightdeck")
	}

	geminiDir := filepath.Join(home, ".gemini", "config")
	if err := os.MkdirAll(filepath.Join(geminiDir, "skills"), 0o755); err != nil {
		return err
	}

	hooksPath := filepath.Join(geminiDir, "hooks.json")
	hooks := map[string]any{}
	if data, err := os.ReadFile(hooksPath); err == nil && len(strings.TrimSpace(string(data))) > 0 {
		if err := json.Unmarshal(data, &hooks); err != nil {
			return fmt.Errorf("existing %s is not valid JSON; refusing to overwrite: %w", hooksPath, err)
		}
	}

	hooks["rex-osc7501"] = map[string]any{
		"PreInvocation": []map[string]any{
			{"type": "command", "command": selfBin + " hook working", "timeout": 5},
		},
		"Stop": []map[string]any{
			{"type": "command", "command": selfBin + " hook stop", "timeout": 5},
		},
	}

	encoded, err := json.MarshalIndent(hooks, "", "  ")
	if err != nil {
		return err
	}
	tmp := hooksPath + ".tmp"
	if err := os.WriteFile(tmp, append(encoded, '\n'), 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, hooksPath); err != nil {
		return err
	}

	// Bridge Rex skill if present.
	rexSkillSrc := filepath.Join(home, ".agents", "skills", "rex")
	rexSkillDst := filepath.Join(geminiDir, "skills", "rex")
	if _, err := os.Stat(filepath.Join(rexSkillSrc, "SKILL.md")); err != nil {
		_ = exec.Command("rex", "skill", "setup").Run()
	}
	if info, err := os.Stat(rexSkillSrc); err == nil && info.IsDir() {
		if _, err := os.Lstat(rexSkillDst); os.IsNotExist(err) {
			_ = os.Symlink(rexSkillSrc, rexSkillDst)
		}
	}

	fmt.Printf("FlightDeck hooks registered in %s (binary: %s)\n", hooksPath, selfBin)
	return nil
}

func rexSessionExists(label string) (bool, error) {
	out, err := exec.Command("rex", "--autostart=false", "ls", "--json").Output()
	if err != nil {
		return false, err
	}
	var resp struct {
		Sessions []struct {
			Label string `json:"label"`
		} `json:"sessions"`
	}
	if err := json.Unmarshal(out, &resp); err != nil {
		return false, err
	}
	for _, s := range resp.Sessions {
		if s.Label == label {
			return true, nil
		}
	}
	return false, nil
}
