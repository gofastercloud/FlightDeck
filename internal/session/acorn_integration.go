package session

import (
	"fmt"
	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"os"
	"slices"
	"strings"

	"github.com/gofastercloud/bordersquirrel/internal/acorn"
	"github.com/gofastercloud/bordersquirrel/internal/policy"
	"github.com/gofastercloud/bordersquirrel/internal/standards"
)

// AcornRubricHeading is the section heading inserted for an Acorn cartridge's
// custom critic rubric ahead of any repository-level rubric.
const AcornRubricHeading = "## Acorn Cartridge Standards (Custom Rubric)"

// LoadActiveAcorn resolves and loads the active Acorn cartridge, or returns
// (nil, nil) with zero extra filesystem reads when ResolveAcorn returns "".
func LoadActiveAcorn(explicit, workdir, orgPackDir string, getenv func(string) string) (*acorn.Acorn, error) {
	name := bsq.ResolveAcorn(explicit, workdir, getenv)
	if name == "" {
		return nil, nil
	}
	return acorn.Load(name, acorn.LoadOptions{
		OrgPackDir: bsq.ResolveOrgPackDir(orgPackDir, workdir, getenv),
		Getenv:     getenv,
	})
}

// ApplyAcornGrantDefaults copies an Acorn cartridge's grant defaults onto req
// without weakening req.OrgForbiddenGlobs, req.Grant.DeniedGlobs, or credential denylists.
func ApplyAcornGrantDefaults(req *policy.PolicyRequest, a *acorn.Acorn) {
	if req == nil || a == nil {
		return
	}
	gd := a.Manifest.GrantDefaults
	req.AcornReadOnlyRepo = gd.ReadOnlyRepo
	req.AcornAllowedWriteGlobs = slices.Clone(gd.AllowedWriteGlobs)
	req.AcornLockedGlobs = slices.Clone(gd.LockedGlobs)
	req.AcornAllowWebResearch = gd.AllowWebResearch
}

var acornRolePersonaMap = map[string]string{
	policy.RoleCoS:     "cos",
	"orchestrator":     "cos",
	policy.RoleCTO:     "cto",
	policy.RoleBuilder: "builder",
	policy.RoleCritic:  "critic",
}

// MapRoleToAcornPersona maps internal FlightDeck role identifiers to Acorn
// persona file keys, returning "" for unmapped roles.
func MapRoleToAcornPersona(role string) string {
	return acornRolePersonaMap[strings.ToLower(strings.TrimSpace(role))]
}

// FormatAcornPersonaOverlay returns a bounded header block containing the
// role-specific persona markdown from a, or "" when unavailable.
func FormatAcornPersonaOverlay(a *acorn.Acorn, role string) string {
	if a == nil {
		return ""
	}
	persona := strings.TrimSpace(a.Personas[MapRoleToAcornPersona(role)])
	if persona == "" {
		return ""
	}
	mode := a.Manifest.ArtifactMode
	if mode == "" {
		mode = acorn.ArtifactModeCode
	}
	return fmt.Sprintf("Acorn cartridge %q (%s) persona overlay:\n%s", a.Manifest.Name, mode, persona)
}

// AcornLayer1Linters converts an Acorn cartridge's verify.layer1_commands into
// OrgPackLinter entries for monotonic execution.
func AcornLayer1Linters(a *acorn.Acorn) []policy.OrgPackLinter {
	if a == nil || len(a.Manifest.Verify.Layer1Commands) == 0 {
		return nil
	}
	out := make([]policy.OrgPackLinter, 0, len(a.Manifest.Verify.Layer1Commands))
	for _, c := range a.Manifest.Verify.Layer1Commands {
		out = append(out, policy.OrgPackLinter{
			Name: c.Name, Command: c.Command, Args: slices.Clone(c.Args),
			Severity: c.Severity, Patterns: slices.Clone(c.Patterns),
			Optional: c.Optional, SkipIfMissing: c.SkipIfMissing,
			TimeoutSeconds: c.TimeoutSeconds, Format: c.Format,
		})
	}
	return out
}

// MergeAcornCriticRubric merges org-pack, Acorn cartridge, and repository
// critic rubrics monotonically so org-pack rules remain at the top.
func MergeAcornCriticRubric(orgRubric, acornRubric, repoRubric string) string {
	if strings.TrimSpace(acornRubric) == "" {
		return policy.MergeCriticRubric(orgRubric, repoRubric)
	}
	lower := standards.MergeRubricSections(AcornRubricHeading, acornRubric, policy.RepoRubricHeading, repoRubric)
	if orgTrim := strings.TrimSpace(orgRubric); orgTrim != "" {
		return policy.OrgRubricHeading + "\n" + orgTrim + "\n\n" + lower
	}
	return lower
}

// LoadAcornPublishingStandards loads publishing standards with monotonic
// org > repo > user > built-in precedence using a's critic rubric as built-in.
func LoadAcornPublishingStandards(a *acorn.Acorn, workdir, orgPackDir string, getenv func(string) string) (standards.Resolved, error) {
	return loadAcornStandards(standards.ModePublishing, a, workdir, orgPackDir, getenv)
}

// LoadAcornCodingStandards loads coding standards with monotonic
// org > repo > user > built-in precedence using a's critic rubric as built-in.
func LoadAcornCodingStandards(a *acorn.Acorn, workdir, orgPackDir string, getenv func(string) string) (standards.Resolved, error) {
	return loadAcornStandards(standards.ModeCode, a, workdir, orgPackDir, getenv)
}

func loadAcornStandards(mode standards.Mode, a *acorn.Acorn, workdir, orgPackDir string, getenv func(string) string) (standards.Resolved, error) {
	var builtin string
	if a != nil {
		builtin = strings.TrimSpace(a.CriticRubric)
	}
	opts := standards.LoadOptions{
		Workdir:    workdir,
		OrgPackDir: bsq.ResolveOrgPackDir(orgPackDir, workdir, getenv),
		Builtin:    builtin,
		Getenv:     getenv,
	}
	if mode == standards.ModePublishing {
		return standards.LoadPublishingStandards(opts)
	}
	return standards.LoadCodingStandards(opts)
}

// AcornModelResolutionInput configures 4-tier role model resolution:
// explicit CLI flag > bsq.env / roster > Acorn manifest > global env / backend default.
type AcornModelResolutionInput struct {
	ExplicitCos, ExplicitCto, ExplicitWorker, ExplicitCritic string
	RosterCos, RosterCto, RosterWorker, RosterCritic         string
	Workdir, Project, HomeDir                                string
	Acorn                                                    *acorn.Acorn
	Backend                                                  bsq.Backend
	Getenv                                                   func(string) string
}

// AcornResolvedModels holds the resolved per-role model identifiers.
type AcornResolvedModels struct {
	Cos, Cto, Worker, Critic string
}

func isAgyGeminiModel(model string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(model)), "gemini")
}

// ResolveAcornRoleModels resolves per-role model identifiers using 4-tier precedence,
// gating Agy Gemini Acorn defaults (Tier 3) to empty or BackendAgy backends.
func ResolveAcornRoleModels(in AcornModelResolutionInput) AcornResolvedModels {
	getenv := in.Getenv
	if getenv == nil {
		getenv = os.Getenv
	}
	projectEnvPath := bsq.ResolveProjectEnvPath(in.Project, in.HomeDir, getenv)
	hasWorkdir := strings.TrimSpace(in.Workdir) != ""

	resolveRole := func(explicit, roster, envKey, acornDefault, backendDefault string) string {
		if v := strings.TrimSpace(explicit); v != "" {
			return v
		}
		if v := strings.TrimSpace(roster); v != "" {
			return v
		}
		if hasWorkdir {
			if v := bsq.ReadRepoEnvKey(in.Workdir, envKey); v != "" {
				return v
			}
		}
		if projectEnvPath != "" {
			if v := bsq.ReadEnvFileKey(projectEnvPath, envKey); v != "" {
				return v
			}
		}
		if v := strings.TrimSpace(acornDefault); v != "" && (in.Backend == "" || in.Backend == bsq.BackendAgy || !isAgyGeminiModel(v)) {
			return v
		}
		if v := bsq.LookupEnv(getenv, envKey); v != "" {
			return v
		}
		return backendDefault
	}

	var models acorn.ModelDefaults
	if in.Acorn != nil && in.Acorn.Manifest.Models != nil {
		models = *in.Acorn.Manifest.Models
	}
	var defCos, defCto, defWorker string
	if in.Backend != "" {
		defCos, defCto, defWorker = bsq.DefaultModelsForBackend(in.Backend)
	}

	return AcornResolvedModels{
		Cos:    resolveRole(in.ExplicitCos, in.RosterCos, "BSQ_COS_MODEL", models.CoS, defCos),
		Cto:    resolveRole(in.ExplicitCto, in.RosterCto, "BSQ_CTO_MODEL", models.CTO, defCto),
		Worker: resolveRole(in.ExplicitWorker, in.RosterWorker, "BSQ_WORKER_MODEL", models.Worker, defWorker),
		Critic: resolveRole(in.ExplicitCritic, in.RosterCritic, bsq.EnvCriticModel, models.Critic, ""),
	}
}
