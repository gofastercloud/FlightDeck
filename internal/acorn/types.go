package acorn

import "io/fs"

const (
	// MaxManifestBytes is the maximum permitted size of acorn.json.
	MaxManifestBytes = 64 * 1024
	// MaxPersonaBytes is the maximum permitted size of each persona markdown file.
	MaxPersonaBytes = 16 * 1024
	// MaxRubricBytes is the maximum permitted size of critic-rubric.md.
	MaxRubricBytes = 16 * 1024
)

// Tier constants classify Acorn cartridges by packaging and support boundary.
const (
	TierCore     = 1 // Software Core (embedded built-in)
	TierBusiness = 2 // Business & Product (opt-in/installable)
	TierExternal = 3 // Externals/Publishing (opt-in/installable)
	TierCustom   = 4 // 3P/Custom Acorns
)

// ArtifactMode defines the primary output mode of an Acorn cartridge.
type ArtifactMode string

const (
	ArtifactModeCode     ArtifactMode = "code"
	ArtifactModeProof    ArtifactMode = "proof"
	ArtifactModeDocument ArtifactMode = "document"
)

// SourceKind identifies which resolution tier provided an Acorn cartridge.
type SourceKind string

const (
	SourceOrg     SourceKind = "org"
	SourceUser    SourceKind = "user"
	SourceBuiltin SourceKind = "builtin"
)

// ValidPersonaRoles lists the supported role-specific persona markdown files.
var ValidPersonaRoles = []string{"cos", "cto", "builder", "critic"}

// GrantDefaults configures default mechanical grant restrictions for an Acorn.
type GrantDefaults struct {
	ReadOnlyRepo      bool     `json:"read_only_repo,omitempty"`
	AllowedWriteGlobs []string `json:"allowed_write_globs,omitempty"`
	LockedGlobs       []string `json:"locked_globs,omitempty"`
	AllowWebResearch  bool     `json:"allow_web_research,omitempty"`
}

// Layer1Command defines a declarative deterministic check command for an Acorn.
type Layer1Command struct {
	Name           string   `json:"name"`
	Command        string   `json:"command"`
	Args           []string `json:"args,omitempty"`
	Severity       string   `json:"severity,omitempty"`
	Patterns       []string `json:"patterns,omitempty"`
	Optional       bool     `json:"optional,omitempty"`
	SkipIfMissing  bool     `json:"skip_if_missing,omitempty"`
	TimeoutSeconds int      `json:"timeout_seconds,omitempty"`
	Format         string   `json:"format,omitempty"`
}

// VerifyConfig configures verification behaviour for an Acorn.
type VerifyConfig struct {
	RevertCheck    *bool           `json:"revert_check,omitempty"`
	Layer1Commands []Layer1Command `json:"layer1_commands,omitempty"`
}

// EffectiveRevertCheck returns whether revert-based verification should run
// for the given ArtifactMode, respecting any explicit RevertCheck override.
func (v VerifyConfig) EffectiveRevertCheck(mode ArtifactMode) bool {
	if v.RevertCheck != nil {
		return *v.RevertCheck
	}
	return mode == "" || mode == ArtifactModeCode
}

// DoctorBinary declares a binary dependency checked by `doctor`.
type DoctorBinary struct {
	Name     string `json:"name"`
	Required bool   `json:"required,omitempty"`
	Install  string `json:"install,omitempty"`
}

// RuntimeConfig configures runtime watchdog, preview, and doctor behaviour.
type RuntimeConfig struct {
	WatchdogActiveProcs []string       `json:"watchdog_active_procs,omitempty"`
	PreviewPort         bool           `json:"preview_port,omitempty"`
	DoctorBinaries      []DoctorBinary `json:"doctor_binaries,omitempty"`
}

// ModelDefaults configures optional per-role default model identifiers for an Acorn.
type ModelDefaults struct {
	CoS    string `json:"cos,omitempty"`
	CTO    string `json:"cto,omitempty"`
	Worker string `json:"worker,omitempty"`
	Critic string `json:"critic,omitempty"`
}

// BackfillSpec configures declarative governance document backfilling for an Acorn.
type BackfillSpec struct {
	Description string   `json:"description,omitempty"`
	Artifacts   []string `json:"artifacts,omitempty"`
	Inputs      []string `json:"inputs,omitempty"`
	Provenance  []string `json:"provenance,omitempty"`
	Guardrails  []string `json:"guardrails,omitempty"`
	Prompt      string   `json:"prompt,omitempty"`
}

// Manifest represents the parsed acorn.json cartridge manifest.
type Manifest struct {
	Name          string         `json:"name"`
	Version       string         `json:"version,omitempty"`
	Tier          int            `json:"tier,omitempty"`
	Aliases       []string       `json:"aliases,omitempty"`
	Description   string         `json:"description,omitempty"`
	ArtifactMode  ArtifactMode   `json:"artifact_mode,omitempty"`
	Models        *ModelDefaults `json:"models,omitempty"`
	GrantDefaults GrantDefaults  `json:"grant_defaults,omitempty"`
	Verify        VerifyConfig   `json:"verify,omitempty"`
	Runtime       RuntimeConfig  `json:"runtime,omitempty"`
	Backfill      *BackfillSpec  `json:"backfill,omitempty"`
}

// Skill represents a cartridge-bundled skill directory.
type Skill struct {
	Name  string
	Dir   string
	Files map[string][]byte
}

// Acorn holds a fully loaded and validated Acorn cartridge.
type Acorn struct {
	Manifest       Manifest
	Source         SourceKind
	RootDir        string
	LoadedViaAlias string
	Personas       map[string]string
	CriticRubric   string
	Skills         []Skill
}

// Summary provides lightweight metadata for cartridge listing.
type Summary struct {
	Name         string
	Version      string
	Tier         int
	Aliases      []string
	Description  string
	ArtifactMode ArtifactMode
	Source       SourceKind
}

// LoadOptions configures 3-tier cartridge discovery and loading.
type LoadOptions struct {
	OrgPackDir    string
	XDGConfigHome string
	HomeDir       string
	BuiltinFS     fs.FS
	Getenv        func(string) string
}
