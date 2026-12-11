package bsq

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// BuildDaemonPATH builds a clean, deduplicated PATH suitable for launchd and
// systemd user services. It includes <home>/.local/bin, filepath.Dir(binPath),
// /opt/homebrew/bin, /usr/local/bin, any non-empty entries from currentPATH,
// and standard system paths (/usr/bin, /bin, /usr/sbin, /sbin).
func BuildDaemonPATH(home, binPath, currentPATH string) string {
	var candidates []string
	if h := strings.TrimSpace(home); h != "" {
		candidates = append(candidates, filepath.Join(h, ".local", "bin"))
	}
	if b := strings.TrimSpace(binPath); b != "" {
		candidates = append(candidates, filepath.Dir(b))
	}
	candidates = append(candidates, "/opt/homebrew/bin", "/usr/local/bin")
	if currentPATH != "" {
		candidates = append(candidates, filepath.SplitList(currentPATH)...)
	}
	candidates = append(candidates, "/usr/bin", "/bin", "/usr/sbin", "/sbin")

	seen := make(map[string]struct{}, len(candidates))
	out := make([]string, 0, len(candidates))
	for _, raw := range candidates {
		trimmed := strings.TrimSpace(raw)
		if trimmed == "" {
			continue
		}
		cleaned := filepath.Clean(trimmed)
		if _, ok := seen[cleaned]; ok {
			continue
		}
		seen[cleaned] = struct{}{}
		out = append(out, cleaned)
	}
	return strings.Join(out, string(os.PathListSeparator))
}

// EnsureRuntimePATH defensively augments the current process PATH so child
// subprocesses (rex, gh, bsq, git) resolve reliably even when launched by
// launchd or systemd with a minimal PATH.
func EnsureRuntimePATH() string {
	home := strings.TrimSpace(os.Getenv("HOME"))
	if home == "" {
		if h, err := os.UserHomeDir(); err == nil {
			home = strings.TrimSpace(h)
		}
	}
	binPath, _ := os.Executable()
	augmented := BuildDaemonPATH(home, binPath, os.Getenv("PATH"))
	if augmented != "" {
		_ = os.Setenv("PATH", augmented)
	}
	return augmented
}

// ResolveBinaryPath resolves an executable binary (such as rex, bsq, or gh)
// defensively: it checks exec.LookPath first, then entries in getenv("PATH"),
// <home>/.local/bin, filepath.Dir(binPath), /opt/homebrew/bin, and
// /usr/local/bin, verifying the target is a regular executable file.
func ResolveBinaryPath(name, home, binPath string, getenv func(string) string) string {
	name = strings.TrimSpace(name)
	if name == "" {
		return ""
	}
	if getenv == nil {
		getenv = os.Getenv
	}
	if found, err := exec.LookPath(name); err == nil && isExecutableFile(found) {
		return found
	}

	var dirs []string
	if p := getenv("PATH"); p != "" {
		dirs = append(dirs, filepath.SplitList(p)...)
	}
	resolvedHome := strings.TrimSpace(home)
	if resolvedHome == "" {
		resolvedHome = strings.TrimSpace(getenv("HOME"))
	}
	if resolvedHome != "" {
		dirs = append(dirs, filepath.Join(resolvedHome, ".local", "bin"))
	}
	if b := strings.TrimSpace(binPath); b != "" {
		dirs = append(dirs, filepath.Dir(b))
	}
	dirs = append(dirs, "/opt/homebrew/bin", "/usr/local/bin")

	seen := make(map[string]struct{}, len(dirs))
	for _, dir := range dirs {
		dir = strings.TrimSpace(dir)
		if dir == "" {
			continue
		}
		cleaned := filepath.Clean(dir)
		if _, ok := seen[cleaned]; ok {
			continue
		}
		seen[cleaned] = struct{}{}
		cand := filepath.Join(cleaned, name)
		if isExecutableFile(cand) {
			return cand
		}
	}
	return ""
}

func isExecutableFile(path string) bool {
	info, err := os.Stat(path)
	if err != nil || info.IsDir() {
		return false
	}
	return info.Mode()&0o111 != 0
}
