// Package roles provides deterministic agent role classification and shared
// visual badge metadata (ANSI colours, compact text badges, and PWA CSS/hex
// styling) across bsq dash, bsq fleet dash, and bsq web.
package roles

import (
	"fmt"
	"strings"
)

const (
	ansiReset = "\033[0m"
	ansiBold  = "\033[1m"
)

// Kind identifies the canonical BorderSquirrel agent role category.
type Kind string

const (
	KindPM       Kind = "pm"
	KindCoS      Kind = "cos"
	KindCTO      Kind = "cto"
	KindAcornSME Kind = "acorn_sme"
	KindCritic   Kind = "critic"
	KindBuilder  Kind = "builder"
)

// Badge describes the visual representation of an agent's role across TUI and
// web surfaces.
type Badge struct {
	Kind       Kind   `json:"kind"`
	Label      string `json:"label"`
	ShortBadge string `json:"short_badge"`
	Acorn      string `json:"acorn,omitempty"`
	ANSIColor  string `json:"-"`
	Bold       bool   `json:"bold"`
	CSSClass   string `json:"css_class"`
	HexColor   string `json:"hex_color"`
}

// Classify deterministically maps an agent or session name, raw role string,
// and optional Acorn cartridge name to a role Badge.
func Classify(name, role, acorn string) Badge {
	lowerName := strings.ToLower(strings.TrimSpace(name))
	lowerRole := strings.ToLower(strings.TrimSpace(role))
	cleanAcorn := strings.ToLower(strings.TrimSpace(acorn))

	if isPM(lowerName, lowerRole) {
		return Badge{
			Kind:       KindPM,
			Label:      "PM",
			ShortBadge: "[PM]",
			ANSIColor:  "\033[95m",
			Bold:       true,
			CSSClass:   "role-pm",
			HexColor:   "#c084fc",
		}
	}

	if isCTO(lowerName, lowerRole) {
		return Badge{
			Kind:       KindCTO,
			Label:      "CTO",
			ShortBadge: "[CTO]",
			ANSIColor:  "\033[33m",
			Bold:       true,
			CSSClass:   "role-cto",
			HexColor:   "#fbbf24",
		}
	}

	if isCritic(lowerName, lowerRole) {
		return Badge{
			Kind:       KindCritic,
			Label:      "Critic",
			ShortBadge: "[CRITIC]",
			ANSIColor:  "\033[91m",
			Bold:       true,
			CSSClass:   "role-critic",
			HexColor:   "#f87171",
		}
	}

	if cleanAcorn != "" {
		return acornSMEBadge(cleanAcorn)
	}

	if isCoS(lowerName, lowerRole) {
		return Badge{
			Kind:       KindCoS,
			Label:      "CoS",
			ShortBadge: "[CoS]",
			ANSIColor:  "\033[36m",
			Bold:       true,
			CSSClass:   "role-cos",
			HexColor:   "#38bdf8",
		}
	}

	if extracted, ok := matchAcornSME(lowerName, lowerRole, cleanAcorn); ok {
		return acornSMEBadge(extracted)
	}

	return Badge{
		Kind:       KindBuilder,
		Label:      "Builder",
		ShortBadge: "[BLDR]",
		ANSIColor:  "\033[94m",
		Bold:       false,
		CSSClass:   "role-builder",
		HexColor:   "#60a5fa",
	}
}

func acornSMEBadge(extracted string) Badge {
	short := "[SME]"
	if extracted != "" {
		short = fmt.Sprintf("[SME:%s]", extracted)
	}
	return Badge{
		Kind:       KindAcornSME,
		Label:      "Acorn SME",
		ShortBadge: short,
		Acorn:      extracted,
		ANSIColor:  "\033[32m",
		Bold:       true,
		CSSClass:   "role-acorn-sme",
		HexColor:   "#34d399",
	}
}

func isPM(lowerName, lowerRole string) bool {
	return lowerRole == "pm" ||
		lowerName == "pm" ||
		strings.HasPrefix(lowerName, "bs-pm-")
}

func isCoS(lowerName, lowerRole string) bool {
	if lowerRole == "orchestrator" || lowerRole == "cos" || lowerRole == "chief" {
		return true
	}
	if lowerName == "coordinator" || lowerName == "orchestrator" || lowerName == "cos" || lowerName == "chief of staff" {
		return true
	}
	return strings.HasPrefix(lowerName, "bs-") && !strings.HasPrefix(lowerName, "bs-pm-")
}

func isCTO(lowerName, lowerRole string) bool {
	return lowerRole == "cto" ||
		lowerName == "cto" ||
		strings.HasPrefix(lowerName, "cto-")
}

func matchAcornSME(lowerName, lowerRole, cleanAcorn string) (string, bool) {
	if cleanAcorn != "" {
		return cleanAcorn, true
	}
	if idx := strings.Index(lowerName, "acorn-"); idx >= 0 {
		cartridge := strings.Trim(lowerName[idx+len("acorn-"):], "- ")
		return cartridge, true
	}
	switch lowerRole {
	case "acorn", "sme", "specialist", "acorn_sme", "acorn-sme":
		return "", true
	default:
		return "", false
	}
}

func isCritic(lowerName, lowerRole string) bool {
	return lowerRole == "critic" ||
		lowerName == "critic" ||
		strings.HasPrefix(lowerName, "critic-") ||
		lowerName == "qa-builder" ||
		strings.HasPrefix(lowerName, "qa-builder-") ||
		strings.HasPrefix(lowerName, "qa-")
}

// FormatBadgeANSI formats the compact role badge with ANSI colour and bold
// styling when configured. The badge text remains legible if ANSI is stripped.
func FormatBadgeANSI(b Badge) string {
	return styleANSI(b, b.ShortBadge)
}

// FormatNameANSI formats an agent or session name with the badge's ANSI colour
// and bold styling.
func FormatNameANSI(b Badge, name string) string {
	if name == "" {
		return ""
	}
	return styleANSI(b, name)
}

func styleANSI(b Badge, text string) string {
	if text == "" {
		return ""
	}
	prefix := b.ANSIColor
	if b.Bold {
		prefix += ansiBold
	}
	if prefix == "" {
		return text
	}
	return prefix + text + ansiReset
}
