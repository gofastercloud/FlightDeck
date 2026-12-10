package flightdeck

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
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
)

func resolveGetenv(getenv func(string) string) func(string) string {
	if getenv != nil {
		return getenv
	}
	return os.Getenv
}

// ReadFlightdeckEnvKey reads a KEY=VALUE entry from .flightdeck.env in workdir.
// It supports `#` comments, an optional `export ` prefix, and single/double quotes.
// Returns "" if workdir is empty, the file is missing, or the key is absent.
func ReadFlightdeckEnvKey(workdir, key string) string {
	if strings.TrimSpace(workdir) == "" || strings.TrimSpace(key) == "" {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(workdir, ".flightdeck.env"))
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

// ResolveStringConfig resolves a string setting with precedence:
// explicit -> getenv(key) -> .flightdeck.env in workdir -> fallback.
func ResolveStringConfig(explicit, workdir, key, fallback string, getenv func(string) string) string {
	if v := strings.TrimSpace(explicit); v != "" {
		return v
	}
	get := resolveGetenv(getenv)
	if v := strings.TrimSpace(get(key)); v != "" {
		return v
	}
	if v := strings.TrimSpace(ReadFlightdeckEnvKey(workdir, key)); v != "" {
		return v
	}
	return fallback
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
// explicit -> getenv(key) -> .flightdeck.env in workdir -> fallback.
// Accepts 1/true/yes/on and 0/false/no/off (case-insensitive); invalid values fall through.
func ResolveBoolConfig(explicit *bool, workdir, key string, fallback bool, getenv func(string) string) bool {
	if explicit != nil {
		return *explicit
	}
	get := resolveGetenv(getenv)
	if v, ok := parseBoolConfig(get(key)); ok {
		return v
	}
	if v, ok := parseBoolConfig(ReadFlightdeckEnvKey(workdir, key)); ok {
		return v
	}
	return fallback
}

// ResolveInt64Config resolves a positive int64 setting with precedence:
// explicit (> 0) -> getenv(key) -> .flightdeck.env in workdir -> fallback.
func ResolveInt64Config(explicit int64, workdir, key string, fallback int64, getenv func(string) string) int64 {
	if explicit > 0 {
		return explicit
	}
	get := resolveGetenv(getenv)
	if v, err := strconv.ParseInt(strings.TrimSpace(get(key)), 10, 64); err == nil && v > 0 {
		return v
	}
	if v, err := strconv.ParseInt(strings.TrimSpace(ReadFlightdeckEnvKey(workdir, key)), 10, 64); err == nil && v > 0 {
		return v
	}
	return fallback
}

func isValidDuration(d time.Duration, allowZero bool) bool {
	if allowZero {
		return d >= 0
	}
	return d > 0
}

// ResolveDurationConfig resolves a duration setting with precedence:
// explicit -> getenv(key) -> .flightdeck.env in workdir -> fallback.
func ResolveDurationConfig(explicit *time.Duration, workdir, key string, fallback time.Duration, allowZero bool, getenv func(string) string) time.Duration {
	if explicit != nil && isValidDuration(*explicit, allowZero) {
		return *explicit
	}
	get := resolveGetenv(getenv)
	if d, err := time.ParseDuration(strings.TrimSpace(get(key))); err == nil && isValidDuration(d, allowZero) {
		return d
	}
	if d, err := time.ParseDuration(strings.TrimSpace(ReadFlightdeckEnvKey(workdir, key))); err == nil && isValidDuration(d, allowZero) {
		return d
	}
	return fallback
}
