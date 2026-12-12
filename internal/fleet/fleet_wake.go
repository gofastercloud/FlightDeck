package fleet

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
)

const (
	// DefaultFleetWakeDebounce suppresses rapid burst auto-wakes for the same target session.
	DefaultFleetWakeDebounce = 30 * time.Second
	// DefaultFleetRewakeCooldown prevents re-waking the same unread sequence on every tick.
	DefaultFleetRewakeCooldown = 5 * time.Minute
	// DefaultFleetWakeCaptureDebounce is the double-capture window used to detect active human typing.
	DefaultFleetWakeCaptureDebounce = 500 * time.Millisecond
)

var (
	highSignalFleetMarkers = []string{"[done]", "[escalate]", "[approval]", "[blocked]", "[dispatch]"}
	activeTurnSpinnerRunes = "⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏⣾⣽⣻⢿⡿⣟⣯⣷◐◓◑◒"
	activeTurnPhrases      = []string{
		"esc to interrupt", "ctrl+c to interrupt", "ctrl+c to cancel",
		"thinking...", "thinking…", "generating...", "generating…",
		"streaming...", "streaming…", "running tool", "working...", "working…",
	}
	promptMarkers = []string{">", "❯", "›"}
	fleetWakeMu   sync.Mutex
)

type fleetWakeDebounceState struct {
	LastWakeAt time.Time `json:"last_wake_at"`
	LastSeq    int64     `json:"last_seq"`
}

type fleetWakeClaimResult struct {
	Claimed, HadPrev bool
	PrevState        fleetWakeDebounceState
	Path             string
	Now              time.Time
	Seq              int64
}

// IsHighSignalFleetMessage reports whether text carries a leading high-signal Fleet Board marker.
func IsHighSignalFleetMessage(text string) bool {
	s := strings.TrimSpace(text)
	for strings.HasPrefix(s, "@") {
		idx := strings.IndexAny(s, " \t\r\n")
		if idx < 0 {
			return false
		}
		s = strings.TrimSpace(s[idx:])
	}
	lower := strings.ToLower(s)
	return slices.ContainsFunc(highSignalFleetMarkers, func(m string) bool { return strings.HasPrefix(lower, m) })
}

// FormatFleetWakePrompt formats a concise wake-up prompt for an idle or waiting orchestrator pane.
func FormatFleetWakePrompt(msg bsq.FleetBoardMessage) string {
	kind := "message"
	if IsDispatchMessage(msg.Text) {
		kind = "dispatch"
	}
	return fmt.Sprintf("New Fleet Board %s (#%d) from %s — read and action it now.", kind, msg.Seq, cmp.Or(strings.TrimSpace(msg.From), "unknown"))
}

func resolveFleetBoardDirWithState(boardDir, stateDir string, getenv func(string) string) (string, error) {
	if d := strings.TrimSpace(boardDir); d != "" {
		return d, nil
	}
	if s := strings.TrimSpace(stateDir); s != "" {
		return filepath.Join(s, "boards"), nil
	}
	return bsq.FleetBoardDir(getenv)
}

func fleetWakeDebouncePath(stateDir, project, session string) (string, error) {
	project, session = strings.TrimSpace(project), strings.TrimSpace(session)
	if project == "" || session == "" {
		return "", errors.New("fleet wake debounce requires non-empty project and session")
	}
	if err := bsq.ValidateProjectName(project); err != nil {
		return "", err
	}
	if strings.Contains(session, "..") || strings.ContainsAny(session, "/\\") {
		return "", fmt.Errorf("invalid session name %q for wake debounce", session)
	}
	return filepath.Join(stateDir, "wake-debounce", bsq.SanitiseSessionName(project), bsq.SanitiseSessionName(session)+".json"), nil
}

func withFleetWakeLock(path string, fn func() error) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("create wake debounce directory: %w", err)
	}
	fleetWakeMu.Lock()
	defer fleetWakeMu.Unlock()
	lockFile, err := os.OpenFile(path+".lock", os.O_CREATE|os.O_RDWR, 0o644)
	if err != nil {
		return fmt.Errorf("open wake debounce lock: %w", err)
	}
	defer lockFile.Close()
	if err := lockFleetWakeFile(lockFile); err != nil {
		return fmt.Errorf("lock wake debounce file: %w", err)
	}
	defer unlockFleetWakeFile(lockFile)
	return fn()
}

// TryClaimFleetWake records an auto-wake attempt for (project, session) under stateDir/wake-debounce.
func TryClaimFleetWake(stateDir, project, session string, seq int64, now time.Time, window time.Duration) (bool, error) {
	res, err := tryClaimFleetWakeLocked(stateDir, project, session, seq, now, window, 0, false)
	return res.Claimed, err
}

func tryClaimFleetWakeLocked(stateDir, project, session string, seq int64, now time.Time, debounceWindow, rewakeCooldown time.Duration, bypassDebounce bool) (fleetWakeClaimResult, error) {
	path, err := fleetWakeDebouncePath(cmp.Or(strings.TrimSpace(stateDir), bsq.StateRootDir(os.Getenv)), project, session)
	if err != nil {
		return fleetWakeClaimResult{}, err
	}
	if now.IsZero() {
		now = time.Now()
	}
	now = now.UTC()
	debounceWindow = cmp.Or(debounceWindow, DefaultFleetWakeDebounce)

	var res fleetWakeClaimResult
	err = withFleetWakeLock(path, func() error {
		var prev fleetWakeDebounceState
		var hadPrev bool
		if raw, readErr := os.ReadFile(path); readErr == nil {
			if json.Unmarshal(raw, &prev) == nil && !prev.LastWakeAt.IsZero() {
				hadPrev = true
				elapsed := now.Sub(prev.LastWakeAt)
				if !bypassDebounce && (elapsed < debounceWindow || (rewakeCooldown > 0 && seq > 0 && prev.LastSeq == seq && elapsed < rewakeCooldown)) {
					return nil
				}
			}
		} else if !errors.Is(readErr, fs.ErrNotExist) {
			return fmt.Errorf("read wake debounce state: %w", readErr)
		}
		if err := bsq.WriteJSONAtomic(path, fleetWakeDebounceState{LastWakeAt: now, LastSeq: seq}, 0o644); err != nil {
			return err
		}
		res = fleetWakeClaimResult{Claimed: true, HadPrev: hadPrev, PrevState: prev, Path: path, Now: now, Seq: seq}
		return nil
	})
	return res, err
}

func rollbackFleetWakeClaim(claim fleetWakeClaimResult) {
	if !claim.Claimed || strings.TrimSpace(claim.Path) == "" {
		return
	}
	_ = withFleetWakeLock(claim.Path, func() error {
		var cur fleetWakeDebounceState
		if raw, err := os.ReadFile(claim.Path); err != nil || json.Unmarshal(raw, &cur) != nil || cur.LastSeq != claim.Seq || !cur.LastWakeAt.Equal(claim.Now) {
			return nil
		}
		if claim.HadPrev {
			return bsq.WriteJSONAtomic(claim.Path, claim.PrevState, 0o644)
		}
		if err := os.Remove(claim.Path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	})
}

func isSessionStateSafeToWake(state string) bool { return state == "idle" || state == "waiting" }

func isOrchestratorPromptReady(runner FleetRunner, target FleetSession, rexSession, blockTarget string) bool {
	return isOrchestratorPromptReadyWithDebounce(runner, target, rexSession, blockTarget, DefaultFleetWakeCaptureDebounce, time.Sleep)
}

func isOrchestratorPromptReadyWithDebounce(runner FleetRunner, target FleetSession, rexSession, blockTarget string, debounce time.Duration, sleep func(time.Duration)) bool {
	if !isSessionStateSafeToWake(target.State) || runner == nil {
		return false
	}
	cap1, err := runner.CapturePane(target.Host, rexSession, blockTarget)
	if err != nil {
		return false
	}
	ok1, _ := isOrchestratorPaneSafeToWake(cap1)
	if !ok1 {
		return false
	}
	region1, hasRegion1 := extractPaneInputRegion(cap1)
	if !hasRegion1 {
		return false
	}
	if debounce <= 0 {
		debounce = DefaultFleetWakeCaptureDebounce
	}
	if sleep == nil {
		sleep = time.Sleep
	}
	sleep(debounce)

	cap2, err := runner.CapturePane(target.Host, rexSession, blockTarget)
	if err != nil {
		return false
	}
	ok2, _ := isOrchestratorPaneSafeToWake(cap2)
	if !ok2 {
		return false
	}
	region2, hasRegion2 := extractPaneInputRegion(cap2)
	if !hasRegion2 || region1 != region2 {
		return false
	}
	return true
}

func normalisePaneTail(paneOutput string) []string {
	var tail []string
	for _, line := range strings.Split(paneOutput, "\n") {
		if t := strings.TrimRight(strings.TrimSuffix(line, "\r"), " \t"); strings.TrimSpace(t) != "" {
			tail = append(tail, t)
		}
	}
	if len(tail) > 15 {
		tail = tail[len(tail)-15:]
	}
	return tail
}

func isBoxBottomBorder(trimmed string) bool {
	return strings.HasPrefix(trimmed, "╰") || strings.HasPrefix(trimmed, "└") || strings.HasPrefix(trimmed, "╚")
}

func isBoxTopBorder(trimmed string) bool {
	return strings.HasPrefix(trimmed, "╭") || strings.HasPrefix(trimmed, "┌") || strings.HasPrefix(trimmed, "╔")
}

func isHorizontalRule(trimmed string) bool {
	if len([]rune(trimmed)) < 3 {
		return false
	}
	for _, r := range trimmed {
		switch r {
		case '─', '━', '═', '-', '_':
		default:
			return false
		}
	}
	return true
}

func isOrchestratorPaneSafeToWake(paneOutput string) (bool, string) {
	tail := normalisePaneTail(paneOutput)
	if len(tail) == 0 {
		return false, "empty_capture"
	}
	for _, line := range tail {
		if strings.ContainsAny(line, activeTurnSpinnerRunes) {
			return false, "active_turn_spinner"
		}
		lower := strings.ToLower(line)
		if slices.ContainsFunc(activeTurnPhrases, func(p string) bool { return strings.Contains(lower, p) }) {
			return false, "active_turn_indicator"
		}
	}

	inBoxBottom, sawBoxContent := false, false
	for i := len(tail) - 1; i >= 0; i-- {
		trimmed := strings.TrimSpace(tail[i])
		if isBoxBottomBorder(trimmed) {
			inBoxBottom, sawBoxContent = true, false
			continue
		}
		if isBoxTopBorder(trimmed) {
			if inBoxBottom && sawBoxContent {
				return false, "no_idle_prompt"
			}
			inBoxBottom, sawBoxContent = false, false
			continue
		}
		if isHorizontalRule(trimmed) {
			if inBoxBottom {
				if sawBoxContent {
					return false, "no_idle_prompt"
				}
				inBoxBottom, sawBoxContent = false, false
			} else {
				inBoxBottom, sawBoxContent = true, false
			}
			continue
		}
		inner, boxed := stripBoxBorder(trimmed)
		candidate := trimmed
		if boxed {
			candidate = inner
		}
		if matched, empty := matchPromptMarker(candidate); matched {
			if !empty {
				return false, "dirty_prompt"
			}
			if inBoxBottom && sawBoxContent {
				return false, "dirty_multiline_prompt"
			}
			return true, "empty_prompt"
		}
		if inBoxBottom && candidate != "" {
			sawBoxContent = true
		}
	}
	return false, "no_idle_prompt"
}

func extractPaneInputRegion(paneOutput string) (string, bool) {
	tail := normalisePaneTail(paneOutput)
	if len(tail) == 0 {
		return "", false
	}
	inBoxBottom := false
	boxEnd := len(tail) - 1
	for i := len(tail) - 1; i >= 0; i-- {
		trimmed := strings.TrimSpace(tail[i])
		if isBoxBottomBorder(trimmed) {
			inBoxBottom = true
			boxEnd = i
			continue
		}
		if isBoxTopBorder(trimmed) {
			if inBoxBottom {
				inBoxBottom = false
			}
			continue
		}
		if isHorizontalRule(trimmed) {
			if !inBoxBottom {
				inBoxBottom = true
				boxEnd = i
			} else {
				inBoxBottom = false
			}
			continue
		}
		inner, boxed := stripBoxBorder(trimmed)
		candidate := trimmed
		if boxed {
			candidate = inner
		}
		if matched, _ := matchPromptMarker(candidate); matched {
			start := i
			end := boxEnd
			if !inBoxBottom {
				end = len(tail) - 1
			}
			return strings.Join(tail[start:end+1], "\n"), true
		}
	}
	return "", false
}

func stripBoxBorder(line string) (string, bool) {
	for _, b := range []string{"│", "┃", "║"} {
		if strings.HasPrefix(line, b) && strings.HasSuffix(line, b) && len(line) >= 2*len(b) {
			return strings.TrimSpace(line[len(b) : len(line)-len(b)]), true
		}
	}
	return "", false
}

func matchPromptMarker(trimmed string) (matched, empty bool) {
	for _, m := range promptMarkers {
		if strings.HasPrefix(trimmed, m) {
			return true, strings.TrimSpace(trimmed[len(m):]) == ""
		}
	}
	return false, false
}

// WakeTransport delivers a wake notification to a target session.
// Out-of-band IPC transports bypass PTY prompt injection and do not risk clobbering human typing;
// PTY transports fall back to guarded rex send-text injection.
type WakeTransport interface {
	Name() string
	CanWake(target FleetSession) bool
	Wake(target FleetSession, rexSession, blockTarget, prompt string) error
}

// SocketWakeTransport delivers out-of-band wake notifications over a Unix domain socket
// when the agent backend exposes a wake IPC endpoint.
type SocketWakeTransport struct {
	ResolveSocket func(target FleetSession) string
	DialTimeout   time.Duration
}

// Name returns the transport identifier.
func (t *SocketWakeTransport) Name() string { return "ipc-socket" }

// CanWake reports whether a Unix socket path is configured for target.
func (t *SocketWakeTransport) CanWake(target FleetSession) bool {
	return t != nil && t.ResolveSocket != nil && strings.TrimSpace(t.ResolveSocket(target)) != ""
}

// Wake sends a JSON wake payload over the target's Unix domain socket.
func (t *SocketWakeTransport) Wake(target FleetSession, rexSession, blockTarget, prompt string) error {
	if !t.CanWake(target) {
		return errors.New("ipc wake socket not configured")
	}
	sockPath := strings.TrimSpace(t.ResolveSocket(target))
	timeout := cmp.Or(t.DialTimeout, 500*time.Millisecond)
	conn, err := net.DialTimeout("unix", sockPath, timeout)
	if err != nil {
		return fmt.Errorf("dial wake socket %s: %w", sockPath, err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(timeout))

	payload, err := json.Marshal(struct {
		Project     string `json:"project"`
		Session     string `json:"session"`
		RexSession  string `json:"rex_session"`
		BlockTarget string `json:"block_target"`
		Prompt      string `json:"prompt"`
	}{
		Project:     target.Project,
		Session:     target.Session,
		RexSession:  rexSession,
		BlockTarget: blockTarget,
		Prompt:      prompt,
	})
	if err != nil {
		return fmt.Errorf("marshal wake payload: %w", err)
	}
	payload = append(payload, '\n')
	if _, err := conn.Write(payload); err != nil {
		return fmt.Errorf("write wake socket %s: %w", sockPath, err)
	}
	return nil
}

// FleetWakeSweepOptions configures SweepUnreadHighSignalWakes.
type FleetWakeSweepOptions struct {
	Project, StateDir, BoardDir    string
	LocalOnly                      bool
	Report                         *FleetReport
	Runner                         FleetRunner
	WakeTransport                  WakeTransport
	Getenv                         func(string) string
	Now                            func() time.Time
	Sleep                          func(time.Duration)
	DebounceWindow, RewakeCooldown time.Duration
	CaptureDebounce                time.Duration
}

// FleetWakeSweepResult summarises one deterministic mechanical wake sweep.
type FleetWakeSweepResult struct {
	Checked, Woken, Skipped int
	Errors                  []string
}

// SweepUnreadHighSignalWakes wakes idle or waiting sessions with unread high-signal Fleet Board messages.
func SweepUnreadHighSignalWakes(opts FleetWakeSweepOptions) (FleetWakeSweepResult, error) {
	var result FleetWakeSweepResult
	getenv := bsq.ResolveGetenv(opts.Getenv)
	now := time.Now().UTC()
	if opts.Now != nil {
		now = opts.Now().UTC()
	}
	runner := cmp.Or[FleetRunner](opts.Runner, &rexFleetRunner{})
	debounceWindow := cmp.Or(opts.DebounceWindow, DefaultFleetWakeDebounce)
	rewakeCooldown := cmp.Or(opts.RewakeCooldown, DefaultFleetRewakeCooldown)
	stateDir := cmp.Or(strings.TrimSpace(opts.StateDir), bsq.StateRootDir(getenv))
	boardDir, err := resolveFleetBoardDirWithState(opts.BoardDir, opts.StateDir, getenv)
	if err != nil {
		return result, err
	}
	var report FleetReport
	if opts.Report != nil {
		report = *opts.Report
	} else {
		report = DiscoverFleet(FleetOptions{Project: opts.Project, LocalOnly: opts.LocalOnly, Runner: runner, StateDir: opts.StateDir})
	}
	if err := report.LocalError(); err != nil {
		return result, err
	}

	for _, s := range report.Sessions {
		sessionProject, workdir := strings.TrimSpace(s.Project), "."
		if s.Host == "local" && strings.TrimSpace(s.Workspace) != "" {
			workdir = strings.TrimSpace(s.Workspace)
		}
		if sessionProject == "" || (opts.Project != "" && !strings.EqualFold(sessionProject, opts.Project)) ||
			!isSessionStateSafeToWake(s.State) || !bsq.ResolveBoolConfig(nil, workdir, bsq.EnvFleetAutoWake, bsq.DefaultFleetAutoWake, getenv) {
			result.Skipped++
			continue
		}
		result.Checked++

		unread, err := bsq.ReadUnreadFleetMessagesInDir(boardDir, sessionProject, s.Session, false)
		if err != nil {
			if bsq.IsPermissionError(err) {
				return result, err
			}
			result.Errors = append(result.Errors, fmt.Sprintf("%s: %v", s.Session, err))
			continue
		}
		var latest bsq.FleetBoardMessage
		var found bool
		for _, m := range unread {
			if !strings.EqualFold(strings.TrimSpace(m.From), s.Session) && IsHighSignalFleetMessage(m.Text) {
				latest, found = m, true
			}
		}
		if !found {
			result.Skipped++
			continue
		}
		rexSession := s.RexSession()
		blockTarget := resolveOrchestratorBlockTarget(runner, s, rexSession)
		prompt := FormatFleetWakePrompt(latest)
		if opts.WakeTransport != nil && opts.WakeTransport.CanWake(s) {
			claim, err := tryClaimFleetWakeLocked(stateDir, sessionProject, s.Session, latest.Seq, now, debounceWindow, rewakeCooldown, false)
			if err != nil {
				if bsq.IsPermissionError(err) {
					return result, err
				}
				result.Errors = append(result.Errors, fmt.Sprintf("%s: %v", s.Session, err))
				continue
			}
			if !claim.Claimed {
				result.Skipped++
				continue
			}
			if err := opts.WakeTransport.Wake(s, rexSession, blockTarget, prompt); err == nil {
				result.Woken++
				continue
			}
			rollbackFleetWakeClaim(claim)
		}
		if !isOrchestratorPromptReadyWithDebounce(runner, s, rexSession, blockTarget, opts.CaptureDebounce, opts.Sleep) {
			result.Skipped++
			continue
		}
		claim, err := tryClaimFleetWakeLocked(stateDir, sessionProject, s.Session, latest.Seq, now, debounceWindow, rewakeCooldown, false)
		if err != nil {
			if bsq.IsPermissionError(err) {
				return result, err
			}
			result.Errors = append(result.Errors, fmt.Sprintf("%s: %v", s.Session, err))
			continue
		}
		if !claim.Claimed {
			result.Skipped++
			continue
		}
		if err := runner.SendToBlock(s.Host, rexSession, blockTarget, prompt); err != nil {
			rollbackFleetWakeClaim(claim)
			result.Errors = append(result.Errors, fmt.Sprintf("%s: %v", s.Session, err))
			continue
		}
		result.Woken++
	}
	return result, nil
}
