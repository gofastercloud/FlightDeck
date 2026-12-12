package bsq

import (
	"cmp"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func dedupeCleanPaths(candidates []string) []string {
	seen := make(map[string]struct{}, len(candidates))
	out := make([]string, 0, len(candidates))
	for _, raw := range candidates {
		if trimmed := strings.TrimSpace(raw); trimmed != "" {
			cleaned := filepath.Clean(trimmed)
			if _, ok := seen[cleaned]; !ok {
				seen[cleaned] = struct{}{}
				out = append(out, cleaned)
			}
		}
	}
	return out
}

func standardBinDirs(home, binPath string) []string {
	var dirs []string
	if h := strings.TrimSpace(home); h != "" {
		dirs = append(dirs, filepath.Join(h, ".local", "bin"))
	}
	if b := strings.TrimSpace(binPath); b != "" {
		dirs = append(dirs, filepath.Dir(b))
	}
	return append(dirs, "/opt/homebrew/bin", "/usr/local/bin")
}

// BuildDaemonPATH builds a clean, deduplicated PATH suitable for launchd and systemd user services.
func BuildDaemonPATH(home, binPath, currentPATH string) string {
	candidates := standardBinDirs(home, binPath)
	if currentPATH != "" {
		candidates = append(candidates, filepath.SplitList(currentPATH)...)
	}
	candidates = append(candidates, "/usr/bin", "/bin", "/usr/sbin", "/sbin")
	return strings.Join(dedupeCleanPaths(candidates), string(os.PathListSeparator))
}

// EnsureRuntimePATH defensively augments the current process PATH so child subprocesses resolve reliably.
func EnsureRuntimePATH() string {
	home := strings.TrimSpace(os.Getenv("HOME"))
	if home == "" {
		if h, err := os.UserHomeDir(); err == nil {
			home = strings.TrimSpace(h)
		}
	}
	binPath, _ := os.Executable()
	if augmented := BuildDaemonPATH(home, binPath, os.Getenv("PATH")); augmented != "" {
		_ = os.Setenv("PATH", augmented)
		return augmented
	}
	return ""
}

// ResolveBinaryPath resolves an executable binary defensively across LookPath, PATH, and standard directories.
func ResolveBinaryPath(name, home, binPath string, getenv func(string) string) string {
	if name = strings.TrimSpace(name); name == "" {
		return ""
	}
	get := ResolveGetenv(getenv)
	if found, err := exec.LookPath(name); err == nil && isExecutableFile(found) {
		return found
	}
	var dirs []string
	if p := get("PATH"); p != "" {
		dirs = append(dirs, filepath.SplitList(p)...)
	}
	dirs = append(dirs, standardBinDirs(cmp.Or(strings.TrimSpace(home), strings.TrimSpace(get("HOME"))), binPath)...)
	for _, dir := range dedupeCleanPaths(dirs) {
		if cand := filepath.Join(dir, name); isExecutableFile(cand) {
			return cand
		}
	}
	return ""
}

func isExecutableFile(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir() && info.Mode()&0o111 != 0
}
