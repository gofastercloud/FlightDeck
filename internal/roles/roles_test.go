package roles

import (
	"regexp"
	"strings"
	"testing"
)

var ansiRE = regexp.MustCompile(`\x1b\[[0-9;]*m`)

func stripANSI(s string) string {
	return ansiRE.ReplaceAllString(s, "")
}

func TestClassify(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		agentName string
		role      string
		acorn     string
		wantKind  Kind
		wantShort string
		wantAcorn string
		wantBold  bool
		wantClass string
	}{
		{
			name:      "pm by session prefix",
			agentName: "BS-PM-bordersquirrel",
			role:      "",
			wantKind:  KindPM,
			wantShort: "[PM]",
			wantBold:  true,
			wantClass: "role-pm",
		},
		{
			name:      "pm overrides chief role when session is BS-PM",
			agentName: "BS-PM-acorns",
			role:      "chief",
			wantKind:  KindPM,
			wantShort: "[PM]",
			wantBold:  true,
			wantClass: "role-pm",
		},
		{
			name:      "pm by role",
			agentName: "planner",
			role:      "pm",
			wantKind:  KindPM,
			wantShort: "[PM]",
			wantBold:  true,
			wantClass: "role-pm",
		},
		{
			name:      "cos by orchestrator role",
			agentName: "Chief of Staff",
			role:      "orchestrator",
			wantKind:  KindCoS,
			wantShort: "[CoS]",
			wantBold:  true,
			wantClass: "role-cos",
		},
		{
			name:      "cos by BS session prefix",
			agentName: "BS-bordersquirrel",
			role:      "",
			wantKind:  KindCoS,
			wantShort: "[CoS]",
			wantBold:  true,
			wantClass: "role-cos",
		},
		{
			name:      "cos by coordinator name",
			agentName: "coordinator",
			role:      "",
			wantKind:  KindCoS,
			wantShort: "[CoS]",
			wantBold:  true,
			wantClass: "role-cos",
		},
		{
			name:      "cto exact",
			agentName: "cto",
			role:      "worker",
			wantKind:  KindCTO,
			wantShort: "[CTO]",
			wantBold:  true,
			wantClass: "role-cto",
		},
		{
			name:      "cto numbered",
			agentName: "cto-3",
			role:      "worker",
			wantKind:  KindCTO,
			wantShort: "[CTO]",
			wantBold:  true,
			wantClass: "role-cto",
		},
		{
			name:      "acorn sme by explicit acorn arg",
			agentName: "sec-agent",
			role:      "worker",
			acorn:     "security",
			wantKind:  KindAcornSME,
			wantShort: "[SME:security]",
			wantAcorn: "security",
			wantBold:  true,
			wantClass: "role-acorn-sme",
		},
		{
			name:      "acorn sme extracted from builder-acorn-devops",
			agentName: "builder-acorn-devops",
			role:      "worker",
			wantKind:  KindAcornSME,
			wantShort: "[SME:devops]",
			wantAcorn: "devops",
			wantBold:  true,
			wantClass: "role-acorn-sme",
		},
		{
			name:      "acorn sme extracted from sme-acorn-studio",
			agentName: "sme-acorn-studio",
			role:      "",
			wantKind:  KindAcornSME,
			wantShort: "[SME:studio]",
			wantAcorn: "studio",
			wantBold:  true,
			wantClass: "role-acorn-sme",
		},
		{
			name:      "acorn sme by role without cartridge",
			agentName: "advisor",
			role:      "sme",
			wantKind:  KindAcornSME,
			wantShort: "[SME]",
			wantAcorn: "",
			wantBold:  true,
			wantClass: "role-acorn-sme",
		},
		{
			name:      "critic exact and prefixed",
			agentName: "critic-244",
			role:      "worker",
			wantKind:  KindCritic,
			wantShort: "[CRITIC]",
			wantBold:  true,
			wantClass: "role-critic",
		},
		{
			name:      "critic qa-builder alias",
			agentName: "qa-builder",
			role:      "worker",
			wantKind:  KindCritic,
			wantShort: "[CRITIC]",
			wantBold:  true,
			wantClass: "role-critic",
		},
		{
			name:      "critic qa-lsp worker",
			agentName: "qa-lsp",
			role:      "worker",
			wantKind:  KindCritic,
			wantShort: "[CRITIC]",
			wantBold:  true,
			wantClass: "role-critic",
		},
		{
			name:      "critic qa-acorns worker",
			agentName: "qa-acorns",
			role:      "worker",
			wantKind:  KindCritic,
			wantShort: "[CRITIC]",
			wantBold:  true,
			wantClass: "role-critic",
		},
		{
			name:      "critic qa-pwa worker",
			agentName: "qa-pwa",
			role:      "worker",
			wantKind:  KindCritic,
			wantShort: "[CRITIC]",
			wantBold:  true,
			wantClass: "role-critic",
		},
		{
			name:      "critic qa-stats worker",
			agentName: "qa-stats",
			role:      "worker",
			wantKind:  KindCritic,
			wantShort: "[CRITIC]",
			wantBold:  true,
			wantClass: "role-critic",
		},
		{
			name:      "critic qa-layout-badges worker",
			agentName: "qa-layout-badges",
			role:      "worker",
			wantKind:  KindCritic,
			wantShort: "[CRITIC]",
			wantBold:  true,
			wantClass: "role-critic",
		},
		{
			name:      "explicit acorn overrides orchestrator role for session",
			agentName: "BS-security",
			role:      "orchestrator",
			acorn:     "security",
			wantKind:  KindAcornSME,
			wantShort: "[SME:security]",
			wantAcorn: "security",
			wantBold:  true,
			wantClass: "role-acorn-sme",
		},
		{
			name:      "explicit acorn overrides chief role for agent",
			agentName: "Chief of Staff",
			role:      "chief",
			acorn:     "devops",
			wantKind:  KindAcornSME,
			wantShort: "[SME:devops]",
			wantAcorn: "devops",
			wantBold:  true,
			wantClass: "role-acorn-sme",
		},
		{
			name:      "pm precedence preserved when acorn set",
			agentName: "BS-PM-acorns",
			role:      "pm",
			acorn:     "devops",
			wantKind:  KindPM,
			wantShort: "[PM]",
			wantBold:  true,
			wantClass: "role-pm",
		},
		{
			name:      "cto precedence preserved when acorn set",
			agentName: "cto-1",
			role:      "worker",
			acorn:     "devops",
			wantKind:  KindCTO,
			wantShort: "[CTO]",
			wantBold:  true,
			wantClass: "role-cto",
		},
		{
			name:      "critic precedence preserved when acorn set",
			agentName: "qa-acorns",
			role:      "worker",
			acorn:     "devops",
			wantKind:  KindCritic,
			wantShort: "[CRITIC]",
			wantBold:  true,
			wantClass: "role-critic",
		},
		{
			name:      "builder default fallback",
			agentName: "builder-244",
			role:      "worker",
			wantKind:  KindBuilder,
			wantShort: "[BLDR]",
			wantBold:  false,
			wantClass: "role-builder",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := Classify(tc.agentName, tc.role, tc.acorn)
			if got.Kind != tc.wantKind {
				t.Errorf("Kind = %q, want %q", got.Kind, tc.wantKind)
			}
			if got.ShortBadge != tc.wantShort {
				t.Errorf("ShortBadge = %q, want %q", got.ShortBadge, tc.wantShort)
			}
			if got.Acorn != tc.wantAcorn {
				t.Errorf("Acorn = %q, want %q", got.Acorn, tc.wantAcorn)
			}
			if got.Bold != tc.wantBold {
				t.Errorf("Bold = %v, want %v", got.Bold, tc.wantBold)
			}
			if got.CSSClass != tc.wantClass {
				t.Errorf("CSSClass = %q, want %q", got.CSSClass, tc.wantClass)
			}
			if got.ANSIColor == "" || got.HexColor == "" || got.Label == "" {
				t.Errorf("expected non-empty ANSIColor, HexColor, Label; got %+v", got)
			}
		})
	}
}

func TestDistinctPaletteAndANSIFormatting(t *testing.T) {
	t.Parallel()

	samples := []Badge{
		Classify("BS-PM-proj", "pm", ""),
		Classify("BS-proj", "orchestrator", ""),
		Classify("cto-1", "cto", ""),
		Classify("builder-acorn-devops", "worker", ""),
		Classify("critic-1", "critic", ""),
		Classify("builder-1", "worker", ""),
	}

	seenANSI := make(map[string]Kind)
	seenHex := make(map[string]Kind)
	seenShort := make(map[string]Kind)

	for _, b := range samples {
		if prev, ok := seenANSI[b.ANSIColor]; ok {
			t.Errorf("duplicate ANSIColor %q between %s and %s", b.ANSIColor, prev, b.Kind)
		}
		seenANSI[b.ANSIColor] = b.Kind

		if prev, ok := seenHex[b.HexColor]; ok {
			t.Errorf("duplicate HexColor %q between %s and %s", b.HexColor, prev, b.Kind)
		}
		seenHex[b.HexColor] = b.Kind

		if prev, ok := seenShort[b.ShortBadge]; ok {
			t.Errorf("duplicate ShortBadge %q between %s and %s", b.ShortBadge, prev, b.Kind)
		}
		seenShort[b.ShortBadge] = b.Kind

		formattedBadge := FormatBadgeANSI(b)
		if !strings.Contains(formattedBadge, "\033[0m") {
			t.Errorf("FormatBadgeANSI(%s) missing reset sequence", b.Kind)
		}
		if b.Bold && !strings.Contains(formattedBadge, "\033[1m") {
			t.Errorf("FormatBadgeANSI(%s) expected bold sequence", b.Kind)
		}
		if !b.Bold && strings.Contains(formattedBadge, "\033[1m") {
			t.Errorf("FormatBadgeANSI(%s) should not be bold", b.Kind)
		}
		if stripANSI(formattedBadge) != b.ShortBadge {
			t.Errorf("stripped FormatBadgeANSI = %q, want %q", stripANSI(formattedBadge), b.ShortBadge)
		}

		formattedName := FormatNameANSI(b, "agent-x")
		if stripANSI(formattedName) != "agent-x" {
			t.Errorf("stripped FormatNameANSI = %q, want agent-x", stripANSI(formattedName))
		}
	}

	if FormatNameANSI(samples[0], "") != "" {
		t.Errorf("FormatNameANSI with empty name should return empty string")
	}
}
