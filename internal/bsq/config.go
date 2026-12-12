package bsq

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/lsp"
)

const (
	// EnvFleetAutoWake controls whether `bsq fleet send` automatically wakes
	// idle or waiting target sessions when posting a `[dispatch]` message.
	EnvFleetAutoWake = "BSQ_FLEET_AUTO_WAKE"

	// DefaultFleetAutoWake is the default auto-wake behaviour when neither CLI flags,
	// environment variables, nor bsq.env override it.
	DefaultFleetAutoWake = true

	// EnvPMReportReminder controls whether the CoS Stop hook reminds the
	// Chief of Staff to report `[done]` or `[status]` back to the PM when a
	// read `[dispatch]` has no subsequent `[done]` or `[blocked]` reply.
	EnvPMReportReminder = "BSQ_PM_REPORT_REMINDER"

	// DefaultPMReportReminder is the default CoS PM reporting reminder behaviour.
	DefaultPMReportReminder = true

	// EnvPMReportCooldown sets the minimum interval between PM reporting
	// reminders for the same dispatch and before reminding while workers are active.
	EnvPMReportCooldown = "BSQ_PM_REPORT_COOLDOWN"

	// DefaultPMReportCooldown is the default cooldown between PM reporting reminders.
	DefaultPMReportCooldown = 15 * time.Minute

	// EnvTestsStaleAfter configures the age threshold after which a failing or timed-out
	// test result is marked stale in `bsq fleet status` and `bsq fleet dash`.
	EnvTestsStaleAfter = "BSQ_TESTS_STALE_AFTER"

	// DefaultTestsStaleAfter is the default staleness threshold for test results.
	DefaultTestsStaleAfter = 30 * time.Minute

	// EnvCTOWarnCtx configures the CTO context-token threshold that triggers a
	// proactive rotation warning in `bsq hook` and at incoming PM `[dispatch]`
	// epic boundaries.
	EnvCTOWarnCtx = "BSQ_CTO_WARN_CTX"

	// DefaultCTOWarnCtx is the default CTO context-token warning threshold.
	DefaultCTOWarnCtx int64 = 150_000

	// EnvCTORotateCtx configures the CTO context-token threshold that triggers a
	// mandatory rotation directive in `bsq hook`.
	EnvCTORotateCtx = "BSQ_CTO_ROTATE_CTX"

	// DefaultCTORotateCtx is the default CTO context-token mandatory rotation threshold.
	DefaultCTORotateCtx int64 = 200_000

	// EnvCoSWarnCtx configures the Chief of Staff context-token threshold that
	// triggers a proactive handover boundary capsule in `bsq hook`.
	EnvCoSWarnCtx = "BSQ_COS_WARN_CTX"

	// DefaultCoSWarnCtx is the default Chief of Staff context-token warning threshold.
	DefaultCoSWarnCtx int64 = 180_000

	// EnvVerifyLandMaxBounces configures the maximum Critic bounce rounds in
	// `bsq verify-and-land` before aborting.
	EnvVerifyLandMaxBounces = "BSQ_VERIFY_LAND_MAX_BOUNCES"

	// DefaultVerifyLandMaxBounces is the default maximum Critic bounce rounds.
	DefaultVerifyLandMaxBounces int64 = 3

	// EnvTestTimeout configures the maximum duration for a single test run in `bsq tests`.
	EnvTestTimeout = "BSQ_TEST_TIMEOUT"

	// DefaultTestTimeoutDefault is the default per-run test timeout on non-ARM64 Linux hosts.
	DefaultTestTimeoutDefault = 3 * time.Minute

	// DefaultTestTimeoutARM64 is the default per-run test timeout on linux/arm64 hosts.
	DefaultTestTimeoutARM64 = 5 * time.Minute

	// --- P0.1: Remote Rex Fleet Transport & Discovery ---

	// EnvRexTimeout configures the default timeout for short Rex control-plane queries.
	EnvRexTimeout = "BSQ_REX_TIMEOUT"
	// DefaultRexTimeout is the default Rex control-plane query timeout.
	DefaultRexTimeout = 5 * time.Second

	// EnvRexCPTimeout configures the timeout for `rex cp` transfers.
	EnvRexCPTimeout = "BSQ_REX_CP_TIMEOUT"
	// DefaultRexCPTimeout is the default `rex cp` transfer timeout.
	DefaultRexCPTimeout = 15 * time.Second

	// EnvRexRunTimeout configures the timeout for `rex run --wait` commands.
	EnvRexRunTimeout = "BSQ_REX_RUN_TIMEOUT"
	// DefaultRexRunTimeout is the default `rex run --wait` timeout.
	DefaultRexRunTimeout = 30 * time.Second

	// EnvRexReconnectInterval configures the polling interval when waiting for Rex reconnects.
	EnvRexReconnectInterval = "BSQ_REX_RECONNECT_INTERVAL"
	// DefaultRexReconnectInterval is the default Rex reconnect polling interval.
	DefaultRexReconnectInterval = 5 * time.Second

	// EnvRexReconnectTimeout configures the overall timeout when reconnecting to a Rex host.
	EnvRexReconnectTimeout = "BSQ_REX_RECONNECT_TIMEOUT"
	// DefaultRexReconnectTimeout is the default Rex reconnect timeout.
	DefaultRexReconnectTimeout = 30 * time.Second

	// EnvFleetDiscoverConcurrency configures the maximum concurrent host probes in DiscoverFleet.
	EnvFleetDiscoverConcurrency = "BSQ_FLEET_DISCOVER_CONCURRENCY"
	// DefaultFleetDiscoverConcurrency is the default DiscoverFleet concurrency limit.
	DefaultFleetDiscoverConcurrency int64 = 6

	// EnvClockSkewTolerance configures the allowable clock skew across fleet hosts.
	EnvClockSkewTolerance = "BSQ_CLOCK_SKEW_TOLERANCE"
	// DefaultClockSkewTolerance is the default cross-host clock-skew tolerance.
	DefaultClockSkewTolerance = 5 * time.Second

	// EnvMaxParallelBuilders configures the maximum number of parallel builder workers.
	EnvMaxParallelBuilders = "BSQ_MAX_PARALLEL_BUILDERS"
	// DefaultMaxParallelBuilders is the default maximum parallel builders.
	DefaultMaxParallelBuilders int64 = 2
	// DefaultYOLOMaxParallelBuilders is the default maximum parallel builders in YOLO mode.
	DefaultYOLOMaxParallelBuilders int64 = 6

	// EnvRetroLast configures the default number of recent sessions included in fleet retro.
	EnvRetroLast = "BSQ_RETRO_LAST"
	// DefaultRetroLast is the default `--last` count for fleet retro.
	DefaultRetroLast int64 = 3

	// EnvBoardMaxRetries configures the maximum delivery retries for Fleet Board messages.
	EnvBoardMaxRetries = "BSQ_BOARD_MAX_RETRIES"
	// DefaultBoardMaxRetries is the default Fleet Board retry limit.
	DefaultBoardMaxRetries int64 = 3

	// --- P0.2: Mechanical Role, File-Ownership & Identity Enforcement ---

	// EnvGrantKeyPath configures the path to the host-scoped HMAC worktree grant signing key.
	EnvGrantKeyPath = "BSQ_GRANT_KEY_PATH"

	// EnvStrictPolicy controls whether strict mechanical policy enforcement is active.
	EnvStrictPolicy = "BSQ_STRICT_POLICY"
	// DefaultStrictPolicy is the default strict policy enforcement behaviour.
	DefaultStrictPolicy = true

	// EnvOrgPackDir configures an optional read-only organisation pack directory
	// providing monotonic policy, critic rubric, linters, and skills.
	EnvOrgPackDir = "BSQ_ORG_PACK_DIR"

	// EnvAcorn configures the active Acorn domain cartridge name.
	EnvAcorn = "BSQ_ACORN"

	// --- P1.1: Zero-Context Adversarial Critic ---

	// EnvCriticEnabled controls whether the zero-context adversarial critic pass is enabled.
	EnvCriticEnabled = "BSQ_CRITIC_ENABLED"
	// DefaultCriticEnabled is the default critic enablement behaviour.
	DefaultCriticEnabled = true

	// EnvCriticMaxAttempts configures the maximum builder-critic retry attempts.
	EnvCriticMaxAttempts = "BSQ_CRITIC_MAX_ATTEMPTS"
	// DefaultCriticMaxAttempts is the default maximum critic retry attempts.
	DefaultCriticMaxAttempts int64 = 3

	// EnvCriticBackend configures the agent backend used by the adversarial critic.
	EnvCriticBackend = "BSQ_CRITIC_BACKEND"
	// DefaultCriticBackend is the default critic backend.
	DefaultCriticBackend = "agy"

	// EnvCriticModel configures the model used by the adversarial critic.
	EnvCriticModel = "BSQ_CRITIC_MODEL"
	// DefaultCriticModel is the default critic model (empty defers to backend default).
	DefaultCriticModel = ""

	// EnvCriticEffort configures the reasoning effort level for the adversarial critic.
	EnvCriticEffort = "BSQ_CRITIC_EFFORT"
	// DefaultCriticEffort is the default critic reasoning effort.
	DefaultCriticEffort = "high"

	// EnvCriticTimeout configures the timeout for a single adversarial critic pass.
	EnvCriticTimeout = "BSQ_CRITIC_TIMEOUT"
	// DefaultCriticTimeout is the default adversarial critic timeout.
	DefaultCriticTimeout = 4 * time.Minute

	// EnvCriticRevertCheck controls whether the critic runs an anti-falsification revert check.
	EnvCriticRevertCheck = "BSQ_CRITIC_REVERT_CHECK"
	// DefaultCriticRevertCheck is the default critic revert-check behaviour.
	DefaultCriticRevertCheck = true

	// EnvCriticRubric configures an optional per-repo custom critic rubric path.
	EnvCriticRubric = "BSQ_CRITIC_RUBRIC"
	// DefaultCriticRubric is the default relative path for per-repo custom critic standards.
	DefaultCriticRubric = ".bsq/critic-rubric.md"
	// MaxCriticRubricBytes caps custom critic rubric files loaded into the prompt at 16 KB.
	MaxCriticRubricBytes = 16 * 1024

	// --- P1.2: Serialised & Bisecting Merge Queue ---

	// EnvMQBatchSize configures the maximum PR batch size for the merge queue.
	EnvMQBatchSize = "BSQ_MQ_BATCH_SIZE"
	// DefaultMQBatchSize is the default merge queue batch size.
	DefaultMQBatchSize int64 = 4

	// EnvMQVerifyTimeout configures the verification timeout for a merge queue candidate.
	EnvMQVerifyTimeout = "BSQ_MQ_VERIFY_TIMEOUT"
	// DefaultMQVerifyTimeout is the default merge queue verification timeout.
	DefaultMQVerifyTimeout = 5 * time.Minute

	// EnvMQFlakyRetries configures the number of flaky-test retries in the merge queue.
	EnvMQFlakyRetries = "BSQ_MQ_FLAKY_RETRIES"
	// DefaultMQFlakyRetries is the default merge queue flaky-test retry count.
	DefaultMQFlakyRetries int64 = 1

	// EnvMQMergeMethod configures the GitHub merge method used by the merge queue.
	EnvMQMergeMethod = "BSQ_MQ_MERGE_METHOD"
	// DefaultMQMergeMethod is the default merge queue merge method.
	DefaultMQMergeMethod = "squash"

	// EnvMQCheckInterval configures the polling interval for GitHub CI checks in the merge queue.
	EnvMQCheckInterval = "BSQ_MQ_CHECK_INTERVAL"
	// DefaultMQCheckInterval is the default merge queue CI check polling interval.
	DefaultMQCheckInterval = 15 * time.Second

	// --- P3.2: Crash-Durable Run Ledger & Watchdog ---

	// EnvWatchdogInterval configures the watchdog tick interval.
	EnvWatchdogInterval = "BSQ_WATCHDOG_INTERVAL"
	// DefaultWatchdogInterval is the default watchdog tick interval.
	DefaultWatchdogInterval = 15 * time.Second

	// EnvWatchdogStallAfter configures the inactivity duration before a worker is marked stalled.
	EnvWatchdogStallAfter = "BSQ_WATCHDOG_STALL_AFTER"
	// DefaultWatchdogStallAfter is the default watchdog stall threshold.
	DefaultWatchdogStallAfter = 5 * time.Minute

	// EnvWatchdogMaxResets configures the maximum automatic resets before watchdog escalation.
	EnvWatchdogMaxResets = "BSQ_WATCHDOG_MAX_RESETS"
	// DefaultWatchdogMaxResets is the default maximum watchdog resets.
	DefaultWatchdogMaxResets int64 = 3

	// EnvWatchdogBackoffBase configures the base backoff duration between watchdog resets.
	EnvWatchdogBackoffBase = "BSQ_WATCHDOG_BACKOFF_BASE"
	// DefaultWatchdogBackoffBase is the default watchdog reset backoff base.
	DefaultWatchdogBackoffBase = 30 * time.Second

	// EnvWatchdogActiveProcs configures the comma-separated active process names that suppress stall detection.
	EnvWatchdogActiveProcs = "BSQ_WATCHDOG_ACTIVE_PROCS"
	// DefaultWatchdogActiveProcs is the default active process allowlist for the watchdog.
	DefaultWatchdogActiveProcs = "go,compile,link,gcc,clang,rustc,cargo,pytest,node,tsc,make,ninja"

	// EnvLedgerCompactEvery configures how many ledger records trigger automatic snapshot compaction.
	EnvLedgerCompactEvery = "BSQ_LEDGER_COMPACT_EVERY"
	// DefaultLedgerCompactEvery is the default ledger compaction cadence.
	DefaultLedgerCompactEvery int64 = 500

	// EnvLedgerFsync configures the run ledger fsync policy.
	EnvLedgerFsync = "BSQ_LEDGER_FSYNC"
	// DefaultLedgerFsync is the default run ledger fsync policy.
	DefaultLedgerFsync = "always"

	// EnvResetBriefingMaxBytes configures the maximum byte size of a recovery briefing capsule.
	EnvResetBriefingMaxBytes = "BSQ_RESET_BRIEFING_MAX_BYTES"
	// DefaultResetBriefingMaxBytes is the default recovery briefing byte limit.
	DefaultResetBriefingMaxBytes int64 = 14000

	// EnvReconcileGHTimeout configures the GitHub reconciliation timeout during startup.
	EnvReconcileGHTimeout = "BSQ_RECONCILE_GH_TIMEOUT"
	// DefaultReconcileGHTimeout is the default GitHub reconciliation timeout.
	DefaultReconcileGHTimeout = 10 * time.Second

	// --- P3.3: Ephemeral Port-Block Leases & Orphan Reaper ---

	// EnvPortRangeStart configures the base TCP port for contiguous per-worktree port blocks.
	EnvPortRangeStart = "BSQ_PORT_RANGE_START"
	// DefaultPortRangeStart is the default starting port for worktree port-block leases.
	DefaultPortRangeStart int64 = 20000

	// EnvPortStride configures the number of contiguous ports allocated per worktree slot.
	EnvPortStride = "BSQ_PORT_STRIDE"
	// DefaultPortStride is the default per-slot port stride.
	DefaultPortStride int64 = 10

	// EnvPortMaxSlots configures the maximum number of concurrent worktree port-block slots.
	EnvPortMaxSlots = "BSQ_PORT_MAX_SLOTS"
	// DefaultPortMaxSlots is the default maximum port-block slots.
	DefaultPortMaxSlots int64 = 100

	// EnvScratchRoot configures the host-scoped root directory for per-worktree scratch directories.
	EnvScratchRoot = "BSQ_SCRATCH_ROOT"

	// EnvReapGrace configures the SIGTERM-to-SIGKILL grace period for orphan process reaping.
	EnvReapGrace = "BSQ_REAP_GRACE"
	// DefaultReapGrace is the default orphan reaper grace period.
	DefaultReapGrace = 2 * time.Second

	// EnvAllowWildcardBind controls whether wildcard (0.0.0.0 / ::) binds are permitted by policy.
	EnvAllowWildcardBind = "BSQ_ALLOW_WILDCARD_BIND"
	// DefaultAllowWildcardBind is the default wildcard-bind policy behaviour.
	DefaultAllowWildcardBind = false

	// --- PM Workspace UX: PRs & Issues Panes ---

	// DefaultPRsPoll is the default polling interval for `bsq prs`.
	DefaultPRsPoll = 90 * time.Second

	// EnvIssuesPoll configures the refresh polling interval for `bsq issues`.
	EnvIssuesPoll = "BSQ_ISSUES_POLL"
	// DefaultIssuesPoll is the default polling interval for `bsq issues`.
	DefaultIssuesPoll = 90 * time.Second

	// DefaultFleetDashInterval is the default polling interval for `bsq fleet dash`.
	DefaultFleetDashInterval = 15 * time.Second

	// EnvIssuesLimit configures the maximum number of open issues fetched per repository.
	EnvIssuesLimit = "BSQ_ISSUES_LIMIT"
	// DefaultIssuesLimit is the default per-repository open issue fetch limit.
	DefaultIssuesLimit int64 = 50

	// --- PM Workspace UX: Multi-Tab Project Sessions ---

	// EnvUpStandalone controls whether `bsq up --project <X>` creates a
	// standalone BS-<repo> session even when BS-PM-<X> is live on the same Rex host.
	EnvUpStandalone = "BSQ_STANDALONE"
	// DefaultUpStandalone is the default standalone opt-out behaviour for `bsq up`.
	DefaultUpStandalone = false

	// --- RFC-002: Tailscale Web Console ---

	// EnvWebListenAddr configures the loopback HTTP listen address for `bsq web serve`.
	EnvWebListenAddr = "BSQ_WEB_LISTEN"
	// DefaultWebListenAddr is the default loopback listen address for `bsq web serve`.
	DefaultWebListenAddr = "127.0.0.1:19501"

	// EnvWebPublicOrigin configures the public HTTPS origin URL for `bsq web`.
	EnvWebPublicOrigin = "BSQ_WEB_ORIGIN"
	// DefaultWebPublicOrigin is empty, triggering Tailscale auto-discovery when available.
	DefaultWebPublicOrigin = ""

	// EnvWebBasePath configures the URL base path for `bsq web`.
	EnvWebBasePath = "BSQ_WEB_BASE_PATH"
	// DefaultWebBasePath is the default URL base path for `bsq web`.
	DefaultWebBasePath = "/bsq"

	// EnvWebPollInterval configures the fleet and approval polling cadence for `bsq web serve`.
	EnvWebPollInterval = "BSQ_WEB_POLL_INTERVAL"
	// DefaultWebPollInterval is the default polling cadence for `bsq web serve`.
	DefaultWebPollInterval = 2 * time.Second

	// EnvWebPushDelay configures the anti-flap grace window before emitting Web Push notifications.
	EnvWebPushDelay = "BSQ_WEB_PUSH_DELAY"
	// DefaultWebPushDelay is the default anti-flap grace window (maps to web.Config.ApprovalGrace).
	DefaultWebPushDelay = 1500 * time.Millisecond

	// EnvWebPushTTL configures the HTTP TTL for Web Push messages.
	EnvWebPushTTL = "BSQ_WEB_PUSH_TTL"
	// DefaultWebPushTTL is the default Web Push message TTL.
	DefaultWebPushTTL = 1 * time.Hour

	// EnvWebVAPIDSubject configures the VAPID contact subject (mailto: or https://) for Web Push.
	EnvWebVAPIDSubject = "BSQ_WEB_VAPID_SUBJECT"
	// DefaultWebVAPIDSubject is the default VAPID contact subject.
	DefaultWebVAPIDSubject = "mailto:bsq@localhost"

	// EnvWebBiometric configures the opt-in WebAuthn biometric gate mode for `bsq web serve`.
	// Valid values: "off", "approvals", "destructive".
	EnvWebBiometric = "BSQ_WEB_BIOMETRIC"
	// DefaultWebBiometric is the default biometric gate mode.
	DefaultWebBiometric = "off"

	// --- Native GitHub App Integration ---

	// EnvGHAppID configures the GitHub App ID.
	EnvGHAppID = "BSQ_GH_APP_ID"

	// EnvGHAppInstallationID configures the GitHub App installation ID.
	EnvGHAppInstallationID = "BSQ_GH_APP_INSTALLATION_ID"

	// EnvGHAppPrivateKeyPath configures the host-scoped 0600 RSA private key PEM path.
	EnvGHAppPrivateKeyPath = "BSQ_GH_APP_PRIVATE_KEY_PATH"

	// EnvGHAppConfigDir configures the host-scoped GitHub App config directory (default ~/.config/bsq).
	EnvGHAppConfigDir = "BSQ_GH_APP_CONFIG_DIR"

	// EnvGHAppAPIBaseURL configures the GitHub REST API base URL (default https://api.github.com).
	EnvGHAppAPIBaseURL = "BSQ_GH_APP_API_BASE_URL"

	// DefaultGHAPIBaseURL is the default GitHub REST API base URL.
	DefaultGHAPIBaseURL = "https://api.github.com"
)

func stateRootForApp(getenv func(string) string, app string) string {
	get := resolveGetenv(getenv)
	if xdg := strings.TrimSpace(get("XDG_STATE_HOME")); xdg != "" {
		return filepath.Join(xdg, app)
	}
	if home := strings.TrimSpace(get("HOME")); home != "" {
		return filepath.Join(home, ".local", "state", app)
	}
	if home, err := os.UserHomeDir(); err == nil && home != "" {
		return filepath.Join(home, ".local", "state", app)
	}
	return filepath.Join(os.TempDir(), app)
}

// StateRootDir returns the host-scoped BorderSquirrel state directory
// ($XDG_STATE_HOME/bsq or ~/.local/state/bsq).
func StateRootDir(getenv func(string) string) string {
	return stateRootForApp(getenv, "bsq")
}

// ResolveStateFile resolves a host-scoped state path under $XDG_STATE_HOME/bsq/<elem>
// (or ~/.local/state/bsq/<elem>).
func ResolveStateFile(getenv func(string) string, elem ...string) string {
	return filepath.Join(append([]string{StateRootDir(getenv)}, elem...)...)
}

// RepoStateDir returns the canonical per-repo BorderSquirrel state directory (<workdir>/.bsq).
func RepoStateDir(workdir string) string {
	return filepath.Join(workdir, ".bsq")
}

// ResolveRepoStatePath resolves a per-repo state path under <workdir>/.bsq/<elem>.
func ResolveRepoStatePath(workdir string, elem ...string) string {
	return filepath.Join(append([]string{RepoStateDir(workdir)}, elem...)...)
}

// ResolveLedgerDir resolves the per-repo run-ledger directory (<workdir>/.bsq).
func ResolveLedgerDir(workdir string) string {
	return RepoStateDir(workdir)
}

// DefaultGrantKeyPath returns the host-scoped path for the worktree grant HMAC signing key
// ($XDG_STATE_HOME/bsq/grant.key).
func DefaultGrantKeyPath(getenv func(string) string) string {
	return ResolveStateFile(getenv, "grant.key")
}

// StateScratchDir returns the host-scoped root directory for per-worktree scratch directories
// ($XDG_STATE_HOME/bsq/scratch).
func StateScratchDir(getenv func(string) string) string {
	return ResolveStateFile(getenv, "scratch")
}

// DefaultScratchRoot returns StateScratchDir(getenv).
func DefaultScratchRoot(getenv func(string) string) string {
	return StateScratchDir(getenv)
}

// StateWorktreesDir returns the host-scoped root directory for detached worktrees
// ($XDG_STATE_HOME/bsq/worktrees or ~/.local/state/bsq/worktrees).
func StateWorktreesDir(getenv func(string) string) string {
	return filepath.Join(StateRootDir(getenv), "worktrees")
}

// ResolveProjectEnvPath resolves the per-project environment file path:
// $XDG_CONFIG_HOME/bsq/projects/<project>.env when XDG_CONFIG_HOME is non-empty,
// otherwise <homeDir>/.config/bsq/projects/<project>.env (falling back to $HOME
// or os.UserHomeDir() when homeDir is empty).
// Returns "" when project is empty or invalid.
func ResolveProjectEnvPath(project, homeDir string, getenv func(string) string) string {
	project = strings.TrimSpace(project)
	if project == "" || ValidateProjectName(project) != nil {
		return ""
	}
	get := resolveGetenv(getenv)
	if xdg := strings.TrimSpace(get("XDG_CONFIG_HOME")); xdg != "" {
		return filepath.Join(xdg, "bsq", "projects", project+".env")
	}
	home := strings.TrimSpace(homeDir)
	if home == "" {
		home = strings.TrimSpace(get("HOME"))
	}
	if home == "" {
		var err error
		home, err = os.UserHomeDir()
		if err != nil {
			return ""
		}
		home = strings.TrimSpace(home)
	}
	if home == "" {
		return ""
	}
	return filepath.Join(home, ".config", "bsq", "projects", project+".env")
}

// UpsertRepoEnvKey writes or updates KEY=VALUE in <workdir>/bsq.env
// (or <workdir>/.bsq.env when bsq.env is absent and .bsq.env exists),
// preserving existing keys, comments, export prefixes, and formatting via an atomic write.
func UpsertRepoEnvKey(workdir, key, value string) error {
	workdir = strings.TrimSpace(workdir)
	key = strings.TrimSpace(key)
	if workdir == "" {
		return errors.New("workdir is required")
	}
	if key == "" || strings.ContainsAny(key, "=\r\n\t ") {
		return fmt.Errorf("invalid env key %q", key)
	}
	if strings.ContainsAny(value, "\r\n") {
		return fmt.Errorf("invalid env value for %q: contains newline", key)
	}

	targetName := PrimaryEnvFileName
	for _, filename := range RepoEnvFileNames() {
		candidate := filepath.Join(workdir, filename)
		if info, err := os.Stat(candidate); err == nil && !info.IsDir() {
			targetName = filename
			break
		}
	}
	envPath := filepath.Join(workdir, targetName)
	raw, err := os.ReadFile(envPath)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("read %s: %w", envPath, err)
	}

	var outLines []string
	replaced := false
	if len(raw) > 0 {
		content := strings.ReplaceAll(string(raw), "\r\n", "\n")
		hadTrailingNewline := strings.HasSuffix(content, "\n")
		lines := strings.Split(content, "\n")
		if hadTrailingNewline && len(lines) > 0 && lines[len(lines)-1] == "" {
			lines = lines[:len(lines)-1]
		}
		for _, rawLine := range lines {
			trimmed := strings.TrimSpace(rawLine)
			if trimmed == "" || strings.HasPrefix(trimmed, "#") {
				outLines = append(outLines, rawLine)
				continue
			}
			line := trimmed
			exportPrefix := ""
			if strings.HasPrefix(line, "export ") || strings.HasPrefix(line, "export\t") {
				exportPrefix = "export "
				line = strings.TrimSpace(strings.TrimPrefix(line, "export"))
			}
			eqIdx := strings.IndexByte(line, '=')
			if eqIdx > 0 && strings.TrimSpace(line[:eqIdx]) == key {
				if !replaced {
					outLines = append(outLines, exportPrefix+key+"="+value)
					replaced = true
				}
				continue
			}
			outLines = append(outLines, rawLine)
		}
	}
	if !replaced {
		outLines = append(outLines, key+"="+value)
	}

	body := strings.Join(outLines, "\n") + "\n"
	return WriteFileAtomic(envPath, []byte(body), 0o644)
}

func resolveConfigCandidates(workdir, key string, getenv func(string) string, match func(string) bool) {
	key = strings.TrimSpace(key)
	if key == "" {
		return
	}
	get := resolveGetenv(getenv)
	if match(get(key)) {
		return
	}
	if strings.TrimSpace(workdir) == "" {
		return
	}
	for _, filename := range RepoEnvFileNames() {
		path := filepath.Join(workdir, filename)
		if match(readEnvFileKey(path, key)) {
			return
		}
	}
}

// ResolveStringConfig resolves a string setting with precedence:
// explicit -> BSQ_* env -> bsq.env -> .bsq.env -> fallback.
func ResolveStringConfig(explicit, workdir, key, fallback string, getenv func(string) string) string {
	if v := strings.TrimSpace(explicit); v != "" {
		return v
	}
	out := fallback
	resolveConfigCandidates(workdir, key, getenv, func(raw string) bool {
		if v := strings.TrimSpace(raw); v != "" {
			out = v
			return true
		}
		return false
	})
	return out
}

func parseBoolConfig(raw string) (bool, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "true", "yes", "on":
		return true, true
	case "0", "false", "no", "off":
		return false, true
	default:
		return false, false
	}
}

// ResolveBoolConfig resolves a boolean setting with precedence:
// explicit -> BSQ_* env -> bsq.env -> .bsq.env -> fallback.
// Accepts 1/true/yes/on and 0/false/no/off (case-insensitive); invalid values fall through.
func ResolveBoolConfig(explicit *bool, workdir, key string, fallback bool, getenv func(string) string) bool {
	if explicit != nil {
		return *explicit
	}
	out := fallback
	resolveConfigCandidates(workdir, key, getenv, func(raw string) bool {
		if v, ok := parseBoolConfig(raw); ok {
			out = v
			return true
		}
		return false
	})
	return out
}

// ResolveInt64Config resolves a positive int64 setting with precedence:
// explicit (> 0) -> BSQ_* env -> bsq.env -> .bsq.env -> fallback.
func ResolveInt64Config(explicit int64, workdir, key string, fallback int64, getenv func(string) string) int64 {
	if explicit > 0 {
		return explicit
	}
	out := fallback
	resolveConfigCandidates(workdir, key, getenv, func(raw string) bool {
		if v, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64); err == nil && v > 0 {
			out = v
			return true
		}
		return false
	})
	return out
}

// ResolveMaxParallelBuilders resolves the maximum parallel builder limit with
// precedence: explicit (> 0) > BSQ_MAX_PARALLEL_BUILDERS env > bsq.env/.bsq.env > default (6 when yolo is true, else 2).
func ResolveMaxParallelBuilders(explicit int64, workdir string, yolo bool, getenv func(string) string) int64 {
	fallback := DefaultMaxParallelBuilders
	if yolo {
		fallback = DefaultYOLOMaxParallelBuilders
	}
	return ResolveInt64Config(explicit, workdir, EnvMaxParallelBuilders, fallback, getenv)
}

// ResolveNonNegativeInt64Config resolves a non-negative (>= 0) int64 setting with precedence:
// explicit (>= 0) -> BSQ_* env -> bsq.env -> .bsq.env -> fallback.
func ResolveNonNegativeInt64Config(explicit *int64, workdir, key string, fallback int64, getenv func(string) string) int64 {
	if explicit != nil && *explicit >= 0 {
		return *explicit
	}
	out := fallback
	resolveConfigCandidates(workdir, key, getenv, func(raw string) bool {
		if v, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64); err == nil && v >= 0 {
			out = v
			return true
		}
		return false
	})
	return out
}

func isValidDuration(d time.Duration, allowZero bool) bool {
	if allowZero {
		return d >= 0
	}
	return d > 0
}

// ResolveDurationConfig resolves a duration setting with precedence:
// explicit -> BSQ_* env -> bsq.env -> .bsq.env -> fallback.
func ResolveDurationConfig(explicit *time.Duration, workdir, key string, fallback time.Duration, allowZero bool, getenv func(string) string) time.Duration {
	if explicit != nil && isValidDuration(*explicit, allowZero) {
		return *explicit
	}
	out := fallback
	resolveConfigCandidates(workdir, key, getenv, func(raw string) bool {
		if d, err := time.ParseDuration(strings.TrimSpace(raw)); err == nil && isValidDuration(d, allowZero) {
			out = d
			return true
		}
		return false
	})
	return out
}

// WebConfig holds the resolved configuration for `bsq web`.
type WebConfig struct {
	ListenAddr   string
	PublicOrigin string
	BasePath     string
	PollInterval time.Duration
	PushDelay    time.Duration
	PushTTL      time.Duration
	VAPIDSubject string
	Biometric    string
}

// ValidateWebBiometric normalises and validates the biometric gate mode.
// Valid values are "off", "approvals", and "destructive".
func ValidateWebBiometric(raw string) (string, error) {
	mode := strings.ToLower(strings.TrimSpace(raw))
	if mode == "" {
		return DefaultWebBiometric, nil
	}
	switch mode {
	case "off", "approvals", "destructive":
		return mode, nil
	default:
		return "", fmt.Errorf("invalid %s %q: must be one of off, approvals, destructive", EnvWebBiometric, raw)
	}
}

// NormalizeWebBasePath normalises and validates the URL base path for `bsq web`.
// Empty input returns DefaultWebBasePath ("/bsq"). "/" is preserved for
// explicit root mounts; all other non-empty paths get a leading "/" and have
// trailing "/" stripped. Path traversal (".."), whitespace, and query/fragment
// characters are rejected.
func NormalizeWebBasePath(raw string) (string, error) {
	if raw == "" {
		return DefaultWebBasePath, nil
	}
	if strings.ContainsAny(raw, " \t\r\n?#\\") {
		return "", fmt.Errorf("invalid %s %q: contains forbidden characters", EnvWebBasePath, raw)
	}
	if raw == "/" {
		return "/", nil
	}
	p := raw
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	p = strings.TrimRight(p, "/")
	if p == "" {
		return "/", nil
	}
	if strings.Contains(p, "//") {
		return "", fmt.Errorf("invalid %s %q: empty path segment", EnvWebBasePath, raw)
	}
	for _, seg := range strings.Split(p[1:], "/") {
		if seg == "." || seg == ".." || seg == "" {
			return "", fmt.Errorf("invalid %s %q: path traversal not allowed", EnvWebBasePath, raw)
		}
	}
	return p, nil
}

func normalizeTailscaleHost(raw string) string {
	host := strings.ToLower(strings.TrimSuffix(strings.TrimSpace(raw), "."))
	if host == "" || strings.ContainsAny(host, " \t\r\n/?#:@\\") {
		return ""
	}
	if !strings.HasSuffix(host, ".ts.net") || len(host) <= len(".ts.net") {
		return ""
	}
	labels := strings.Split(host, ".")
	for _, lbl := range labels {
		if lbl == "" || strings.HasPrefix(lbl, "-") || strings.HasSuffix(lbl, "-") {
			return ""
		}
		for i := 0; i < len(lbl); i++ {
			c := lbl[i]
			if !((c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-') {
				return ""
			}
		}
	}
	return host
}

// DiscoverTailscaleOrigin queries `tailscale status --json` and returns
// "https://" + Self.DNSName when valid (*.ts.net), falling back to
// CertDomains[0] only when Self.DNSName is empty or unusable.
func DiscoverTailscaleOrigin(runCmd func(string, ...string) ([]byte, error)) string {
	if runCmd == nil {
		runCmd = func(name string, args ...string) ([]byte, error) {
			return exec.Command(name, args...).Output()
		}
	}
	out, err := runCmd("tailscale", "status", "--json")
	if err != nil {
		return ""
	}
	var st struct {
		Self *struct {
			DNSName string `json:"DNSName"`
		} `json:"Self"`
		CertDomains []string `json:"CertDomains"`
	}
	if err := json.Unmarshal(out, &st); err != nil {
		return ""
	}
	if st.Self != nil {
		if domain := normalizeTailscaleHost(st.Self.DNSName); domain != "" {
			return "https://" + domain
		}
	}
	for _, candidate := range st.CertDomains {
		if domain := normalizeTailscaleHost(candidate); domain != "" {
			return "https://" + domain
		}
	}
	return ""
}

// ResolveWebConfig resolves all web console tuneables with precedence:
// explicit -> getenv(BSQ_WEB_*) -> per-repo bsq.env/.bsq.env -> default.
// When PublicOrigin resolves to empty and discoverOrigin is non-nil,
// discoverOrigin is consulted to auto-discover the Tailscale HTTPS origin.
func ResolveWebConfig(workdir string, explicit WebConfig, getenv func(string) string, discoverOrigin func() string) WebConfig {
	var pollPtr, delayPtr, ttlPtr *time.Duration
	if explicit.PollInterval > 0 {
		d := explicit.PollInterval
		pollPtr = &d
	}
	if explicit.PushDelay > 0 {
		d := explicit.PushDelay
		delayPtr = &d
	}
	if explicit.PushTTL > 0 {
		d := explicit.PushTTL
		ttlPtr = &d
	}

	origin := ResolveStringConfig(explicit.PublicOrigin, workdir, EnvWebPublicOrigin, DefaultWebPublicOrigin, getenv)
	if origin == "" && discoverOrigin != nil {
		origin = strings.TrimSpace(discoverOrigin())
	}

	rawBasePath := ResolveStringConfig(explicit.BasePath, workdir, EnvWebBasePath, DefaultWebBasePath, getenv)
	basePath := rawBasePath
	if norm, err := NormalizeWebBasePath(rawBasePath); err == nil {
		basePath = norm
	}

	return WebConfig{
		ListenAddr:   ResolveStringConfig(explicit.ListenAddr, workdir, EnvWebListenAddr, DefaultWebListenAddr, getenv),
		PublicOrigin: origin,
		BasePath:     basePath,
		PollInterval: ResolveDurationConfig(pollPtr, workdir, EnvWebPollInterval, DefaultWebPollInterval, false, getenv),
		PushDelay:    ResolveDurationConfig(delayPtr, workdir, EnvWebPushDelay, DefaultWebPushDelay, false, getenv),
		PushTTL:      ResolveDurationConfig(ttlPtr, workdir, EnvWebPushTTL, DefaultWebPushTTL, false, getenv),
		VAPIDSubject: ResolveStringConfig(explicit.VAPIDSubject, workdir, EnvWebVAPIDSubject, DefaultWebVAPIDSubject, getenv),
		Biometric:    strings.ToLower(strings.TrimSpace(ResolveStringConfig(explicit.Biometric, workdir, EnvWebBiometric, DefaultWebBiometric, getenv))),
	}
}

// ResolveCoSWarnCtx resolves the CoS context-token warning threshold using
// standard precedence (explicit -> BSQ_COS_WARN_CTX -> bsq.env -> .bsq.env -> DefaultCoSWarnCtx).
func ResolveCoSWarnCtx(explicit int64, workdir string, getenv func(string) string) int64 {
	return ResolveInt64Config(explicit, workdir, EnvCoSWarnCtx, DefaultCoSWarnCtx, getenv)
}

// ResolveVerifyLandMaxBounces resolves the maximum Critic bounce rounds for
// `bsq verify-and-land` using standard precedence.
func ResolveVerifyLandMaxBounces(explicit int64, workdir string, getenv func(string) string) int64 {
	return ResolveInt64Config(explicit, workdir, EnvVerifyLandMaxBounces, DefaultVerifyLandMaxBounces, getenv)
}

// ResolveOrgPackDir resolves the optional organisation pack directory using
// standard precedence (explicit -> BSQ_ORG_PACK_DIR -> bsq.env -> .bsq.env -> "").
func ResolveOrgPackDir(explicit, workdir string, getenv func(string) string) string {
	return ResolveStringConfig(explicit, workdir, EnvOrgPackDir, "", getenv)
}

// ResolveAcorn resolves the optional Acorn cartridge name using standard
// precedence (explicit -> BSQ_ACORN -> bsq.env -> .bsq.env -> "").
func ResolveAcorn(explicit, workdir string, getenv func(string) string) string {
	return ResolveStringConfig(explicit, workdir, EnvAcorn, "", getenv)
}

// --- Proactive Watcher & Maintenance Orders ---

const (
	// EnvWatchRepos configures a comma-separated list of GitHub repositories (owner/repo)
	// monitored by `bsq watch`. Empty defaults to resolving the current workdir's origin remote.
	EnvWatchRepos = "BSQ_WATCH_REPOS"

	// EnvWatchInterval configures the polling interval for `bsq watch`.
	EnvWatchInterval = "BSQ_WATCH_INTERVAL"
	// DefaultWatchInterval is the default polling interval for `bsq watch`.
	DefaultWatchInterval = 60 * time.Second

	// EnvWatchLabel configures the GitHub issue label watched by `bsq watch`.
	EnvWatchLabel = "BSQ_WATCH_LABEL"
	// DefaultWatchLabel is the default issue label watched by `bsq watch`.
	DefaultWatchLabel = "bsq:ready"

	// EnvWatchMaxConcurrent configures the maximum concurrent worker dispatches in `bsq watch`.
	EnvWatchMaxConcurrent = "BSQ_WATCH_MAX_CONCURRENT"
	// DefaultWatchMaxConcurrent is the default concurrency limit for `bsq watch`.
	DefaultWatchMaxConcurrent = 2

	// EnvTrustedActors configures a comma-separated allowlist of trusted GitHub
	// usernames authorised to trigger autonomous execution via labels or approvals.
	EnvTrustedActors = "BSQ_TRUSTED_ACTORS"
)

// WatchConfig holds the resolved configuration for `bsq watch`.
type WatchConfig struct {
	Repos         []string
	Interval      time.Duration
	Label         string
	MaxConcurrent int
	TrustedActors []string
}

// ParseRepoList splits a comma-separated list of owner/repo entries, trimming
// whitespace and omitting empty items.
func ParseRepoList(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	seen := make(map[string]struct{}, len(parts))
	for _, p := range parts {
		trimmed := strings.TrimSpace(p)
		if trimmed == "" {
			continue
		}
		if _, ok := seen[trimmed]; ok {
			continue
		}
		seen[trimmed] = struct{}{}
		out = append(out, trimmed)
	}
	return out
}

// ResolveWatchConfig resolves `bsq watch` settings with standard precedence
// (explicit -> BSQ_* env -> bsq.env -> .bsq.env -> defaults).
// When Repos resolves empty, it attempts to resolve the current workdir's GitHub origin remote.
func ResolveWatchConfig(workdir string, explicit WatchConfig, getenv func(string) string) WatchConfig {
	var repos []string
	for _, r := range explicit.Repos {
		if trimmed := strings.TrimSpace(r); trimmed != "" {
			repos = append(repos, trimmed)
		}
	}
	if len(repos) == 0 {
		rawRepos := ResolveStringConfig("", workdir, EnvWatchRepos, "", getenv)
		repos = ParseRepoList(rawRepos)
	}
	if len(repos) == 0 {
		if owner, repo, err := ResolveGitHubRepo(workdir); err == nil && owner != "" && repo != "" {
			repos = []string{owner + "/" + repo}
		}
	}

	var intervalPtr *time.Duration
	if explicit.Interval > 0 {
		d := explicit.Interval
		intervalPtr = &d
	}

	maxConc := int(ResolveInt64Config(int64(explicit.MaxConcurrent), workdir, EnvWatchMaxConcurrent, int64(DefaultWatchMaxConcurrent), getenv))
	if maxConc <= 0 {
		maxConc = DefaultWatchMaxConcurrent
	}

	return WatchConfig{
		Repos:         repos,
		Interval:      ResolveDurationConfig(intervalPtr, workdir, EnvWatchInterval, DefaultWatchInterval, false, getenv),
		Label:         ResolveStringConfig(explicit.Label, workdir, EnvWatchLabel, DefaultWatchLabel, getenv),
		MaxConcurrent: maxConc,
		TrustedActors: ResolveTrustedActors(explicit.TrustedActors, workdir, getenv),
	}
}

// ParseTrustedActors splits a comma-separated list of GitHub logins, normalising
// each entry to trimmed lowercase and deduplicating in order.
func ParseTrustedActors(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	seen := make(map[string]struct{}, len(parts))
	for _, p := range parts {
		norm := strings.ToLower(strings.TrimSpace(p))
		if norm == "" {
			continue
		}
		if _, ok := seen[norm]; ok {
			continue
		}
		seen[norm] = struct{}{}
		out = append(out, norm)
	}
	return out
}

// ResolveTrustedActors resolves the allowlist of trusted GitHub usernames using
// standard precedence (explicit -> BSQ_TRUSTED_ACTORS -> bsq.env -> .bsq.env -> empty).
func ResolveTrustedActors(explicit []string, workdir string, getenv func(string) string) []string {
	if len(explicit) > 0 {
		out := make([]string, 0, len(explicit))
		seen := make(map[string]struct{}, len(explicit))
		for _, item := range explicit {
			for _, norm := range ParseTrustedActors(item) {
				if _, ok := seen[norm]; ok {
					continue
				}
				seen[norm] = struct{}{}
				out = append(out, norm)
			}
		}
		return out
	}
	raw := ResolveStringConfig("", workdir, EnvTrustedActors, "", getenv)
	return ParseTrustedActors(raw)
}

// IsBotActor reports whether actorLogin or actorType identifies a bot account.
func IsBotActor(actorLogin, actorType string) bool {
	return isBotActor(actorLogin, actorType)
}

func isBotActor(actorLogin, actorType string) bool {
	if strings.EqualFold(strings.TrimSpace(actorType), "Bot") {
		return true
	}
	lower := strings.ToLower(strings.TrimSpace(actorLogin))
	if lower == "" {
		return false
	}
	return strings.HasSuffix(lower, "[bot]") || strings.HasPrefix(lower, "app/")
}

// IsTrustedActor enforces a fail-closed trust check for GitHub actors.
// Empty logins and bot actors (Bot type, [bot] suffix, or app/ prefix) are
// always rejected even if authorAssociation is spoofed or present in allowlist.
func IsTrustedActor(actorLogin, actorType, authorAssociation, repoOwner string, allowlist []string) bool {
	login := strings.ToLower(strings.TrimSpace(actorLogin))
	if login == "" || isBotActor(login, actorType) {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(authorAssociation), "OWNER") {
		return true
	}
	if owner := strings.ToLower(strings.TrimSpace(repoOwner)); owner != "" && login == owner {
		return true
	}
	for _, entry := range allowlist {
		norm := strings.ToLower(strings.TrimSpace(entry))
		if norm == "" || isBotActor(norm, "") {
			continue
		}
		if login == norm {
			return true
		}
	}
	return false
}

// MergePolicy controls CTO pull-request merge authority.
type MergePolicy string

const (
	MergePolicyAuto          MergePolicy = "auto"
	MergePolicyCIGreen       MergePolicy = "ci-green"
	MergePolicyHumanApproval MergePolicy = "human-approval"
)

// ResolveMergePolicy resolves the merge policy from an explicit flag value,
// falling back to BSQ_MERGE_POLICY and defaulting to MergePolicyAuto ("auto").
func ResolveMergePolicy(explicit string) (MergePolicy, error) {
	raw := strings.TrimSpace(explicit)
	if raw == "" {
		raw = LookupEnv(nil, "BSQ_MERGE_POLICY")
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

// ResolveSessionEnv returns the trimmed BSQ_SESSION value, falling back
// to the deprecated BUILDER_SESSION variable when BSQ_SESSION is unset.
func ResolveSessionEnv(getenv func(string) string) string {
	if v := LookupEnv(getenv, "BSQ_SESSION"); v != "" {
		return v
	}
	return strings.TrimSpace(resolveGetenv(getenv)("BUILDER_SESSION"))
}

// ResolveUpSessionEnv returns the default --session value for `bsq up`.
// When invoked from inside an existing BorderSquirrel pane (BSQ_ROLE is set),
// it returns "" so nested invocations do not inherit the caller's session.
func ResolveUpSessionEnv(getenv func(string) string) string {
	if LookupEnv(getenv, "BSQ_ROLE") != "" {
		return ""
	}
	return ResolveSessionEnv(getenv)
}

// ResolveYOLOEnv reports whether BSQ_YOLO is set to a truthy value
// ("1", "true", "yes", or "on", case-insensitive).
func ResolveYOLOEnv(getenv func(string) string) bool {
	switch strings.ToLower(LookupEnv(getenv, "BSQ_YOLO")) {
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
		return fmt.Errorf("cannot combine --yolo (BSQ_YOLO=1) with --merge-policy=%s: YOLO mode merges verified PRs immediately with zero escalations (omit --merge-policy or use %q)", policy, MergePolicyAuto)
	}
	return nil
}

// ResolveGitHubRepo resolves the GitHub (owner, repo) pair from `git remote get-url origin` in workdir.
func ResolveGitHubRepo(workdir string) (string, string, error) {
	args := []string{"remote", "get-url", "origin"}
	if wd := strings.TrimSpace(workdir); wd != "" {
		args = append([]string{"-C", wd}, args...)
	}
	out, err := exec.Command("git", args...).CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			msg = err.Error()
		}
		return "", "", fmt.Errorf("git remote get-url origin: %s", msg)
	}
	return ParseGitHubRemoteURL(string(out))
}

// ParseGitHubRemoteURL extracts (owner, repo) from an HTTPS or SSH GitHub remote URL.
func ParseGitHubRemoteURL(rawURL string) (string, string, error) {
	s := strings.TrimSpace(rawURL)
	if s == "" {
		return "", "", errors.New("empty git remote URL")
	}

	var pathPart string
	if strings.Contains(s, "://") {
		u, err := url.Parse(s)
		if err != nil {
			return "", "", fmt.Errorf("parse git remote URL %q: %w", s, err)
		}
		pathPart = strings.TrimPrefix(u.Path, "/")
	} else if idx := strings.IndexByte(s, ':'); idx > 0 && !strings.Contains(s[:idx], "/") {
		// SCP-style SSH remote: git@github.com:owner/repo.git
		pathPart = s[idx+1:]
	} else {
		return "", "", fmt.Errorf("unsupported git remote URL %q", s)
	}

	pathPart = strings.TrimSuffix(strings.Trim(pathPart, "/"), ".git")
	parts := strings.Split(pathPart, "/")
	if len(parts) < 2 {
		return "", "", fmt.Errorf("cannot extract owner/repo from remote %q", s)
	}
	owner := strings.TrimSpace(parts[len(parts)-2])
	repo := strings.TrimSpace(parts[len(parts)-1])
	if owner == "" || repo == "" {
		return "", "", fmt.Errorf("invalid owner/repo in remote %q", s)
	}
	return owner, repo, nil
}

// SplitOwnerRepo splits an "owner/repo" slug into (owner, repo).
func SplitOwnerRepo(fullRepo string) (string, string, error) {
	parts := strings.Split(strings.TrimSpace(fullRepo), "/")
	if len(parts) != 2 || strings.TrimSpace(parts[0]) == "" || strings.TrimSpace(parts[1]) == "" {
		return "", "", fmt.Errorf("invalid GitHub repository %q (expected owner/repo)", fullRepo)
	}
	return strings.TrimSpace(parts[0]), strings.TrimSpace(parts[1]), nil
}

func splitOwnerRepo(fullRepo string) (string, string, error) {
	return SplitOwnerRepo(fullRepo)
}

// ShortRepoName strips any leading "owner/" prefix from a repository slug.
func ShortRepoName(repo string) string {
	repo = strings.TrimSpace(repo)
	if idx := strings.LastIndex(repo, "/"); idx >= 0 && idx+1 < len(repo) {
		return repo[idx+1:]
	}
	return repo
}

func shortRepoName(repo string) string {
	return ShortRepoName(repo)
}

// ReadConfiguredRepos returns deduplicated repository slugs from BSQ_REPOS
// (env or repo bsq.env/.bsq.env).
func ReadConfiguredRepos(workdir string, getenv func(string) string) []string {
	raw := cmp.Or(LookupEnv(getenv, "BSQ_REPOS"), ReadRepoEnvKey(workdir, "BSQ_REPOS"))
	if raw == "" {
		return nil
	}
	seen := make(map[string]struct{})
	var out []string
	for _, f := range strings.Fields(raw) {
		if _, ok := seen[f]; !ok {
			seen[f] = struct{}{}
			out = append(out, f)
		}
	}
	return out
}

func readConfiguredRepos(workdir string, getenv func(string) string) []string {
	return ReadConfiguredRepos(workdir, getenv)
}

// IsCTOName reports whether name matches ^cto(-\d+)?$ (case-insensitive).
func IsCTOName(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	if lower == "cto" {
		return true
	}
	suffix, ok := strings.CutPrefix(lower, "cto-")
	if !ok || suffix == "" {
		return false
	}
	for i := 0; i < len(suffix); i++ {
		if suffix[i] < '0' || suffix[i] > '9' {
			return false
		}
	}
	return true
}

func isCTOName(name string) bool {
	return IsCTOName(name)
}

// Backend identifies the agent runtime driving FlightDeck.
type Backend string

const (
	BackendAgy    Backend = "agy"
	BackendClaude Backend = "claude"
	BackendACP    Backend = "acp"
)

// ResolveBackend resolves the configured backend from an explicit flag value,
// falling back to BSQ_BACKEND and defaulting to BackendAgy ("agy").
func ResolveBackend(explicit string) (Backend, error) {
	raw := strings.TrimSpace(explicit)
	if raw == "" {
		raw = LookupEnv(nil, "BSQ_BACKEND")
	}
	if raw == "" {
		return BackendAgy, nil
	}
	switch strings.ToLower(raw) {
	case string(BackendAgy):
		return BackendAgy, nil
	case string(BackendClaude):
		return BackendClaude, nil
	case string(BackendACP):
		return BackendACP, nil
	default:
		return "", fmt.Errorf("invalid backend %q: must be %q, %q, or %q", raw, BackendAgy, BackendClaude, BackendACP)
	}
}

// DefaultModelsForBackend returns the default (cos, cto, worker) model names
// for the given backend.
func DefaultModelsForBackend(b Backend) (cos, cto, worker string) {
	switch b {
	case BackendClaude:
		return "sonnet", "opus", "sonnet"
	case BackendACP:
		return "google/gemini-2.5-flash", "google/gemini-2.5-pro", "google/gemini-2.5-flash"
	default:
		return "Gemini 4 Neon (Medium)", "gemini-4-neon-high", "gemini-4-hydrogen-medium"
	}
}

// FormatLSPAvailabilityHint returns a concise hint listing installed LSP servers
// for workdir, or "" when none are detected.
func FormatLSPAvailabilityHint(workdir string) string {
	statuses := lsp.DetectAll(workdir)
	var installed []string
	for _, s := range statuses {
		if s.Installed {
			installed = append(installed, s.Name)
		}
	}
	if len(installed) == 0 {
		return ""
	}
	return fmt.Sprintf("LSP code navigation available (%s): prefer `bsq lsp def|refs|hover <file>:<line>:<col>` and `bsq lsp syms <query>` over broad grep loops.", strings.Join(installed, ", "))
}

func formatLSPAvailabilityHint(workdir string) string {
	return FormatLSPAvailabilityHint(workdir)
}

// IsPermissionError reports whether err represents a local filesystem or
// socket permission failure (EPERM/EACCES), either as a Go/syscall error or
// inside a wrapped subprocess/Rex error message.
func IsPermissionError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, os.ErrPermission) ||
		errors.Is(err, fs.ErrPermission) ||
		errors.Is(err, syscall.EPERM) ||
		errors.Is(err, syscall.EACCES) {
		return true
	}
	lower := strings.ToLower(err.Error())
	return strings.Contains(lower, "operation not permitted") ||
		strings.Contains(lower, "permission denied")
}

// SanitiseTrailerValue strips CR, LF, and all ASCII control characters (< 0x20 and 0x7f).
func SanitiseTrailerValue(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c < 0x20 || c == 0x7f {
			continue
		}
		b.WriteByte(c)
	}
	return strings.TrimSpace(b.String())
}
