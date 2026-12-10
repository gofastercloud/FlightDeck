package runtime

import (
	"sort"
	"strings"
)

var allowedBlockBaseEnvKeys = map[string]bool{
	"PATH":          true,
	"HOME":          true,
	"USER":          true,
	"LOGNAME":       true,
	"SHELL":         true,
	"TERM":          true,
	"LANG":          true,
	"TMPDIR":        true,
	"TZ":            true,
	"SSH_AUTH_SOCK": true,
}

var allowedBlockBaseEnvPrefixes = []string{
	"LC_",
	"XDG_",
	"BSQ_",
	"FLIGHTDECK_",
}

func isAllowedBlockBaseEnvKey(key string) bool {
	if allowedBlockBaseEnvKeys[key] {
		return true
	}
	for _, prefix := range allowedBlockBaseEnvPrefixes {
		if strings.HasPrefix(key, prefix) {
			return true
		}
	}
	return false
}

// filterBlockBaseEnv filters host environment entries (KEY=VALUE) down to a
// safe allowlist so credentials and unrelated host secrets are not leaked
// into child PTY block processes.
func filterBlockBaseEnv(environ []string) []string {
	merged := make(map[string]string)
	for _, entry := range environ {
		k, v, ok := strings.Cut(entry, "=")
		if !ok || k == "" {
			continue
		}
		if isAllowedBlockBaseEnvKey(k) {
			merged[k] = v
		}
	}
	keys := make([]string, 0, len(merged))
	for k := range merged {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+merged[k])
	}
	return out
}

func buildBlockEnvFrom(environ []string, extra map[string]string) []string {
	merged := make(map[string]string)
	for _, entry := range filterBlockBaseEnv(environ) {
		if k, v, ok := strings.Cut(entry, "="); ok {
			merged[k] = v
		}
	}
	if _, ok := merged["TERM"]; !ok {
		merged["TERM"] = "xterm-256color"
	}
	for k, v := range extra {
		merged[k] = v
	}
	keys := make([]string, 0, len(merged))
	for k := range merged {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+merged[k])
	}
	return out
}
