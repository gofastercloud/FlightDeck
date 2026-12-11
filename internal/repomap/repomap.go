// Package repomap generates deterministic, cache-stable AST and symbol-graph
// repository maps within a configurable token budget.
package repomap

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

const (
	// SchemaVersion is the stable schema version for Result JSON output.
	SchemaVersion = 1

	// DefaultBudgetTokens is the default token budget when Options.BudgetTokens == 0.
	DefaultBudgetTokens = 2000

	// maxRepomapFileBytes caps per-file reads to 2 MiB to prevent OOM on huge generated files.
	maxRepomapFileBytes int64 = 2 << 20
)

// SymbolKind classifies an extracted code or document symbol.
type SymbolKind string

const (
	KindInterface SymbolKind = "interface"
	KindStruct    SymbolKind = "struct"
	KindType      SymbolKind = "type"
	KindClass     SymbolKind = "class"
	KindFunc      SymbolKind = "func"
	KindMethod    SymbolKind = "method"
	KindConst     SymbolKind = "const"
	KindVar       SymbolKind = "var"
	KindHeading   SymbolKind = "heading"
)

// Symbol represents a single exported or top-level symbol in a file.
type Symbol struct {
	Kind      SymbolKind `json:"kind"`
	Name      string     `json:"name"`
	Signature string     `json:"signature"`
	Receiver  string     `json:"receiver,omitempty"`
	Line      int        `json:"line,omitempty"`
}

// FileMap holds the extracted symbols for a single repository file.
type FileMap struct {
	Path     string   `json:"path"`
	Language string   `json:"language"`
	Package  string   `json:"package,omitempty"`
	Symbols  []Symbol `json:"symbols"`
}

// SymbolEnricher is an optional hook allowing LSP or external symbol providers
// to augment extracted symbols for fallback files without breaking offline
// pure-Go determinism.
type SymbolEnricher interface {
	EnrichFile(relPath string, lang string) ([]Symbol, error)
}

// Options configures repository map generation.
type Options struct {
	BudgetTokens int
	Languages    []string
	IncludeTests bool
	Enricher     SymbolEnricher
}

// Result is the complete deterministic output of Generate.
type Result struct {
	Version         int       `json:"version"`
	PrefixHash      string    `json:"prefix_hash"`
	EstimatedTokens int       `json:"estimated_tokens"`
	BudgetTokens    int       `json:"budget_tokens"`
	Truncated       bool      `json:"truncated"`
	FileCount       int       `json:"file_count"`
	SymbolCount     int       `json:"symbol_count"`
	Files           []FileMap `json:"files"`
	Rendered        string    `json:"rendered"`
}

var skippedDirs = map[string]bool{
	".git":         true,
	"node_modules": true,
	"vendor":       true,
	"dist":         true,
	"build":        true,
	".bsq":         true,
	".next":        true,
	"target":       true,
	"__pycache__":  true,
}

// NormaliseLanguage maps user-supplied language aliases to canonical short codes.
func NormaliseLanguage(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "go", "golang":
		return "go"
	case "ts", "tsx", "typescript":
		return "ts"
	case "js", "jsx", "mjs", "javascript":
		return "js"
	case "py", "python":
		return "py"
	case "md", "markdown":
		return "md"
	default:
		return strings.ToLower(strings.TrimSpace(raw))
	}
}

func languageForPath(relPath string) string {
	ext := strings.ToLower(filepath.Ext(relPath))
	switch ext {
	case ".go":
		return "go"
	case ".ts", ".tsx":
		return "ts"
	case ".js", ".jsx", ".mjs":
		return "js"
	case ".py":
		return "py"
	case ".md":
		return "md"
	default:
		return ""
	}
}

// Generate walks root deterministically and builds a cache-stable symbol map.
func Generate(root string, opts Options) (Result, error) {
	if strings.TrimSpace(root) == "" {
		root = "."
	}
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return Result{}, fmt.Errorf("resolve root %q: %w", root, err)
	}
	info, err := os.Stat(absRoot)
	if err != nil {
		return Result{}, fmt.Errorf("stat root %q: %w", root, err)
	}
	if !info.IsDir() {
		return Result{}, fmt.Errorf("root %q is not a directory", root)
	}

	budget := opts.BudgetTokens
	if budget == 0 {
		budget = DefaultBudgetTokens
	}

	langFilter := buildLanguageFilter(opts.Languages)

	var relPaths []string
	err = filepath.WalkDir(absRoot, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		name := d.Name()
		if d.IsDir() {
			if path == absRoot {
				return nil
			}
			if skippedDirs[name] || strings.HasPrefix(name, ".") {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		if strings.HasPrefix(name, ".") {
			return nil
		}
		rel, err := filepath.Rel(absRoot, path)
		if err != nil {
			return err
		}
		relSlash := filepath.ToSlash(rel)
		lang := languageForPath(relSlash)
		if lang == "" {
			return nil
		}
		if len(langFilter) > 0 && !langFilter[lang] {
			return nil
		}
		if lang == "go" && !opts.IncludeTests && strings.HasSuffix(name, "_test.go") {
			return nil
		}
		relPaths = append(relPaths, relSlash)
		return nil
	})
	if err != nil {
		return Result{}, fmt.Errorf("walk %q: %w", root, err)
	}

	sort.Strings(relPaths)

	var files []FileMap
	for _, relSlash := range relPaths {
		absPath := filepath.Join(absRoot, filepath.FromSlash(relSlash))
		lang := languageForPath(relSlash)

		var fm FileMap
		var extractErr error
		if lang == "go" {
			fm, extractErr = extractGoFile(absPath, relSlash)
		} else {
			fm, extractErr = extractFallbackFile(absPath, relSlash, lang, opts.Enricher)
		}
		if extractErr != nil {
			// Skip unparseable files deterministically rather than aborting the whole repo map.
			continue
		}
		if len(fm.Symbols) == 0 && fm.Package == "" {
			continue
		}
		sortSymbols(fm.Symbols)
		if len(fm.Symbols) == 0 {
			continue
		}
		files = append(files, fm)
	}

	sortFiles(files)

	selected, rendered, truncated := applyBudget(files, budget)
	rendered = normaliseLF(rendered)

	symbolCount := 0
	for _, f := range selected {
		symbolCount += len(f.Symbols)
	}

	return Result{
		Version:         SchemaVersion,
		PrefixHash:      hashText(rendered),
		EstimatedTokens: EstimateTokens(rendered),
		BudgetTokens:    budget,
		Truncated:       truncated,
		FileCount:       len(selected),
		SymbolCount:     symbolCount,
		Files:           selected,
		Rendered:        rendered,
	}, nil
}

// RenderPrefix formats a Result inside a stable, cache-friendly prompt-prefix block.
func RenderPrefix(res Result) string {
	var b strings.Builder
	b.WriteString("# Repository Symbol Map (Immutable Prefix)\n")
	b.WriteString("# Note: Use `bsq lsp` for deep on-demand symbol lookups, definitions, and references.\n")
	if res.PrefixHash != "" {
		fmt.Fprintf(&b, "# Prefix-SHA256: %s\n", res.PrefixHash)
	}
	b.WriteString("\n")
	if res.Rendered != "" {
		b.WriteString(res.Rendered)
		if !strings.HasSuffix(res.Rendered, "\n") {
			b.WriteString("\n")
		}
	}
	return normaliseLF(b.String())
}

// RenderPrefix formats this Result inside a stable, cache-friendly prompt-prefix block.
func (r Result) RenderPrefix() string {
	return RenderPrefix(r)
}

func buildLanguageFilter(langs []string) map[string]bool {
	if len(langs) == 0 {
		return nil
	}
	out := make(map[string]bool, len(langs))
	for _, l := range langs {
		norm := NormaliseLanguage(l)
		if norm != "" {
			out[norm] = true
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func kindRank(k SymbolKind) int {
	switch k {
	case KindInterface:
		return 1
	case KindStruct, KindClass:
		return 2
	case KindType:
		return 3
	case KindFunc:
		return 4
	case KindMethod:
		return 5
	case KindConst:
		return 6
	case KindVar:
		return 7
	case KindHeading:
		return 8
	default:
		return 9
	}
}

func sortSymbols(syms []Symbol) {
	sort.Slice(syms, func(i, j int) bool {
		ri, rj := kindRank(syms[i].Kind), kindRank(syms[j].Kind)
		if ri != rj {
			return ri < rj
		}
		if syms[i].Name != syms[j].Name {
			return syms[i].Name < syms[j].Name
		}
		if syms[i].Signature != syms[j].Signature {
			return syms[i].Signature < syms[j].Signature
		}
		return syms[i].Line < syms[j].Line
	})
}

func sortFiles(files []FileMap) {
	sort.Slice(files, func(i, j int) bool {
		return files[i].Path < files[j].Path
	})
}

func readFileBounded(absPath string, maxBytes int64) ([]byte, error) {
	f, err := os.Open(absPath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if info, err := f.Stat(); err == nil && info.Size() > maxBytes {
		return nil, fmt.Errorf("file %s exceeds %d byte cap", absPath, maxBytes)
	}
	data, err := io.ReadAll(io.LimitReader(f, maxBytes+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > maxBytes {
		return nil, fmt.Errorf("file %s exceeds %d byte cap", absPath, maxBytes)
	}
	return data, nil
}

func hashText(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func normaliseLF(s string) string {
	return strings.ReplaceAll(s, "\r\n", "\n")
}
