package repomap

import (
	"fmt"
	"path/filepath"
	"sort"
	"strings"
)

// EstimateTokens returns a deterministic token estimate using ceil(len(s)/4).
func EstimateTokens(s string) int {
	return estimateTokensFromBytes(len(s))
}

func estimateTokensFromBytes(n int) int {
	if n <= 0 {
		return 0
	}
	return (n + 3) / 4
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

	// Count cross-references across symbols deterministically in O(S) via identifier tokenisation.
	refCounts := make(map[string]int)
	totalSyms := 0
	for _, f := range files {
		totalSyms += len(f.Symbols)
		for _, s := range f.Symbols {
			if len(s.Name) >= 3 {
				refCounts[s.Name] = 0
			}
		}
	}
	if len(refCounts) > 0 {
		seen := make(map[string]int, 16)
		symID := 0
		for _, f := range files {
			for _, s := range f.Symbols {
				symID++
				countSignatureRefs(s.Signature, s.Name, symID, refCounts, seen)
			}
		}
	}

	ranked := make([]rankedSymbol, 0, totalSyms)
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

	fileHeaderBytes := make([]int, len(files))
	for fi, f := range files {
		if f.Package != "" {
			fileHeaderBytes[fi] = 12 + len(f.Path) + len(f.Package)
		} else {
			fileHeaderBytes[fi] = 4 + len(f.Path)
		}
	}

	selectedByFile := make([][]bool, len(files))
	selectedCountByFile := make([]int, len(files))
	numSelectedFiles := 0
	currentBytes := 0
	if notice != "" {
		currentBytes = len(notice) + 1
	}

	for _, cand := range ranked {
		sig := files[cand.fileIdx].Symbols[cand.symIdx].Signature
		delta := 3 + len(sig)
		if selectedCountByFile[cand.fileIdx] == 0 {
			delta += fileHeaderBytes[cand.fileIdx]
			if numSelectedFiles > 0 || notice != "" {
				delta++
			}
		}
		newBytes := currentBytes + delta
		if estimateTokensFromBytes(newBytes) > budgetTokens {
			continue
		}
		if selectedByFile[cand.fileIdx] == nil {
			selectedByFile[cand.fileIdx] = make([]bool, len(files[cand.fileIdx].Symbols))
		}
		selectedByFile[cand.fileIdx][cand.symIdx] = true
		if selectedCountByFile[cand.fileIdx] == 0 {
			numSelectedFiles++
		}
		selectedCountByFile[cand.fileIdx]++
		currentBytes = newBytes
	}

	finalFiles := materialiseSelected(files, selectedByFile, selectedCountByFile)
	return finalFiles, renderFiles(finalFiles, notice), true
}

func isIdentByte(b byte) bool {
	return (b >= 'a' && b <= 'z') ||
		(b >= 'A' && b <= 'Z') ||
		(b >= '0' && b <= '9') ||
		b == '_' ||
		b >= 0x80
}

func countSignatureRefs(sig, selfName string, symID int, refCounts, seen map[string]int) {
	n := len(sig)
	i := 0
	for i < n {
		for i < n && !isIdentByte(sig[i]) {
			i++
		}
		if i >= n {
			break
		}
		start := i
		for i < n && isIdentByte(sig[i]) {
			i++
		}
		if i-start < 3 {
			continue
		}
		tok := sig[start:i]
		if tok == selfName {
			continue
		}
		if _, ok := refCounts[tok]; ok && seen[tok] != symID {
			seen[tok] = symID
			refCounts[tok]++
		}
	}
}

func materialiseSelected(files []FileMap, selectedByFile [][]bool, selectedCountByFile []int) []FileMap {
	var out []FileMap
	for fi, f := range files {
		count := selectedCountByFile[fi]
		if count == 0 {
			continue
		}
		symSet := selectedByFile[fi]
		copied := FileMap{
			Path:     f.Path,
			Language: f.Language,
			Package:  f.Package,
			Symbols:  make([]Symbol, 0, count),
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
