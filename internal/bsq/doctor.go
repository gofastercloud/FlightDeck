package bsq

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/acorn"
	"github.com/gofastercloud/bordersquirrel/internal/dash"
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
	Home                  string
	XDGConfigHome         string
	Workdir               string
	StateDir              string
	Backend               Backend
	BlinktAddr            string
	WebListenAddr         string
	WebAuthEnabled        bool
	RemoteHost            string
	Acorn                 string
	OrgPackDir            string
	Project               string
	DetectProjectRepos    func(project string, explicit []string, opts FleetOptions) []string
	RepoVisibilityFetcher RepoVisibilityFetcher
	RemoteRunner          RemoteDoctorRunner
	Getenv                func(string) string
	LookPath              func(string) (string, error)
	RunCmd                func(name string, args ...string) ([]byte, error)
	ProbeHTTP             func(addr string) bool
	CheckExecutable       func(binPath string) error
	RunPreToolUseDryRun   func(binPath string, backend Backend) ([]byte, error)
}

// RemoteDoctorOptions configures `flightdeck doctor --remote <host>`.
type RemoteDoctorOptions struct {
	Host               string
	Backend            Backend
	RexTimeout         time.Duration
	ClockSkewTolerance time.Duration
	Runner             RemoteDoctorRunner
}

// RemoteDoctorRunner probes a remote Rex host for pre-flight diagnostics.
type RemoteDoctorRunner interface {
	ProbeHost(host string, timeout time.Duration) (RemoteHostProbe, error)
}

// RemoteHostProbe captures the remote host's Rex, toolchain, resource, and clock telemetry.
type RemoteHostProbe struct {
	RexVersion     string
	RexAPIRecv     int
	OS             string
	Arch           string
	NProc          int
	MemAvailMiB    int
	GitVersion     string
	GoVersion      string
	GHVersion      string
	GHAuthed       bool
	AgentBin       string
	FlightDeckBin  string
	RemoteUnixNano int64
	LocalUnixNano  int64
	RaceSupported  bool
	RaceProbeError string
	MaxOpenFiles   int
	FSAvailable    bool
}

const (
	minRemoteRexAPIRevision = 31
	minGitMajorVersion      = 2
	minGitMinorVersion      = 38
	minRemoteMemAvailMiB    = 1024
	minRemoteOpenFiles      = 4096
)

var (
	rexVersionLineRE = regexp.MustCompile(`(?m)^version:\s*(\S+)`)
	rexAPIRevLineRE  = regexp.MustCompile(`(?m)^api:\s*revision\s+(\d+)`)
	gitVersionRE     = regexp.MustCompile(`(\d+)\.(\d+)`)
)

// RunDoctor executes the FlightDeck environment health checks in order.
// When RemoteHost is set, it delegates to RunRemoteDoctor.
func RunDoctor(opts DoctorOptions) []CheckResult {
	if strings.TrimSpace(opts.RemoteHost) != "" {
		return RunRemoteDoctor(RemoteDoctorOptions{
			Host:    opts.RemoteHost,
			Backend: opts.Backend,
			Runner:  opts.RemoteRunner,
		})
	}

	backend, err := ResolveBackend(string(opts.Backend))
	if err != nil {
		return []CheckResult{{Name: "backend", Status: CheckFail, Detail: err.Error()}}
	}

	getenv := resolveGetenv(opts.Getenv)
	home := opts.Home
	xdgConfigHome := opts.XDGConfigHome
	if home == "" {
		home, _ = os.UserHomeDir()
		if xdgConfigHome == "" {
			xdgConfigHome = getenv("XDG_CONFIG_HOME")
		}
	}
	workdir := strings.TrimSpace(opts.Workdir)
	if workdir == "" {
		if wd, wdErr := os.Getwd(); wdErr == nil {
			workdir = wd
		} else {
			workdir = "."
		}
	}
	blinktAddr := opts.BlinktAddr
	if blinktAddr == "" {
		blinktAddr = getenv("BLINKT_ADDR")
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
	checkExec := opts.CheckExecutable
	if checkExec == nil {
		checkExec = defaultCheckExecutable
	}
	runDryRun := opts.RunPreToolUseDryRun
	if runDryRun == nil {
		runDryRun = defaultRunPreToolUseDryRun
	}

	webAddr := ResolveStringConfig(opts.WebListenAddr, workdir, EnvWebListenAddr, DefaultWebListenAddr, getenv)
	webPort := webPortFromAddr(webAddr)

	if backend == BackendClaude {
		results := make([]CheckResult, 0, 15)
		results = append(results, checkBinary("rex", lookPath))
		results = append(results, checkBinary("claude", lookPath))
		results = append(results, checkClaudeAgentTeamsDoctor(lookPath, runCmd))
		ghAppRes := checkGHApp(home, xdgConfigHome, getenv)
		ghAppHealthy := ghAppRes.Status == CheckPass && strings.HasPrefix(ghAppRes.Detail, "configured ")
		results = append(results, checkGHAuth(lookPath, runCmd, ghAppHealthy))
		results = append(results, ghAppRes)
		settingsRes, hookBin := checkClaudeSettingsJSON(home, checkExec)
		results = append(results, settingsRes)
		results = append(results, checkPreToolUseDryRun(hookBin, backend, runDryRun))
		results = append(results, checkClaudeCosRules(home))
		results = append(results, checkClaudeRexSkill(home))
		results = append(results, checkRexLuaModule(home, xdgConfigHome))
		results = append(results, checkGrantKey(workdir, getenv))
		results = append(results, checkGitHooks(workdir, runCmd))
		results = append(results, checkPortLeases(opts.StateDir, getenv))
		results = append(results, checkBlinkt(blinktAddr, probeHTTP))
		results = append(results, CheckTailscaleFunnel(webPort, opts.WebAuthEnabled, lookPath, runCmd))
		results = append(results, checkAcorn(opts, workdir, home, xdgConfigHome, getenv, lookPath)...)
		results = append(results, checkRepoEnvFile(workdir)...)
		results = append(results, legacyCleanupCheck(home, xdgConfigHome, workdir, getenv)...)
		results = append(results, checkProjectVisibility(opts, workdir, getenv)...)
		return results
	}

	results := make([]CheckResult, 0, 14)
	results = append(results, checkBinary("rex", lookPath))
	results = append(results, checkBinary("agy", lookPath))
	ghAppRes := checkGHApp(home, xdgConfigHome, getenv)
	ghAppHealthy := ghAppRes.Status == CheckPass && strings.HasPrefix(ghAppRes.Detail, "configured ")
	results = append(results, checkGHAuth(lookPath, runCmd, ghAppHealthy))
	results = append(results, ghAppRes)
	hooksRes, hookBin := checkHooksJSON(home, checkExec)
	results = append(results, hooksRes)
	results = append(results, checkPreToolUseDryRun(hookBin, backend, runDryRun))
	results = append(results, checkCosRules(home))
	results = append(results, checkRexSkill(home))
	results = append(results, checkRexLuaModule(home, xdgConfigHome))
	results = append(results, checkGrantKey(workdir, getenv))
	results = append(results, checkGitHooks(workdir, runCmd))
	results = append(results, checkPortLeases(opts.StateDir, getenv))
	results = append(results, checkBlinkt(blinktAddr, probeHTTP))
	results = append(results, CheckTailscaleFunnel(webPort, opts.WebAuthEnabled, lookPath, runCmd))
	results = append(results, checkAcorn(opts, workdir, home, xdgConfigHome, getenv, lookPath)...)
	results = append(results, checkRepoEnvFile(workdir)...)
	results = append(results, legacyCleanupCheck(home, xdgConfigHome, workdir, getenv)...)
	results = append(results, checkProjectVisibility(opts, workdir, getenv)...)
	return results
}

// RunRemoteDoctor executes the 10-point RFC-001 remote host pre-flight checks.
func RunRemoteDoctor(opts RemoteDoctorOptions) []CheckResult {
	host := strings.TrimSpace(opts.Host)
	if host == "" {
		return []CheckResult{{Name: "rex-reachability", Status: CheckFail, Detail: "remote host is required"}}
	}
	backend, err := ResolveBackend(string(opts.Backend))
	if err != nil {
		return []CheckResult{{Name: "rex-reachability", Status: CheckFail, Detail: err.Error()}}
	}

	var explicitTimeout *time.Duration
	if opts.RexTimeout > 0 {
		t := opts.RexTimeout
		explicitTimeout = &t
	}
	timeout := ResolveDurationConfig(explicitTimeout, "", EnvRexTimeout, DefaultRexTimeout, false, os.Getenv)

	var explicitTol *time.Duration
	if opts.ClockSkewTolerance > 0 {
		t := opts.ClockSkewTolerance
		explicitTol = &t
	}
	skewTol := ResolveDurationConfig(explicitTol, "", EnvClockSkewTolerance, DefaultClockSkewTolerance, true, os.Getenv)

	runner := opts.Runner
	if runner == nil {
		runner = newRexRemoteDoctorRunner(backend, timeout)
	}

	probe, err := runner.ProbeHost(host, timeout)
	if err != nil {
		return []CheckResult{{Name: "rex-reachability", Status: CheckFail, Detail: err.Error()}}
	}

	results := make([]CheckResult, 0, 10)
	results = append(results, CheckResult{Name: "rex-reachability", Status: CheckPass, Detail: host})

	// 2. rex-api-version
	if probe.RexAPIRecv >= minRemoteRexAPIRevision {
		detail := fmt.Sprintf("api %d", probe.RexAPIRecv)
		if probe.RexVersion != "" {
			detail = fmt.Sprintf("api %d (%s)", probe.RexAPIRecv, probe.RexVersion)
		}
		results = append(results, CheckResult{Name: "rex-api-version", Status: CheckPass, Detail: detail})
	} else {
		results = append(results, CheckResult{
			Name:   "rex-api-version",
			Status: CheckFail,
			Detail: fmt.Sprintf("incompatible api revision %d (require >= %d)", probe.RexAPIRecv, minRemoteRexAPIRevision),
		})
	}

	// 3. rex-fs-block
	if probe.FSAvailable {
		results = append(results, CheckResult{Name: "rex-fs-block", Status: CheckPass, Detail: "fs block active"})
	} else {
		results = append(results, CheckResult{Name: "rex-fs-block", Status: CheckFail, Detail: "--no-fs active or fs block unavailable"})
	}

	// 4. bsq-remote
	if strings.TrimSpace(probe.FlightDeckBin) == "" {
		results = append(results, CheckResult{Name: "bsq-remote", Status: CheckFail, Detail: "bsq binary missing on remote host"})
	} else {
		results = append(results, CheckResult{Name: "bsq-remote", Status: CheckPass, Detail: probe.FlightDeckBin})
	}

	// 5. agent-backend
	if strings.TrimSpace(probe.AgentBin) == "" {
		results = append(results, CheckResult{
			Name:   "agent-backend",
			Status: CheckFail,
			Detail: fmt.Sprintf("%s binary missing on remote host", backend),
		})
	} else {
		results = append(results, CheckResult{Name: "agent-backend", Status: CheckPass, Detail: probe.AgentBin})
	}

	// 6. git-merge-tree
	if maj, min, ok := parseGitVersion(probe.GitVersion); ok && (maj > minGitMajorVersion || (maj == minGitMajorVersion && min >= minGitMinorVersion)) {
		results = append(results, CheckResult{Name: "git-merge-tree", Status: CheckPass, Detail: probe.GitVersion})
	} else {
		results = append(results, CheckResult{
			Name:   "git-merge-tree",
			Status: CheckFail,
			Detail: fmt.Sprintf("git >= %d.%d required (got %q)", minGitMajorVersion, minGitMinorVersion, probe.GitVersion),
		})
	}

	// 7. gh-auth
	if probe.GHAuthed {
		detail := "authenticated"
		if strings.TrimSpace(probe.GHVersion) != "" {
			detail = fmt.Sprintf("authenticated (%s)", probe.GHVersion)
		}
		results = append(results, CheckResult{Name: "gh-auth", Status: CheckPass, Detail: detail})
	} else {
		results = append(results, CheckResult{Name: "gh-auth", Status: CheckWarn, Detail: "gh missing or unauthenticated"})
	}

	// 8. go-race
	if strings.TrimSpace(probe.GoVersion) == "" {
		results = append(results, CheckResult{Name: "go-race", Status: CheckFail, Detail: "go missing on remote host"})
	} else if probe.RaceSupported {
		results = append(results, CheckResult{Name: "go-race", Status: CheckPass, Detail: probe.GoVersion})
	} else {
		detail := fmt.Sprintf("%s: -race unsupported (e.g. VMA=39 ARM64); CI covers -race", probe.GoVersion)
		if strings.TrimSpace(probe.RaceProbeError) != "" {
			detail = fmt.Sprintf("%s: -race probe failed (%s); CI covers -race", probe.GoVersion, probe.RaceProbeError)
		}
		results = append(results, CheckResult{
			Name:   "go-race",
			Status: CheckWarn,
			Detail: detail,
		})
	}

	// 9. clock-skew
	if probe.RemoteUnixNano == 0 || probe.LocalUnixNano == 0 {
		results = append(results, CheckResult{Name: "clock-skew", Status: CheckWarn, Detail: "clock timestamp unavailable"})
	} else {
		offset := time.Duration(probe.RemoteUnixNano - probe.LocalUnixNano)
		if offset < 0 {
			offset = -offset
		}
		if offset <= skewTol {
			results = append(results, CheckResult{
				Name:   "clock-skew",
				Status: CheckPass,
				Detail: fmt.Sprintf("offset %s (tolerance %s)", offset.Round(time.Millisecond), skewTol),
			})
		} else {
			results = append(results, CheckResult{
				Name:   "clock-skew",
				Status: CheckWarn,
				Detail: fmt.Sprintf("offset %s exceeds tolerance %s", offset.Round(time.Millisecond), skewTol),
			})
		}
	}

	// 10. host-headroom
	if probe.MemAvailMiB >= minRemoteMemAvailMiB && probe.MaxOpenFiles >= minRemoteOpenFiles {
		results = append(results, CheckResult{
			Name:   "host-headroom",
			Status: CheckPass,
			Detail: fmt.Sprintf("mem=%dMiB, nofile=%d, nproc=%d", probe.MemAvailMiB, probe.MaxOpenFiles, probe.NProc),
		})
	} else {
		results = append(results, CheckResult{
			Name:   "host-headroom",
			Status: CheckWarn,
			Detail: fmt.Sprintf("tight resources (mem=%dMiB, nofile=%d): recommend lowering max_parallel_builders", probe.MemAvailMiB, probe.MaxOpenFiles),
		})
	}

	return results
}

func parseGitVersion(raw string) (int, int, bool) {
	m := gitVersionRE.FindStringSubmatch(raw)
	if len(m) != 3 {
		return 0, 0, false
	}
	maj, err1 := strconv.Atoi(m[1])
	min, err2 := strconv.Atoi(m[2])
	if err1 != nil || err2 != nil {
		return 0, 0, false
	}
	return maj, min, true
}

type rexRemoteDoctorRunner struct {
	backend Backend
	client  *RexRemoteClient
}

func newRexRemoteDoctorRunner(backend Backend, timeout time.Duration) *rexRemoteDoctorRunner {
	cfg := ResolveRexRemoteConfig("", RexRemoteConfig{Timeout: timeout}, os.Getenv)
	return &rexRemoteDoctorRunner{
		backend: backend,
		client:  NewRexRemoteClient(RexRemoteOptions{Config: cfg}),
	}
}

func (r *rexRemoteDoctorRunner) ProbeHost(host string, timeout time.Duration) (RemoteHostProbe, error) {
	if timeout <= 0 {
		timeout = DefaultRexTimeout
	}

	// 1. Verify reachability via `rex -S <host> ls --json` and pick a live target session.
	lsCtx, lsCancel := context.WithTimeout(context.Background(), timeout)
	defer lsCancel()
	lsOut, err := r.client.runner.RunRex(lsCtx, []string{"-S", host, "ls", "--json"})
	if err != nil {
		return RemoteHostProbe{}, fmt.Errorf("rex -S %s ls --json failed: %w", host, formatRexCmdErr(err, lsOut))
	}
	targetSession := selectRemoteDoctorSession(lsOut)

	probe := RemoteHostProbe{}

	// 2. Query `rex -S <host> server status`.
	statusCtx, statusCancel := context.WithTimeout(context.Background(), timeout)
	defer statusCancel()
	if statusOut, err := r.client.runner.RunRex(statusCtx, []string{"-S", host, "server", "status"}); err == nil {
		if m := rexVersionLineRE.FindSubmatch(statusOut); len(m) == 2 {
			probe.RexVersion = string(m[1])
		}
		if m := rexAPIRevLineRE.FindSubmatch(statusOut); len(m) == 2 {
			probe.RexAPIRecv, _ = strconv.Atoi(string(m[1]))
		}
	}

	// Derive per-step RPC context budget from RunTimeout + CPTimeout + control-plane timeout
	// so ProbeHost never truncates r.client.cfg.RunTimeout.
	runTimeout := r.client.cfg.RunTimeout
	if runTimeout <= 0 {
		runTimeout = DefaultRexRunTimeout
	}
	cpTimeout := r.client.cfg.CPTimeout
	if cpTimeout <= 0 {
		cpTimeout = DefaultRexCPTimeout
	}
	probeTimeout := runTimeout + cpTimeout + timeout

	// 3. Fast base probe via RexRemoteClient.Run (also exercises rex cp FS block).
	agentBinName := "agy"
	if r.backend == BackendClaude {
		agentBinName = "claude"
	}
	baseScript := fmt.Sprintf(`
export PATH="$HOME/.local/bin:$HOME/go/bin:/usr/local/go/bin:$PATH"
os=$(uname -s 2>/dev/null || true)
arch=$(uname -m 2>/dev/null || true)
nproc=$(nproc 2>/dev/null || sysctl -n hw.ncpu 2>/dev/null || echo 1)
mem_mib=$(awk '/MemAvailable:/ {printf "%%d", $2/1024; found=1; exit} END {if (!found) print 0}' /proc/meminfo 2>/dev/null || echo 0)
if [ "$mem_mib" = "0" ] && command -v sysctl >/dev/null 2>&1; then
  mem_bytes=$(sysctl -n hw.memsize 2>/dev/null || echo 0)
  mem_mib=$((mem_bytes / 1048576))
fi
git_v=$(git --version 2>/dev/null || true)
go_v=$(go version 2>/dev/null || true)
gh_v=$(gh --version 2>/dev/null | head -n1 || true)
gh_auth=0
if command -v gh >/dev/null 2>&1 && gh auth status >/dev/null 2>&1; then gh_auth=1; fi
agent_bin=$(command -v %s 2>/dev/null || true)
fd_bin=$(command -v bsq 2>/dev/null || true)
ts_ns=$(date +%%s%%N 2>/dev/null || true)
case "$ts_ns" in
  ""|*N*) ts_ns="$(date +%%s 2>/dev/null || echo 0)000000000" ;;
esac
nofile=$(ulimit -n 2>/dev/null || echo 0)
printf 'OS=%%s\nARCH=%%s\nNPROC=%%s\nMEM=%%s\nGIT=%%s\nGO=%%s\nGH=%%s\nGH_AUTH=%%s\nAGENT=%%s\nFD=%%s\nTS_NS=%%s\nNOFILE=%%s\n' \
  "$os" "$arch" "$nproc" "$mem_mib" "$git_v" "$go_v" "$gh_v" "$gh_auth" "$agent_bin" "$fd_bin" "$ts_ns" "$nofile"
`, agentBinName)

	baseCtx, baseCancel := context.WithTimeout(context.Background(), probeTimeout)
	defer baseCancel()
	res, runErr := r.client.Run(baseCtx, host, RemoteRunRequest{
		Session:         targetSession,
		Command:         baseScript,
		CheckBlockChurn: true,
	})
	probe.LocalUnixNano = time.Now().UnixNano()
	if runErr != nil {
		if errMsg := strings.TrimSpace(string(res.Stderr)); errMsg != "" && !strings.Contains(runErr.Error(), errMsg) {
			return RemoteHostProbe{}, fmt.Errorf("remote probe on %s failed: %w: %s", host, runErr, errMsg)
		}
		return RemoteHostProbe{}, fmt.Errorf("remote probe on %s failed: %w", host, runErr)
	}
	probe.FSAvailable = true
	parseRemoteProbeOutput(&probe, string(res.Stdout))

	// 4. Separate bounded -race probe (only when Go is present) so a slow/cold
	// compile never poisons or times out the base probe.
	if strings.TrimSpace(probe.GoVersion) != "" {
		raceCtx, raceCancel := context.WithTimeout(context.Background(), probeTimeout)
		defer raceCancel()

		raceSecs := max(int(runTimeout.Seconds()), 1)
		raceScript := fmt.Sprintf(`
export PATH="$HOME/.local/bin:$HOME/go/bin:/usr/local/go/bin:$PATH"
race_ok=0
if command -v go >/dev/null 2>&1; then
  tmpd=$(mktemp -d 2>/dev/null || true)
  if [ -n "$tmpd" ]; then
    printf 'package main\nfunc main(){}\n' > "$tmpd/main.go"
    if command -v timeout >/dev/null 2>&1; then
      if timeout %d go run -race "$tmpd/main.go" >/dev/null 2>&1; then race_ok=1; fi
    else
      if go run -race "$tmpd/main.go" >/dev/null 2>&1; then race_ok=1; fi
    fi
    rm -rf "$tmpd"
  fi
fi
printf 'RACE=%%s\n' "$race_ok"
`, raceSecs)

		raceRes, raceErr := r.client.Run(raceCtx, host, RemoteRunRequest{
			Session:         targetSession,
			Command:         raceScript,
			CheckBlockChurn: true,
		})
		if raceErr != nil {
			probe.RaceSupported = false
			probe.RaceProbeError = raceErr.Error()
		} else {
			parseRemoteProbeOutput(&probe, string(raceRes.Stdout))
		}
	}

	return probe, nil
}

// selectRemoteDoctorSession parses `rex ls --json` output and chooses an
// existing live session for doctor probes, preferring any managed `BS-*`
// session and otherwise falling back to the first live session.
// Returns "" when no live sessions exist.
func selectRemoteDoctorSession(lsOut []byte) string {
	var resp struct {
		Sessions []RexSessionInfo `json:"sessions"`
	}
	if err := json.Unmarshal(lsOut, &resp); err != nil {
		return ""
	}
	var fallback string
	for _, s := range resp.Sessions {
		name := strings.TrimSpace(s.Label)
		if name == "" {
			name = strings.TrimSpace(s.SessionID)
		}
		if name == "" {
			continue
		}
		if IsManagedSessionName(name) {
			return name
		}
		if fallback == "" {
			fallback = name
		}
	}
	return fallback
}

func parseRemoteProbeOutput(probe *RemoteHostProbe, stdout string) {
	for _, line := range strings.Split(stdout, "\n") {
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		switch k {
		case "OS":
			probe.OS = v
		case "ARCH":
			probe.Arch = v
		case "NPROC":
			probe.NProc, _ = strconv.Atoi(v)
		case "MEM":
			probe.MemAvailMiB, _ = strconv.Atoi(v)
		case "GIT":
			probe.GitVersion = v
		case "GO":
			probe.GoVersion = v
		case "GH":
			probe.GHVersion = v
		case "GH_AUTH":
			probe.GHAuthed = v == "1"
		case "AGENT":
			probe.AgentBin = v
		case "FD":
			probe.FlightDeckBin = v
		case "TS_NS":
			probe.RemoteUnixNano, _ = strconv.ParseInt(v, 10, 64)
		case "NOFILE":
			probe.MaxOpenFiles, _ = strconv.Atoi(v)
		case "RACE":
			probe.RaceSupported = v == "1"
		}
	}
}

func defaultCheckExecutable(binPath string) error {
	if strings.HasPrefix(binPath, "~/") || binPath == "~" {
		return fmt.Errorf("tilde path %q is not allowed; use an absolute path", binPath)
	}
	if !filepath.IsAbs(binPath) {
		return fmt.Errorf("binary path %q must be absolute", binPath)
	}
	info, err := os.Stat(binPath)
	if err != nil {
		return fmt.Errorf("stat %s: %w", binPath, err)
	}
	if info.IsDir() {
		return fmt.Errorf("%s is a directory", binPath)
	}
	if info.Mode().Perm()&0o111 == 0 {
		return fmt.Errorf("%s is not executable (mode %04o)", binPath, info.Mode().Perm())
	}
	return nil
}

func extractCommandBinary(cmd string) string {
	trimmed := strings.TrimSpace(cmd)
	if trimmed == "" {
		return ""
	}
	if strings.HasPrefix(trimmed, "\"") {
		if end := strings.IndexByte(trimmed[1:], '"'); end >= 0 {
			return trimmed[1 : 1+end]
		}
	}
	fields := strings.Fields(trimmed)
	if len(fields) == 0 {
		return ""
	}
	return fields[0]
}

func checkBinary(name string, lookPath func(string) (string, error)) CheckResult {
	path, err := lookPath(name)
	if err != nil {
		return CheckResult{Name: name, Status: CheckFail, Detail: "not found in PATH"}
	}
	return CheckResult{Name: name, Status: CheckPass, Detail: path}
}

func checkGHAuth(lookPath func(string) (string, error), runCmd func(string, ...string) ([]byte, error), ghAppHealthy bool) CheckResult {
	if _, err := lookPath("gh"); err != nil {
		return CheckResult{Name: "gh auth", Status: CheckFail, Detail: "gh not found in PATH"}
	}
	out, err := runCmd("gh", "auth", "status")
	if err != nil {
		if ghAppHealthy {
			return CheckResult{Name: "gh auth", Status: CheckPass, Detail: "optional (authenticated via GitHub App)"}
		}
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

func checkGHApp(home, xdgConfigHome string, getenv func(string) string) CheckResult {
	get := resolveGetenv(getenv)
	docGetenv := func(k string) string {
		if v := strings.TrimSpace(get(k)); v != "" {
			return v
		}
		if k == "XDG_CONFIG_HOME" && strings.TrimSpace(xdgConfigHome) != "" {
			return xdgConfigHome
		}
		if k == "HOME" && strings.TrimSpace(home) != "" {
			return home
		}
		return ""
	}
	// When opts.Home is explicitly provided in DoctorOptions, isolate HOME/XDG_CONFIG_HOME
	// from the host environment unless explicitly overridden via getenv.
	if strings.TrimSpace(home) != "" {
		docGetenv = func(k string) string {
			if k == "HOME" {
				return home
			}
			if k == "XDG_CONFIG_HOME" {
				if v := strings.TrimSpace(get("XDG_CONFIG_HOME")); v != "" {
					return v
				}
				return xdgConfigHome
			}
			return get(k)
		}
	}

	cfg, ok, err := ResolveGHAppConfig("", docGetenv)
	if err != nil {
		return CheckResult{Name: "github-app", Status: CheckFail, Detail: err.Error()}
	}
	if !ok {
		return CheckResult{Name: "github-app", Status: CheckPass, Detail: "GitHub App not configured; using local gh CLI fallback"}
	}

	pemBytes, err := loadGHAppPrivateKeyPEM(cfg)
	if err != nil {
		return CheckResult{Name: "github-app", Status: CheckFail, Detail: err.Error()}
	}
	if _, err := ParseRSAPrivateKeyPEM(pemBytes); err != nil {
		return CheckResult{Name: "github-app", Status: CheckFail, Detail: fmt.Sprintf("invalid GitHub App RSA private key %s: %v", cfg.PrivateKeyPath, err)}
	}

	if strings.TrimSpace(docGetenv("BSQ_GH_APP_OFFLINE")) != "1" {
		ts := NewGHAppTokenSource(cfg)
		client := NewGHClient(cfg.APIBaseURL, ts.For("cos"), cfg.HTTPClient)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := client.VerifyInstallation(ctx); err != nil {
			return CheckResult{Name: "github-app", Status: CheckFail, Detail: fmt.Sprintf("GitHub App verification failed: %v", err)}
		}
	}

	return CheckResult{
		Name:   "github-app",
		Status: CheckPass,
		Detail: fmt.Sprintf("configured (app %s, installation %s)", cfg.AppID, cfg.InstallationID),
	}
}

func checkHooksJSON(home string, checkExec func(string) error) (CheckResult, string) {
	hooksPath := filepath.Join(home, ".gemini", "config", "hooks.json")
	data, err := os.ReadFile(hooksPath)
	if err != nil {
		return CheckResult{Name: "hooks.json", Status: CheckFail, Detail: fmt.Sprintf("cannot read %s: %v", hooksPath, err)}, ""
	}
	var parsed map[string]any
	if err := json.Unmarshal(data, &parsed); err != nil {
		return CheckResult{Name: "hooks.json", Status: CheckFail, Detail: fmt.Sprintf("invalid JSON in %s: %v", hooksPath, err)}, ""
	}

	required := []string{"SessionStart", "PreInvocation", "PreToolUse", "Stop"}
	var missing []string
	var execErrs []string
	var preToolUseBin string

	for _, ev := range required {
		entries, ok := findHookEventEntries(parsed, ev)
		if !ok {
			missing = append(missing, ev)
			continue
		}
		for _, entry := range entries {
			m, ok := entry.(map[string]any)
			if !ok {
				continue
			}
			cmd, _ := m["command"].(string)
			bin := extractCommandBinary(cmd)
			if bin == "" {
				execErrs = append(execErrs, fmt.Sprintf("%s: empty command", ev))
				continue
			}
			if err := checkExec(bin); err != nil {
				execErrs = append(execErrs, fmt.Sprintf("%s: %v", ev, err))
				continue
			}
			if ev == "PreToolUse" && preToolUseBin == "" {
				preToolUseBin = bin
			}
		}
	}
	if len(missing) > 0 {
		return CheckResult{
			Name:   "hooks.json",
			Status: CheckFail,
			Detail: fmt.Sprintf("missing events: %s", strings.Join(missing, ", ")),
		}, preToolUseBin
	}
	if len(execErrs) > 0 {
		return CheckResult{
			Name:   "hooks.json",
			Status: CheckFail,
			Detail: strings.Join(execErrs, "; "),
		}, ""
	}
	return CheckResult{Name: "hooks.json", Status: CheckPass, Detail: hooksPath}, preToolUseBin
}

func findHookEventEntries(doc map[string]any, event string) ([]any, bool) {
	if items, ok := doc[event].([]any); ok && len(items) > 0 {
		return items, true
	}
	for _, v := range doc {
		if group, ok := v.(map[string]any); ok {
			if items, ok := group[event].([]any); ok && len(items) > 0 {
				return items, true
			}
		}
	}
	return nil, false
}

func isNonEmptySlice(v any) bool {
	items, ok := v.([]any)
	return ok && len(items) > 0
}

func checkCosRules(home string) CheckResult {
	return checkCosRulesAt(filepath.Join(home, ".gemini", "config", "rules", "bsq-cos.md"))
}

func checkClaudeCosRules(home string) CheckResult {
	return checkCosRulesAt(filepath.Join(home, ".claude", "bsq-cos.md"))
}

func checkCosRulesAt(rulesPath string) CheckResult {
	data, err := os.ReadFile(rulesPath)
	if err != nil {
		return CheckResult{Name: "bsq-cos.md", Status: CheckFail, Detail: fmt.Sprintf("cannot read %s: %v", rulesPath, err)}
	}
	if len(strings.TrimSpace(string(data))) == 0 {
		return CheckResult{Name: "bsq-cos.md", Status: CheckFail, Detail: fmt.Sprintf("%s is empty", rulesPath)}
	}
	return CheckResult{Name: "bsq-cos.md", Status: CheckPass, Detail: rulesPath}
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

func checkClaudeSettingsJSON(home string, checkExec func(string) error) (CheckResult, string) {
	settingsPath := filepath.Join(home, ".claude", "settings.json")
	data, err := os.ReadFile(settingsPath)
	if err != nil {
		return CheckResult{Name: "settings.json", Status: CheckFail, Detail: fmt.Sprintf("cannot read %s: %v", settingsPath, err)}, ""
	}
	var parsed map[string]any
	if err := json.Unmarshal(data, &parsed); err != nil {
		return CheckResult{Name: "settings.json", Status: CheckFail, Detail: fmt.Sprintf("invalid JSON in %s: %v", settingsPath, err)}, ""
	}

	var problems []string
	envMap, _ := parsed["env"].(map[string]any)
	if val, _ := envMap["CLAUDE_CODE_EXPERIMENTAL_AGENT_TEAMS"].(string); val != "1" {
		problems = append(problems, "missing env.CLAUDE_CODE_EXPERIMENTAL_AGENT_TEAMS=1")
	}

	hooksMap, _ := parsed["hooks"].(map[string]any)
	requiredEvents := []string{
		"SessionStart",
		"PreToolUse",
		"UserPromptSubmit",
		"Stop",
		"StopFailure",
		"TeammateIdle",
		"CwdChanged",
		"SubagentStart",
	}
	nonMatcherEvents := map[string]bool{
		"UserPromptSubmit": true,
		"Stop":             true,
		"TeammateIdle":     true,
		"CwdChanged":       true,
		"WorktreeCreate":   true,
	}

	var preToolUseBin string
	for _, ev := range requiredEvents {
		if hooksMap == nil || !isNonEmptySlice(hooksMap[ev]) {
			problems = append(problems, "missing hooks."+ev)
		}
	}

	if hooksMap != nil {
		for ev, rawEntries := range hooksMap {
			entries, ok := rawEntries.([]any)
			if !ok {
				continue
			}
			for _, rawEntry := range entries {
				entry, ok := rawEntry.(map[string]any)
				if !ok {
					continue
				}
				if nonMatcherEvents[ev] {
					if _, hasMatcher := entry["matcher"]; hasMatcher {
						problems = append(problems, fmt.Sprintf("unexpected matcher key on non-matcher event %s", ev))
					}
				}
				innerHooks, _ := entry["hooks"].([]any)
				for _, rawHook := range innerHooks {
					h, ok := rawHook.(map[string]any)
					if !ok {
						continue
					}
					cmd, _ := h["command"].(string)
					bin := extractCommandBinary(cmd)
					if bin == "" {
						problems = append(problems, fmt.Sprintf("%s: empty command", ev))
						continue
					}
					if err := checkExec(bin); err != nil {
						problems = append(problems, fmt.Sprintf("%s: %v", ev, err))
						continue
					}
					if ev == "PreToolUse" && preToolUseBin == "" {
						preToolUseBin = bin
					}
				}
			}
		}
	}

	if len(problems) > 0 {
		return CheckResult{
			Name:   "settings.json",
			Status: CheckFail,
			Detail: strings.Join(problems, "; "),
		}, ""
	}
	return CheckResult{Name: "settings.json", Status: CheckPass, Detail: settingsPath}, preToolUseBin
}

func defaultRunPreToolUseDryRun(binPath string, backend Backend) ([]byte, error) {
	payload := `{"conversationId":"doctor-dry-run","toolCall":{"name":"edit_file","args":{"Path":"README.md"}}}`
	if backend == BackendClaude {
		payload = `{"hook_event_name":"PreToolUse","tool_name":"Edit","tool_input":{"file_path":"README.md"}}`
	}
	cmd := exec.Command(binPath, "hook", "pre-tool-use")
	cmd.Stdin = strings.NewReader(payload)
	cmd.Env = append(os.Environ(),
		"BSQ_ROLE=orchestrator",
		"BSQ_BACKEND="+string(backend),
	)
	return cmd.CombinedOutput()
}

func checkPreToolUseDryRun(binPath string, backend Backend, runDryRun func(string, Backend) ([]byte, error)) CheckResult {
	if strings.TrimSpace(binPath) == "" {
		return CheckResult{Name: "pre-tool-use", Status: CheckFail, Detail: "PreToolUse hook binary not registered"}
	}
	out, err := runDryRun(binPath, backend)
	if err != nil {
		return CheckResult{
			Name:   "pre-tool-use",
			Status: CheckFail,
			Detail: fmt.Sprintf("dry-run failed: %v (%s)", err, strings.TrimSpace(string(out))),
		}
	}
	trimmed := strings.TrimSpace(string(out))
	if strings.Contains(trimmed, `"decision":"deny"`) || strings.Contains(trimmed, `"permissionDecision":"deny"`) {
		return CheckResult{Name: "pre-tool-use", Status: CheckPass, Detail: "orchestrator edit_file denied"}
	}
	return CheckResult{
		Name:   "pre-tool-use",
		Status: CheckFail,
		Detail: fmt.Sprintf("expected deny decision in output, got %q", trimmed),
	}
}

func checkGrantKey(workdir string, getenv func(string) string) CheckResult {
	keyPath := ResolveGrantKeyPath("", workdir, getenv)
	info, err := os.Stat(keyPath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return CheckResult{Name: "grant-key", Status: CheckWarn, Detail: fmt.Sprintf("not yet created (%s)", keyPath)}
		}
		return CheckResult{Name: "grant-key", Status: CheckFail, Detail: fmt.Sprintf("stat %s: %v", keyPath, err)}
	}
	mode := info.Mode().Perm()
	if mode&0o077 != 0 {
		return CheckResult{
			Name:   "grant-key",
			Status: CheckFail,
			Detail: fmt.Sprintf("%s has permissive mode %04o (expected 0600)", keyPath, mode),
		}
	}
	return CheckResult{Name: "grant-key", Status: CheckPass, Detail: fmt.Sprintf("%s (%04o)", keyPath, mode)}
}

func checkGitHooks(workdir string, runCmd func(string, ...string) ([]byte, error)) CheckResult {
	out, err := runCmd("git", "-C", workdir, "rev-parse", "--git-path", "hooks/prepare-commit-msg")
	if err != nil {
		return CheckResult{Name: "git-hooks", Status: CheckWarn, Detail: "not a git repository (skipping prepare-commit-msg check)"}
	}
	hookPath := strings.TrimSpace(string(out))
	if hookPath == "" {
		return CheckResult{Name: "git-hooks", Status: CheckWarn, Detail: "prepare-commit-msg hook path empty"}
	}
	if !filepath.IsAbs(hookPath) {
		hookPath = filepath.Join(workdir, hookPath)
	}
	info, err := os.Stat(hookPath)
	if err != nil {
		return CheckResult{Name: "git-hooks", Status: CheckWarn, Detail: fmt.Sprintf("missing %s", hookPath)}
	}
	if info.IsDir() || info.Mode().Perm()&0o111 == 0 {
		return CheckResult{Name: "git-hooks", Status: CheckWarn, Detail: fmt.Sprintf("%s is not executable", hookPath)}
	}
	return CheckResult{Name: "git-hooks", Status: CheckPass, Detail: hookPath}
}

func checkPortLeases(stateDir string, getenv func(string) string) CheckResult {
	leases, err := ListPortLeases(PortLeaseOptions{
		StateDir: stateDir,
		Getenv:   getenv,
	})
	if err != nil {
		return CheckResult{Name: "port-leases", Status: CheckFail, Detail: err.Error()}
	}
	return CheckResult{Name: "port-leases", Status: CheckPass, Detail: fmt.Sprintf("%d active lease(s)", len(leases))}
}

func checkRexLuaModule(home, xdgConfigHome string) CheckResult {
	path := filepath.Join(RexConfigDir(home, xdgConfigHome), RexLuaModuleFileName)
	data, err := os.ReadFile(path)
	if err != nil || len(strings.TrimSpace(string(data))) == 0 {
		return CheckResult{
			Name:   "rex lua module",
			Status: CheckWarn,
			Detail: fmt.Sprintf("missing %s (optional; run bsq install)", path),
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

const defaultWebPort = "19501"

func webPortFromAddr(addr string) string {
	if _, port, err := net.SplitHostPort(strings.TrimSpace(addr)); err == nil && port != "" {
		return port
	}
	return defaultWebPort
}

// CheckTailscaleFunnel verifies that no public Tailscale Funnel exposes the
// FlightDeck web console port while authentication is disabled.
func CheckTailscaleFunnel(webPort string, authEnabled bool, lookPath func(string) (string, error), runCmd func(string, ...string) ([]byte, error)) CheckResult {
	if strings.TrimSpace(webPort) == "" {
		webPort = defaultWebPort
	}
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	if runCmd == nil {
		runCmd = func(name string, args ...string) ([]byte, error) {
			return exec.Command(name, args...).CombinedOutput()
		}
	}
	if _, err := lookPath("tailscale"); err != nil {
		return CheckResult{
			Name:   "tailscale-funnel",
			Status: CheckWarn,
			Detail: "tailscale not found in PATH (skipping Funnel check)",
		}
	}

	out, err := runCmd("tailscale", "funnel", "status")
	text := strings.TrimSpace(string(out))
	lower := strings.ToLower(text)
	if err != nil {
		if strings.Contains(lower, "no serve config") || strings.Contains(lower, "not enabled") || strings.Contains(lower, "funnel is off") {
			return CheckResult{Name: "tailscale-funnel", Status: CheckPass, Detail: "Funnel is off"}
		}
		detail := text
		if detail == "" {
			detail = err.Error()
		}
		return CheckResult{
			Name:   "tailscale-funnel",
			Status: CheckWarn,
			Detail: fmt.Sprintf("unable to query tailscale funnel status: %s", detail),
		}
	}

	if text == "" || strings.Contains(lower, "no serve config") || strings.Contains(lower, "not enabled") || strings.Contains(lower, "funnel is off") {
		return CheckResult{Name: "tailscale-funnel", Status: CheckPass, Detail: "Funnel is off"}
	}

	publicBlocks := publicTailscaleFunnelBlocks(text)
	if len(publicBlocks) == 0 {
		return CheckResult{Name: "tailscale-funnel", Status: CheckPass, Detail: "Funnel is off"}
	}

	portRe := regexp.MustCompile(`:` + regexp.QuoteMeta(webPort) + `(?:\b|$|/)`)
	for _, block := range publicBlocks {
		if portRe.MatchString(block) {
			if !authEnabled {
				return CheckResult{
					Name:   "tailscale-funnel",
					Status: CheckFail,
					Detail: fmt.Sprintf("public Tailscale Funnel targets port %s with auth disabled (run: tailscale funnel off)", webPort),
				}
			}
			return CheckResult{
				Name:   "tailscale-funnel",
				Status: CheckPass,
				Detail: fmt.Sprintf("Tailscale Funnel targets port %s (auth enabled)", webPort),
			}
		}
	}

	return CheckResult{
		Name:   "tailscale-funnel",
		Status: CheckPass,
		Detail: fmt.Sprintf("Funnel is off for port %s", webPort),
	}
}

// publicTailscaleFunnelBlocks splits `tailscale funnel status` output into
// per-endpoint blocks and returns only blocks that expose a public Funnel.
// Blocks marked "(tailnet only)" are private to the tailnet and excluded.
func publicTailscaleFunnelBlocks(text string) []string {
	type block struct {
		header string
		lines  []string
	}
	var blocks []block
	var cur *block

	for _, rawLine := range strings.Split(text, "\n") {
		trimmed := strings.TrimSpace(rawLine)
		if trimmed == "" {
			continue
		}
		lower := strings.ToLower(trimmed)
		if strings.HasPrefix(lower, "https://") || strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "tcp://") {
			blocks = append(blocks, block{header: trimmed, lines: []string{trimmed}})
			cur = &blocks[len(blocks)-1]
			continue
		}
		if cur != nil {
			cur.lines = append(cur.lines, trimmed)
		}
	}

	var public []string
	for _, b := range blocks {
		headerLower := strings.ToLower(b.header)
		if strings.Contains(headerLower, "(tailnet only)") {
			continue
		}
		body := strings.Join(b.lines, "\n")
		bodyLower := strings.ToLower(body)
		if strings.Contains(headerLower, "(funnel on)") || (strings.HasPrefix(headerLower, "https://") && strings.Contains(bodyLower, "proxy")) {
			public = append(public, body)
		}
	}
	return public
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

func checkAcorn(opts DoctorOptions, workdir, home, xdgConfigHome string, getenv func(string) string, lookPath func(string) (string, error)) []CheckResult {
	acornName := ResolveAcorn(opts.Acorn, workdir, getenv)
	if acornName == "" {
		return nil
	}
	orgPackDir := ResolveOrgPackDir(opts.OrgPackDir, workdir, getenv)
	ac, err := acorn.Load(acornName, acorn.LoadOptions{
		OrgPackDir:    orgPackDir,
		XDGConfigHome: xdgConfigHome,
		HomeDir:       home,
		Getenv:        getenv,
	})
	if err != nil {
		return []CheckResult{{
			Name:   "acorn:" + acornName,
			Status: CheckFail,
			Detail: err.Error(),
		}}
	}

	results := make([]CheckResult, 0, 1+len(ac.Manifest.Runtime.DoctorBinaries))
	results = append(results, CheckResult{
		Name:   "acorn:" + acornName,
		Status: CheckPass,
		Detail: fmt.Sprintf("source=%s artifact_mode=%s", ac.Source, ac.Manifest.ArtifactMode),
	})
	for _, bin := range ac.Manifest.Runtime.DoctorBinaries {
		name := strings.TrimSpace(bin.Name)
		if name == "" {
			continue
		}
		path, err := lookPath(name)
		if err == nil {
			results = append(results, CheckResult{
				Name:   "acorn-bin:" + name,
				Status: CheckPass,
				Detail: path,
			})
			continue
		}
		detail := "not found in PATH"
		if hint := strings.TrimSpace(bin.Install); hint != "" {
			detail = fmt.Sprintf("%s (install: %s)", detail, hint)
		}
		status := CheckWarn
		if bin.Required {
			status = CheckFail
		}
		results = append(results, CheckResult{
			Name:   "acorn-bin:" + name,
			Status: status,
			Detail: detail,
		})
	}
	return results
}

func checkRepoEnvFile(workdir string) []CheckResult {
	workdir = strings.TrimSpace(workdir)
	if workdir == "" {
		return nil
	}
	var present []string
	for _, filename := range RepoEnvFileNames() {
		if info, err := os.Stat(filepath.Join(workdir, filename)); err == nil && !info.IsDir() {
			present = append(present, filename)
		}
	}
	if len(present) == 0 {
		return nil
	}
	if present[0] == PrimaryEnvFileName {
		detail := PrimaryEnvFileName
		if len(present) > 1 {
			detail = fmt.Sprintf("%s (active; legacy %s also present)", PrimaryEnvFileName, strings.Join(present[1:], ", "))
		}
		return []CheckResult{{
			Name:   "repo-env",
			Status: CheckPass,
			Detail: detail,
		}}
	}
	return []CheckResult{{
		Name:   "repo-env",
		Status: CheckWarn,
		Detail: fmt.Sprintf("using legacy %s; consider renaming to %s", strings.Join(present, ", "), PrimaryEnvFileName),
	}}
}

func checkProjectVisibility(opts DoctorOptions, workdir string, getenv func(string) string) []CheckResult {
	project, err := ResolveProject(opts.Project, workdir, getenv)
	if err != nil {
		return []CheckResult{{
			Name:   "project-visibility",
			Status: CheckWarn,
			Detail: fmt.Sprintf("invalid project name: %v", err),
		}}
	}
	if project == "" {
		return nil
	}
	configured := readConfiguredRepos(workdir, getenv)
	detect := opts.DetectProjectRepos
	if detect == nil {
		detect = DetectProjectRepos
	}
	repos := detect(project, configured, FleetOptions{StateDir: opts.StateDir})
	if len(repos) < 2 {
		return []CheckResult{{
			Name:   "project-visibility",
			Status: CheckPass,
			Detail: fmt.Sprintf("project %q: %d repository discovered (no mixed-visibility risk)", project, len(repos)),
		}}
	}
	fetcher := opts.RepoVisibilityFetcher
	if fetcher == nil {
		fetcher = DefaultRepoVisibilityFetcher(workdir)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	vis := CheckMixedRepoVisibility(ctx, repos, fetcher)
	if vis.Mixed {
		return []CheckResult{{
			Name:   "project-visibility",
			Status: CheckWarn,
			Detail: FormatMixedVisibilityWarning(project, vis),
		}}
	}
	if len(vis.UnknownRepos) == len(repos) {
		return []CheckResult{{
			Name:   "project-visibility",
			Status: CheckPass,
			Detail: fmt.Sprintf("project %q: visibility check skipped (%d repo(s) unreachable/offline)", project, len(vis.UnknownRepos)),
		}}
	}
	return []CheckResult{{
		Name:   "project-visibility",
		Status: CheckPass,
		Detail: fmt.Sprintf("project %q: %d repo(s) uniform visibility (public=%d, private=%d, unknown=%d)",
			project, len(repos), len(vis.PublicRepos), len(vis.PrivateRepos), len(vis.UnknownRepos)),
	}}
}

func legacyCleanupCheck(home, xdgConfigHome, workdir string, getenv func(string) string) []CheckResult {
	var candidates []string
	if h := strings.TrimSpace(home); h != "" {
		candidates = append(candidates,
			filepath.Join(h, ".gemini", "config", "rules", "flightdeck-cos.md"),
			filepath.Join(h, ".gemini", "config", "rules", "flightdeck-pm.md"),
			filepath.Join(h, ".claude", "flightdeck-cos.md"),
			filepath.Join(h, ".claude", "flightdeck-pm.md"),
		)
	}
	var stateDir string
	if xdgState := strings.TrimSpace(resolveGetenv(getenv)("XDG_STATE_HOME")); xdgState != "" {
		stateDir = filepath.Join(xdgState, "flightdeck")
	} else if h := strings.TrimSpace(home); h != "" {
		stateDir = filepath.Join(h, ".local", "state", "flightdeck")
	}
	if stateDir != "" {
		candidates = append(candidates, stateDir)
	}
	if cfg := strings.TrimSpace(xdgConfigHome); cfg != "" {
		candidates = append(candidates, filepath.Join(cfg, "flightdeck"))
	} else if h := strings.TrimSpace(home); h != "" {
		candidates = append(candidates, filepath.Join(h, ".config", "flightdeck"))
	}
	if wd := strings.TrimSpace(workdir); wd != "" {
		candidates = append(candidates,
			filepath.Join(wd, ".flightdeck"),
			filepath.Join(wd, ".flightdeck.env"),
			filepath.Join(wd, ".env.flightdeck"),
		)
	}

	var found []string
	for _, p := range candidates {
		if _, err := os.Lstat(p); err == nil {
			found = append(found, p)
		}
	}
	if len(found) == 0 {
		return nil
	}
	return []CheckResult{{
		Name:   "legacy-paths",
		Status: CheckWarn,
		Detail: fmt.Sprintf("found legacy FlightDeck paths (%s); remove them or run `bsq install` to clean up stale rule files", strings.Join(found, ", ")),
	}}
}
