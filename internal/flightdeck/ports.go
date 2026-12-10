package flightdeck

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	portLeasesFileName = "port-leases.json"
	portLeasesLockName = "port-leases.lock"
	envFlightdeckFile  = ".env.flightdeck"
)

// PortLease records a contiguous TCP port-block lease and associated scratch
// directory assigned to a worktree session.
type PortLease struct {
	Slot         int       `json:"slot"`
	BasePort     int       `json:"base_port"`
	Stride       int       `json:"stride"`
	Session      string    `json:"session"`
	WorktreePath string    `json:"worktree_path"`
	PID          int       `json:"pid"`
	PGID         int       `json:"pgid"`
	AcquiredAt   time.Time `json:"acquired_at"`
	HeartbeatAt  time.Time `json:"heartbeat_at"`
}

// PortLeaseOptions configures port-block lease allocation, persistence, and
// deterministic test hooks.
type PortLeaseOptions struct {
	Session        string
	WorktreePath   string
	PID            int
	PGID           int
	ProtectedPGIDs []int

	StateDir    string
	ScratchRoot string
	RangeStart  int
	Stride      int
	MaxSlots    int

	Getenv     func(string) string
	Now        func() time.Time
	PGIDAlive  func(pgid int) bool
	PathExists func(path string) bool
	ProbePort  func(port int) error
}

func (o PortLeaseOptions) stateDir() string {
	if strings.TrimSpace(o.StateDir) != "" {
		return o.StateDir
	}
	return flightdeckStatePath(o.Getenv)
}

func (o PortLeaseOptions) scratchRoot() string {
	return ResolveStringConfig(
		o.ScratchRoot,
		o.WorktreePath,
		EnvScratchRoot,
		DefaultScratchRoot(o.Getenv),
		o.Getenv,
	)
}

func (o PortLeaseOptions) rangeStart() int {
	return int(ResolveInt64Config(
		int64(o.RangeStart),
		o.WorktreePath,
		EnvPortRangeStart,
		DefaultPortRangeStart,
		o.Getenv,
	))
}

func (o PortLeaseOptions) stride() int {
	return int(ResolveInt64Config(
		int64(o.Stride),
		o.WorktreePath,
		EnvPortStride,
		DefaultPortStride,
		o.Getenv,
	))
}

func (o PortLeaseOptions) maxSlots() int {
	return int(ResolveInt64Config(
		int64(o.MaxSlots),
		o.WorktreePath,
		EnvPortMaxSlots,
		DefaultPortMaxSlots,
		o.Getenv,
	))
}

func (o PortLeaseOptions) now() time.Time {
	if o.Now != nil {
		return o.Now().UTC()
	}
	return time.Now().UTC()
}

func (o PortLeaseOptions) pgidAlive(pgid int) bool {
	if o.PGIDAlive != nil {
		return o.PGIDAlive(pgid)
	}
	if pgid <= 1 {
		return false
	}
	return syscall.Kill(-pgid, 0) != syscall.ESRCH
}

func (o PortLeaseOptions) pathExists(path string) bool {
	if o.PathExists != nil {
		return o.PathExists(path)
	}
	_, err := os.Stat(path)
	return err == nil
}

func (o PortLeaseOptions) probePort(port int) error {
	if o.ProbePort != nil {
		return o.ProbePort(port)
	}
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port))
	if err != nil {
		return err
	}
	return ln.Close()
}

func isProtectedPGID(pgid int, protected []int) bool {
	if pgid <= 0 {
		return false
	}
	for _, p := range protected {
		if p > 0 && p == pgid {
			return true
		}
	}
	return false
}

func withPortLeasesLock(stateDir string, how int, fn func(leasesPath string) error) error {
	if err := os.MkdirAll(stateDir, 0700); err != nil {
		return fmt.Errorf("create flightdeck state dir %q: %w", stateDir, err)
	}
	lockPath := filepath.Join(stateDir, portLeasesLockName)
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return fmt.Errorf("open port leases lock %q: %w", lockPath, err)
	}
	defer f.Close()

	if err := syscall.Flock(int(f.Fd()), how); err != nil {
		return fmt.Errorf("flock port leases lock %q: %w", lockPath, err)
	}
	defer func() {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	}()

	return fn(filepath.Join(stateDir, portLeasesFileName))
}

func readPortLeasesFile(leasesPath string) ([]PortLease, error) {
	data, err := os.ReadFile(leasesPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("read port leases %q: %w", leasesPath, err)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, nil
	}
	var leases []PortLease
	if err := json.Unmarshal(data, &leases); err != nil {
		return nil, fmt.Errorf("decode port leases %q: %w", leasesPath, err)
	}
	return leases, nil
}

func writePortLeasesFileAtomic(leasesPath string, leases []PortLease) error {
	if leases == nil {
		leases = []PortLease{}
	}
	sort.Slice(leases, func(i, j int) bool {
		return leases[i].Slot < leases[j].Slot
	})

	payload, err := json.MarshalIndent(leases, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal port leases: %w", err)
	}
	payload = append(payload, '\n')

	dir := filepath.Dir(leasesPath)
	tmp, err := os.CreateTemp(dir, "port-leases-*.tmp")
	if err != nil {
		return fmt.Errorf("create temp port leases file: %w", err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmp.Chmod(0600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod temp port leases file: %w", err)
	}
	if _, err := tmp.Write(payload); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("write temp port leases file: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("sync temp port leases file: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close temp port leases file: %w", err)
	}
	if err := os.Rename(tmpPath, leasesPath); err != nil {
		return fmt.Errorf("rename temp port leases file: %w", err)
	}
	cleanup = false
	return nil
}

// AcquirePortLease acquires an exclusive flock on port-leases.lock, prunes stale
// leases, finds the lowest free slot whose entire port stride on 127.0.0.1 is
// unbound, persists port-leases.json (0600), and creates the slot scratch dir (0700).
func AcquirePortLease(opts PortLeaseOptions) (PortLease, error) {
	if isProtectedPGID(opts.PGID, opts.ProtectedPGIDs) {
		return PortLease{}, fmt.Errorf("refusing to acquire port lease for protected pgid %d", opts.PGID)
	}

	rangeStart := opts.rangeStart()
	stride := opts.stride()
	maxSlots := opts.maxSlots()
	if rangeStart <= 0 || stride <= 0 || maxSlots <= 0 {
		return PortLease{}, fmt.Errorf("invalid port range configuration: start=%d stride=%d maxSlots=%d", rangeStart, stride, maxSlots)
	}

	stateDir := opts.stateDir()
	scratchRoot := opts.scratchRoot()
	worktreePath := strings.TrimSpace(opts.WorktreePath)
	if worktreePath != "" {
		worktreePath = filepath.Clean(worktreePath)
	}

	pid := opts.PID
	if pid <= 0 {
		pid = os.Getpid()
	}

	var acquired PortLease
	err := withPortLeasesLock(stateDir, syscall.LOCK_EX, func(leasesPath string) error {
		existing, err := readPortLeasesFile(leasesPath)
		if err != nil {
			return err
		}

		active := make([]PortLease, 0, len(existing))
		usedSlots := make(map[int]bool, len(existing))
		for _, l := range existing {
			if l.PGID > 1 && !opts.pgidAlive(l.PGID) {
				continue
			}
			if l.WorktreePath != "" && !opts.pathExists(l.WorktreePath) {
				continue
			}
			active = append(active, l)
			usedSlots[l.Slot] = true
		}

		chosenSlot := -1
		chosenBase := 0
		for s := 0; s < maxSlots; s++ {
			if usedSlots[s] {
				continue
			}
			base := rangeStart + s*stride
			blockFree := true
			for p := base; p < base+stride; p++ {
				if err := opts.probePort(p); err != nil {
					blockFree = false
					break
				}
			}
			if blockFree {
				chosenSlot = s
				chosenBase = base
				break
			}
		}

		if chosenSlot < 0 {
			return fmt.Errorf("no free contiguous port block available across %d slots (start=%d stride=%d)", maxSlots, rangeStart, stride)
		}

		now := opts.now()
		acquired = PortLease{
			Slot:         chosenSlot,
			BasePort:     chosenBase,
			Stride:       stride,
			Session:      opts.Session,
			WorktreePath: worktreePath,
			PID:          pid,
			PGID:         opts.PGID,
			AcquiredAt:   now,
			HeartbeatAt:  now,
		}
		active = append(active, acquired)

		if err := writePortLeasesFileAtomic(leasesPath, active); err != nil {
			return err
		}

		scratchDir := ScratchDirForLease(acquired, scratchRoot)
		if err := os.MkdirAll(scratchDir, 0700); err != nil {
			return fmt.Errorf("create scratch dir %q: %w", scratchDir, err)
		}
		if err := os.Chmod(scratchDir, 0700); err != nil {
			return fmt.Errorf("chmod scratch dir %q: %w", scratchDir, err)
		}
		return nil
	})
	if err != nil {
		return PortLease{}, err
	}
	return acquired, nil
}

// ReleasePortLease removes the lease for the specified slot under flock.
func ReleasePortLease(opts PortLeaseOptions, slot int) error {
	return withPortLeasesLock(opts.stateDir(), syscall.LOCK_EX, func(leasesPath string) error {
		leases, err := readPortLeasesFile(leasesPath)
		if err != nil {
			return err
		}
		kept := make([]PortLease, 0, len(leases))
		for _, l := range leases {
			if l.Slot == slot {
				continue
			}
			kept = append(kept, l)
		}
		return writePortLeasesFileAtomic(leasesPath, kept)
	})
}

// ReleasePortLeaseByWorktree removes any lease matching worktreePath under flock.
func ReleasePortLeaseByWorktree(opts PortLeaseOptions, worktreePath string) error {
	target := filepath.Clean(strings.TrimSpace(worktreePath))
	if target == "" || target == "." {
		return fmt.Errorf("worktree path must not be empty")
	}
	return withPortLeasesLock(opts.stateDir(), syscall.LOCK_EX, func(leasesPath string) error {
		leases, err := readPortLeasesFile(leasesPath)
		if err != nil {
			return err
		}
		kept := make([]PortLease, 0, len(leases))
		for _, l := range leases {
			if l.WorktreePath != "" && filepath.Clean(l.WorktreePath) == target {
				continue
			}
			kept = append(kept, l)
		}
		return writePortLeasesFileAtomic(leasesPath, kept)
	})
}

// ListPortLeases returns all persisted port-block leases under a shared flock.
func ListPortLeases(opts PortLeaseOptions) ([]PortLease, error) {
	var leases []PortLease
	err := withPortLeasesLock(opts.stateDir(), syscall.LOCK_SH, func(leasesPath string) error {
		var readErr error
		leases, readErr = readPortLeasesFile(leasesPath)
		return readErr
	})
	if err != nil {
		return nil, err
	}
	return leases, nil
}

// HeartbeatPortLease updates HeartbeatAt for the specified slot under flock.
func HeartbeatPortLease(opts PortLeaseOptions, slot int) error {
	return withPortLeasesLock(opts.stateDir(), syscall.LOCK_EX, func(leasesPath string) error {
		leases, err := readPortLeasesFile(leasesPath)
		if err != nil {
			return err
		}
		found := false
		now := opts.now()
		for i := range leases {
			if leases[i].Slot == slot {
				leases[i].HeartbeatAt = now
				found = true
				break
			}
		}
		if !found {
			return fmt.Errorf("port lease for slot %d not found", slot)
		}
		return writePortLeasesFileAtomic(leasesPath, leases)
	})
}

// ScratchDirForLease returns the isolated per-worktree scratch directory path:
// <ScratchRoot>/<SanitiseSessionName(session)>/<slot>.
func ScratchDirForLease(lease PortLease, scratchRoot string) string {
	root := strings.TrimSpace(scratchRoot)
	if root == "" {
		root = DefaultScratchRoot(nil)
	}
	return filepath.Join(root, SanitiseSessionName(lease.Session), strconv.Itoa(lease.Slot))
}

// PortLeaseEnvMap builds the canonical FlightDeck port and scratch environment
// map for a leased worktree slot.
func PortLeaseEnvMap(lease PortLease, scratchRoot string) map[string]string {
	return map[string]string{
		"FLIGHTDECK_WORKTREE_SLOT": strconv.Itoa(lease.Slot),
		"FLIGHTDECK_PORT_BASE":     strconv.Itoa(lease.BasePort),
		"FLIGHTDECK_PORT_HTTP":     strconv.Itoa(lease.BasePort + 0),
		"FLIGHTDECK_PORT_MCP":      strconv.Itoa(lease.BasePort + 1),
		"FLIGHTDECK_PORT_METRICS":  strconv.Itoa(lease.BasePort + 2),
		"FLIGHTDECK_SCRATCH_DIR":   ScratchDirForLease(lease, scratchRoot),
	}
}

func shellSingleQuote(val string) string {
	return "'" + strings.ReplaceAll(val, "'", `'\''`) + "'"
}

// FormatClaudeEnvExports renders envMap as deterministic POSIX `export KEY='val'`
// lines suitable for $CLAUDE_ENV_FILE and .env.flightdeck.
func FormatClaudeEnvExports(envMap map[string]string) string {
	if len(envMap) == 0 {
		return ""
	}
	keys := make([]string, 0, len(envMap))
	for k := range envMap {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var b strings.Builder
	for _, k := range keys {
		b.WriteString("export ")
		b.WriteString(k)
		b.WriteByte('=')
		b.WriteString(shellSingleQuote(envMap[k]))
		b.WriteByte('\n')
	}
	return b.String()
}

// WriteWorktreeEnvFile writes <worktreeRoot>/.env.flightdeck with 0640 permissions
// and registers .env.flightdeck in Git's info/exclude via `git rev-parse --git-path info/exclude`.
func WriteWorktreeEnvFile(worktreeRoot string, envMap map[string]string) (string, error) {
	root := strings.TrimSpace(worktreeRoot)
	if root == "" {
		return "", fmt.Errorf("worktreeRoot must not be empty")
	}
	envPath := filepath.Join(root, envFlightdeckFile)
	content := FormatClaudeEnvExports(envMap)

	if err := os.WriteFile(envPath, []byte(content), 0640); err != nil {
		return "", fmt.Errorf("write %q: %w", envPath, err)
	}
	if err := os.Chmod(envPath, 0640); err != nil {
		return "", fmt.Errorf("chmod %q: %w", envPath, err)
	}
	if err := ensureEnvGitExclude(root, envFlightdeckFile); err != nil {
		return "", err
	}
	return envPath, nil
}

func ensureEnvGitExclude(worktreeRoot, pattern string) error {
	cmd := exec.Command("git", "-C", worktreeRoot, "rev-parse", "--git-path", "info/exclude")
	out, err := cmd.Output()
	if err != nil {
		// Not a Git worktree (e.g. plain temp dir); nothing to exclude.
		return nil
	}
	excludePath := strings.TrimSpace(string(out))
	if excludePath == "" {
		return nil
	}
	if !filepath.IsAbs(excludePath) {
		excludePath = filepath.Join(worktreeRoot, excludePath)
	}

	if err := os.MkdirAll(filepath.Dir(excludePath), 0755); err != nil {
		return fmt.Errorf("create git exclude dir for %q: %w", excludePath, err)
	}

	existing, err := os.ReadFile(excludePath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("read git exclude %q: %w", excludePath, err)
	}

	for _, line := range strings.Split(string(existing), "\n") {
		if strings.TrimSpace(line) == pattern {
			return nil
		}
	}

	var updated bytes.Buffer
	updated.Write(existing)
	if len(existing) > 0 && existing[len(existing)-1] != '\n' {
		updated.WriteByte('\n')
	}
	updated.WriteString(pattern)
	updated.WriteByte('\n')

	if err := os.WriteFile(excludePath, updated.Bytes(), 0644); err != nil {
		return fmt.Errorf("write git exclude %q: %w", excludePath, err)
	}
	return nil
}
