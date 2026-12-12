package standards

import (
	_ "embed"
	"fmt"
	"path/filepath"
	"strings"
)

//go:embed skills/standards-init/SKILL.md
var initSkillMD string

// InitSkill returns the embedded declarative standards-init SKILL.md prompt.
func InitSkill() string {
	return strings.TrimSpace(initSkillMD)
}

// BuildInitInstruction renders the declarative agent instruction for analysing
// a repository and generating .bsq/standards.md and/or .bsq/publishing-standards.md.
func BuildInitInstruction(workdir, mode string, force bool) string {
	target := strings.TrimSpace(workdir)
	if target == "" {
		target = "."
	}
	repoName := filepath.Base(target)
	if abs, err := filepath.Abs(target); err == nil {
		repoName = filepath.Base(abs)
	}
	if repoName == "" || repoName == "." || repoName == string(filepath.Separator) {
		repoName = "repository"
	}
	normMode, err := NormaliseMode(Mode(mode))
	if err != nil {
		normMode = ModeAuto
	}

	var b strings.Builder
	fmt.Fprintf(&b, "# Standards Init (%s)\n\n", normMode)
	fmt.Fprintf(&b, "**Target Repository:** `%s` (run in current working directory `.`)\n", repoName)
	fmt.Fprintf(&b, "**Mode:** `%s`\n", normMode)
	fmt.Fprintf(&b, "**Force Overwrite:** `%t`\n\n", force)
	b.WriteString(InitSkill())
	b.WriteByte('\n')
	return b.String()
}
