package bsq

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	// PrimaryEnvFileName is the canonical visible repository/project environment file name.
	PrimaryEnvFileName = "bsq.env"

	// EnvFleetAutoWake controls whether `flightdeck fleet send` automatically wakes
	// idle or waiting target sessions when posting a `[dispatch]` message.
	EnvFleetAutoWake = "FLIGHTDECK_FLEET_AUTO_WAKE"

	// DefaultFleetAutoWake is the default auto-wake behaviour when neither CLI flags,
	// environment variables, nor .flightdeck.env override it.
	DefaultFleetAutoWake = true

	// EnvPMReportReminder controls whether the CoS Stop hook reminds the
	// Chief of Staff to report `[done]` or `[status]` back to the PM when a
	// read `[dispatch]` has no subsequent `[done]` or `[blocked]` reply.
	EnvPMReportReminder = "FLIGHTDECK_PM_REPORT_REMINDER"

	// DefaultPMReportReminder is the default CoS PM reporting reminder behaviour.
	DefaultPMReportReminder = true

	// EnvPMReportCooldown sets the minimum interval between PM reporting
	// reminders for the same dispatch and before reminding while workers are active.
	EnvPMReportCooldown = "FLIGHTDECK_PM_REPORT_COOLDOWN"

	// DefaultPMReportCooldown is the default cooldown between PM reporting reminders.
	DefaultPMReportCooldown = 15 * time.Minute

	// EnvTestsStaleAfter configures the age threshold after which a failing or timed-out
	// test result is marked stale in `flightdeck fleet status` and `flightdeck fleet dash`.
	EnvTestsStaleAfter = "FLIGHTDECK_TESTS_STALE_AFTER"

	// DefaultTestsStaleAfter is the default staleness threshold for test results.
	DefaultTestsStaleAfter = 30 * time.Minute

	// EnvCTOWarnCtx configures the CTO context-token threshold that triggers a
	// proactive rotation warning in `flightdeck hook` and at incoming PM `[dispatch]`
	// epic boundaries.
	EnvCTOWarnCtx = "FLIGHTDECK_CTO_WARN_CTX"

	// DefaultCTOWarnCtx is the default CTO context-token warning threshold.
	DefaultCTOWarnCtx int64 = 150_000

	// EnvCTORotateCtx configures the CTO context-token threshold that triggers a
	// mandatory rotation directive in `flightdeck hook`.
	EnvCTORotateCtx = "FLIGHTDECK_CTO_ROTATE_CTX"

	// DefaultCTORotateCtx is the default CTO context-token mandatory rotation threshold.
	DefaultCTORotateCtx int64 = 200_000

	// EnvCoSWarnCtx configures the Chief of Staff context-token threshold that
	// triggers a proactive handover boundary capsule in `bsq hook`.
	EnvCoSWarnCtx = "FLIGHTDECK_COS_WARN_CTX"

	// DefaultCoSWarnCtx is the default Chief of Staff context-token warning threshold.
	DefaultCoSWarnCtx int64 = 180_000

	// EnvVerifyLandMaxBounces configures the maximum Critic bounce rounds in
	// `bsq verify-and-land` before aborting.
	EnvVerifyLandMaxBounces = "FLIGHTDECK_VERIFY_LAND_MAX_BOUNCES"

	// DefaultVerifyLandMaxBounces is the default maximum Critic bounce rounds.
	DefaultVerifyLandMaxBounces int64 = 3

	// EnvTestTimeout configures the maximum duration for a single test run in `flightdeck tests`.
	EnvTestTimeout = "FLIGHTDECK_TEST_TIMEOUT"

	// DefaultTestTimeoutDefault is the default per-run test timeout on non-ARM64 Linux hosts.
	DefaultTestTimeoutDefault = 3 * time.Minute

	// DefaultTestTimeoutARM64 is the default per-run test timeout on linux/arm64 hosts.
	DefaultTestTimeoutARM64 = 5 * time.Minute

	// --- P0.1: Remote Rex Fleet Transport & Discovery ---

	// EnvRexTimeout configures the default timeout for short Rex control-plane queries.
	EnvRexTimeout = "FLIGHTDECK_REX_TIMEOUT"
	// DefaultRexTimeout is the default Rex control-plane query timeout.
	DefaultRexTimeout = 5 * time.Second

	// EnvRexCPTimeout configures the timeout for `rex cp` transfers.
	EnvRexCPTimeout = "FLIGHTDECK_REX_CP_TIMEOUT"
	// DefaultRexCPTimeout is the default `rex cp` transfer timeout.
	DefaultRexCPTimeout = 15 * time.Second

	// EnvRexRunTimeout configures the timeout for `rex run --wait` commands.
	EnvRexRunTimeout = "FLIGHTDECK_REX_RUN_TIMEOUT"
	// DefaultRexRunTimeout is the default `rex run --wait` timeout.
	DefaultRexRunTimeout = 30 * time.Second

	// EnvRexReconnectInterval configures the polling interval when waiting for Rex reconnects.
	EnvRexReconnectInterval = "FLIGHTDECK_REX_RECONNECT_INTERVAL"
	// DefaultRexReconnectInterval is the default Rex reconnect polling interval.
	DefaultRexReconnectInterval = 5 * time.Second

	// EnvRexReconnectTimeout configures the overall timeout when reconnecting to a Rex host.
	EnvRexReconnectTimeout = "FLIGHTDECK_REX_RECONNECT_TIMEOUT"
	// DefaultRexReconnectTimeout is the default Rex reconnect timeout.
	DefaultRexReconnectTimeout = 30 * time.Second

	// EnvFleetDiscoverConcurrency configures the maximum concurrent host probes in DiscoverFleet.
	EnvFleetDiscoverConcurrency = "FLIGHTDECK_FLEET_DISCOVER_CONCURRENCY"
	// DefaultFleetDiscoverConcurrency is the default DiscoverFleet concurrency limit.
	DefaultFleetDiscoverConcurrency int64 = 6

	// EnvClockSkewTolerance configures the allowable clock skew across fleet hosts.
	EnvClockSkewTolerance = "FLIGHTDECK_CLOCK_SKEW_TOLERANCE"
	// DefaultClockSkewTolerance is the default cross-host clock-skew tolerance.
	DefaultClockSkewTolerance = 5 * time.Second

	// EnvMaxParallelBuilders configures the maximum number of parallel builder workers.
	EnvMaxParallelBuilders = "FLIGHTDECK_MAX_PARALLEL_BUILDERS"
	// DefaultMaxParallelBuilders is the default maximum parallel builders.
	DefaultMaxParallelBuilders int64 = 2
	// DefaultYOLOMaxParallelBuilders is the default maximum parallel builders in YOLO mode.
	DefaultYOLOMaxParallelBuilders int64 = 6

	// EnvRetroLast configures the default number of recent sessions included in fleet retro.
	EnvRetroLast = "FLIGHTDECK_RETRO_LAST"
	// DefaultRetroLast is the default `--last` count for fleet retro.
	DefaultRetroLast int64 = 3

	// EnvBoardMaxRetries configures the maximum delivery retries for Fleet Board messages.
	EnvBoardMaxRetries = "FLIGHTDECK_BOARD_MAX_RETRIES"
	// DefaultBoardMaxRetries is the default Fleet Board retry limit.
	DefaultBoardMaxRetries int64 = 3

	// --- P0.2: Mechanical Role, File-Ownership & Identity Enforcement ---

	// EnvHookBudget configures the latency budget for `flightdeck hook` invocations.
	EnvHookBudget = "FLIGHTDECK_HOOK_BUDGET"
	// DefaultHookBudget is the default hook latency budget.
	DefaultHookBudget = 15 * time.Millisecond

	// EnvGrantKeyPath configures the path to the host-scoped HMAC worktree grant signing key.
	EnvGrantKeyPath = "FLIGHTDECK_GRANT_KEY_PATH"

	// EnvStrictPolicy controls whether strict mechanical policy enforcement is active.
	EnvStrictPolicy = "FLIGHTDECK_STRICT_POLICY"
	// DefaultStrictPolicy is the default strict policy enforcement behaviour.
	DefaultStrictPolicy = true

	// EnvOrgPackDir configures an optional read-only organisation pack directory
	// providing monotonic policy, critic rubric, linters, and skills.
	EnvOrgPackDir = "BSQ_ORG_PACK_DIR"

	// EnvAcorn configures the active Acorn domain cartridge name.
	EnvAcorn = "BSQ_ACORN"

	// --- P1.1: Zero-Context Adversarial Critic ---

	// EnvCriticEnabled controls whether the zero-context adversarial critic pass is enabled.
	EnvCriticEnabled = "FLIGHTDECK_CRITIC_ENABLED"
	// DefaultCriticEnabled is the default critic enablement behaviour.
	DefaultCriticEnabled = true

	// EnvCriticMaxAttempts configures the maximum builder-critic retry attempts.
	EnvCriticMaxAttempts = "FLIGHTDECK_CRITIC_MAX_ATTEMPTS"
	// DefaultCriticMaxAttempts is the default maximum critic retry attempts.
	DefaultCriticMaxAttempts int64 = 3

	// EnvCriticBackend configures the agent backend used by the adversarial critic.
	EnvCriticBackend = "FLIGHTDECK_CRITIC_BACKEND"
	// DefaultCriticBackend is the default critic backend.
	DefaultCriticBackend = "agy"

	// EnvCriticModel configures the model used by the adversarial critic.
	EnvCriticModel = "FLIGHTDECK_CRITIC_MODEL"
	// DefaultCriticModel is the default critic model (empty defers to backend default).
	DefaultCriticModel = ""

	// EnvCriticEffort configures the reasoning effort level for the adversarial critic.
	EnvCriticEffort = "FLIGHTDECK_CRITIC_EFFORT"
	// DefaultCriticEffort is the default critic reasoning effort.
	DefaultCriticEffort = "high"

	// EnvCriticTimeout configures the timeout for a single adversarial critic pass.
	EnvCriticTimeout = "FLIGHTDECK_CRITIC_TIMEOUT"
	// DefaultCriticTimeout is the default adversarial critic timeout.
	DefaultCriticTimeout = 4 * time.Minute

	// EnvCriticRevertCheck controls whether the critic runs an anti-falsification revert check.
	EnvCriticRevertCheck = "FLIGHTDECK_CRITIC_REVERT_CHECK"
	// DefaultCriticRevertCheck is the default critic revert-check behaviour.
	DefaultCriticRevertCheck = true

	// EnvCriticRubric configures an optional per-repo custom critic rubric path.
	EnvCriticRubric = "FLIGHTDECK_CRITIC_RUBRIC"
	// DefaultCriticRubric is the default relative path for per-repo custom critic standards.
	DefaultCriticRubric = ".flightdeck/critic-rubric.md"
	// MaxCriticRubricBytes caps custom critic rubric files loaded into the prompt at 16 KB.
	MaxCriticRubricBytes = 16 * 1024

	// --- P1.2: Serialised & Bisecting Merge Queue ---

	// EnvMQBatchSize configures the maximum PR batch size for the merge queue.
	EnvMQBatchSize = "FLIGHTDECK_MQ_BATCH_SIZE"
	// DefaultMQBatchSize is the default merge queue batch size.
	DefaultMQBatchSize int64 = 4

	// EnvMQVerifyTimeout configures the verification timeout for a merge queue candidate.
	EnvMQVerifyTimeout = "FLIGHTDECK_MQ_VERIFY_TIMEOUT"
	// DefaultMQVerifyTimeout is the default merge queue verification timeout.
	DefaultMQVerifyTimeout = 5 * time.Minute

	// EnvMQFlakyRetries configures the number of flaky-test retries in the merge queue.
	EnvMQFlakyRetries = "FLIGHTDECK_MQ_FLAKY_RETRIES"
	// DefaultMQFlakyRetries is the default merge queue flaky-test retry count.
	DefaultMQFlakyRetries int64 = 1

	// EnvMQMergeMethod configures the GitHub merge method used by the merge queue.
	EnvMQMergeMethod = "FLIGHTDECK_MQ_MERGE_METHOD"
	// DefaultMQMergeMethod is the default merge queue merge method.
	DefaultMQMergeMethod = "squash"

	// EnvMQCheckInterval configures the polling interval for GitHub CI checks in the merge queue.
	EnvMQCheckInterval = "FLIGHTDECK_MQ_CHECK_INTERVAL"
	// DefaultMQCheckInterval is the default merge queue CI check polling interval.
	DefaultMQCheckInterval = 15 * time.Second

	// --- P3.2: Crash-Durable Run Ledger & Watchdog ---

	// EnvWatchdogInterval configures the watchdog tick interval.
	EnvWatchdogInterval = "FLIGHTDECK_WATCHDOG_INTERVAL"
	// DefaultWatchdogInterval is the default watchdog tick interval.
	DefaultWatchdogInterval = 15 * time.Second

	// EnvWatchdogStallAfter configures the inactivity duration before a worker is marked stalled.
	EnvWatchdogStallAfter = "FLIGHTDECK_WATCHDOG_STALL_AFTER"
	// DefaultWatchdogStallAfter is the default watchdog stall threshold.
	DefaultWatchdogStallAfter = 5 * time.Minute

	// EnvWatchdogMaxResets configures the maximum automatic resets before watchdog escalation.
	EnvWatchdogMaxResets = "FLIGHTDECK_WATCHDOG_MAX_RESETS"
	// DefaultWatchdogMaxResets is the default maximum watchdog resets.
	DefaultWatchdogMaxResets int64 = 3

	// EnvWatchdogBackoffBase configures the base backoff duration between watchdog resets.
	EnvWatchdogBackoffBase = "FLIGHTDECK_WATCHDOG_BACKOFF_BASE"
	// DefaultWatchdogBackoffBase is the default watchdog reset backoff base.
	DefaultWatchdogBackoffBase = 30 * time.Second

	// EnvWatchdogActiveProcs configures the comma-separated active process names that suppress stall detection.
	EnvWatchdogActiveProcs = "FLIGHTDECK_WATCHDOG_ACTIVE_PROCS"
	// DefaultWatchdogActiveProcs is the default active process allowlist for the watchdog.
	DefaultWatchdogActiveProcs = "go,compile,link,gcc,clang,rustc,cargo,pytest,node,tsc,make,ninja"

	// EnvLedgerCompactEvery configures how many ledger records trigger automatic snapshot compaction.
	EnvLedgerCompactEvery = "FLIGHTDECK_LEDGER_COMPACT_EVERY"
	// DefaultLedgerCompactEvery is the default ledger compaction cadence.
	DefaultLedgerCompactEvery int64 = 500

	// EnvLedgerFsync configures the run ledger fsync policy.
	EnvLedgerFsync = "FLIGHTDECK_LEDGER_FSYNC"
	// DefaultLedgerFsync is the default run ledger fsync policy.
	DefaultLedgerFsync = "always"

	// EnvResetBriefingMaxBytes configures the maximum byte size of a recovery briefing capsule.
	EnvResetBriefingMaxBytes = "FLIGHTDECK_RESET_BRIEFING_MAX_BYTES"
	// DefaultResetBriefingMaxBytes is the default recovery briefing byte limit.
	DefaultResetBriefingMaxBytes int64 = 14000

	// EnvReconcileGHTimeout configures the GitHub reconciliation timeout during startup.
	EnvReconcileGHTimeout = "FLIGHTDECK_RECONCILE_GH_TIMEOUT"
	// DefaultReconcileGHTimeout is the default GitHub reconciliation timeout.
	DefaultReconcileGHTimeout = 10 * time.Second

	// --- P3.3: Ephemeral Port-Block Leases & Orphan Reaper ---

	// EnvPortRangeStart configures the base TCP port for contiguous per-worktree port blocks.
	EnvPortRangeStart = "FLIGHTDECK_PORT_RANGE_START"
	// DefaultPortRangeStart is the default starting port for worktree port-block leases.
	DefaultPortRangeStart int64 = 20000

	// EnvPortStride configures the number of contiguous ports allocated per worktree slot.
	EnvPortStride = "FLIGHTDECK_PORT_STRIDE"
	// DefaultPortStride is the default per-slot port stride.
	DefaultPortStride int64 = 10

	// EnvPortMaxSlots configures the maximum number of concurrent worktree port-block slots.
	EnvPortMaxSlots = "FLIGHTDECK_PORT_MAX_SLOTS"
	// DefaultPortMaxSlots is the default maximum port-block slots.
	DefaultPortMaxSlots int64 = 100

	// EnvScratchRoot configures the host-scoped root directory for per-worktree scratch directories.
	EnvScratchRoot = "FLIGHTDECK_SCRATCH_ROOT"

	// EnvReapGrace configures the SIGTERM-to-SIGKILL grace period for orphan process reaping.
	EnvReapGrace = "FLIGHTDECK_REAP_GRACE"
	// DefaultReapGrace is the default orphan reaper grace period.
	DefaultReapGrace = 2 * time.Second

	// EnvAllowWildcardBind controls whether wildcard (0.0.0.0 / ::) binds are permitted by policy.
	EnvAllowWildcardBind = "FLIGHTDECK_ALLOW_WILDCARD_BIND"
	// DefaultAllowWildcardBind is the default wildcard-bind policy behaviour.
	DefaultAllowWildcardBind = false

	// --- PM Workspace UX: Issues Pane ---

	// EnvIssuesPoll configures the refresh polling interval for `flightdeck issues`.
	EnvIssuesPoll = "FLIGHTDECK_ISSUES_POLL"
	// DefaultIssuesPoll is the default polling interval for `flightdeck issues`.
	DefaultIssuesPoll = 30 * time.Second

	// EnvIssuesLimit configures the maximum number of open issues fetched per repository.
	EnvIssuesLimit = "FLIGHTDECK_ISSUES_LIMIT"
	// DefaultIssuesLimit is the default per-repository open issue fetch limit.
	DefaultIssuesLimit int64 = 50

	// --- PM Workspace UX: Multi-Tab Project Sessions ---

	// EnvUpStandalone controls whether `flightdeck up --project <X>` creates a
	// standalone FD-<repo> session even when FD-PM-<X> is live on the same Rex host.
	EnvUpStandalone = "FLIGHTDECK_STANDALONE"
	// DefaultUpStandalone is the default standalone opt-out behaviour for `flightdeck up`.
	DefaultUpStandalone = false

	// --- RFC-002: Tailscale Web Console ---

	// EnvWebListenAddr configures the loopback HTTP listen address for `flightdeck web serve`.
	EnvWebListenAddr = "FLIGHTDECK_WEB_LISTEN"
	// DefaultWebListenAddr is the default loopback listen address for `flightdeck web serve`.
	DefaultWebListenAddr = "127.0.0.1:19501"

	// EnvWebPublicOrigin configures the public HTTPS origin URL for `flightdeck web`.
	EnvWebPublicOrigin = "FLIGHTDECK_WEB_ORIGIN"
	// DefaultWebPublicOrigin is empty, triggering Tailscale auto-discovery when available.
	DefaultWebPublicOrigin = ""

	// EnvWebBasePath configures the URL base path for `flightdeck web`.
	EnvWebBasePath = "FLIGHTDECK_WEB_BASE_PATH"
	// DefaultWebBasePath is the default URL base path for `bsq web` / `flightdeck web`.
	DefaultWebBasePath = "/bsq"
	// LegacyWebBasePath is the legacy URL base path retained for seamless compatibility.
	LegacyWebBasePath = "/flightdeck"

	// EnvWebPollInterval configures the fleet and approval polling cadence for `flightdeck web serve`.
	EnvWebPollInterval = "FLIGHTDECK_WEB_POLL_INTERVAL"
	// DefaultWebPollInterval is the default polling cadence for `flightdeck web serve`.
	DefaultWebPollInterval = 2 * time.Second

	// EnvWebPushDelay configures the anti-flap grace window before emitting Web Push notifications.
	EnvWebPushDelay = "FLIGHTDECK_WEB_PUSH_DELAY"
	// DefaultWebPushDelay is the default anti-flap grace window (maps to web.Config.ApprovalGrace).
	DefaultWebPushDelay = 1500 * time.Millisecond

	// EnvWebPushTTL configures the HTTP TTL for Web Push messages.
	EnvWebPushTTL = "FLIGHTDECK_WEB_PUSH_TTL"
	// DefaultWebPushTTL is the default Web Push message TTL.
	DefaultWebPushTTL = 1 * time.Hour

	// EnvWebVAPIDSubject configures the VAPID contact subject (mailto: or https://) for Web Push.
	EnvWebVAPIDSubject = "FLIGHTDECK_WEB_VAPID_SUBJECT"
	// DefaultWebVAPIDSubject is the default VAPID contact subject.
	DefaultWebVAPIDSubject = "mailto:flightdeck@localhost"

	// EnvWebBiometric configures the opt-in WebAuthn biometric gate mode for `flightdeck web serve`.
	// Valid values: "off", "approvals", "destructive".
	EnvWebBiometric = "FLIGHTDECK_WEB_BIOMETRIC"
	// DefaultWebBiometric is the default biometric gate mode.
	DefaultWebBiometric = "off"

	// --- RFC-003: Runtime Seam ---

	// EnvRuntime configures the execution runtime driver ("rex" or "headless").
	EnvRuntime = "FLIGHTDECK_RUNTIME"
	// DefaultRuntime is the default execution runtime driver.
	DefaultRuntime = "rex"

	// --- RFC-003: ACP & Per-Role Model Router ---

	// EnvModelCoS configures the Chief of Staff model (BSQ_MODEL_COS > FLIGHTDECK_MODEL_COS).
	EnvModelCoS = "FLIGHTDECK_MODEL_COS"
	// EnvModelCTO configures the CTO model (BSQ_MODEL_CTO > FLIGHTDECK_MODEL_CTO).
	EnvModelCTO = "FLIGHTDECK_MODEL_CTO"
	// EnvModelBuilder configures the builder worker model (BSQ_MODEL_BUILDER > FLIGHTDECK_MODEL_BUILDER).
	EnvModelBuilder = "FLIGHTDECK_MODEL_BUILDER"
	// EnvModelCritic configures the adversarial critic model (BSQ_MODEL_CRITIC > FLIGHTDECK_MODEL_CRITIC).
	EnvModelCritic = "FLIGHTDECK_MODEL_CRITIC"
	// EnvProviderEndpoint configures an optional custom ACP/LLM provider endpoint URL.
	EnvProviderEndpoint = "FLIGHTDECK_PROVIDER_ENDPOINT"
	// EnvACPCommand configures the ACP v1 subprocess command (default "opencode acp").
	EnvACPCommand = "FLIGHTDECK_ACP_COMMAND"
	// DefaultACPCommand is the default ACP v1 subprocess command.
	DefaultACPCommand = "opencode acp"
	// EnvACPTimeout configures the timeout for an ACP prompt/session invocation.
	EnvACPTimeout = "FLIGHTDECK_ACP_TIMEOUT"
	// DefaultACPTimeout is the default ACP invocation timeout.
	DefaultACPTimeout = 5 * time.Minute
	// EnvACPAuthMethod configures the explicit ACP authentication method ID
	// (e.g. "gemini-api-key") via BSQ_ACP_AUTH_METHOD / FLIGHTDECK_ACP_AUTH_METHOD.
	EnvACPAuthMethod = "FLIGHTDECK_ACP_AUTH_METHOD"
	// EnvACPThoughtLevel configures the ACP thought level (low|medium|high|xhigh)
	// via BSQ_ACP_THOUGHT_LEVEL / FLIGHTDECK_ACP_THOUGHT_LEVEL.
	EnvACPThoughtLevel = "FLIGHTDECK_ACP_THOUGHT_LEVEL"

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

// LegacyStateRootDir returns the legacy host-scoped FlightDeck state directory
// ($XDG_STATE_HOME/flightdeck or ~/.local/state/flightdeck).
func LegacyStateRootDir(getenv func(string) string) string {
	return stateRootForApp(getenv, "flightdeck")
}

// ResolveStateFile resolves a host-scoped state path, preferring $XDG_STATE_HOME/bsq/<elem>
// if it exists, falling back to $XDG_STATE_HOME/flightdeck/<elem> if that exists,
// and otherwise returning the bsq path for fresh installs.
func ResolveStateFile(getenv func(string) string, elem ...string) string {
	bsqPath := filepath.Join(append([]string{StateRootDir(getenv)}, elem...)...)
	if _, err := os.Stat(bsqPath); err == nil {
		return bsqPath
	}
	legacyPath := filepath.Join(append([]string{LegacyStateRootDir(getenv)}, elem...)...)
	if _, err := os.Stat(legacyPath); err == nil {
		return legacyPath
	}
	return bsqPath
}

// RepoStateDir returns the canonical per-repo BorderSquirrel state directory (<workdir>/.bsq).
func RepoStateDir(workdir string) string {
	return filepath.Join(workdir, ".bsq")
}

// LegacyRepoStateDir returns the legacy per-repo FlightDeck state directory (<workdir>/.flightdeck).
func LegacyRepoStateDir(workdir string) string {
	return filepath.Join(workdir, ".flightdeck")
}

// ResolveRepoStatePath resolves a per-repo state path, preferring <workdir>/.bsq/<elem>
// if it exists, falling back to <workdir>/.flightdeck/<elem> if that exists,
// and otherwise returning the .bsq path for fresh installs.
func ResolveRepoStatePath(workdir string, elem ...string) string {
	bsqPath := filepath.Join(append([]string{RepoStateDir(workdir)}, elem...)...)
	if _, err := os.Stat(bsqPath); err == nil {
		return bsqPath
	}
	legacyPath := filepath.Join(append([]string{LegacyRepoStateDir(workdir)}, elem...)...)
	if _, err := os.Stat(legacyPath); err == nil {
		return legacyPath
	}
	return bsqPath
}

// ResolveLedgerDir resolves the per-repo run-ledger directory, preferring
// <workdir>/.bsq when ledger.jsonl or ledger.snapshot.json exists there,
// falling back to <workdir>/.flightdeck when either exists there, and
// defaulting fresh repositories to <workdir>/.bsq.
func ResolveLedgerDir(workdir string) string {
	for _, dir := range []string{RepoStateDir(workdir), LegacyRepoStateDir(workdir)} {
		for _, file := range []string{"ledger.jsonl", "ledger.snapshot.json"} {
			if _, err := os.Stat(filepath.Join(dir, file)); err == nil {
				return dir
			}
		}
	}
	return RepoStateDir(workdir)
}

// DefaultGrantKeyPath returns the host-scoped path for the worktree grant HMAC signing key
// ($XDG_STATE_HOME/bsq/grant.key or legacy $XDG_STATE_HOME/flightdeck/grant.key).
func DefaultGrantKeyPath(getenv func(string) string) string {
	return ResolveStateFile(getenv, "grant.key")
}

// StateScratchDir returns the host-scoped root directory for per-worktree scratch directories
// ($XDG_STATE_HOME/bsq/scratch or legacy $XDG_STATE_HOME/flightdeck/scratch).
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

func resolveGetenv(getenv func(string) string) func(string) string {
	if getenv != nil {
		return getenv
	}
	return os.Getenv
}

// DualEnvKeys returns the canonical BSQ_* key and legacy FLIGHTDECK_* key
// for a given environment variable name.
func DualEnvKeys(key string) (bsqKey, legacyKey string) {
	key = strings.TrimSpace(key)
	switch {
	case strings.HasPrefix(key, "BSQ_"):
		return key, "FLIGHTDECK_" + strings.TrimPrefix(key, "BSQ_")
	case strings.HasPrefix(key, "FLIGHTDECK_"):
		return "BSQ_" + strings.TrimPrefix(key, "FLIGHTDECK_"), key
	default:
		return key, ""
	}
}

// LookupEnvDual reads key using getenv, preferring BSQ_* over FLIGHTDECK_*.
func LookupEnvDual(getenv func(string) string, key string) string {
	get := resolveGetenv(getenv)
	bsqKey, legacyKey := DualEnvKeys(key)
	if bsqKey != "" {
		if v := strings.TrimSpace(get(bsqKey)); v != "" {
			return v
		}
	}
	if legacyKey != "" {
		if v := strings.TrimSpace(get(legacyKey)); v != "" {
			return v
		}
	}
	return ""
}

func readEnvFileKey(envPath, key string) string {
	if strings.TrimSpace(key) == "" {
		return ""
	}
	data, err := os.ReadFile(envPath)
	if err != nil {
		return ""
	}
	for _, rawLine := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if strings.HasPrefix(line, "export ") || strings.HasPrefix(line, "export\t") {
			line = strings.TrimSpace(strings.TrimPrefix(line, "export"))
		}
		eqIdx := strings.IndexByte(line, '=')
		if eqIdx <= 0 {
			continue
		}
		if strings.TrimSpace(line[:eqIdx]) != key {
			continue
		}
		val := strings.TrimSpace(line[eqIdx+1:])
		if len(val) >= 2 && ((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
			val = val[1 : len(val)-1]
		}
		return strings.TrimSpace(val)
	}
	return ""
}

// RepoEnvFileNames returns the repository environment file names in precedence order:
// bsq.env > .bsq.env > .flightdeck.env.
func RepoEnvFileNames() []string {
	return []string{PrimaryEnvFileName, ".bsq.env", ".flightdeck.env"}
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

// ReadEnvFileKeyDual reads a setting from an explicit env file path,
// preferring BSQ_* over FLIGHTDECK_*.
func ReadEnvFileKeyDual(path, key string) string {
	path = strings.TrimSpace(path)
	key = strings.TrimSpace(key)
	if path == "" || key == "" {
		return ""
	}
	bsqKey, legacyKey := DualEnvKeys(key)
	if bsqKey != "" {
		if v := readEnvFileKey(path, bsqKey); v != "" {
			return v
		}
	}
	if legacyKey != "" {
		if v := readEnvFileKey(path, legacyKey); v != "" {
			return v
		}
	}
	return ""
}

// ReadFlightdeckEnvKey reads an exact KEY=VALUE entry from the highest-precedence
// repository env file in workdir (bsq.env > .bsq.env > .flightdeck.env).
// It supports `#` comments, an optional `export ` prefix, and single/double quotes.
// Returns "" if workdir is empty, no env file is present, or the key is absent.
func ReadFlightdeckEnvKey(workdir, key string) string {
	if strings.TrimSpace(workdir) == "" || strings.TrimSpace(key) == "" {
		return ""
	}
	for _, filename := range RepoEnvFileNames() {
		if v := readEnvFileKey(filepath.Join(workdir, filename), key); v != "" {
			return v
		}
	}
	return ""
}

// ReadEnvKeyDual reads a setting from repository env files in precedence order
// (bsq.env > .bsq.env > .flightdeck.env), preferring BSQ_* then FLIGHTDECK_* within each file.
func ReadEnvKeyDual(workdir, key string) string {
	if strings.TrimSpace(workdir) == "" || strings.TrimSpace(key) == "" {
		return ""
	}
	for _, filename := range RepoEnvFileNames() {
		if v := ReadEnvFileKeyDual(filepath.Join(workdir, filename), key); v != "" {
			return v
		}
	}
	return ""
}

// UpsertFlightdeckEnvKey writes or updates KEY=VALUE in <workdir>/bsq.env
// (or the highest-precedence existing .bsq.env/.flightdeck.env when bsq.env is absent),
// preserving existing keys, comments, export prefixes, and formatting via an atomic write.
func UpsertFlightdeckEnvKey(workdir, key, value string) error {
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
	tmp := envPath + ".tmp"
	if err := os.WriteFile(tmp, []byte(body), 0o644); err != nil {
		return fmt.Errorf("write %s: %w", tmp, err)
	}
	if err := os.Rename(tmp, envPath); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("rename %s: %w", envPath, err)
	}
	return nil
}

func resolveDualCandidates(workdir, key string, getenv func(string) string, match func(string) bool) {
	get := resolveGetenv(getenv)
	bsqKey, legacyKey := DualEnvKeys(key)
	if bsqKey != "" && match(get(bsqKey)) {
		return
	}
	if legacyKey != "" && match(get(legacyKey)) {
		return
	}
	if strings.TrimSpace(workdir) == "" {
		return
	}
	for _, filename := range RepoEnvFileNames() {
		path := filepath.Join(workdir, filename)
		if bsqKey != "" && match(readEnvFileKey(path, bsqKey)) {
			return
		}
		if legacyKey != "" && match(readEnvFileKey(path, legacyKey)) {
			return
		}
	}
}

// ResolveStringConfig resolves a string setting with precedence:
// explicit -> BSQ_* env -> FLIGHTDECK_* env -> bsq.env -> .bsq.env -> .flightdeck.env (BSQ_* then FLIGHTDECK_* per file) -> fallback.
func ResolveStringConfig(explicit, workdir, key, fallback string, getenv func(string) string) string {
	if v := strings.TrimSpace(explicit); v != "" {
		return v
	}
	out := fallback
	resolveDualCandidates(workdir, key, getenv, func(raw string) bool {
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

// ResolveBoolConfig resolves a boolean setting with 6-tier precedence:
// explicit -> BSQ_* env -> FLIGHTDECK_* env -> .bsq.env (BSQ_* then FLIGHTDECK_*) -> .flightdeck.env (BSQ_* then FLIGHTDECK_*) -> fallback.
// Accepts 1/true/yes/on and 0/false/no/off (case-insensitive); invalid values fall through.
func ResolveBoolConfig(explicit *bool, workdir, key string, fallback bool, getenv func(string) string) bool {
	if explicit != nil {
		return *explicit
	}
	out := fallback
	resolveDualCandidates(workdir, key, getenv, func(raw string) bool {
		if v, ok := parseBoolConfig(raw); ok {
			out = v
			return true
		}
		return false
	})
	return out
}

// ResolveInt64Config resolves a positive int64 setting with 6-tier precedence:
// explicit (> 0) -> BSQ_* env -> FLIGHTDECK_* env -> .bsq.env (BSQ_* then FLIGHTDECK_*) -> .flightdeck.env (BSQ_* then FLIGHTDECK_*) -> fallback.
func ResolveInt64Config(explicit int64, workdir, key string, fallback int64, getenv func(string) string) int64 {
	if explicit > 0 {
		return explicit
	}
	out := fallback
	resolveDualCandidates(workdir, key, getenv, func(raw string) bool {
		if v, err := strconv.ParseInt(strings.TrimSpace(raw), 10, 64); err == nil && v > 0 {
			out = v
			return true
		}
		return false
	})
	return out
}

// ResolveMaxParallelBuilders resolves the maximum parallel builder limit with
// precedence: explicit (> 0) > BSQ_MAX_PARALLEL_BUILDERS / FLIGHTDECK_MAX_PARALLEL_BUILDERS
// env > bsq.env/.bsq.env/.flightdeck.env > default (6 when yolo is true, else 2).
func ResolveMaxParallelBuilders(explicit int64, workdir string, yolo bool, getenv func(string) string) int64 {
	fallback := DefaultMaxParallelBuilders
	if yolo {
		fallback = DefaultYOLOMaxParallelBuilders
	}
	return ResolveInt64Config(explicit, workdir, EnvMaxParallelBuilders, fallback, getenv)
}

// ResolveNonNegativeInt64Config resolves a non-negative (>= 0) int64 setting with 6-tier precedence:
// explicit (>= 0) -> BSQ_* env -> FLIGHTDECK_* env -> .bsq.env (BSQ_* then FLIGHTDECK_*) -> .flightdeck.env (BSQ_* then FLIGHTDECK_*) -> fallback.
func ResolveNonNegativeInt64Config(explicit *int64, workdir, key string, fallback int64, getenv func(string) string) int64 {
	if explicit != nil && *explicit >= 0 {
		return *explicit
	}
	out := fallback
	resolveDualCandidates(workdir, key, getenv, func(raw string) bool {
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

// ResolveDurationConfig resolves a duration setting with 6-tier precedence:
// explicit -> BSQ_* env -> FLIGHTDECK_* env -> .bsq.env (BSQ_* then FLIGHTDECK_*) -> .flightdeck.env (BSQ_* then FLIGHTDECK_*) -> fallback.
func ResolveDurationConfig(explicit *time.Duration, workdir, key string, fallback time.Duration, allowZero bool, getenv func(string) string) time.Duration {
	if explicit != nil && isValidDuration(*explicit, allowZero) {
		return *explicit
	}
	out := fallback
	resolveDualCandidates(workdir, key, getenv, func(raw string) bool {
		if d, err := time.ParseDuration(strings.TrimSpace(raw)); err == nil && isValidDuration(d, allowZero) {
			out = d
			return true
		}
		return false
	})
	return out
}

// WebConfig holds the resolved configuration for `flightdeck web`.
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

// ResolveWebConfig resolves all web console tuneables with 4-tier precedence:
// explicit -> getenv(FLIGHTDECK_WEB_*) -> per-repo .flightdeck.env -> default.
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
// 6-tier precedence (explicit -> BSQ_COS_WARN_CTX -> FLIGHTDECK_COS_WARN_CTX ->
// .bsq.env -> .flightdeck.env -> DefaultCoSWarnCtx).
func ResolveCoSWarnCtx(explicit int64, workdir string, getenv func(string) string) int64 {
	return ResolveInt64Config(explicit, workdir, EnvCoSWarnCtx, DefaultCoSWarnCtx, getenv)
}

// ResolveVerifyLandMaxBounces resolves the maximum Critic bounce rounds for
// `bsq verify-and-land` using 6-tier precedence.
func ResolveVerifyLandMaxBounces(explicit int64, workdir string, getenv func(string) string) int64 {
	return ResolveInt64Config(explicit, workdir, EnvVerifyLandMaxBounces, DefaultVerifyLandMaxBounces, getenv)
}

// ResolveOrgPackDir resolves the optional organisation pack directory using
// 6-tier precedence (explicit -> BSQ_ORG_PACK_DIR -> FLIGHTDECK_ORG_PACK_DIR ->
// .bsq.env -> .flightdeck.env -> "").
func ResolveOrgPackDir(explicit, workdir string, getenv func(string) string) string {
	return ResolveStringConfig(explicit, workdir, EnvOrgPackDir, "", getenv)
}

// ResolveAcorn resolves the optional Acorn cartridge name using 6-tier
// precedence (explicit -> BSQ_ACORN -> FLIGHTDECK_ACORN -> .bsq.env ->
// .flightdeck.env -> "").
func ResolveAcorn(explicit, workdir string, getenv func(string) string) string {
	return ResolveStringConfig(explicit, workdir, EnvAcorn, "", getenv)
}

// ResolveRuntime resolves and validates the execution runtime ("rex" or "headless")
// using 6-tier precedence (explicit -> BSQ_RUNTIME -> FLIGHTDECK_RUNTIME ->
// .bsq.env -> .flightdeck.env -> DefaultRuntime).
func ResolveRuntime(explicit, workdir string, getenv func(string) string) (string, error) {
	raw := strings.ToLower(strings.TrimSpace(ResolveStringConfig(explicit, workdir, EnvRuntime, DefaultRuntime, getenv)))
	switch raw {
	case "rex", "headless":
		return raw, nil
	default:
		return "", fmt.Errorf("invalid %s %q: must be \"rex\" or \"headless\"", EnvRuntime, raw)
	}
}

// RoleModelConfig holds resolved per-role model and ACP provider routing settings.
type RoleModelConfig struct {
	CoS              string
	CTO              string
	Builder          string
	Critic           string
	ProviderEndpoint string
	ACPCommand       string
	ACPTimeout       time.Duration
}

// ResolveRoleModelConfig resolves per-role model and ACP provider settings using
// 6-tier precedence (BSQ_* -> FLIGHTDECK_* -> .bsq.env -> .flightdeck.env ->
// backend defaults).
func ResolveRoleModelConfig(workdir string, backend Backend, getenv func(string) string) RoleModelConfig {
	defaultCoS, defaultCTO, defaultBuilder := DefaultModelsForBackend(backend)
	cosFallback := ResolveStringConfig("", workdir, "FLIGHTDECK_COS_MODEL", defaultCoS, getenv)
	ctoFallback := ResolveStringConfig("", workdir, "FLIGHTDECK_CTO_MODEL", defaultCTO, getenv)
	builderFallback := ResolveStringConfig("", workdir, "FLIGHTDECK_WORKER_MODEL", defaultBuilder, getenv)
	criticFallback := ResolveStringConfig("", workdir, EnvCriticModel, ctoFallback, getenv)

	return RoleModelConfig{
		CoS:              ResolveStringConfig("", workdir, EnvModelCoS, cosFallback, getenv),
		CTO:              ResolveStringConfig("", workdir, EnvModelCTO, ctoFallback, getenv),
		Builder:          ResolveStringConfig("", workdir, EnvModelBuilder, builderFallback, getenv),
		Critic:           ResolveStringConfig("", workdir, EnvModelCritic, criticFallback, getenv),
		ProviderEndpoint: ResolveStringConfig("", workdir, EnvProviderEndpoint, "", getenv),
		ACPCommand:       ResolveStringConfig("", workdir, EnvACPCommand, DefaultACPCommand, getenv),
		ACPTimeout:       ResolveDurationConfig(nil, workdir, EnvACPTimeout, DefaultACPTimeout, false, getenv),
	}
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

	// EnvOrdersFile configures the path to the declarative maintenance orders JSON file.
	EnvOrdersFile = "BSQ_ORDERS_FILE"
	// DefaultOrdersFile is the default repo-relative path for declarative maintenance orders.
	DefaultOrdersFile = ".bsq/orders.json"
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

// ResolveWatchConfig resolves `bsq watch` settings with 6-tier precedence
// (explicit -> BSQ_* env -> FLIGHTDECK_* env -> .bsq.env -> .flightdeck.env -> defaults).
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
// 6-tier precedence (explicit -> BSQ_TRUSTED_ACTORS -> FLIGHTDECK_TRUSTED_ACTORS ->
// .bsq.env -> .flightdeck.env -> empty).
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

// ResolveOrdersFile resolves the declarative maintenance orders path using 6-tier
// precedence, falling back to `.bsq/orders.json` (or legacy `.flightdeck/orders.json`
// if present) via ResolveRepoStatePath.
func ResolveOrdersFile(explicit, workdir string, getenv func(string) string) string {
	resolved := ResolveStringConfig(explicit, workdir, EnvOrdersFile, "", getenv)
	if resolved != "" {
		if !filepath.IsAbs(resolved) && strings.TrimSpace(workdir) != "" {
			return filepath.Join(workdir, resolved)
		}
		return resolved
	}
	return ResolveRepoStatePath(workdir, "orders.json")
}
