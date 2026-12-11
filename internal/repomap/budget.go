package repomap

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"
)

// EstimateTokens returns a deterministic token estimate using ceil(len(s)/4).
func EstimateTokens(s string) int {
	if len(s) == 0 {
		return 0
	}
	return (len(s) + 3) / 4
}

func renderFiles(files []FileMap, notice string) string {
	var b strings.Builder
	for i, f := range files {
		if i > 0 {
			b.WriteString("\n")
		}
		if f.Package != "" {
			fmt.Fprintf(&b, "## %s [pkg: %s]\n", f.Path, f.Package)
		} else {
			fmt.Fprintf(&b, "## %s\n", f.Path)
		}
		for _, sym := range f.Symbols {
			fmt.Fprintf(&b, "  %s\n", sym.Signature)
		}
	}
	if notice != "" {
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		b.WriteString(notice)
		b.WriteString("\n")
	}
	return b.String()
}

type rankedSymbol struct {
	fileIdx int
	symIdx  int
	score   int
	path    string
	name    string
}

func applyBudget(files []FileMap, budgetTokens int) ([]FileMap, string, bool) {
	full := renderFiles(files, "")
	if budgetTokens < 0 || EstimateTokens(full) <= budgetTokens {
		return files, full, false
	}

	notice := fmt.Sprintf("... (truncated to fit %d token budget)", budgetTokens)
	maxBytes := budgetTokens * 4
	if EstimateTokens(notice+"\n") > budgetTokens {
		if maxBytes <= 0 {
			return nil, "", true
		}
		clipped := notice
		if len(clipped) > maxBytes {
			clipped = clipped[:maxBytes]
		}
		return nil, clipped, true
	}

	// Count cross-references across symbols deterministically.
	refCounts := make(map[string]int)
	for _, f := range files {
		for _, s := range f.Symbols {
			if s.Name != "" {
				refCounts[s.Name] = 0
			}
		}
	}
	for _, f := range files {
		for _, s := range f.Symbols {
			for name := range refCounts {
				if name != s.Name && len(name) >= 3 && strings.Contains(s.Signature, name) {
					refCounts[name]++
				}
			}
		}
	}

	var ranked []rankedSymbol
	for fi, f := range files {
		base := strings.ToLower(filepath.Base(f.Path))
		entryBonus := 0
		if base == "main.go" || base == "cli.go" || base == "readme.md" || strings.HasPrefix(base, "index.") {
			entryBonus = 15
		}
		langBonus := 0
		if f.Language == "go" {
			langBonus = 10
		}
		for si, s := range f.Symbols {
			score := symbolPriority(s.Kind) + entryBonus + langBonus
			if refs := refCounts[s.Name]; refs > 0 {
				if refs > 10 {
					refs = 10
				}
				score += refs * 10
			}
			ranked = append(ranked, rankedSymbol{
				fileIdx: fi,
				symIdx:  si,
				score:   score,
				path:    f.Path,
				name:    s.Name,
			})
		}
	}

	sort.Slice(ranked, func(i, j int) bool {
		if ranked[i].score != ranked[j].score {
			return ranked[i].score > ranked[j].score
		}
		if ranked[i].path != ranked[j].path {
			return ranked[i].path < ranked[j].path
		}
		if ranked[i].name != ranked[j].name {
			return ranked[i].name < ranked[j].name
		}
		return ranked[i].symIdx < ranked[j].symIdx
	})

	selectedByFile := make(map[int]map[int]bool)
	for _, cand := range ranked {
		if selectedByFile[cand.fileIdx] == nil {
			selectedByFile[cand.fileIdx] = make(map[int]bool)
		}
		selectedByFile[cand.fileIdx][cand.symIdx] = true

		candidateFiles := materialiseSelected(files, selectedByFile)
		candidateText := renderFiles(candidateFiles, notice)
		if EstimateTokens(candidateText) > budgetTokens {
			delete(selectedByFile[cand.fileIdx], cand.symIdx)
			if len(selectedByFile[cand.fileIdx]) == 0 {
				delete(selectedByFile, cand.fileIdx)
			}
		}
	}

	finalFiles := materialiseSelected(files, selectedByFile)
	return finalFiles, renderFiles(finalFiles, notice), true
}

func materialiseSelected(files []FileMap, selectedByFile map[int]map[int]bool) []FileMap {
	var out []FileMap
	for fi, f := range files {
		symSet := selectedByFile[fi]
		if len(symSet) == 0 {
			continue
		}
		copied := FileMap{
			Path:     f.Path,
			Language: f.Language,
			Package:  f.Package,
			Symbols:  make([]Symbol, 0, len(symSet)),
		}
		for si, s := range f.Symbols {
			if symSet[si] {
				copied.Symbols = append(copied.Symbols, s)
			}
		}
		if len(copied.Symbols) > 0 {
			out = append(out, copied)
		}
	}
	return out
}

func symbolPriority(k SymbolKind) int {
	switch k {
	case KindInterface:
		return 100
	case KindStruct, KindClass:
		return 90
	case KindType:
		return 80
	case KindFunc:
		return 70
	case KindMethod:
		return 60
	case KindConst:
		return 40
	case KindVar:
		return 35
	case KindHeading:
		return 30
	default:
		return 10
	}
}
