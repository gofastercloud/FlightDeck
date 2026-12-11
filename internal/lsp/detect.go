package lsp

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

// ServerSpec describes a supported Language Server Protocol backend.
type ServerSpec struct {
	Name        string
	Languages   []string
	Command     []string
	Extensions  []string
	LanguageIDs map[string]string
	RootMarkers []string
}

// LanguageID returns the LSP languageId for filePath based on its extension.
func (s ServerSpec) LanguageID(filePath string) string {
	ext := strings.ToLower(filepath.Ext(filePath))
	if id, ok := s.LanguageIDs[ext]; ok {
		return id
	}
	if len(s.Languages) > 0 {
		return s.Languages[0]
	}
	return "plaintext"
}

// DefaultRegistry returns the built-in ordered list of supported language servers.
// For Python, `ty` is preferred over `pyright-langserver` when both are installed.
func DefaultRegistry() []ServerSpec {
	return []ServerSpec{
		{
			Name:       "gopls",
			Languages:  []string{"go"},
			Command:    []string{"gopls"},
			Extensions: []string{".go"},
			LanguageIDs: map[string]string{
				".go": "go",
			},
			RootMarkers: []string{"go.mod", "go.work"},
		},
		{
			Name:       "ty",
			Languages:  []string{"python"},
			Command:    []string{"ty", "server"},
			Extensions: []string{".py", ".pyi"},
			LanguageIDs: map[string]string{
				".py":  "python",
				".pyi": "python",
			},
			RootMarkers: []string{"pyproject.toml", "setup.py", "requirements.txt", "ty.toml"},
		},
		{
			Name:       "pyright",
			Languages:  []string{"python"},
			Command:    []string{"pyright-langserver", "--stdio"},
			Extensions: []string{".py", ".pyi"},
			LanguageIDs: map[string]string{
				".py":  "python",
				".pyi": "python",
			},
			RootMarkers: []string{"pyproject.toml", "pyrightconfig.json", "setup.py", "requirements.txt"},
		},
		{
			Name:       "typescript-language-server",
			Languages:  []string{"typescript", "javascript"},
			Command:    []string{"typescript-language-server", "--stdio"},
			Extensions: []string{".ts", ".tsx", ".js", ".jsx", ".mts", ".cts", ".mjs", ".cjs"},
			LanguageIDs: map[string]string{
				".ts":  "typescript",
				".mts": "typescript",
				".cts": "typescript",
				".tsx": "typescriptreact",
				".js":  "javascript",
				".mjs": "javascript",
				".cjs": "javascript",
				".jsx": "javascriptreact",
			},
			RootMarkers: []string{"tsconfig.json", "jsconfig.json", "package.json"},
		},
	}
}

// DetectForFile finds the best installed language server for filePath.
// Returns (spec, binaryPath, true) when a matching server binary is installed.
// If the extension matches a known language but no server binary is installed,
// it returns (firstMatchingSpec, "", false).
func DetectForFile(root, filePath string) (ServerSpec, string, bool) {
	return DetectForFileWithLookup(root, filePath, exec.LookPath)
}

// DetectForFileWithLookup is the testable variant of DetectForFile using a custom LookPath function.
func DetectForFileWithLookup(root, filePath string, lookPath func(string) (string, error)) (ServerSpec, string, bool) {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	absPath := filePath
	if !filepath.IsAbs(absPath) && root != "" {
		absPath = filepath.Join(root, absPath)
	}
	if info, err := os.Stat(absPath); err == nil && info.IsDir() {
		return ServerSpec{}, "", false
	}
	ext := strings.ToLower(filepath.Ext(filePath))
	if ext == "" {
		return ServerSpec{}, "", false
	}

	var firstMatch *ServerSpec
	for _, spec := range DefaultRegistry() {
		if !slices.Contains(spec.Extensions, ext) {
			continue
		}
		if firstMatch == nil {
			s := spec
			firstMatch = &s
		}
		if len(spec.Command) == 0 {
			continue
		}
		if bin, err := lookPath(spec.Command[0]); err == nil && bin != "" {
			return spec, bin, true
		}
	}
	if firstMatch != nil {
		return *firstMatch, "", false
	}
	return ServerSpec{}, "", false
}

// DetectAll checks every supported language server and reports installation and daemon status.
func DetectAll(root string) []ServerStatus {
	return DetectAllWithLookup(root, exec.LookPath, "")
}

// DetectAllWithLookup is the testable variant of DetectAll.
func DetectAllWithLookup(root string, lookPath func(string) (string, error), stateDir string) []ServerStatus {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	specs := DefaultRegistry()
	out := make([]ServerStatus, 0, len(specs))
	for _, spec := range specs {
		var bin string
		installed := false
		if len(spec.Command) > 0 {
			if resolved, err := lookPath(spec.Command[0]); err == nil && resolved != "" {
				bin = resolved
				installed = true
			}
		}
		var sock string
		var running bool
		if root != "" {
			sock = SocketPath(stateDir, root, spec.Name)
			running = CheckDaemon(sock)
		}
		out = append(out, ServerStatus{
			Name:          spec.Name,
			Languages:     slices.Clone(spec.Languages),
			Binary:        bin,
			Command:       slices.Clone(spec.Command),
			Installed:     installed,
			SocketPath:    sock,
			DaemonRunning: running,
		})
	}
	return out
}

// DetectWorkspaceServers returns installed servers relevant to root, ordered by
// root marker match first and then any remaining installed servers.
func DetectWorkspaceServers(root string) []ServerSpec {
	return DetectWorkspaceServersWithLookup(root, exec.LookPath)
}

// DetectWorkspaceServersWithLookup is the testable variant of DetectWorkspaceServers.
func DetectWorkspaceServersWithLookup(root string, lookPath func(string) (string, error)) []ServerSpec {
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	var matched []ServerSpec
	var fallback []ServerSpec
	for _, spec := range DefaultRegistry() {
		if len(spec.Command) == 0 {
			continue
		}
		bin, err := lookPath(spec.Command[0])
		if err != nil || bin == "" {
			continue
		}
		if hasAnyRootMarker(root, spec.RootMarkers) {
			matched = append(matched, spec)
		} else {
			fallback = append(fallback, spec)
		}
	}
	if len(matched) > 0 {
		return matched
	}
	return fallback
}

func hasAnyRootMarker(root string, markers []string) bool {
	if root == "" || len(markers) == 0 {
		return false
	}
	for _, m := range markers {
		if _, err := os.Stat(filepath.Join(root, m)); err == nil {
			return true
		}
	}
	return false
}
