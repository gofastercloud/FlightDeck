package flightdeck

import (
	"fmt"
	"strings"

	"github.com/gofastercloud/bordersquirrel/internal/acorn"
	"github.com/gofastercloud/bordersquirrel/internal/standards"
)

// AcornRubricHeading is the section heading inserted for an Acorn cartridge's
// custom critic rubric when merged ahead of any repository-level rubric.
const AcornRubricHeading = "## Acorn Cartridge Standards (Custom Rubric)"

// LoadActiveAcorn resolves and loads the active Acorn cartridge for the given
// explicit override, working directory, and optional org-pack directory.
// When ResolveAcorn returns "", it returns (nil, nil) with zero extra
// filesystem reads.
func LoadActiveAcorn(explicit, workdir, orgPackDir string, getenv func(string) string) (*acorn.Acorn, error) {
	name := ResolveAcorn(explicit, workdir, getenv)
	if name == "" {
		return nil, nil
	}
	resolvedOrg := ResolveOrgPackDir(orgPackDir, workdir, getenv)
	return acorn.Load(name, acorn.LoadOptions{
		OrgPackDir: resolvedOrg,
		Getenv:     getenv,
	})
}

// ApplyAcornGrantDefaults copies an Acorn cartridge's grant defaults onto req.
// It never weakens req.OrgForbiddenGlobs, req.Grant.DeniedGlobs, or
// unconditional credential denylists.
func ApplyAcornGrantDefaults(req *PolicyRequest, a *acorn.Acorn) {
	if req == nil || a == nil {
		return
	}
	gd := a.Manifest.GrantDefaults
	req.AcornReadOnlyRepo = gd.ReadOnlyRepo
	req.AcornAllowedWriteGlobs = append([]string(nil), gd.AllowedWriteGlobs...)
	req.AcornLockedGlobs = append([]string(nil), gd.LockedGlobs...)
	req.AcornAllowWebResearch = gd.AllowWebResearch
}

// MapRoleToAcornPersona maps internal FlightDeck role identifiers to Acorn
// persona file keys without altering any internal Go role enums.
// Unmapped roles (such as RolePM) return "".
func MapRoleToAcornPersona(role string) string {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case RoleCoS, "orchestrator":
		return "cos"
	case RoleCTO:
		return "cto"
	case RoleBuilder:
		return "builder"
	case RoleCritic:
		return "critic"
	default:
		return ""
	}
}

// FormatAcornPersonaOverlay returns a bounded header block containing the
// role-specific persona markdown from a, or "" when a is nil or defines no
// persona for role.
func FormatAcornPersonaOverlay(a *acorn.Acorn, role string) string {
	if a == nil {
		return ""
	}
	personaKey := MapRoleToAcornPersona(role)
	if personaKey == "" {
		return ""
	}
	persona := strings.TrimSpace(a.Personas[personaKey])
	if persona == "" {
		return ""
	}
	mode := a.Manifest.ArtifactMode
	if mode == "" {
		mode = acorn.ArtifactModeCode
	}
	return fmt.Sprintf("Acorn cartridge %q (%s) persona overlay:\n%s", a.Manifest.Name, mode, persona)
}

// AcornLayer1Linters converts an Acorn cartridge's declarative
// verify.layer1_commands into OrgPackLinter entries for monotonic execution.
func AcornLayer1Linters(a *acorn.Acorn) []OrgPackLinter {
	if a == nil || len(a.Manifest.Verify.Layer1Commands) == 0 {
		return nil
	}
	out := make([]OrgPackLinter, 0, len(a.Manifest.Verify.Layer1Commands))
	for _, cmd := range a.Manifest.Verify.Layer1Commands {
		out = append(out, OrgPackLinter{
			Name:           cmd.Name,
			Command:        cmd.Command,
			Args:           append([]string(nil), cmd.Args...),
			Severity:       cmd.Severity,
			Patterns:       append([]string(nil), cmd.Patterns...),
			Optional:       cmd.Optional,
			SkipIfMissing:  cmd.SkipIfMissing,
			TimeoutSeconds: cmd.TimeoutSeconds,
			Format:         cmd.Format,
		})
	}
	return out
}

// MergeAcornCriticRubric merges org-pack, Acorn cartridge, and repository
// critic rubrics monotonically so mandatory org-pack rules always remain at
// the top and cannot be weakened. When acornRubric is empty, it delegates
// identically to MergeCriticRubric.
func MergeAcornCriticRubric(orgRubric, acornRubric, repoRubric string) string {
	acornTrim := strings.TrimSpace(acornRubric)
	if acornTrim == "" {
		return MergeCriticRubric(orgRubric, repoRubric)
	}
	orgTrim := strings.TrimSpace(orgRubric)
	repoTrim := strings.TrimSpace(repoRubric)

	sections := make([]string, 0, 3)
	if orgTrim != "" {
		sections = append(sections, OrgRubricHeading+"\n"+orgTrim)
	}
	sections = append(sections, AcornRubricHeading+"\n"+acornTrim)
	if repoTrim != "" {
		sections = append(sections, RepoRubricHeading+"\n"+repoTrim)
	}
	return strings.Join(sections, "\n\n")
}

// LoadAcornPublishingStandards loads publishing standards with monotonic
// org > repo > user > built-in precedence, passing the Acorn cartridge's
// critic rubric as the lowest-precedence built-in tier when a is non-nil.
func LoadAcornPublishingStandards(a *acorn.Acorn, workdir, orgPackDir string, getenv func(string) string) (standards.Resolved, error) {
	return loadAcornStandards(standards.ModePublishing, a, workdir, orgPackDir, getenv)
}

// LoadAcornCodingStandards loads coding standards with monotonic
// org > repo > user > built-in precedence, passing the Acorn cartridge's
// critic rubric as the lowest-precedence built-in tier when a is non-nil.
func LoadAcornCodingStandards(a *acorn.Acorn, workdir, orgPackDir string, getenv func(string) string) (standards.Resolved, error) {
	return loadAcornStandards(standards.ModeCode, a, workdir, orgPackDir, getenv)
}

func loadAcornStandards(mode standards.Mode, a *acorn.Acorn, workdir, orgPackDir string, getenv func(string) string) (standards.Resolved, error) {
	resolvedOrg := ResolveOrgPackDir(orgPackDir, workdir, getenv)
	var builtin string
	if a != nil {
		builtin = strings.TrimSpace(a.CriticRubric)
	}
	opts := standards.LoadOptions{
		Workdir:    workdir,
		OrgPackDir: resolvedOrg,
		Builtin:    builtin,
		Getenv:     getenv,
	}
	if mode == standards.ModePublishing {
		return standards.LoadPublishingStandards(opts)
	}
	return standards.LoadCodingStandards(opts)
}
