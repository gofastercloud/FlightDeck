package flightdeck

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/gofastercloud/FlightDeck/internal/dash"
)

// CheckStatus represents the outcome of a single doctor diagnostic check.
type CheckStatus string

const (
	CheckPass CheckStatus = "PASS"
	CheckWarn CheckStatus = "WARN"
	CheckFail CheckStatus = "FAIL"
)

// CheckResult holds the result of one diagnostic check.
type CheckResult struct {
	Name   string
	Status CheckStatus
	Detail string
}

// DoctorOptions configures dependencies and paths for RunDoctor.
type DoctorOptions struct {
	Home          string
	XDGConfigHome string
	Backend       Backend
	BlinktAddr    string
	LookPath      func(string) (string, error)
	RunCmd        func(name string, args ...string) ([]byte, error)
	ProbeHTTP     func(addr string) bool
}

// RunDoctor executes the FlightDeck environment health checks in order.
func RunDoctor(opts DoctorOptions) []CheckResult {
	backend, err := ResolveBackend(string(opts.Backend))
	if err != nil {
		return []CheckResult{{Name: "backend", Status: CheckFail, Detail: err.Error()}}
	}

	home := opts.Home
	xdgConfigHome := opts.XDGConfigHome
	if home == "" {
		home, _ = os.UserHomeDir()
		if xdgConfigHome == "" {
			xdgConfigHome = os.Getenv("XDG_CONFIG_HOME")
		}
	}
	blinktAddr := opts.BlinktAddr
	if blinktAddr == "" {
		blinktAddr = os.Getenv("BLINKT_ADDR")
	}
	lookPath := opts.LookPath
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	runCmd := opts.RunCmd
	if runCmd == nil {
		runCmd = func(name string, args ...string) ([]byte, error) {
			return exec.Command(name, args...).CombinedOutput()
		}
	}
	probeHTTP := opts.ProbeHTTP
	if probeHTTP == nil {
		probeHTTP = func(addr string) bool {
			return dash.NewBlinktClient(addr, "doctor").Probe()
		}
	}

	if backend == BackendClaude {
		results := make([]CheckResult, 0, 9)
		results = append(results, checkBinary("rex", lookPath))
		results = append(results, checkBinary("claude", lookPath))
		results = append(results, checkClaudeAgentTeamsDoctor(lookPath, runCmd))
		results = append(results, checkGHAuth(lookPath, runCmd))
		results = append(results, checkClaudeSettingsJSON(home))
		results = append(results, checkClaudeCosRules(home))
		results = append(results, checkClaudeRexSkill(home))
		results = append(results, checkRexLuaModule(home, xdgConfigHome))
		results = append(results, checkBlinkt(blinktAddr, probeHTTP))
		return results
	}

	results := make([]CheckResult, 0, 8)
	results = append(results, checkBinary("rex", lookPath))
	results = append(results, checkBinary("agy", lookPath))
	results = append(results, checkGHAuth(lookPath, runCmd))
	results = append(results, checkHooksJSON(home))
	results = append(results, checkCosRules(home))
	results = append(results, checkRexSkill(home))
	results = append(results, checkRexLuaModule(home, xdgConfigHome))
	results = append(results, checkBlinkt(blinktAddr, probeHTTP))
	return results
}

func checkBinary(name string, lookPath func(string) (string, error)) CheckResult {
	path, err := lookPath(name)
	if err != nil {
		return CheckResult{Name: name, Status: CheckFail, Detail: "not found in PATH"}
	}
	return CheckResult{Name: name, Status: CheckPass, Detail: path}
}

func checkGHAuth(lookPath func(string) (string, error), runCmd func(string, ...string) ([]byte, error)) CheckResult {
	if _, err := lookPath("gh"); err != nil {
		return CheckResult{Name: "gh auth", Status: CheckFail, Detail: "gh not found in PATH"}
	}
	out, err := runCmd("gh", "auth", "status")
	if err != nil {
		detail := strings.TrimSpace(string(out))
		if detail == "" {
			detail = err.Error()
		}
		if idx := strings.IndexByte(detail, '\n'); idx >= 0 {
			detail = strings.TrimSpace(detail[:idx])
		}
		return CheckResult{Name: "gh auth", Status: CheckFail, Detail: detail}
	}
	return CheckResult{Name: "gh auth", Status: CheckPass, Detail: "authenticated"}
}

func checkHooksJSON(home string) CheckResult {
	hooksPath := filepath.Join(home, ".gemini", "config", "hooks.json")
	data, err := os.ReadFile(hooksPath)
	if err != nil {
		return CheckResult{Name: "hooks.json", Status: CheckFail, Detail: fmt.Sprintf("cannot read %s: %v", hooksPath, err)}
	}
	var parsed map[string]any
	if err := json.Unmarshal(data, &parsed); err != nil {
		return CheckResult{Name: "hooks.json", Status: CheckFail, Detail: fmt.Sprintf("invalid JSON in %s: %v", hooksPath, err)}
	}

	required := []string{"SessionStart", "PreInvocation", "Stop"}
	var missing []string
	for _, ev := range required {
		if !hasHookEvent(parsed, ev) {
			missing = append(missing, ev)
		}
	}
	if len(missing) > 0 {
		return CheckResult{
			Name:   "hooks.json",
			Status: CheckFail,
			Detail: fmt.Sprintf("missing events: %s", strings.Join(missing, ", ")),
		}
	}
	return CheckResult{Name: "hooks.json", Status: CheckPass, Detail: hooksPath}
}

func hasHookEvent(doc map[string]any, event string) bool {
	if isNonEmptySlice(doc[event]) {
		return true
	}
	for _, v := range doc {
		if group, ok := v.(map[string]any); ok {
			if isNonEmptySlice(group[event]) {
				return true
			}
		}
	}
	return false
}

func isNonEmptySlice(v any) bool {
	items, ok := v.([]any)
	return ok && len(items) > 0
}

func checkCosRules(home string) CheckResult {
	return checkCosRulesAt(filepath.Join(home, ".gemini", "config", "rules", "flightdeck-cos.md"))
}

func checkClaudeCosRules(home string) CheckResult {
	return checkCosRulesAt(filepath.Join(home, ".claude", "flightdeck-cos.md"))
}

func checkCosRulesAt(rulesPath string) CheckResult {
	data, err := os.ReadFile(rulesPath)
	if err != nil {
		return CheckResult{Name: "flightdeck-cos.md", Status: CheckFail, Detail: fmt.Sprintf("cannot read %s: %v", rulesPath, err)}
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return CheckResult{Name: "flightdeck-cos.md", Status: CheckFail, Detail: fmt.Sprintf("%s is empty", rulesPath)}
	}
	return CheckResult{Name: "flightdeck-cos.md", Status: CheckPass, Detail: rulesPath}
}

func checkRexSkill(home string) CheckResult {
	return checkRexSkillAt(filepath.Join(home, ".gemini", "config", "skills", "rex"))
}

func checkClaudeRexSkill(home string) CheckResult {
	return checkRexSkillAt(filepath.Join(home, ".claude", "skills", "rex"))
}

func checkRexSkillAt(skillDir string) CheckResult {
	info, err := os.Lstat(skillDir)
	if err != nil {
		return CheckResult{Name: "rex skill", Status: CheckWarn, Detail: fmt.Sprintf("missing %s (optional)", skillDir)}
	}
	skillFile := filepath.Join(skillDir, "SKILL.md")
	if _, err := os.ReadFile(skillFile); err != nil {
		return CheckResult{Name: "rex skill", Status: CheckWarn, Detail: fmt.Sprintf("unreadable %s: %v", skillFile, err)}
	}
	if info.Mode()&os.ModeSymlink != 0 {
		if target, err := os.Readlink(skillDir); err == nil {
			return CheckResult{Name: "rex skill", Status: CheckPass, Detail: fmt.Sprintf("%s -> %s", skillDir, target)}
		}
	}
	return CheckResult{Name: "rex skill", Status: CheckPass, Detail: skillDir}
}

func checkClaudeAgentTeamsDoctor(lookPath func(string) (string, error), runCmd func(string, ...string) ([]byte, error)) CheckResult {
	if err := CheckClaudeAgentTeams(lookPath, runCmd); err != nil {
		return CheckResult{Name: "claude teams", Status: CheckFail, Detail: err.Error()}
	}
	return CheckResult{Name: "claude teams", Status: CheckPass, Detail: "--teammate-mode supported"}
}

func checkClaudeSettingsJSON(home string) CheckResult {
	settingsPath := filepath.Join(home, ".claude", "settings.json")
	data, err := os.ReadFile(settingsPath)
	if err != nil {
		return CheckResult{Name: "settings.json", Status: CheckFail, Detail: fmt.Sprintf("cannot read %s: %v", settingsPath, err)}
	}
	var parsed map[string]any
	if err := json.Unmarshal(data, &parsed); err != nil {
		return CheckResult{Name: "settings.json", Status: CheckFail, Detail: fmt.Sprintf("invalid JSON in %s: %v", settingsPath, err)}
	}

	var missing []string
	envMap, _ := parsed["env"].(map[string]any)
	if val, _ := envMap["CLAUDE_CODE_EXPERIMENTAL_AGENT_TEAMS"].(string); val != "1" {
		missing = append(missing, "env.CLAUDE_CODE_EXPERIMENTAL_AGENT_TEAMS=1")
	}
	hooksMap, _ := parsed["hooks"].(map[string]any)
	for _, ev := range []string{"UserPromptSubmit", "Stop"} {
		if hooksMap == nil || !isNonEmptySlice(hooksMap[ev]) {
			missing = append(missing, "hooks."+ev)
		}
	}
	if len(missing) > 0 {
		return CheckResult{
			Name:   "settings.json",
			Status: CheckFail,
			Detail: fmt.Sprintf("missing %s", strings.Join(missing, ", ")),
		}
	}
	return CheckResult{Name: "settings.json", Status: CheckPass, Detail: settingsPath}
}

func checkRexLuaModule(home, xdgConfigHome string) CheckResult {
	path := filepath.Join(RexConfigDir(home, xdgConfigHome), RexLuaModuleFileName)
	data, err := os.ReadFile(path)
	if err != nil || len(strings.TrimSpace(string(data))) == 0 {
		return CheckResult{
			Name:   "rex lua module",
			Status: CheckWarn,
			Detail: fmt.Sprintf("missing %s (optional; run flightdeck install)", path),
		}
	}
	return CheckResult{Name: "rex lua module", Status: CheckPass, Detail: path}
}

func checkBlinkt(addr string, probeHTTP func(string) bool) CheckResult {
	if probeHTTP(addr) {
		detail := "reachable"
		if strings.TrimSpace(addr) != "" {
			detail = addr
		}
		return CheckResult{Name: "blinkt", Status: CheckPass, Detail: detail}
	}
	return CheckResult{Name: "blinkt", Status: CheckWarn, Detail: "not reachable (optional)"}
}

// RenderDoctor formats the diagnostic checklist and summary line.
func RenderDoctor(results []CheckResult) string {
	var b strings.Builder
	var passed, warned, failed int
	for _, r := range results {
		switch r.Status {
		case CheckPass:
			passed++
		case CheckWarn:
			warned++
		case CheckFail:
			failed++
		}
		fmt.Fprintf(&b, "%-4s  %-18s  %s\n", r.Status, r.Name, r.Detail)
	}
	fmt.Fprintf(&b, "\n%d passed, %d warnings, %d failed\n", passed, warned, failed)
	return b.String()
}

// DoctorExitCode returns 1 if any check failed, or 0 otherwise.
func DoctorExitCode(results []CheckResult) int {
	for _, r := range results {
		if r.Status == CheckFail {
			return 1
		}
	}
	return 0
}
