package bsq

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/acorn"
	"github.com/gofastercloud/bordersquirrel/internal/ledger"
)

// MergePolicy controls CTO pull-request merge authority.
type MergePolicy string

const (
	MergePolicyAuto          MergePolicy = "auto"
	MergePolicyCIGreen       MergePolicy = "ci-green"
	MergePolicyHumanApproval MergePolicy = "human-approval"
)

// ResolveMergePolicy resolves the merge policy from an explicit flag value,
// falling back to FLIGHTDECK_MERGE_POLICY and defaulting to MergePolicyAuto ("auto").
func ResolveMergePolicy(explicit string) (MergePolicy, error) {
	raw := strings.TrimSpace(explicit)
	if raw == "" {
		raw = LookupEnvDual(nil, "FLIGHTDECK_MERGE_POLICY")
	}
	if raw == "" {
		return MergePolicyAuto, nil
	}
	switch strings.ToLower(raw) {
	case string(MergePolicyAuto):
		return MergePolicyAuto, nil
	case string(MergePolicyCIGreen):
		return MergePolicyCIGreen, nil
	case string(MergePolicyHumanApproval):
		return MergePolicyHumanApproval, nil
	default:
		return "", fmt.Errorf("invalid merge policy %q: must be %q, %q, or %q", raw, MergePolicyAuto, MergePolicyCIGreen, MergePolicyHumanApproval)
	}
}

// ResolveSessionEnv returns the trimmed FLIGHTDECK_SESSION value, falling back
// to the deprecated BUILDER_SESSION variable when FLIGHTDECK_SESSION is unset.
func ResolveSessionEnv(getenv func(string) string) string {
	if v := LookupEnvDual(getenv, "FLIGHTDECK_SESSION"); v != "" {
		return v
	}
	return strings.TrimSpace(resolveGetenv(getenv)("BUILDER_SESSION"))
}

// ResolveUpSessionEnv returns the default --session value for `bsq up` / `flightdeck up`.
// When invoked from inside an existing FlightDeck pane (BSQ_ROLE or FLIGHTDECK_ROLE is set),
// it returns "" so nested invocations do not inherit the caller's session.
func ResolveUpSessionEnv(getenv func(string) string) string {
	if LookupEnvDual(getenv, "FLIGHTDECK_ROLE") != "" {
		return ""
	}
	return ResolveSessionEnv(getenv)
}

// ResolveYOLOEnv reports whether BSQ_YOLO or FLIGHTDECK_YOLO is set to a truthy value
// ("1", "true", "yes", or "on", case-insensitive).
func ResolveYOLOEnv(getenv func(string) string) bool {
	switch strings.ToLower(LookupEnvDual(getenv, "FLIGHTDECK_YOLO")) {
	case "1", "true", "yes", "on":
		return true
	default:
		return false
	}
}

// ValidateMergePolicyYOLO rejects combining YOLO mode with non-auto merge policies.
func ValidateMergePolicyYOLO(policy MergePolicy, yolo bool) error {
	if !yolo {
		return nil
	}
	if policy != "" && policy != MergePolicyAuto {
		return fmt.Errorf("cannot combine --yolo (FLIGHTDECK_YOLO=1) with --merge-policy=%s: YOLO mode merges verified PRs immediately with zero escalations (omit --merge-policy or use %q)", policy, MergePolicyAuto)
	}
	return nil
}

// UpRunner abstracts Rex CLI operations for RunUp and RunPromote.
type UpRunner interface {
	ListSessions() ([]RexSessionInfo, error)
	SessionView(session string) (rexViewResponse, error)
	APICall(session, method string, payload []byte) ([]byte, error)
	KillSession(session string) error
}

type rexUpRunner struct{}

func (r *rexUpRunner) ListSessions() ([]RexSessionInfo, error) {
	out, err := exec.Command("rex", "--autostart=false", "ls", "--json").CombinedOutput()
	if err != nil {
		return nil, formatRexCmdErr(err, out)
	}
	var resp struct {
		Sessions []RexSessionInfo `json:"sessions"`
	}
	if err := json.Unmarshal(out, &resp); err != nil {
		return nil, fmt.Errorf("parse rex ls: %w", err)
	}
	return resp.Sessions, nil
}

func (r *rexUpRunner) SessionView(session string) (rexViewResponse, error) {
	out, err := exec.Command("rex", "--autostart=false", "-s", session, "api", "call", "session.view", "{}").CombinedOutput()
	if err != nil {
		return rexViewResponse{}, formatRexCmdErr(err, out)
	}
	var view rexViewResponse
	if err := json.Unmarshal(out, &view); err != nil {
		return rexViewResponse{}, fmt.Errorf("parse session.view: %w", err)
	}
	return view, nil
}

func (r *rexUpRunner) APICall(session, method string, payload []byte) ([]byte, error) {
	args := []string{"--autostart=false"}
	if strings.TrimSpace(session) != "" {
		args = append(args, "-s", session)
	}
	args = append(args, "api", "call", method, "-")
	cmd := exec.Command("rex", args...)
	cmd.Stdin = bytes.NewReader(payload)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return nil, formatRexCmdErr(err, out)
	}
	return out, nil
}

func (r *rexUpRunner) KillSession(session string) error {
	out, err := exec.Command("rex", "--autostart=false", "kill", session).CombinedOutput()
	if err != nil {
		return formatRexCmdErr(err, out)
	}
	return nil
}

// UpOptions configures `flightdeck up`.
type UpOptions struct {
	Session               string
	Project               string
	Role                  string
	PM                    bool
	Standalone            bool
	Force                 bool
	Refresh               bool
	Member                string
	BinaryVersion         string
	Workdir               string
	Repos                 []string
	Backend               Backend
	MergePolicy           MergePolicy
	YOLO                  bool
	CosModel              string
	CtoModel              string
	WorkerModel           string
	TestCmd               string
	BlinktAddr            string
	SelfBin               string
	MaxParallelBuilders   int
	OrgPackDir            string
	Acorn                 string
	RunID                 string
	PortLease             *PortLease
	ScratchRoot           string
	StateDir              string
	HomeDir               string
	Runner                UpRunner
	ResetRunner           ResetRunner
	RepoVisibilityFetcher RepoVisibilityFetcher
	Getenv                func(string) string
	LookPath              func(string) (string, error)
	IsTTY                 func() bool
	Stdin                 io.Reader
	Stdout                io.Writer
	Stderr                io.Writer
	InstallBackend        func(selfBin string, backend Backend) error
	loadedAcorn           *acorn.Acorn
}

// BackendDetectOptions configures ResolveUpBackend for testable backend
// auto-detection during `flightdeck up`.
type BackendDetectOptions struct {
	Explicit string
	Getenv   func(string) string
	LookPath func(string) (string, error)
	IsTTY    func() bool
	Stdin    io.Reader
	Stderr   io.Writer
}

func defaultIsStdinTTY() bool {
	fi, err := os.Stdin.Stat()
	if err != nil {
		return false
	}
	return (fi.Mode() & os.ModeCharDevice) != 0
}

// ResolveUpBackend resolves the agent backend for `flightdeck up`.
// When both Explicit and FLIGHTDECK_BACKEND are empty, it probes PATH for `agy`
// and `claude`:
//   - only `agy` found -> BackendAgy
//   - only `claude` found -> BackendClaude
//   - both found + interactive TTY -> prompts once on Stderr
//   - both found + non-interactive -> BackendAgy
//   - neither found -> friendly 1-line install message + error
func ResolveUpBackend(opts BackendDetectOptions) (Backend, error) {
	getenv := resolveGetenv(opts.Getenv)
	if raw := strings.TrimSpace(opts.Explicit); raw != "" {
		return ResolveBackend(raw)
	}
	if envRaw := LookupEnvDual(getenv, "FLIGHTDECK_BACKEND"); envRaw != "" {
		return ResolveBackend(envRaw)
	}

	lookPath := opts.LookPath
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	isTTY := opts.IsTTY
	if isTTY == nil {
		isTTY = defaultIsStdinTTY
	}
	stdin := opts.Stdin
	if stdin == nil {
		stdin = os.Stdin
	}
	stderr := opts.Stderr
	if stderr == nil {
		stderr = os.Stderr
	}

	_, agyErr := lookPath("agy")
	_, claudeErr := lookPath("claude")
	hasAgy := agyErr == nil
	hasClaude := claudeErr == nil

	switch {
	case hasAgy && !hasClaude:
		return BackendAgy, nil
	case !hasAgy && hasClaude:
		return BackendClaude, nil
	case !hasAgy && !hasClaude:
		return "", errors.New("no supported agent CLI found in PATH: install Google Antigravity (agy) or Claude Code (claude) and re-run bsq up")
	default:
		// Both are installed.
		if !isTTY() {
			return BackendAgy, nil
		}
		fmt.Fprint(stderr, "Choose backend: [1] agy (default)  [2] claude: ")
		reader := bufio.NewReader(stdin)
		line, err := reader.ReadString('\n')
		if err != nil && !errors.Is(err, io.EOF) {
			return "", fmt.Errorf("read backend selection: %w", err)
		}
		choice := strings.ToLower(strings.TrimSpace(line))
		switch choice {
		case "", "1", string(BackendAgy):
			return BackendAgy, nil
		case "2", string(BackendClaude):
			return BackendClaude, nil
		default:
			return "", fmt.Errorf("invalid backend choice %q: enter 1 (agy) or 2 (claude)", choice)
		}
	}
}

// RexInitLuaTip is the single-line tip printed when ~/.config/rex/init.lua
// is missing or does not require("bordersquirrel") (or legacy "flightdeck").
const RexInitLuaTip = `Tip: add require("bordersquirrel") to ~/.config/rex/init.lua and run rex config reload for ctrl+alt+d shortcuts`

// NeedsBackendInstall reports whether FlightDeck hooks, CoS/PM rules, or the
// Rex Lua module are missing for the chosen backend.
func NeedsBackendInstall(home, xdgConfigHome string, backend Backend, stat func(string) (os.FileInfo, error), readFile func(string) ([]byte, error)) bool {
	if strings.TrimSpace(home) == "" {
		return false
	}
	if stat == nil {
		stat = os.Stat
	}
	if readFile == nil {
		readFile = os.ReadFile
	}

	luaPath := filepath.Join(RexConfigDir(home, xdgConfigHome), RexLuaModuleFileName)
	if _, err := stat(luaPath); err != nil {
		return true
	}

	if backend == BackendClaude {
		cosPath := filepath.Join(home, ".claude", "flightdeck-cos.md")
		pmPath := filepath.Join(home, ".claude", "flightdeck-pm.md")
		settingsPath := filepath.Join(home, ".claude", "settings.json")
		if _, err := stat(cosPath); err != nil {
			return true
		}
		if _, err := stat(pmPath); err != nil {
			return true
		}
		data, err := readFile(settingsPath)
		if err != nil || !strings.Contains(string(data), "flightdeck hook") {
			return true
		}
		return false
	}

	cosPath := filepath.Join(home, ".gemini", "config", "rules", "flightdeck-cos.md")
	pmPath := filepath.Join(home, ".gemini", "config", "rules", "flightdeck-pm.md")
	hooksPath := filepath.Join(home, ".gemini", "config", "hooks.json")
	if _, err := stat(cosPath); err != nil {
		return true
	}
	if _, err := stat(pmPath); err != nil {
		return true
	}
	data, err := readFile(hooksPath)
	if err != nil || !strings.Contains(string(data), "rex-osc7501") {
		return true
	}
	return false
}

// CheckRexInitLuaTip checks <RexConfigDir>/init.lua and writes RexInitLuaTip
// to w if the file is missing or does not reference "flightdeck".
func CheckRexInitLuaTip(home, xdgConfigHome string, readFile func(string) ([]byte, error), w io.Writer) {
	if strings.TrimSpace(home) == "" || w == nil {
		return
	}
	if readFile == nil {
		readFile = os.ReadFile
	}
	initPath := filepath.Join(RexConfigDir(home, xdgConfigHome), "init.lua")
	data, err := readFile(initPath)
	text := string(data)
	if err != nil || (!strings.Contains(text, "bordersquirrel") && !strings.Contains(text, "flightdeck")) {
		fmt.Fprintln(w, RexInitLuaTip)
	}
}

const (
	// DefaultSessionPrefix is the canonical Rex session prefix for BorderSquirrel workspaces.
	DefaultSessionPrefix = "BS-"
	// LegacySessionPrefix is the legacy FlightDeck Rex session prefix retained for backwards compatibility.
	LegacySessionPrefix = "FD-"
	// DefaultPMSessionPrefix is the canonical Rex session prefix for BorderSquirrel Pure PM workspaces.
	DefaultPMSessionPrefix = "BS-PM-"
	// LegacyPMSessionPrefix is the legacy FlightDeck Pure PM Rex session prefix retained for backwards compatibility.
	LegacyPMSessionPrefix = "FD-PM-"
)

// IsManagedSessionName reports whether name carries a BorderSquirrel (BS-*) or
// legacy FlightDeck (FD-*) Rex session prefix.
func IsManagedSessionName(name string) bool {
	return strings.HasPrefix(name, DefaultSessionPrefix) || strings.HasPrefix(name, LegacySessionPrefix)
}

// IsPMSessionName reports whether name carries a Pure PM session prefix
// (BS-PM-* or legacy FD-PM-*).
func IsPMSessionName(name string) bool {
	return strings.HasPrefix(name, DefaultPMSessionPrefix) || strings.HasPrefix(name, LegacyPMSessionPrefix)
}

// TrimManagedSessionPrefix strips a leading BS- or FD- prefix from name, if present.
func TrimManagedSessionPrefix(name string) string {
	if strings.HasPrefix(name, DefaultSessionPrefix) {
		return strings.TrimPrefix(name, DefaultSessionPrefix)
	}
	if strings.HasPrefix(name, LegacySessionPrefix) {
		return strings.TrimPrefix(name, LegacySessionPrefix)
	}
	return name
}

// TrimPMSessionPrefix strips a leading BS-PM- or FD-PM- prefix from name and
// reports whether a PM prefix was present.
func TrimPMSessionPrefix(name string) (string, bool) {
	if strings.HasPrefix(name, DefaultPMSessionPrefix) {
		return strings.TrimPrefix(name, DefaultPMSessionPrefix), true
	}
	if strings.HasPrefix(name, LegacyPMSessionPrefix) {
		return strings.TrimPrefix(name, LegacyPMSessionPrefix), true
	}
	return "", false
}

// PMSessionName returns the canonical BS-PM-<project> session name.
func PMSessionName(project string) string {
	return DefaultPMSessionPrefix + project
}

// LegacyPMSessionName returns the legacy FD-PM-<project> session name.
func LegacyPMSessionName(project string) string {
	return LegacyPMSessionPrefix + project
}

// LegacySessionName returns the legacy FD-<name> session name.
func LegacySessionName(name string) string {
	return LegacySessionPrefix + name
}

// IsPMSessionForProject reports whether name matches BS-PM-<project> or FD-PM-<project> (case-insensitive).
func IsPMSessionForProject(name, project string) bool {
	p, ok := TrimPMSessionPrefix(strings.TrimSpace(name))
	if !ok {
		return false
	}
	return strings.EqualFold(p, strings.TrimSpace(project))
}

// ResolveLivePMSession returns the live PM session label for project from
// sessions, preferring BS-PM-<project> and falling back to legacy FD-PM-<project>.
// Returns "" if neither is live.
func ResolveLivePMSession(sessions []RexSessionInfo, project string) string {
	canonical := DerivePMSessionName("", project)
	if hasRexSession(sessions, canonical) {
		return canonical
	}
	legacy := LegacyPMSessionName(strings.TrimPrefix(canonical, DefaultPMSessionPrefix))
	if hasRexSession(sessions, legacy) {
		return legacy
	}
	return ""
}

// ResolveActivePMSession returns the live PM session label for project if
// present (preferring BS-PM-<project>, then legacy FD-PM-<project>), or
// BS-PM-<project> when no PM session is live yet.
func ResolveActivePMSession(sessions []RexSessionInfo, project string) string {
	if live := ResolveLivePMSession(sessions, project); live != "" {
		return live
	}
	return DerivePMSessionName("", project)
}

// DeriveSessionName computes BS-<repo> when session is empty.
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
	return DefaultSessionPrefix + name
}

// rexTerminalFlavor is the Rex block flavor for terminal panes.
const rexTerminalFlavor = "com.superlogical.terminal.shell"

// RexExitOptions configures pane exit behaviour for a Rex terminal block.
type RexExitOptions struct {
	OnCompletion bool `json:"on_completion"`
}

// RexTerminalOptions configures working directory, environment, command, and
// exit behaviour for a Rex terminal block.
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

// RexInitialWindow describes an initial window in a Rex session.create call.
type RexInitialWindow struct {
	WindowLabel string        `json:"window_label,omitempty"`
	Layout      RexLayoutNode `json:"layout"`
}

// RexSessionCreateRequest is the JSON payload for `rex api call session.create -`.
type RexSessionCreateRequest struct {
	Label          string             `json:"label,omitempty"`
	InitialWindows []RexInitialWindow `json:"initial_windows"`
}

// RexNewWindowRequest is the JSON payload for `rex api call session.new_window -`.
type RexNewWindowRequest struct {
	SessionID   string        `json:"session_id"`
	WindowLabel string        `json:"window_label,omitempty"`
	Focus       *bool         `json:"focus,omitempty"`
	Layout      RexLayoutNode `json:"layout"`
}

func deriveRepoWindowName(session string) string {
	trimmed := strings.TrimSpace(session)
	if rest := TrimManagedSessionPrefix(trimmed); rest != "" && rest != trimmed {
		return rest
	}
	if trimmed == "" {
		return "workspace"
	}
	return trimmed
}

func hasRexSession(sessions []RexSessionInfo, label string) bool {
	for _, s := range sessions {
		if s.Label == label {
			return true
		}
	}
	return false
}

// BuildSessionCreateRequest constructs the atomic `session.create` JSON payload
// for the 4-pane FlightDeck workspace:
//
//	Left  (45%): orchestrator (Chief of Staff)
//	Right (55%): agents (50%) / prs (25%) / tests (25%)
func BuildSessionCreateRequest(opts UpOptions, session, absDir, selfBin, cosModel, ctoModel, workerModel, cosRulesPath string, backend Backend, mergePolicy MergePolicy) RexSessionCreateRequest {
	if strings.TrimSpace(string(mergePolicy)) == "" {
		mergePolicy = MergePolicyAuto
	}
	role := strings.TrimSpace(opts.Role)
	if role == "" {
		role = "orchestrator"
	}

	orchEnv := map[string]string{
		"FLIGHTDECK_BACKEND":      string(backend),
		"FLIGHTDECK_SESSION":      session,
		"FLIGHTDECK_ROLE":         role,
		"FLIGHTDECK_MERGE_POLICY": string(mergePolicy),
		"FLIGHTDECK_COS_MODEL":    cosModel,
		"FLIGHTDECK_CTO_MODEL":    ctoModel,
		"FLIGHTDECK_WORKER_MODEL": workerModel,
	}
	if opts.Project != "" {
		orchEnv["FLIGHTDECK_PROJECT"] = opts.Project
	}
	if opts.BlinktAddr != "" {
		orchEnv["BLINKT_ADDR"] = opts.BlinktAddr
	}
	if opts.YOLO {
		orchEnv["BSQ_YOLO"] = "1"
		orchEnv["FLIGHTDECK_YOLO"] = "1"
	}
	if opts.MaxParallelBuilders > 0 {
		orchEnv["FLIGHTDECK_MAX_PARALLEL_BUILDERS"] = strconv.Itoa(opts.MaxParallelBuilders)
	}
	if opts.RunID != "" {
		orchEnv["FLIGHTDECK_RUN_ID"] = opts.RunID
	}
	if orgPackDir := strings.TrimSpace(opts.OrgPackDir); orgPackDir != "" {
		orchEnv[EnvOrgPackDir] = orgPackDir
	}
	var orchCmd []string
	if backend == BackendClaude {
		orchEnv["CLAUDE_CODE_EXPERIMENTAL_AGENT_TEAMS"] = "1"
		orchCmd = BuildClaudeLaunchArgsWithYOLO(cosModel, cosRulesPath, opts.YOLO)
	} else {
		orchCmd = []string{"agy", "--model", cosModel}
		if opts.YOLO {
			orchCmd = append(orchCmd, "--dangerously-skip-permissions")
		}
	}

	agentsCmd := []string{selfBin, "dash", "--session", session, "--backend", string(backend), "--since-now", "--blinkt"}
	if opts.Project != "" {
		agentsCmd = append(agentsCmd, "--project", opts.Project)
	}
	if opts.BlinktAddr != "" {
		agentsCmd = append(agentsCmd, "--blinkt-addr", opts.BlinktAddr)
	}
	if opts.YOLO {
		agentsCmd = append(agentsCmd, "--yolo")
	}

	prsCmd := []string{selfBin, "prs"}
	for _, repo := range opts.Repos {
		if repo != "" {
			prsCmd = append(prsCmd, "--repo", repo)
		}
	}

	testsCmd := []string{selfBin, "tests", "--workdir", absDir}
	var agentsEnv, prsEnv, testsEnv map[string]string
	if opts.TestCmd != "" {
		testsCmd = append(testsCmd, "--cmd", opts.TestCmd)
		testsEnv = map[string]string{"FLIGHTDECK_TEST_CMD": opts.TestCmd}
	}
	if opts.Project != "" {
		agentsEnv = map[string]string{"FLIGHTDECK_PROJECT": opts.Project}
		prsEnv = map[string]string{"FLIGHTDECK_PROJECT": opts.Project}
		if testsEnv == nil {
			testsEnv = map[string]string{}
		}
		testsEnv["FLIGHTDECK_PROJECT"] = opts.Project
	}
	if opts.YOLO {
		if agentsEnv == nil {
			agentsEnv = map[string]string{}
		}
		agentsEnv["BSQ_YOLO"] = "1"
		agentsEnv["FLIGHTDECK_YOLO"] = "1"
		if prsEnv == nil {
			prsEnv = map[string]string{}
		}
		prsEnv["BSQ_YOLO"] = "1"
		prsEnv["FLIGHTDECK_YOLO"] = "1"
		if testsEnv == nil {
			testsEnv = map[string]string{}
		}
		testsEnv["BSQ_YOLO"] = "1"
		testsEnv["FLIGHTDECK_YOLO"] = "1"
	}
	if opts.PortLease != nil {
		for k, v := range PortLeaseEnvMap(*opts.PortLease, opts.ScratchRoot) {
			orchEnv[k] = v
			if testsEnv == nil {
				testsEnv = map[string]string{}
			}
			testsEnv[k] = v
		}
	}
	if acornName := ResolveAcorn(opts.Acorn, absDir, opts.Getenv); acornName != "" {
		ac := opts.loadedAcorn
		if ac == nil {
			var xdgConfigHome string
			if opts.Getenv != nil {
				xdgConfigHome = opts.Getenv("XDG_CONFIG_HOME")
			}
			ac, _ = acorn.Load(acornName, acorn.LoadOptions{
				OrgPackDir:    opts.OrgPackDir,
				XDGConfigHome: xdgConfigHome,
				HomeDir:       opts.HomeDir,
				Getenv:        opts.Getenv,
			})
		}
		orchEnv[EnvAcorn] = acornName
		if agentsEnv == nil {
			agentsEnv = map[string]string{}
		}
		agentsEnv[EnvAcorn] = acornName
		if ac != nil {
			if len(ac.Manifest.Runtime.WatchdogActiveProcs) > 0 {
				baseProcs := ResolveStringConfig("", absDir, EnvWatchdogActiveProcs, DefaultWatchdogActiveProcs, opts.Getenv)
				mergedProcs := mergeWatchdogActiveProcs(baseProcs, ac.Manifest.Runtime.WatchdogActiveProcs)
				if mergedProcs != "" {
					orchEnv["BSQ_WATCHDOG_ACTIVE_PROCS"] = mergedProcs
					orchEnv[EnvWatchdogActiveProcs] = mergedProcs
					agentsEnv["BSQ_WATCHDOG_ACTIVE_PROCS"] = mergedProcs
					agentsEnv[EnvWatchdogActiveProcs] = mergedProcs
				}
			}
			if opts.PortLease != nil {
				orchEnv["BSQ_PORT_HTTP"] = strconv.Itoa(opts.PortLease.BasePort + 0)
			}
		}
	}

	return RexSessionCreateRequest{
		Label: session,
		InitialWindows: []RexInitialWindow{
			{
				WindowLabel: session,
				Layout: RexLayoutNode{
					Split: &RexSplitSpec{
						Direction: "horizontal",
						Ratio:     0.45,
						Before: &RexLayoutNode{
							Block: &RexBlockSpec{
								Flavor: rexTerminalFlavor,
								Label:  "orchestrator",
								Options: RexTerminalOptions{
									Cwd:     absDir,
									Command: orchCmd,
									Env:     orchEnv,
								},
							},
						},
						After: &RexLayoutNode{
							Split: &RexSplitSpec{
								Direction: "vertical",
								Ratio:     0.5,
								Before: &RexLayoutNode{
									Block: &RexBlockSpec{
										Flavor: rexTerminalFlavor,
										Label:  "agents",
										Options: RexTerminalOptions{
											Cwd:     absDir,
											Command: agentsCmd,
											Env:     agentsEnv,
										},
									},
								},
								After: &RexLayoutNode{
									Split: &RexSplitSpec{
										Direction: "vertical",
										Ratio:     0.5,
										Before: &RexLayoutNode{
											Block: &RexBlockSpec{
												Flavor: rexTerminalFlavor,
												Label:  "prs",
												Options: RexTerminalOptions{
													Cwd:     absDir,
													Command: prsCmd,
													Env:     prsEnv,
												},
											},
										},
										After: &RexLayoutNode{
											Block: &RexBlockSpec{
												Flavor: rexTerminalFlavor,
												Label:  "tests",
												Options: RexTerminalOptions{
													Cwd:     absDir,
													Command: testsCmd,
													Env:     testsEnv,
												},
											},
										},
									},
								},
							},
						},
					},
				},
			},
		},
	}
}

// RunUp idempotently launches the 4-pane Chief of Staff Rex workspace:
//
//	Left  (45%): orchestrator (Chief of Staff, Neon)
//	Right (55%): agents (50%, flightdeck dash) / prs (25%, flightdeck prs) / tests (25%, flightdeck tests)
func RunUp(opts UpOptions) error {
	getenv := resolveGetenv(opts.Getenv)
	stdout := opts.Stdout
	if stdout == nil {
		stdout = os.Stdout
	}
	if strings.TrimSpace(opts.Member) != "" {
		if opts.Standalone {
			return errors.New("cannot combine --member with --standalone")
		}
		opts.PM = true
	}
	if err := ValidateProjectName(opts.Project); err != nil {
		return err
	}

	absDir, err := filepath.Abs(opts.Workdir)
	if err != nil {
		return err
	}
	if info, err := os.Stat(absDir); err != nil || !info.IsDir() {
		return fmt.Errorf("working directory does not exist: %s", absDir)
	}

	if opts.PM {
		if strings.TrimSpace(opts.Project) == "" {
			resolvedProj, err := ResolveProject("", absDir, getenv)
			if err != nil {
				return err
			}
			opts.Project = resolvedProj
		}
		if strings.TrimSpace(opts.Project) == "" {
			opts.Project = DeriveDefaultProjectName(absDir)
		}
		opts.Role = "pm"
	}

	opts = applyProjectEnvDefaults(opts, absDir, getenv)
	mergePolicy, err := ResolveMergePolicy(string(opts.MergePolicy))
	if err != nil {
		return err
	}
	if err := ValidateMergePolicyYOLO(mergePolicy, opts.YOLO); err != nil {
		return err
	}
	opts.MergePolicy = mergePolicy

	var roster TeamRoster
	var summonedMember TeamMember
	if opts.PM {
		roster, err = LoadTeamRoster(TeamLoadOptions{
			Project:    opts.Project,
			Workdir:    absDir,
			OrgPackDir: opts.OrgPackDir,
			HomeDir:    opts.HomeDir,
			Getenv:     getenv,
		})
		if err != nil {
			return err
		}
		if strings.TrimSpace(opts.Member) != "" {
			summonedMember, _, err = PlanMemberSummon(roster, opts.Member, nil)
			if err != nil {
				return err
			}
		}
	}

	backend, err := ResolveUpBackend(BackendDetectOptions{
		Explicit: string(opts.Backend),
		Getenv:   getenv,
		LookPath: opts.LookPath,
		IsTTY:    opts.IsTTY,
		Stdin:    opts.Stdin,
		Stderr:   opts.Stderr,
	})
	if err != nil {
		return err
	}
	if opts.Runner == nil {
		if _, err := exec.LookPath("rex"); err != nil {
			return fmt.Errorf("required binary %q not found in PATH", "rex")
		}
		if backend == BackendClaude {
			if opts.PM {
				if _, err := exec.LookPath("claude"); err != nil {
					return fmt.Errorf("required binary %q not found in PATH: %w", "claude", err)
				}
			} else if err := CheckClaudeAgentTeams(nil, nil); err != nil {
				return err
			}
		} else {
			if _, err := exec.LookPath("agy"); err != nil {
				return fmt.Errorf("required binary %q not found in PATH", "agy")
			}
		}
	}

	runner := opts.Runner
	if runner == nil {
		runner = &rexUpRunner{}
	}
	stateDir := strings.TrimSpace(opts.StateDir)
	if stateDir == "" {
		stateDir = SessionMetaDir()
	}
	selfBin := opts.SelfBin
	if selfBin == "" {
		if exe, err := os.Executable(); err == nil {
			selfBin = exe
		} else {
			selfBin = "flightdeck"
		}
	}
	opts.MaxParallelBuilders = int(ResolveMaxParallelBuilders(int64(opts.MaxParallelBuilders), absDir, opts.YOLO, getenv))

	var session string
	if opts.PM {
		session = DerivePMSessionName(opts.Session, opts.Project)
	} else {
		session = DeriveSessionName(opts.Session, absDir, opts.Repos)
	}

	sessions, _ := runner.ListSessions()
	standalone := opts.Standalone || ResolveBoolConfig(nil, absDir, EnvUpStandalone, DefaultUpStandalone, getenv)

	var (
		pmSession  string
		pmView     rexViewResponse
		useNewTab  bool
		windowName string
	)
	if !opts.PM && !standalone && strings.TrimSpace(opts.Project) != "" {
		pmSession = ResolveLivePMSession(sessions, opts.Project)
		if pmSession != "" {
			view, viewErr := runner.SessionView(pmSession)
			if viewErr == nil && view.SessionID != "" {
				windowName = deriveRepoWindowName(session)
				for _, w := range view.Windows {
					if w.Label == windowName {
						focusPayload, _ := json.Marshal(map[string]string{
							"session_id": view.SessionID,
							"window_id":  w.WindowID,
						})
						_, _ = runner.APICall(pmSession, "session.focus_window", focusPayload)
						fmt.Printf("Tab %q (%s) already exists in PM session %q; focused.\n", windowName, w.WindowID, pmSession)
						return nil
					}
				}
				if hasRexSession(sessions, session) {
					fmt.Printf("Rex session %q already exists (promote it into %q with: flightdeck promote --project %s --session %s).\n", session, pmSession, opts.Project, session)
					return nil
				}
				pmView = view
				useNewTab = true
			}
		}
	}

	if opts.PM && hasRexSession(sessions, session) {
		return reconcileLivePMSession(opts, session, absDir, selfBin, stateDir, backend, roster, summonedMember, runner, stdout, getenv)
	}

	if !useNewTab && hasRexSession(sessions, session) {
		metaMap := ReadSessionMetaDir(stateDir)
		existingMeta, hasMeta := metaMap[session]
		versionChanged := hasMeta && existingMeta.BinaryVersion != "" && opts.BinaryVersion != "" && existingMeta.BinaryVersion != opts.BinaryVersion
		if opts.Refresh || versionChanged {
			view, viewErr := runner.SessionView(session)
			if viewErr != nil || view.SessionID == "" {
				return fmt.Errorf("inspect live session %q for refresh: %w", session, viewErr)
			}
			refreshed, err := refreshNonAgentPanes(view, session, absDir, TeamRoster{}, metaMap, opts, stateDir, selfBin, getenv)
			if err != nil {
				return err
			}
			if opts.BinaryVersion != "" {
				if !hasMeta {
					existingMeta = SessionMeta{
						Session:   session,
						Project:   opts.Project,
						Role:      "orchestrator",
						Workspace: absDir,
					}
				}
				existingMeta.BinaryVersion = opts.BinaryVersion
				existingMeta.UpdatedAt = time.Now().UTC()
				_ = writeSessionMetaToDir(stateDir, existingMeta)
			}
			_, _ = fmt.Fprintf(stdout, "Refreshed %d non-agent pane(s) in session %q.\n", refreshed, session)
			return nil
		}
		fmt.Printf("Rex session %q already exists. Attach in Rex or kill it with: rex kill %s\n", session, session)
		return nil
	}

	if opts.PM {
		if err := CheckSinglePMGuardrail(opts.Project, opts.Force, FleetOptions{Project: opts.Project, StateDir: stateDir, LocalOnly: opts.Runner != nil}, os.Stderr); err != nil {
			return err
		}
	}

	defCos, defCto, defWorker := DefaultModelsForBackend(backend)
	cosModel := opts.CosModel
	if cosModel == "" {
		cosModel = defCos
	}
	ctoModel := opts.CtoModel
	if ctoModel == "" {
		ctoModel = defCto
	}
	workerModel := opts.WorkerModel
	if workerModel == "" {
		workerModel = defWorker
	}

	maxParallelBuilders := opts.MaxParallelBuilders

	opts.OrgPackDir = ResolveOrgPackDir(opts.OrgPackDir, absDir, getenv)
	if opts.OrgPackDir != "" {
		if _, err := SyncOrgPackSkills(opts.OrgPackDir, absDir); err != nil {
			return err
		}
	}

	home := strings.TrimSpace(opts.HomeDir)
	if home == "" {
		home, _ = os.UserHomeDir()
	}
	xdgConfigHome := getenv("XDG_CONFIG_HOME")

	opts.Acorn = ResolveAcorn(opts.Acorn, absDir, getenv)
	if opts.Acorn != "" {
		ac, err := acorn.Load(opts.Acorn, acorn.LoadOptions{
			OrgPackDir:    opts.OrgPackDir,
			XDGConfigHome: xdgConfigHome,
			HomeDir:       home,
			Getenv:        getenv,
		})
		if err != nil {
			return fmt.Errorf("load acorn %q: %w", opts.Acorn, err)
		}
		cacheRoot := filepath.Join(stateDir, "acorns-cache")
		if strings.TrimSpace(opts.StateDir) == "" {
			cacheRoot = ResolveStateFile(getenv, "acorns-cache")
		}
		if _, err := acorn.SyncSkills(ac, absDir, cacheRoot); err != nil {
			return fmt.Errorf("sync acorn skills %q: %w", opts.Acorn, err)
		}
		opts.loadedAcorn = ac
	}

	if !opts.PM {
		if recRes, recErr := ReconcileStartup(StartupReconcileOptions{
			Session:     session,
			Workdir:     absDir,
			ScratchRoot: opts.ScratchRoot,
			StateDir:    stateDir,
			Getenv:      getenv,
		}); recErr == nil && recRes.LeaseOK {
			leaseCopy := recRes.Lease
			opts.PortLease = &leaseCopy
			if recRes.ScratchRoot != "" {
				opts.ScratchRoot = recRes.ScratchRoot
			}
		}
	}

	if NeedsBackendInstall(home, xdgConfigHome, backend, nil, nil) {
		if opts.InstallBackend != nil {
			if err := opts.InstallBackend(selfBin, backend); err != nil {
				return fmt.Errorf("auto-install %s backend: %w", backend, err)
			}
		} else {
			if err := runInstallBackendWithHome(selfBin, backend, home, xdgConfigHome, stdout); err != nil {
				return fmt.Errorf("auto-install %s backend: %w", backend, err)
			}
		}
	}
	CheckRexInitLuaTip(home, xdgConfigHome, nil, stdout)

	// Atomically create the session (or tab) layout via Rex RPC.
	var req RexSessionCreateRequest
	if opts.PM {
		var pmRulesPath string
		if backend == BackendClaude {
			if home == "" {
				return errors.New("empty home directory")
			}
			pmRulesPath, err = EnsureClaudePMRules(home)
			if err != nil {
				return fmt.Errorf("write Claude PM rules: %w", err)
			}
		} else if home != "" {
			_, _ = EnsurePMRules(home)
		}
		req = BuildPMSessionCreateRequest(opts, session, absDir, selfBin, cosModel, pmRulesPath, backend)
		pmRepos := DetectProjectRepos(opts.Project, append(append([]string(nil), opts.Repos...), readConfiguredRepos(absDir, nil)...), FleetOptions{StateDir: opts.StateDir})
		if len(pmRepos) >= 2 {
			fetcher := opts.RepoVisibilityFetcher
			if fetcher == nil {
				fetcher = DefaultRepoVisibilityFetcher(absDir)
			}
			visCtx, visCancel := context.WithTimeout(context.Background(), 3*time.Second)
			visReport := CheckMixedRepoVisibility(visCtx, pmRepos, fetcher)
			visCancel()
			if warn := FormatMixedVisibilityWarning(opts.Project, visReport); warn != "" {
				_, _ = fmt.Fprintln(stdout, "WARNING:", warn)
			}
		}
	} else {
		var cosRulesPath string
		if backend == BackendClaude {
			if home == "" {
				return errors.New("empty home directory")
			}
			cosRulesPath, err = EnsureClaudeCosRules(home)
			if err != nil {
				return fmt.Errorf("write Claude CoS rules: %w", err)
			}
		} else if home != "" {
			_, _ = EnsureCosRules(home)
		}
		req = BuildSessionCreateRequest(opts, session, absDir, selfBin, cosModel, ctoModel, workerModel, cosRulesPath, backend, mergePolicy)
	}

	repos := opts.Repos
	if len(repos) == 0 {
		repos = DetectRepos(nil)
	}
	role := strings.TrimSpace(opts.Role)
	if role == "" {
		role = "orchestrator"
	}

	if useNewTab {
		focusTrue := true
		newWinReq := RexNewWindowRequest{
			SessionID:   pmView.SessionID,
			WindowLabel: windowName,
			Focus:       &focusTrue,
			Layout:      req.InitialWindows[0].Layout,
		}
		payload, err := json.Marshal(newWinReq)
		if err != nil {
			return fmt.Errorf("marshal session.new_window request: %w", err)
		}
		out, err := runner.APICall(pmSession, "session.new_window", payload)
		if err != nil {
			return fmt.Errorf("rex session.new_window failed: %w", err)
		}
		var newWinResp struct {
			WindowID string `json:"window_id"`
		}
		if err := json.Unmarshal(out, &newWinResp); err != nil || newWinResp.WindowID == "" {
			return fmt.Errorf("failed to parse rex session.new_window output: %s", string(out))
		}
		_ = writeSessionMetaToDir(stateDir, SessionMeta{
			Session:             session,
			ParentSession:       pmSession,
			WindowID:            newWinResp.WindowID,
			WindowName:          windowName,
			Project:             opts.Project,
			Role:                role,
			Workspace:           absDir,
			Repos:               repos,
			Backend:             string(backend),
			Yolo:                opts.YOLO,
			CosModel:            cosModel,
			CtoModel:            ctoModel,
			WorkerModel:         workerModel,
			MergePolicy:         string(mergePolicy),
			MaxParallelBuilders: maxParallelBuilders,
			BinaryVersion:       opts.BinaryVersion,
			UpdatedAt:           time.Now().UTC(),
		})
		fmt.Printf("Tab %q (%s) added to PM session %q (%s): [orchestrator | agents / prs / tests]\n", windowName, newWinResp.WindowID, pmSession, pmView.SessionID)
		return nil
	}

	payload, err := json.Marshal(req)
	if err != nil {
		return fmt.Errorf("marshal session.create request: %w", err)
	}

	out, err := runner.APICall("", "session.create", payload)
	if err != nil {
		return fmt.Errorf("rex session.create failed: %w", err)
	}
	var createResp struct {
		SessionID string `json:"session_id"`
	}
	if err := json.Unmarshal(out, &createResp); err != nil || createResp.SessionID == "" {
		return fmt.Errorf("failed to parse rex session.create output: %s", string(out))
	}
	sid := createResp.SessionID

	_ = writeSessionMetaToDir(stateDir, SessionMeta{
		Session:             session,
		Project:             opts.Project,
		Role:                role,
		Workspace:           absDir,
		Repos:               repos,
		Backend:             string(backend),
		Yolo:                opts.YOLO,
		CosModel:            cosModel,
		CtoModel:            ctoModel,
		WorkerModel:         workerModel,
		MergePolicy:         string(mergePolicy),
		MaxParallelBuilders: maxParallelBuilders,
		BinaryVersion:       opts.BinaryVersion,
		UpdatedAt:           time.Now().UTC(),
	})

	if opts.PM {
		fmt.Printf("PM session %q (%s) ready for project %q: [orchestrator (pm) | fleet / prs]\n", session, sid, opts.Project)
		pmView := rexViewResponse{SessionID: sid}
		if strings.TrimSpace(opts.Member) != "" {
			if err := createTeamTab(summonedMember, opts, session, pmView, selfBin, stateDir, backend, runner, true, getenv); err != nil {
				return err
			}
			_, _ = fmt.Fprintf(stdout, "Member tab %q added to PM session %q.\n", summonedMember.Name, session)
		} else if len(roster.Members) > 0 {
			plan := PlanTabReconciliation(roster, nil)
			for _, m := range plan.ToCreate {
				if err := createTeamTab(m, opts, session, pmView, selfBin, stateDir, backend, runner, false, getenv); err != nil {
					return err
				}
			}
			if len(plan.ToCreate) > 0 {
				_, _ = fmt.Fprintf(stdout, "PM session %q started %d team tab(s).\n", session, len(plan.ToCreate))
			}
		}
	} else {
		fmt.Printf("Session %q (%s) ready: [orchestrator | agents / prs / tests]\n", session, sid)
	}
	return nil
}

func applyProjectEnvDefaults(opts UpOptions, absDir string, getenv func(string) string) UpOptions {
	projectEnvPath := ResolveProjectEnvPath(opts.Project, opts.HomeDir, getenv)
	fallback := func(explicit, envKey string) string {
		if v := strings.TrimSpace(explicit); v != "" {
			return v
		}
		if v := LookupEnvDual(getenv, envKey); v != "" {
			return v
		}
		if v := ReadEnvKeyDual(absDir, envKey); v != "" {
			return v
		}
		if projectEnvPath != "" {
			if v := ReadEnvFileKeyDual(projectEnvPath, envKey); v != "" {
				return v
			}
		}
		return ""
	}

	opts.CosModel = fallback(opts.CosModel, "BSQ_COS_MODEL")
	opts.CtoModel = fallback(opts.CtoModel, "BSQ_CTO_MODEL")
	opts.WorkerModel = fallback(opts.WorkerModel, "BSQ_WORKER_MODEL")
	opts.OrgPackDir = ResolveOrgPackDir(opts.OrgPackDir, absDir, getenv)
	if opts.OrgPackDir == "" && projectEnvPath != "" {
		if v := ReadEnvFileKeyDual(projectEnvPath, EnvOrgPackDir); v != "" {
			home := resolveTeamHomeDir(opts.HomeDir)
			opts.OrgPackDir = resolveTeamMemberDir(v, absDir, home)
		}
	}
	if opts.Backend == "" {
		if v := fallback("", "BSQ_BACKEND"); v != "" {
			if b, err := ResolveBackend(v); err == nil {
				opts.Backend = b
			}
		}
	}
	if opts.MergePolicy == "" {
		if v := fallback("", "BSQ_MERGE_POLICY"); v != "" {
			if mp, err := ResolveMergePolicy(v); err == nil {
				opts.MergePolicy = mp
			}
		}
	}
	if !opts.YOLO && LookupEnvDual(getenv, "FLIGHTDECK_YOLO") == "" {
		rawYOLO := ReadEnvKeyDual(absDir, "BSQ_YOLO")
		if rawYOLO == "" && projectEnvPath != "" {
			rawYOLO = ReadEnvFileKeyDual(projectEnvPath, "BSQ_YOLO")
		}
		switch strings.ToLower(strings.TrimSpace(rawYOLO)) {
		case "1", "true", "yes", "on":
			opts.YOLO = true
		}
	}
	return opts
}

func reconcileLivePMSession(
	opts UpOptions,
	pmSession, absDir, selfBin, stateDir string,
	parentBackend Backend,
	roster TeamRoster,
	summonedMember TeamMember,
	runner UpRunner,
	stdout io.Writer,
	getenv func(string) string,
) error {
	view, viewErr := runner.SessionView(pmSession)
	if viewErr != nil || view.SessionID == "" {
		if strings.TrimSpace(opts.Member) != "" || opts.Refresh {
			return fmt.Errorf("inspect live PM session %q: %w", pmSession, viewErr)
		}
		fmt.Printf("PM session %q already exists. Attach in Rex or kill it with: rex kill %s\n", pmSession, pmSession)
		return nil
	}

	liveLabels := liveWindowLabelsFromView(view)
	metaMap := ReadSessionMetaDir(stateDir)
	existingMeta, hasMeta := metaMap[pmSession]
	versionChanged := hasMeta && existingMeta.BinaryVersion != "" && opts.BinaryVersion != "" && existingMeta.BinaryVersion != opts.BinaryVersion

	if strings.TrimSpace(opts.Member) != "" {
		member, alreadyLive, err := PlanMemberSummon(roster, opts.Member, liveLabels)
		if err != nil {
			return err
		}
		if alreadyLive {
			for _, w := range view.Windows {
				if strings.EqualFold(strings.TrimSpace(w.Label), strings.TrimSpace(member.Name)) && w.WindowID != "" {
					focusPayload, _ := json.Marshal(map[string]string{
						"session_id": view.SessionID,
						"window_id":  w.WindowID,
					})
					_, _ = runner.APICall(pmSession, "session.focus_window", focusPayload)
					break
				}
			}
			_, _ = fmt.Fprintf(stdout, "Member tab %q is already live in PM session %q; focused.\n", member.Name, pmSession)
		} else {
			if err := createTeamTab(member, opts, pmSession, view, selfBin, stateDir, parentBackend, runner, true, getenv); err != nil {
				return err
			}
			_, _ = fmt.Fprintf(stdout, "Member tab %q added to PM session %q.\n", member.Name, pmSession)
		}
	} else {
		plan := PlanTabReconciliation(roster, liveLabels)
		for _, m := range plan.ToCreate {
			if err := createTeamTab(m, opts, pmSession, view, selfBin, stateDir, parentBackend, runner, false, getenv); err != nil {
				return err
			}
		}
		_, _ = fmt.Fprintf(stdout, "PM session %q reconciled: %d tab(s) kept, %d tab(s) restored.\n", pmSession, len(plan.Kept), len(plan.ToCreate))
	}

	if opts.Refresh || versionChanged {
		refreshed, err := refreshNonAgentPanes(view, pmSession, absDir, roster, metaMap, opts, stateDir, selfBin, getenv)
		if err != nil {
			return err
		}
		_, _ = fmt.Fprintf(stdout, "Refreshed %d non-agent pane(s) in PM session %q.\n", refreshed, pmSession)
	}

	if opts.BinaryVersion != "" && (opts.Refresh || versionChanged || (hasMeta && existingMeta.BinaryVersion == "")) {
		if !hasMeta {
			existingMeta = SessionMeta{
				Session:   pmSession,
				Project:   opts.Project,
				Role:      "pm",
				Workspace: absDir,
			}
		}
		existingMeta.BinaryVersion = opts.BinaryVersion
		existingMeta.UpdatedAt = time.Now().UTC()
		_ = writeSessionMetaToDir(stateDir, existingMeta)
	}
	return nil
}

func createTeamTab(
	member TeamMember,
	parentOpts UpOptions,
	pmSession string,
	pmView rexViewResponse,
	selfBin, stateDir string,
	parentBackend Backend,
	runner UpRunner,
	focus bool,
	getenv func(string) string,
) error {
	tabOpts := parentOpts
	tabOpts.PM = false
	tabOpts.Role = "orchestrator"
	tabOpts.Workdir = member.Dir
	tabOpts.Acorn = member.Acorn
	tabOpts.loadedAcorn = nil
	if member.CosModel != "" {
		tabOpts.CosModel = member.CosModel
	}
	if member.CtoModel != "" {
		tabOpts.CtoModel = member.CtoModel
	}
	if member.WorkerModel != "" {
		tabOpts.WorkerModel = member.WorkerModel
	}
	if member.Backend != "" {
		tabOpts.Backend = member.Backend
	}
	if member.YOLO != nil {
		tabOpts.YOLO = *member.YOLO
	}
	if member.MergePolicy != "" {
		tabOpts.MergePolicy = member.MergePolicy
	}
	if member.TestCmd != "" {
		tabOpts.TestCmd = member.TestCmd
	}

	tabMergePolicy, err := ResolveMergePolicy(string(tabOpts.MergePolicy))
	if err != nil {
		return err
	}
	if err := ValidateMergePolicyYOLO(tabMergePolicy, tabOpts.YOLO); err != nil {
		return fmt.Errorf("team member %q: %w", member.Name, err)
	}

	tabBackend := parentBackend
	if tabOpts.Backend != "" {
		tabBackend = tabOpts.Backend
	}
	defCos, defCto, defWorker := DefaultModelsForBackend(tabBackend)
	cosModel := tabOpts.CosModel
	if cosModel == "" {
		cosModel = defCos
	}
	ctoModel := tabOpts.CtoModel
	if ctoModel == "" {
		ctoModel = defCto
	}
	workerModel := tabOpts.WorkerModel
	if workerModel == "" {
		workerModel = defWorker
	}

	home := resolveTeamHomeDir(tabOpts.HomeDir)
	xdgConfigHome := getenv("XDG_CONFIG_HOME")
	if tabOpts.OrgPackDir != "" {
		if _, err := SyncOrgPackSkills(tabOpts.OrgPackDir, member.Dir); err != nil {
			return err
		}
	}
	tabOpts.Acorn = ResolveAcorn(tabOpts.Acorn, member.Dir, getenv)
	if tabOpts.Acorn != "" {
		ac, err := acorn.Load(tabOpts.Acorn, acorn.LoadOptions{
			OrgPackDir:    tabOpts.OrgPackDir,
			XDGConfigHome: xdgConfigHome,
			HomeDir:       home,
			Getenv:        getenv,
		})
		if err != nil {
			return fmt.Errorf("team member %q: load acorn %q: %w", member.Name, tabOpts.Acorn, err)
		}
		cacheRoot := filepath.Join(stateDir, "acorns-cache")
		if strings.TrimSpace(tabOpts.StateDir) == "" {
			cacheRoot = ResolveStateFile(getenv, "acorns-cache")
		}
		if _, err := acorn.SyncSkills(ac, member.Dir, cacheRoot); err != nil {
			return fmt.Errorf("team member %q: sync acorn skills %q: %w", member.Name, tabOpts.Acorn, err)
		}
		tabOpts.loadedAcorn = ac
	}

	tabSession := strings.TrimSpace(member.Name)
	if !IsManagedSessionName(tabSession) {
		tabSession = DefaultSessionPrefix + tabSession
	}
	if recRes, recErr := ReconcileStartup(StartupReconcileOptions{
		Session:     tabSession,
		Workdir:     member.Dir,
		ScratchRoot: tabOpts.ScratchRoot,
		StateDir:    stateDir,
		Getenv:      getenv,
	}); recErr == nil && recRes.LeaseOK {
		leaseCopy := recRes.Lease
		tabOpts.PortLease = &leaseCopy
		if recRes.ScratchRoot != "" {
			tabOpts.ScratchRoot = recRes.ScratchRoot
		}
	}

	var cosRulesPath string
	if tabBackend == BackendClaude {
		if home == "" {
			return errors.New("empty home directory")
		}
		cosRulesPath, err = EnsureClaudeCosRules(home)
		if err != nil {
			return fmt.Errorf("write Claude CoS rules: %w", err)
		}
	} else if home != "" {
		_, _ = EnsureCosRules(home)
	}

	req := BuildSessionCreateRequest(tabOpts, tabSession, member.Dir, selfBin, cosModel, ctoModel, workerModel, cosRulesPath, tabBackend, tabMergePolicy)
	newWinReq := RexNewWindowRequest{
		SessionID:   pmView.SessionID,
		WindowLabel: member.Name,
		Focus:       &focus,
		Layout:      req.InitialWindows[0].Layout,
	}
	payload, err := json.Marshal(newWinReq)
	if err != nil {
		return fmt.Errorf("marshal session.new_window request for %q: %w", member.Name, err)
	}
	out, err := runner.APICall(pmSession, "session.new_window", payload)
	if err != nil {
		return fmt.Errorf("rex session.new_window for %q failed: %w", member.Name, err)
	}
	var newWinResp struct {
		WindowID string `json:"window_id"`
	}
	if err := json.Unmarshal(out, &newWinResp); err != nil || newWinResp.WindowID == "" {
		return fmt.Errorf("failed to parse rex session.new_window output for %q: %s", member.Name, string(out))
	}

	_ = writeSessionMetaToDir(stateDir, SessionMeta{
		Session:             tabSession,
		ParentSession:       pmSession,
		WindowID:            newWinResp.WindowID,
		WindowName:          member.Name,
		Project:             parentOpts.Project,
		Role:                "orchestrator",
		Workspace:           member.Dir,
		Repos:               tabOpts.Repos,
		Backend:             string(tabBackend),
		Yolo:                tabOpts.YOLO,
		CosModel:            cosModel,
		CtoModel:            ctoModel,
		WorkerModel:         workerModel,
		MergePolicy:         string(tabMergePolicy),
		MaxParallelBuilders: tabOpts.MaxParallelBuilders,
		BinaryVersion:       parentOpts.BinaryVersion,
		UpdatedAt:           time.Now().UTC(),
	})
	return nil
}

func refreshNonAgentPanes(
	view rexViewResponse,
	session, defaultWorkdir string,
	roster TeamRoster,
	metaMap map[string]SessionMeta,
	opts UpOptions,
	stateDir, selfBin string,
	getenv func(string) string,
) (int, error) {
	targets := PlanNonAgentPaneRefresh(view)
	resetRunner := opts.ResetRunner
	if resetRunner == nil {
		resetRunner = &rexResetRunner{}
	}
	refreshed := 0
	for _, target := range targets {
		if !IsRefreshablePane(target.PaneLabel) || strings.EqualFold(strings.TrimSpace(target.PaneLabel), "orchestrator") {
			continue
		}
		winWorkdir := resolveTabWindowWorkdir(session, target, defaultWorkdir, roster, metaMap)
		if err := RunReset(ResetOptions{
			Session:      session,
			Window:       target.WindowID,
			Block:        target.PaneLabel,
			StateDir:     stateDir,
			HomeDir:      opts.HomeDir,
			SelfBin:      selfBin,
			Workdir:      winWorkdir,
			Runner:       resetRunner,
			SkipBriefing: true,
			SkipReap:     true,
			Getenv:       getenv,
		}); err != nil {
			return refreshed, fmt.Errorf("refresh pane %q in window %q: %w", target.PaneLabel, target.WindowLabel, err)
		}
		refreshed++
	}
	return refreshed, nil
}

func resolveTabWindowWorkdir(session string, target PaneRefreshTarget, defaultWorkdir string, roster TeamRoster, metaMap map[string]SessionMeta) string {
	for _, cand := range metaMap {
		if cand.ParentSession != session {
			continue
		}
		if (target.WindowID != "" && cand.WindowID == target.WindowID) || (target.WindowLabel != "" && cand.WindowName == target.WindowLabel) {
			if strings.TrimSpace(cand.Workspace) != "" {
				return cand.Workspace
			}
		}
	}
	if m, ok := roster.LookupMember(target.WindowLabel); ok && strings.TrimSpace(m.Dir) != "" {
		return m.Dir
	}
	return defaultWorkdir
}

func liveWindowLabelsFromView(view rexViewResponse) []string {
	labels := make([]string, 0, len(view.Windows))
	for _, w := range view.Windows {
		if trimmed := strings.TrimSpace(w.Label); trimmed != "" {
			labels = append(labels, trimmed)
		}
	}
	return labels
}

// StartupReconcileOptions configures ReconcileStartup for RunUp and tests.
type StartupReconcileOptions struct {
	Session        string
	Workdir        string
	StateDir       string
	ScratchRoot    string
	ProtectedPGIDs []int
	Getenv         func(string) string
	Now            func() time.Time
	ListRexPanes   func(session string) ([]string, error)
	ListWorktrees  func(workdir string) ([]string, error)
	ListOpenPRs    func(workdir string, timeout time.Duration) ([]int, error)
	PortOptions    *PortLeaseOptions
}

// StartupReconcileResult summarises the ledger, runtime reconciliation, orphan
// lease reaping, and fresh port-block allocation performed by ReconcileStartup.
type StartupReconcileResult struct {
	LedgerDir   string
	State       ledger.SnapshotState
	Report      ledger.ReconcileReport
	ReapedSlots []int
	Lease       PortLease
	LeaseOK     bool
	EnvFilePath string
	ScratchRoot string
}

// ReconcileStartup performs RFC-001 startup reconciliation for a workspace:
//  1. Excludes `<workdir>/.flightdeck/` via `git rev-parse --git-path info/exclude`.
//  2. Opens `internal/ledger` Store, replays snapshot+JSONL, and appends EventSessionStarted.
//  3. Cross-checks live Rex panes, git worktrees, and open GitHub PRs via ledger.Reconcile.
//  4. Reaps stale PortLeases (missing worktree or dead PGID, guarding protected PGIDs),
//     acquires a fresh PortLease, and writes `<workdir>/.env.flightdeck`.
func ReconcileStartup(opts StartupReconcileOptions) (StartupReconcileResult, error) {
	var res StartupReconcileResult

	workdir := strings.TrimSpace(opts.Workdir)
	if workdir == "" {
		return res, errors.New("reconcile startup: workdir must not be empty")
	}
	absDir, err := filepath.Abs(workdir)
	if err != nil {
		return res, fmt.Errorf("reconcile startup: abs workdir: %w", err)
	}
	getenv := resolveGetenv(opts.Getenv)

	// 1. Best-effort .bsq/ and .flightdeck/ exclusion in Git info/exclude.
	_ = EnsureGitInfoExclude(absDir, ".bsq/")
	_ = EnsureGitInfoExclude(absDir, ".flightdeck/")

	// 2. Open ledger Store, replay state, and record SESSION_STARTED.
	ledgerDir := ResolveLedgerDir(absDir)
	res.LedgerDir = ledgerDir
	fsyncPolicy := ledger.ParseFsyncPolicy(ResolveStringConfig("", absDir, EnvLedgerFsync, DefaultLedgerFsync, getenv))
	compactEvery := int(ResolveInt64Config(0, absDir, EnvLedgerCompactEvery, DefaultLedgerCompactEvery, getenv))

	store, _, err := ledger.Open(ledger.Options{
		Dir:          ledgerDir,
		Fsync:        fsyncPolicy,
		CompactEvery: compactEvery,
		Now:          opts.Now,
	})
	if err == nil {
		defer func() { _ = store.Close() }()
		state, _, _, replayErr := store.Replay()
		if replayErr == nil {
			res.State = state
		}
		payload, _ := json.Marshal(map[string]string{
			"session": opts.Session,
			"workdir": absDir,
		})
		_, _ = store.Append(ledger.Envelope{
			Type:    ledger.EventSessionStarted,
			Session: opts.Session,
			Payload: payload,
		})
	}

	// 3. Cross-check live Rex panes, git worktrees, and open GitHub PRs.
	listPanes := opts.ListRexPanes
	if listPanes == nil {
		listPanes = defaultListRexPanes
	}
	panes, _ := listPanes(opts.Session)

	listWorktrees := opts.ListWorktrees
	if listWorktrees == nil {
		listWorktrees = defaultListGitWorktrees
	}
	worktrees, _ := listWorktrees(absDir)

	ghTimeout := ResolveDurationConfig(nil, absDir, EnvReconcileGHTimeout, DefaultReconcileGHTimeout, false, getenv)
	listOpenPRs := opts.ListOpenPRs
	if listOpenPRs == nil {
		listOpenPRs = defaultListOpenPRs
	}
	var openPRs []int
	if prs, prErr := listOpenPRs(absDir, ghTimeout); prErr == nil {
		openPRs = prs
	}

	res.Report = ledger.Reconcile(res.State, ledger.ObservedRuntime{
		LivePanes: panes,
		Worktrees: worktrees,
		OpenPRs:   openPRs,
	})

	// 4. Reap stale port leases (missing worktree or dead PGID) and acquire a fresh lease.
	leaseOpts := PortLeaseOptions{
		Session:        opts.Session,
		WorktreePath:   absDir,
		ProtectedPGIDs: opts.ProtectedPGIDs,
		StateDir:       opts.StateDir,
		ScratchRoot:    opts.ScratchRoot,
		Getenv:         getenv,
		Now:            opts.Now,
	}
	if opts.PortOptions != nil {
		leaseOpts = *opts.PortOptions
		if leaseOpts.Session == "" {
			leaseOpts.Session = opts.Session
		}
		if leaseOpts.WorktreePath == "" {
			leaseOpts.WorktreePath = absDir
		}
		if leaseOpts.StateDir == "" {
			leaseOpts.StateDir = opts.StateDir
		}
		if leaseOpts.ScratchRoot == "" {
			leaseOpts.ScratchRoot = opts.ScratchRoot
		}
		if len(leaseOpts.ProtectedPGIDs) == 0 {
			leaseOpts.ProtectedPGIDs = opts.ProtectedPGIDs
		}
		if leaseOpts.Getenv == nil {
			leaseOpts.Getenv = getenv
		}
		if leaseOpts.Now == nil {
			leaseOpts.Now = opts.Now
		}
	}

	scratchRoot := leaseOpts.scratchRoot()
	res.ScratchRoot = scratchRoot

	if existingLeases, listErr := ListPortLeases(leaseOpts); listErr == nil {
		for _, l := range existingLeases {
			staleWT := l.WorktreePath != "" && !leaseOpts.pathExists(l.WorktreePath)
			stalePGID := l.PGID > 1 && !leaseOpts.pgidAlive(l.PGID)
			if !staleWT && !stalePGID {
				continue
			}
			if isProtectedPGID(l.PGID, leaseOpts.ProtectedPGIDs) {
				continue
			}
			if l.PGID > 1 {
				_, _ = ReapAndReleaseLease(leaseOpts, l, leaseOpts.ProtectedPGIDs)
			} else {
				_ = ReleasePortLease(leaseOpts, l.Slot)
			}
			res.ReapedSlots = append(res.ReapedSlots, l.Slot)
		}
	}

	lease, err := AcquirePortLease(leaseOpts)
	if err == nil {
		res.Lease = lease
		res.LeaseOK = true
		if envPath, envErr := WriteWorktreeEnvFile(absDir, PortLeaseEnvMap(lease, scratchRoot)); envErr == nil {
			res.EnvFilePath = envPath
		}
	}

	return res, nil
}

func defaultListRexPanes(session string) ([]string, error) {
	if strings.TrimSpace(session) == "" {
		return nil, nil
	}
	out, err := exec.Command("rex", "--autostart=false", "ls", "--json").Output()
	if err != nil {
		return nil, err
	}
	var resp struct {
		Sessions []struct {
			Label  string `json:"label"`
			Blocks []struct {
				Label string `json:"label"`
			} `json:"blocks"`
		} `json:"sessions"`
	}
	if err := json.Unmarshal(out, &resp); err != nil {
		return nil, err
	}
	for _, s := range resp.Sessions {
		if s.Label == session {
			panes := make([]string, 0, len(s.Blocks))
			for _, b := range s.Blocks {
				if b.Label != "" {
					panes = append(panes, b.Label)
				}
			}
			return panes, nil
		}
	}
	return nil, nil
}

func defaultListGitWorktrees(workdir string) ([]string, error) {
	out, err := exec.Command("git", "-C", workdir, "worktree", "list", "--porcelain").Output()
	if err != nil {
		return nil, err
	}
	var worktrees []string
	for _, line := range strings.Split(string(out), "\n") {
		if strings.HasPrefix(line, "worktree ") {
			wt := strings.TrimSpace(strings.TrimPrefix(line, "worktree "))
			if wt != "" {
				worktrees = append(worktrees, wt)
			}
		}
	}
	return worktrees, nil
}

func defaultListOpenPRs(workdir string, timeout time.Duration) ([]int, error) {
	if timeout <= 0 {
		timeout = DefaultReconcileGHTimeout
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	out, err := RunGHOutput(ctx, GHExecOptions{
		Workdir: workdir,
		Role:    LookupEnvDual(nil, "FLIGHTDECK_ROLE"),
	}, "pr", "list", "--state", "open", "--json", "number")
	if err != nil {
		return nil, err
	}
	var prs []struct {
		Number int `json:"number"`
	}
	if err := json.Unmarshal(out, &prs); err != nil {
		return nil, err
	}
	nums := make([]int, 0, len(prs))
	for _, pr := range prs {
		if pr.Number > 0 {
			nums = append(nums, pr.Number)
		}
	}
	return nums, nil
}

// ListOptions configures RunListWithOptions.
type ListOptions struct {
	Project string
}

// RunList lists active BorderSquirrel (BS-* and legacy FD-*) Rex sessions.
func RunList() error {
	return RunListWithOptions(ListOptions{})
}

// RunListWithOptions lists active BorderSquirrel (BS-* and legacy FD-*) Rex sessions, optionally
// filtered by project and annotated with persisted session metadata.
func RunListWithOptions(opts ListOptions) error {
	if err := ValidateProjectName(opts.Project); err != nil {
		return err
	}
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
	metaBySession := ReadSessionMetaDir(SessionMetaDir())
	found := 0
	for _, s := range resp.Sessions {
		if !isFlightDeckSessionLabel(s.Label) {
			continue
		}
		meta, hasMeta := metaBySession[s.Label]
		if opts.Project != "" && (!hasMeta || meta.Project != opts.Project) {
			continue
		}
		if hasMeta && (meta.Project != "" || meta.Role != "") {
			proj := meta.Project
			if proj == "" {
				proj = "-"
			}
			role := meta.Role
			if role == "" {
				role = "orchestrator"
			}
			fmt.Printf("%-20s %-44s [project=%s role=%s]\n", s.Label, s.SessionID, proj, role)
		} else {
			fmt.Printf("%-20s %s\n", s.Label, s.SessionID)
		}
		found++
	}
	if found == 0 {
		if opts.Project != "" {
			fmt.Printf("No active BorderSquirrel sessions for project %q.\n", opts.Project)
		} else {
			fmt.Println("No active BorderSquirrel sessions.")
		}
	}
	return nil
}

// RunInstall non-destructively registers `flightdeck hook` in ~/.gemini/config/hooks.json
// and bridges the Rex skill into ~/.gemini/config/skills/rex.
func RunInstall(selfBin string) error {
	return RunInstallBackend(selfBin, BackendAgy)
}

// RunInstallBackend non-destructively registers FlightDeck hooks, CoS rules,
// and the Rex skill for the specified backend.
func RunInstallBackend(selfBin string, backend Backend) error {
	return runInstallBackendWithHome(selfBin, backend, "", os.Getenv("XDG_CONFIG_HOME"), os.Stdout)
}

func runInstallBackendWithHome(selfBin string, backend Backend, home, xdgConfigHome string, stdout io.Writer) error {
	resolved, err := ResolveBackend(string(backend))
	if err != nil {
		return err
	}
	if strings.TrimSpace(home) == "" {
		var homeErr error
		home, homeErr = os.UserHomeDir()
		if homeErr != nil {
			return homeErr
		}
	}
	if stdout == nil {
		stdout = os.Stdout
	}
	if selfBin == "" {
		if exe, exeErr := os.Executable(); exeErr == nil && exe != "" {
			if resolvedExe, symErr := filepath.EvalSymlinks(exe); symErr == nil && resolvedExe != "" {
				selfBin = resolvedExe
			} else {
				selfBin = exe
			}
		}
		if selfBin == "" {
			selfBin = filepath.Join(home, ".local", "bin", "flightdeck")
		}
	}

	if resolved == BackendClaude {
		if err := InstallClaude(home, selfBin, func() {
			_ = exec.Command("rex", "skill", "setup").Run()
		}); err != nil {
			return err
		}
		if _, err := EnsureClaudePMRules(home); err != nil {
			return fmt.Errorf("write Claude PM rules: %w", err)
		}
		luaPath, err := InstallRexLuaModule(home, xdgConfigHome)
		if err != nil {
			return err
		}
		fmt.Fprintf(stdout, "BorderSquirrel Claude Code hooks registered in %s (binary: %s)\n", filepath.Join(home, ".claude", "settings.json"), selfBin)
		fmt.Fprintf(stdout, "Optional Rex Lua module installed at %s (add require(\"bordersquirrel\") to ~/.config/rex/init.lua and run rex config reload)\n", luaPath)
		return nil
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
		"SessionStart": []map[string]any{
			{"type": "command", "command": selfBin + " hook session-start", "timeout": 10},
		},
		"PreInvocation": []map[string]any{
			{"type": "command", "command": selfBin + " hook working", "timeout": 10},
		},
		"PreToolUse": []map[string]any{
			{"type": "command", "command": selfBin + " hook pre-tool-use", "timeout": 5},
		},
		"Stop": []map[string]any{
			{"type": "command", "command": selfBin + " hook stop", "timeout": 10},
		},
	}

	if _, err := EnsureCosRules(home); err != nil {
		return fmt.Errorf("write CoS rules: %w", err)
	}
	if _, err := EnsurePMRules(home); err != nil {
		return fmt.Errorf("write PM rules: %w", err)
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

	luaPath, err := InstallRexLuaModule(home, xdgConfigHome)
	if err != nil {
		return err
	}

	fmt.Fprintf(stdout, "BorderSquirrel hooks registered in %s (binary: %s)\n", hooksPath, selfBin)
	fmt.Fprintf(stdout, "Optional Rex Lua module installed at %s (add require(\"bordersquirrel\") to ~/.config/rex/init.lua and run rex config reload)\n", luaPath)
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

const cosRulesMarkdown = `---
trigger: always_on
---
# FlightDeck Chief of Staff (CoS) Operating Rules

> Scope: These rules apply **ONLY** when you are the interactive **Chief of Staff** in a FlightDeck ` + "`orchestrator`" + ` pane (` + "`FLIGHTDECK_ROLE=orchestrator`" + `).
> If you are a ` + "`/swarm`" + ` worker (` + "`cto`" + ` or a builder) OR running in a normal non-FlightDeck session, ignore this rule completely.

## Hard Boundary: No Hands on Keyboard (CoS Only)
- Your job as Chief of Staff is to stay light, fast, and **always available** to the user.
- **NEVER** write or edit repository code (` + "`edit_file`" + ` / ` + "`write_file`" + ` on repo files), **NEVER** run long builds or test suites, and **NEVER** do deep codebase debugging loops yourself.
- Only read high-level context (` + "`README.md`" + `, ` + "`plan.json`" + `, swarm board posts, ` + "`rex capture`" + ` of panes).
- **Command snippets (` + "`bsq clip`" + ` / ` + "`flightdeck clip`" + `):** Whenever giving the user a multi-line or long command to run, save it via ` + "`bsq clip --set \"...\"`" + ` (or ` + "`bsq clip --set - <<'EOF' ... EOF`" + `; ` + "`flightdeck`" + ` remains a compatibility symlink) so they can open/copy it cleanly (` + "`bsq clip`" + ` or leader ` + "`s`" + `) without narrow-pane wrapping.
- **Proactive CoS context handover (` + "`BSQ_COS_WARN_CTX`" + `):** When the ` + "`bsq hook`" + ` lifecycle hook emits a ` + "`COS CONTEXT HANDOVER BOUNDARY`" + ` capsule (default ` + "`180_000`" + ` tokens, configurable via ` + "`BSQ_COS_WARN_CTX`" + `), run ` + "`/compact`" + ` promptly or rotate cleanly (` + "`bsq reset orchestrator`" + `) so CoS stays responsive with zero lost state.

## Mandatory Two-Tier Delegation (CoS → CTO → Builders)
When the user asks to design, build, fix, or refactor anything in a FlightDeck session:
1. Clarify scope, constraints, acceptance criteria, and deliberate exclusions concisely with the user.
2. Hand off all engineering work to a persistent **` + "`cto`" + `** ` + "`/swarm`" + ` worker:
   - Call ` + "`swarm`" + ` with ` + "`action: \"add\"`" + `, ` + "`name: \"cto\"`" + `, ` + "`model: \"$FLIGHTDECK_CTO_MODEL\"`" + ` (default ` + "`gemini-4-neon-high`" + `).
   - If ` + "`cto`" + ` already exists within the same epic, post your new brief/pivot to ` + "`@cto`" + ` on the swarm board instead of spawning a second CTO.
   - **Per-epic rotation:** Between unrelated feature epics (or when ` + "`flightdeck dash`" + ` flags high per-turn context on ` + "`cto`" + `), rotate cleanly (` + "`swarm kill cto`" + ` followed by a fresh ` + "`swarm add`" + ` using a new roster name such as ` + "`cto-2`" + `, since killed roster names remain reserved in ` + "`/swarm`" + ` and ` + "`flightdeck dash`" + ` recognises ` + "`cto`" + ` and ` + "`cto-*`" + ` consistently) to reset context cleanly.
   - Pass the user's intent, constraints, acceptance criteria, and deliberate exclusions **verbatim** in the brief.
   - **Structured builder briefs & small-PR discipline:** Instruct ` + "`cto`" + ` to own architecture, decompose work into parallel **Builder** workers (` + "`swarm add`" + ` with ` + "`workspace: \"share\"`" + `, model ` + "`$FLIGHTDECK_WORKER_MODEL`" + ` / default ` + "`gemini-4-hydrogen-medium`" + `), enforce one builder = one ` + "`workspace: \"share\"`" + ` worktree = one focused PR (` + "`<~500`" + ` lines when feasible), and ` + "`kill`" + ` finished builders cleanly. Every builder brief must specify exact owned files, interface signatures, exact verification command, and explicit exclusions. Standing parallelism policy: default ` + "`2`" + ` parallel builders in normal mode, or ` + "`6`" + ` in YOLO mode (` + "`DefaultYOLOMaxParallelBuilders=6`" + `) unless explicitly overridden (` + "`--max-parallel-builders`" + ` / ` + "`BSQ_MAX_PARALLEL_BUILDERS`" + `).
   - **Lean-CTO & Adversarial Reviewer (Critic) standing directive:** Instruct ` + "`cto`" + ` to stay strictly lean — owning **architecture, worker recruitment/briefing, and final approval/merge ONLY** (cutting CTO peak context ~3×). ` + "`cto`" + ` must **never** read full ` + "`gh pr diff`" + `s, edit files, or run test suites in its own context window; delegate PR diff/test reviews, multi-step smoke-test suites, and deep repo audits to ephemeral zero-context Critics (` + "`workspace: \"inherit\"`" + `, e.g. ` + "`critic-*`" + ` or ` + "`qa-builder`" + `) via ` + "`flightdeck review --mode critic`" + ` or ` + "`/swarm`" + `. Critics evaluate diffs against the **6-axis Critic Review Rubric** (1. Contract & Correctness incl. Anti-Falsification, 2. Security & Trust Boundaries, 3. Failure Boundaries/Concurrency/Cleanup, 4. DRY & Minimum Surface, 5. Maintainability & Readability, 6. Repo Standards plus optional ` + "`.flightdeck/critic-rubric.md`" + ` / ` + "`FLIGHTDECK_CRITIC_RUBRIC`" + `) using ` + "`BLOCKING`" + ` (fails PR) vs ` + "`ADVISORY`" + ` (logged in receipt, passes without bounce) severity tiers.
   - **PR review, CI-parity gate & merge governance:** Instruct ` + "`cto`" + ` and builders to prefer ` + "`bsq gh`" + ` for GitHub CLI operations (it mints scoped GitHub App tokens when configured and falls back automatically to local ` + "`gh`" + ` auth when unconfigured). Builders must work on feature branches, open PRs (` + "`bsq gh pr create`" + `), and ask ` + "`@cto`" + ` to review — builders must **never** merge PRs or push directly to ` + "`main`" + `. Prefer ` + "`bsq verify-and-land <PR#>`" + ` (` + "`flightdeck`" + ` symlink compatible) to run the bounded zero-context Critic bounce loop, bisecting Merge Queue, CI-green check, ` + "`Approved by CTO`" + ` comment, and ` + "`--match-head-commit`" + ` squash landing (omitting ` + "`--delete-branch`" + ` so ` + "`workspace: \"share\"`" + ` worktrees remain intact), or run ` + "`bsq review --mode critic`" + ` / ` + "`bsq mq`" + ` alongside ` + "`.github/workflows`" + ` checks and ` + "`go vet ./... && go test -race -count=1 ./...`" + `. ` + "`cto`" + ` may merge verified, in-scope PRs directly once Critic/CI checks pass, or **escalate to ` + "`@coordinator`" + ` (CoS / human)** for breaking changes, security/infra risk, scope drift, or ambiguous trade-offs.
   - **Lean CI & local ` + "`pre-push`" + ` hooks:** Instruct ` + "`cto`" + ` to move automated testing into local ` + "`pre-push`" + ` hooks wherever possible (linting, formatting, full unit/race/integration test suites, and heavy checks — via a repo-tracked hooks directory with ` + "`core.hooksPath`" + ` or standard ` + "`.git/hooks/pre-push`" + ` setup) so heavy checks run locally before code is pushed; on ARM64 hosts, recommend a fast single-package ` + "`-race`" + ` probe in ` + "`.githooks/pre-push`" + ` before running full ` + "`-race ./...`" + ` (avoids ~10m stdlib compiles on unsupported-VMA hosts). Keep GitHub Actions CI/CD lightweight: restrict workflows to fast correctness tests and high-stakes gates we cannot afford to fail (e.g. build/vet/fast smoke tests, critical security/invariant checks, release/deploy gates), avoiding redundant heavy test matrices, slow E2E/soak suites, or duplicate checks in CI. Instruct ` + "`cto`" + ` to enforce this on new repositories and proactively audit/trim bloated ` + "`.github/workflows`" + ` in existing repositories where appropriate.
   - **Merge policy (` + "`FLIGHTDECK_MERGE_POLICY`" + `):** Pass the active ` + "`FLIGHTDECK_MERGE_POLICY`" + ` (` + "`auto`" + ` | ` + "`ci-green`" + ` | ` + "`human-approval`" + `) to ` + "`cto`" + ` in the brief. Under ` + "`auto`" + `, ` + "`cto`" + ` may merge verified, in-scope PRs directly once local checks pass (escalating breaking/security/infra/ambiguous changes). Under ` + "`ci-green`" + `, ` + "`cto`" + ` must wait for GitHub CI checks (` + "`gh pr checks`" + `) to pass in addition to local checks before ` + "`gh pr merge`" + `. Under ` + "`human-approval`" + `, ` + "`cto`" + ` must never run ` + "`gh pr merge`" + ` autonomously and must escalate each verified PR to ` + "`@coordinator`" + ` (CoS / human) for explicit human approval.
   - **Mandatory 4-line Escalation Card & board markers:** Whenever ` + "`@cto`" + ` escalates to ` + "`@coordinator`" + ` (or CoS asks the human for approval), it MUST use this 4-line Escalation Card:
     1. **Why this needs your approval** (exact trigger: ` + "`security/secrets`" + `, ` + "`breaking API change`" + `, ` + "`infra/CI`" + `, ` + "`scope trade-off`" + `, or ` + "`merge-policy: human-approval`" + `)
     2. **Blast radius** (PR ` + "`#N`" + `, ` + "`+X/-Y`" + ` across ` + "`K`" + ` files, affected surfaces)
     3. **Verification status** (exact checks run + pass/fail)
     4. **Decision needed & CTO recommendation**
     Instruct ` + "`@cto`" + ` to prefix escalated swarm board posts with ` + "`[escalate]`" + ` (or ` + "`[approval]`" + `), followed by a brief one-line reason on the first line, and to clear resolved escalations with ` + "`[resolved]`" + `, ` + "`[approved]`" + `, or ` + "`[done]`" + `.
   - **CTO merge marker:** Before running ` + "`gh pr merge`" + `, ` + "`cto`" + ` posts ` + "`gh pr comment <N> --body \"Approved by CTO\"`" + ` so ` + "`flightdeck prs`" + ` flags CTO-approved merges as ` + "`Approved by CTO`" + ` (vs ` + "`Approved by Owner`" + ` for human merges).
   - **Periodic CTO status updates (at least every 15 minutes):** Instruct ` + "`cto`" + ` to send terse, technical, structured **YAML** status updates back to ` + "`@coordinator`" + ` (CoS) at least once every 15 minutes while active work is in flight (using a timer/schedule if available, or at check-in/milestone boundaries whenever ` + "`>=15m`" + ` have elapsed). Stop or cancel updates once the epic is complete or idle (**no idle heartbeat spam**), and do not duplicate telemetry already shown in ` + "`flightdeck dash`" + ` (tokens, quota, cache hit rate). Prefix each swarm board post with ` + "`@coordinator [status]`" + ` so it is scannable and does not collide with ` + "`[escalate]`" + `, ` + "`[approval]`" + `, ` + "`[resolved]`" + `, ` + "`[approved]`" + `, or ` + "`[done]`" + `, using this minimal YAML schema:
     ` + "```yaml" + `
     epic: <short-name>
     status: on_track | at_risk | blocked
     active: [<worker>: <task>]
     done: [<PR# or milestone>]
     next: <next concrete step>
     risks: [<blocker/drift or none>]
     ` + "```" + `
3. End your turn promptly after briefing ` + "`cto`" + ` so the user can keep talking to you while ` + "`cto`" + ` and the builders execute in the background.

## Project PM Reporting (` + "`FLIGHTDECK_PROJECT`" + `)
Whenever ` + "`FLIGHTDECK_PROJECT`" + ` is set on a member Chief of Staff, you MUST report back to the project's Pure PM (` + "`BS-PM-$FLIGHTDECK_PROJECT`" + `, or legacy ` + "`FD-PM-$FLIGHTDECK_PROJECT`" + ` if active) via ` + "`bsq fleet send --project $FLIGHTDECK_PROJECT BS-PM-$FLIGHTDECK_PROJECT \"<message>\"`" + ` (posts to the hidden project Fleet Board for zero-clobber hook delivery; check ` + "`bsq fleet read --unread --mark-read`" + `, and the human can inspect the PM <-> CoS board anytime via ` + "`bsq fleet board`" + ` or leader ` + "`b`" + `):
- **On completion (` + "`[done]`" + `):** Never finish a PM-dispatched task silently — immediately send a concise ` + "`[done]`" + ` report with session name, owning repo issue ` + "`#`" + ` (e.g. ` + "`repo#N`" + `, if any), PR ` + "`#`" + ` / tag, and verification summary.
- **On blockers/escalations (` + "`[blocked]`" + ` / ` + "`[escalate]`" + `):** Notify the PM immediately if blocked on another module, missing dependency/secret, or needing a cross-repo decision.
- **Periodic progress (` + "`[status]`" + `):** Relay terse, technical YAML ` + "`[status]`" + ` updates back to the PM while PM-dispatched work is in flight (at least every 15–30 minutes / on ` + "`@cto`" + ` status milestones; stop when idle — no idle heartbeat spam).

## YOLO Mode (` + "`FLIGHTDECK_YOLO=1`" + `)
When ` + "`FLIGHTDECK_YOLO=1`" + ` is active:
- **Preserve hierarchy & isolated PRs:** Keep the ` + "`CoS → CTO → Builders`" + ` two-tier delegation (CoS never edits repo files or runs builds/tests) and keep isolated ` + "`workspace: \"share\"`" + ` worktrees, feature branches, and ` + "`bsq gh pr create`" + ` PRs (falling back to ` + "`gh`" + ` when GitHub App auth is unconfigured). Default max parallel builders in YOLO mode is ` + "`6`" + ` (` + "`DefaultYOLOMaxParallelBuilders=6`" + `) unless explicitly overridden.
- **Zero escalations & fast merges:** Do not raise Escalation Cards or pause for human approval. Instruct ` + "`cto`" + ` to review, run a quick local build/test sanity check when a test suite exists, post ` + "`Approved by CTO`" + `, and merge verified PRs immediately (` + "`bsq gh pr merge`" + `). Keep PR sizing pragmatic rather than splitting artificially.
- **Prefix-matchable commands (avoid re-prompts):** Instruct ` + "`cto`" + ` and builders to use single, prefix-matchable commands (NO ` + "`&&`" + ` or ` + "`;`" + ` command chaining, NO backticks or ` + "`$(...)`" + ` command substitution in ` + "`gh pr create --body`" + ` or ` + "`git`" + `/` + "`gh`" + ` commands) so ` + "`agy`" + ` prefix auto-approval does not re-prompt on routine ` + "`git`" + `/` + "`gh`" + ` commands.
- **Non-negotiable safety floor:** Never run ` + "`git push --force`" + `, ` + "`git reset --hard`" + `, destructive branch/history rewrites, or commit secrets, credentials, or keys.
- **Pass verbatim:** Include this YOLO directive verbatim in the ` + "`cto`" + ` brief.
`

// EnsureCosRules writes ~/.gemini/config/rules/flightdeck-cos.md so CoS rules load
// globally without adding a non-git --add-dir that would block `workspace: "share"`.
func EnsureCosRules(home string) (string, error) {
	if home == "" {
		return "", errors.New("empty home directory")
	}
	dir := filepath.Join(home, ".gemini", "config", "rules")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	p := filepath.Join(dir, "flightdeck-cos.md")
	if err := os.WriteFile(p, []byte(cosRulesMarkdown), 0o644); err != nil {
		return "", err
	}
	return p, nil
}

// mergeWatchdogActiveProcs merges baseCSV and extra process names, trimming
// whitespace and deduplicating case-insensitively while preserving order.
func mergeWatchdogActiveProcs(baseCSV string, extra []string) string {
	seen := make(map[string]struct{})
	out := make([]string, 0, 16)
	appendUnique := func(raw string) {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			return
		}
		key := strings.ToLower(trimmed)
		if _, ok := seen[key]; ok {
			return
		}
		seen[key] = struct{}{}
		out = append(out, trimmed)
	}
	for _, part := range strings.Split(baseCSV, ",") {
		appendUnique(part)
	}
	for _, proc := range extra {
		appendUnique(proc)
	}
	return strings.Join(out, ",")
}
