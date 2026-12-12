package session

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
)

const (
	portLeasesFileName = "port-leases.json"
	portLeasesLockName = "port-leases.lock"
	envBSQFile         = ".env.bsq"
)

// PortLease records a contiguous TCP port-block lease and associated scratch directory.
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

// PortLeaseOptions configures port-block lease allocation and persistence.
type PortLeaseOptions struct {
	Session, WorktreePath, StateDir, ScratchRoot string
	PID, PGID, RangeStart, Stride, MaxSlots      int
	ProtectedPGIDs                               []int
	Getenv                                       func(string) string
	Now                                          func() time.Time
	PGIDAlive                                    func(pgid int) bool
	PathExists                                   func(path string) bool
	ProbePort                                    func(port int) error
}

func (o PortLeaseOptions) stateDir() string {
	return defaultStr(o.StateDir, bsq.ResolveStateFile(o.Getenv))
}

// ResolvedScratchRoot returns the resolved scratch directory root.
func (o PortLeaseOptions) ResolvedScratchRoot() string { return o.scratchRoot() }

func (o PortLeaseOptions) scratchRoot() string {
	return bsq.ResolveStringConfig(o.ScratchRoot, o.WorktreePath, bsq.EnvScratchRoot, bsq.DefaultScratchRoot(o.Getenv), o.Getenv)
}

func (o PortLeaseOptions) rangeStart() int {
	return int(bsq.ResolveInt64Config(int64(o.RangeStart), o.WorktreePath, bsq.EnvPortRangeStart, bsq.DefaultPortRangeStart, o.Getenv))
}

func (o PortLeaseOptions) stride() int {
	return int(bsq.ResolveInt64Config(int64(o.Stride), o.WorktreePath, bsq.EnvPortStride, bsq.DefaultPortStride, o.Getenv))
}

func (o PortLeaseOptions) maxSlots() int {
	return int(bsq.ResolveInt64Config(int64(o.MaxSlots), o.WorktreePath, bsq.EnvPortMaxSlots, bsq.DefaultPortMaxSlots, o.Getenv))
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
	return pgid > 1 && syscall.Kill(-pgid, 0) != syscall.ESRCH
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
	return pgid > 0 && slices.Contains(protected, pgid)
}

func withPortLeasesLock(stateDir string, how int, fn func(leasesPath string) error) error {
	if err := os.MkdirAll(stateDir, 0o700); err != nil {
		return fmt.Errorf("create bsq state dir %q: %w", stateDir, err)
	}
	lockPath := filepath.Join(stateDir, portLeasesLockName)
	f, err := os.OpenFile(lockPath, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return fmt.Errorf("open port leases lock %q: %w", lockPath, err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), how); err != nil {
		return fmt.Errorf("flock port leases lock %q: %w", lockPath, err)
	}
	defer func() { _ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN) }()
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
	slices.SortFunc(leases, func(a, b PortLease) int { return cmp.Compare(a.Slot, b.Slot) })
	return bsq.WriteJSONAtomic(leasesPath, leases, 0o600)
}

// AcquirePortLease acquires an exclusive flock on port-leases.lock, prunes stale
// leases, finds the lowest free slot, persists port-leases.json, and creates the scratch dir.
func AcquirePortLease(opts PortLeaseOptions) (PortLease, error) {
	if isProtectedPGID(opts.PGID, opts.ProtectedPGIDs) {
		return PortLease{}, fmt.Errorf("refusing to acquire port lease for protected pgid %d", opts.PGID)
	}
	rangeStart, stride, maxSlots := opts.rangeStart(), opts.stride(), opts.maxSlots()
	if rangeStart <= 0 || stride <= 0 || maxSlots <= 0 {
		return PortLease{}, fmt.Errorf("invalid port range configuration: start=%d stride=%d maxSlots=%d", rangeStart, stride, maxSlots)
	}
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
	err := withPortLeasesLock(opts.stateDir(), syscall.LOCK_EX, func(leasesPath string) error {
		existing, err := readPortLeasesFile(leasesPath)
		if err != nil {
			return err
		}
		active := make([]PortLease, 0, len(existing))
		usedSlots := make(map[int]bool, len(existing))
		for _, l := range existing {
			if (l.PGID > 1 && !opts.pgidAlive(l.PGID)) || (l.WorktreePath != "" && !opts.pathExists(l.WorktreePath)) {
				continue
			}
			active = append(active, l)
			usedSlots[l.Slot] = true
		}

		chosenSlot, chosenBase := -1, 0
		for s := 0; s < maxSlots; s++ {
			if usedSlots[s] {
				continue
			}
			base := rangeStart + s*stride
			free := true
			for p := base; p < base+stride; p++ {
				if opts.probePort(p) != nil {
					free = false
					break
				}
			}
			if free {
				chosenSlot, chosenBase = s, base
				break
			}
		}
		if chosenSlot < 0 {
			return fmt.Errorf("no free contiguous port block available across %d slots (start=%d stride=%d)", maxSlots, rangeStart, stride)
		}

		now := opts.now()
		acquired = PortLease{
			Slot: chosenSlot, BasePort: chosenBase, Stride: stride,
			Session: opts.Session, WorktreePath: worktreePath,
			PID: pid, PGID: opts.PGID, AcquiredAt: now, HeartbeatAt: now,
		}
		if err := writePortLeasesFileAtomic(leasesPath, append(active, acquired)); err != nil {
			return err
		}
		scratchDir := ScratchDirForLease(acquired, scratchRoot)
		if err := os.MkdirAll(scratchDir, 0o700); err != nil {
			return fmt.Errorf("create scratch dir %q: %w", scratchDir, err)
		}
		if err := os.Chmod(scratchDir, 0o700); err != nil {
			return fmt.Errorf("chmod scratch dir %q: %w", scratchDir, err)
		}
		return nil
	})
	return acquired, err
}

func releasePortLeasesWhere(opts PortLeaseOptions, drop func(PortLease) bool) error {
	return withPortLeasesLock(opts.stateDir(), syscall.LOCK_EX, func(leasesPath string) error {
		leases, err := readPortLeasesFile(leasesPath)
		if err != nil {
			return err
		}
		kept := make([]PortLease, 0, len(leases))
		for _, l := range leases {
			if !drop(l) {
				kept = append(kept, l)
			}
		}
		return writePortLeasesFileAtomic(leasesPath, kept)
	})
}

// ReleasePortLease removes the lease for the specified slot under flock.
func ReleasePortLease(opts PortLeaseOptions, slot int) error {
	return releasePortLeasesWhere(opts, func(l PortLease) bool { return l.Slot == slot })
}

// ReleasePortLeaseByWorktree removes any lease matching worktreePath under flock.
func ReleasePortLeaseByWorktree(opts PortLeaseOptions, worktreePath string) error {
	target := filepath.Clean(strings.TrimSpace(worktreePath))
	if target == "" || target == "." {
		return fmt.Errorf("worktree path must not be empty")
	}
	return releasePortLeasesWhere(opts, func(l PortLease) bool {
		return l.WorktreePath != "" && filepath.Clean(l.WorktreePath) == target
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
	return leases, err
}

// HeartbeatPortLease updates HeartbeatAt for the specified slot under flock.
func HeartbeatPortLease(opts PortLeaseOptions, slot int) error {
	return withPortLeasesLock(opts.stateDir(), syscall.LOCK_EX, func(leasesPath string) error {
		leases, err := readPortLeasesFile(leasesPath)
		if err != nil {
			return err
		}
		now := opts.now()
		for i := range leases {
			if leases[i].Slot == slot {
				leases[i].HeartbeatAt = now
				return writePortLeasesFileAtomic(leasesPath, leases)
			}
		}
		return fmt.Errorf("port lease for slot %d not found", slot)
	})
}

// ScratchDirForLease returns <ScratchRoot>/<SanitiseSessionName(session)>/<slot>.
func ScratchDirForLease(lease PortLease, scratchRoot string) string {
	return filepath.Join(defaultStr(scratchRoot, bsq.DefaultScratchRoot(nil)), bsq.SanitiseSessionName(lease.Session), strconv.Itoa(lease.Slot))
}

// PortLeaseEnvMap builds the canonical BorderSquirrel port and scratch environment map.
func PortLeaseEnvMap(lease PortLease, scratchRoot string) map[string]string {
	return map[string]string{
		"BSQ_WORKTREE_SLOT": strconv.Itoa(lease.Slot),
		"BSQ_PORT_BASE":     strconv.Itoa(lease.BasePort),
		"BSQ_PORT_HTTP":     strconv.Itoa(lease.BasePort),
		"BSQ_PORT_MCP":      strconv.Itoa(lease.BasePort + 1),
		"BSQ_PORT_METRICS":  strconv.Itoa(lease.BasePort + 2),
		"BSQ_SCRATCH_DIR":   ScratchDirForLease(lease, scratchRoot),
	}
}

// FormatClaudeEnvExports renders envMap as deterministic POSIX `export KEY='val'` lines.
func FormatClaudeEnvExports(envMap map[string]string) string {
	if len(envMap) == 0 {
		return ""
	}
	var b strings.Builder
	for _, k := range slices.Sorted(maps.Keys(envMap)) {
		fmt.Fprintf(&b, "export %s='%s'\n", k, strings.ReplaceAll(envMap[k], "'", `'\''`))
	}
	return b.String()
}

// WriteWorktreeEnvFile writes <worktreeRoot>/.env.bsq (0640) and registers it in Git's info/exclude.
func WriteWorktreeEnvFile(worktreeRoot string, envMap map[string]string) (string, error) {
	root := strings.TrimSpace(worktreeRoot)
	if root == "" {
		return "", fmt.Errorf("worktreeRoot must not be empty")
	}
	envPath := filepath.Join(root, envBSQFile)
	if err := bsq.WriteFileAtomic(envPath, []byte(FormatClaudeEnvExports(envMap)), 0o640); err != nil {
		return "", fmt.Errorf("write %q: %w", envPath, err)
	}
	if err := bsq.EnsureGitInfoExcludeOptional(root, envBSQFile); err != nil {
		return "", err
	}
	return envPath, nil
}
