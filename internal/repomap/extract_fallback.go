package repomap

import (
	"fmt"
	"regexp"
	"strings"
)

var (
	reTSClass     = regexp.MustCompile(`^export\s+(?:default\s+)?(?:abstract\s+)?class\s+([A-Za-z_$][A-Za-z0-9_$]*)`)
	reTSInterface = regexp.MustCompile(`^export\s+(?:default\s+)?interface\s+([A-Za-z_$][A-Za-z0-9_$]*)`)
	reTSType      = regexp.MustCompile(`^export\s+(?:default\s+)?type\s+([A-Za-z_$][A-Za-z0-9_$]*)`)
	reTSFunc      = regexp.MustCompile(`^export\s+(?:default\s+)?(?:async\s+)?function\s+([A-Za-z_$][A-Za-z0-9_$]*)\s*(\([^)]*\))`)
	reTSConst     = regexp.MustCompile(`^export\s+(?:const|let|var|enum)\s+([A-Za-z_$][A-Za-z0-9_$]*)`)

	rePyClass = regexp.MustCompile(`^class\s+([A-Za-z][A-Za-z0-9_]*)(?:\(([^)]*)\))?:`)
	rePyDef   = regexp.MustCompile(`^(async\s+def|def)\s+([A-Za-z][A-Za-z0-9_]*)\s*(\([^)]*\))(?:\s*->\s*([^:]+))?:`)

	reMDHeading = regexp.MustCompile(`^(#{1,2})\s+(.+?)\s*$`)
)

func extractFallbackFile(absPath, relPath, lang string, enricher SymbolEnricher) (FileMap, error) {
	src, err := readFileBounded(absPath, maxRepomapFileBytes)
	if err != nil {
		return FileMap{}, err
	}
	text := normaliseLF(string(src))
	lines := strings.Split(text, "\n")

	var syms []Symbol
	switch lang {
	case "ts", "js":
		syms = extractTSJSSymbols(lines)
	case "py":
		syms = extractPythonSymbols(lines)
	case "md":
		syms = extractMarkdownHeadings(lines)
	}

	if enricher != nil {
		if extra, err := enricher.EnrichFile(relPath, lang); err == nil && len(extra) > 0 {
			syms = mergeSymbols(syms, extra)
		}
	}

	return FileMap{
		Path:     relPath,
		Language: lang,
		Symbols:  syms,
	}, nil
}

func extractTSJSSymbols(lines []string) []Symbol {
	var out []Symbol
	for i, raw := range lines {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "//") || strings.HasPrefix(line, "/*") {
			continue
		}
		lineNo := i + 1
		switch {
		case reTSInterface.MatchString(line):
			m := reTSInterface.FindStringSubmatch(line)
			out = append(out, Symbol{
				Kind:      KindInterface,
				Name:      m[1],
				Signature: fmt.Sprintf("export interface %s", m[1]),
				Line:      lineNo,
			})
		case reTSClass.MatchString(line):
			m := reTSClass.FindStringSubmatch(line)
			out = append(out, Symbol{
				Kind:      KindClass,
				Name:      m[1],
				Signature: fmt.Sprintf("export class %s", m[1]),
				Line:      lineNo,
			})
		case reTSType.MatchString(line):
			m := reTSType.FindStringSubmatch(line)
			out = append(out, Symbol{
				Kind:      KindType,
				Name:      m[1],
				Signature: fmt.Sprintf("export type %s", m[1]),
				Line:      lineNo,
			})
		case reTSFunc.MatchString(line):
			m := reTSFunc.FindStringSubmatch(line)
			params := compactWhitespace(m[2])
			out = append(out, Symbol{
				Kind:      KindFunc,
				Name:      m[1],
				Signature: fmt.Sprintf("export function %s%s", m[1], params),
				Line:      lineNo,
			})
		case reTSConst.MatchString(line):
			m := reTSConst.FindStringSubmatch(line)
			out = append(out, Symbol{
				Kind:      KindConst,
				Name:      m[1],
				Signature: fmt.Sprintf("export const %s", m[1]),
				Line:      lineNo,
			})
		}
	}
	return out
}

func extractPythonSymbols(lines []string) []Symbol {
	var out []Symbol
	for i, raw := range lines {
		// Top-level symbols only (no leading indentation).
		if raw == "" || strings.HasPrefix(raw, " ") || strings.HasPrefix(raw, "\t") || strings.HasPrefix(raw, "#") {
			continue
		}
		lineNo := i + 1
		if m := rePyClass.FindStringSubmatch(raw); len(m) > 0 {
			name := m[1]
			if strings.HasPrefix(name, "_") {
				continue
			}
			sig := fmt.Sprintf("class %s", name)
			if bases := compactWhitespace(m[2]); bases != "" {
				sig = fmt.Sprintf("class %s(%s)", name, bases)
			}
			out = append(out, Symbol{
				Kind:      KindClass,
				Name:      name,
				Signature: sig,
				Line:      lineNo,
			})
			continue
		}
		if m := rePyDef.FindStringSubmatch(raw); len(m) > 0 {
			kw := compactWhitespace(m[1])
			name := m[2]
			if strings.HasPrefix(name, "_") {
				continue
			}
			params := compactWhitespace(m[3])
			sig := fmt.Sprintf("%s %s%s", kw, name, params)
			if ret := compactWhitespace(m[4]); ret != "" {
				sig += " -> " + ret
			}
			out = append(out, Symbol{
				Kind:      KindFunc,
				Name:      name,
				Signature: sig,
				Line:      lineNo,
			})
		}
	}
	return out
}

func extractMarkdownHeadings(lines []string) []Symbol {
	var out []Symbol
	inFence := false
	for i, raw := range lines {
		trimmed := strings.TrimSpace(raw)
		if strings.HasPrefix(trimmed, "```") || strings.HasPrefix(trimmed, "~~~") {
			inFence = !inFence
			continue
		}
		if inFence {
			continue
		}
		if m := reMDHeading.FindStringSubmatch(trimmed); len(m) > 0 {
			heading := compactWhitespace(m[2])
			out = append(out, Symbol{
				Kind:      KindHeading,
				Name:      heading,
				Signature: m[1] + " " + heading,
				Line:      i + 1,
			})
		}
	}
	return out
}

func mergeSymbols(base, extra []Symbol) []Symbol {
	seen := make(map[string]int, len(base))
	out := make([]Symbol, 0, len(base)+len(extra))
	for _, s := range base {
		key := string(s.Kind) + "|" + s.Name
		seen[key] = len(out)
		out = append(out, s)
	}
	for _, s := range extra {
		key := string(s.Kind) + "|" + s.Name
		if idx, ok := seen[key]; ok {
			// Enriched symbol replaces regex fallback when it provides a fuller signature.
			if len(s.Signature) >= len(out[idx].Signature) {
				out[idx] = s
			}
			continue
		}
		seen[key] = len(out)
		out = append(out, s)
	}
	return out
}

func compactWhitespace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
