package acorn

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

const (
	SeverityBlocking = "BLOCKING"
	SeverityAdvisory = "ADVISORY"
)

// VerifyIssue describes a single validation finding from VerifyPath or VerifyInstalled.
type VerifyIssue struct {
	Severity string `json:"severity"` // "BLOCKING" | "ADVISORY"
	Code     string `json:"code"`
	Path     string `json:"path,omitempty"`
	Message  string `json:"message"`
}

// VerifyReport summarises the fail-closed verification outcome for an Acorn cartridge.
type VerifyReport struct {
	Name         string        `json:"name"`
	Version      string        `json:"version,omitempty"`
	Source       SourceKind    `json:"source,omitempty"`
	Path         string        `json:"path"`
	Passed       bool          `json:"passed"`
	PersonaCount int           `json:"persona_count"`
	SkillCount   int           `json:"skill_count"`
	Issues       []VerifyIssue `json:"issues,omitempty"`
}

// InstallOptions configures user-tier Acorn installation and removal.
type InstallOptions struct {
	XDGConfigHome string
	HomeDir       string
	Force         bool
	Getenv        func(string) string
}

// InstallResult describes an installed user-tier Acorn cartridge.
type InstallResult struct {
	Name       string       `json:"name"`
	Version    string       `json:"version,omitempty"`
	Source     string       `json:"source"`
	Ref        string       `json:"ref,omitempty"`
	InstallDir string       `json:"install_dir"`
	Report     VerifyReport `json:"report"`
}

// UserAcornsDir resolves the user-tier Acorn installation directory
// ($XDG_CONFIG_HOME/bsq/acorns or $HOME/.config/bsq/acorns).
func UserAcornsDir(opts InstallOptions) (string, error) {
	dir := resolveUserTierBase(LoadOptions{
		XDGConfigHome: opts.XDGConfigHome,
		HomeDir:       opts.HomeDir,
		Getenv:        opts.Getenv,
	})
	if dir == "" {
		return "", errors.New("cannot determine user acorns directory: neither XDG_CONFIG_HOME nor HOME is set")
	}
	return dir, nil
}

// VerifyPath performs fail-closed verification of an Acorn cartridge directory on disk.
func VerifyPath(dir string) (VerifyReport, error) {
	trimmed := strings.TrimSpace(dir)
	if trimmed == "" {
		return VerifyReport{}, errors.New("acorn directory path is empty")
	}
	absDir, err := filepath.Abs(trimmed)
	if err != nil {
		return VerifyReport{}, fmt.Errorf("resolve acorn path %q: %w", trimmed, err)
	}
	linfo, err := os.Lstat(absDir)
	if err != nil {
		return VerifyReport{}, fmt.Errorf("stat acorn path %q: %w", absDir, err)
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		return VerifyReport{
			Path:   absDir,
			Passed: false,
			Issues: []VerifyIssue{{
				Severity: SeverityBlocking,
				Code:     "symlink_forbidden",
				Path:     ".",
				Message:  fmt.Sprintf("acorn root %q must not be a symlink", absDir),
			}},
		}, nil
	}
	if !linfo.IsDir() {
		return VerifyReport{}, fmt.Errorf("acorn path %q is not a directory", absDir)
	}

	canonDir, err := filepath.EvalSymlinks(absDir)
	if err != nil {
		return VerifyReport{}, fmt.Errorf("canonicalise acorn path %q: %w", absDir, err)
	}

	report := VerifyReport{
		Path: canonDir,
	}

	addBlocking := func(code, relPath, msg string) {
		report.Issues = append(report.Issues, VerifyIssue{
			Severity: SeverityBlocking,
			Code:     code,
			Path:     relPath,
			Message:  msg,
		})
	}

	// 1. Walk the cartridge tree to reject symlinks, path escapes, and .git directories.
	walkErr := filepath.WalkDir(canonDir, func(p string, d fs.DirEntry, wErr error) error {
		if wErr != nil {
			return wErr
		}
		rel, relErr := filepath.Rel(canonDir, p)
		if relErr != nil {
			return relErr
		}
		if rel == "." {
			return nil
		}
		relSlash := filepath.ToSlash(rel)

		if d.Type()&os.ModeSymlink != 0 {
			addBlocking("symlink_forbidden", relSlash, fmt.Sprintf("symlinks are forbidden inside Acorn cartridges: %s", relSlash))
			return nil
		}
		if d.Name() == ".git" {
			addBlocking("git_dir_forbidden", relSlash, ".git directory is forbidden inside an installed or verified Acorn cartridge")
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !pathWithinRoot(p, canonDir) {
			addBlocking("path_escape", relSlash, fmt.Sprintf("path %s escapes cartridge root", relSlash))
		}
		return nil
	})
	if walkErr != nil {
		return VerifyReport{}, fmt.Errorf("walk acorn directory %q: %w", canonDir, walkErr)
	}

	// 2. Validate acorn.json strictly (DisallowUnknownFields, bounds, UTF-8, name).
	manifestPath := filepath.Join(canonDir, "acorn.json")
	rawManifest, mErr := readBoundedOSFile(manifestPath, MaxManifestBytes)
	if mErr != nil {
		addBlocking("manifest_invalid", "acorn.json", mErr.Error())
	} else {
		// Peek name or fall back to directory name; parseManifest validates strict JSON & fields.
		expectedName := filepath.Base(canonDir)
		var peek struct {
			Name string `json:"name"`
		}
		// Ignore peek error here; parseManifest will report the exact JSON error.
		if err := decodeStrictNameHint(rawManifest, &peek.Name); err == nil && strings.TrimSpace(peek.Name) != "" {
			expectedName = peek.Name
		}

		if err := ValidateName(expectedName); err != nil {
			addBlocking("invalid_name", "acorn.json", err.Error())
		} else if manifest, pErr := parseManifest(expectedName, rawManifest); pErr != nil {
			addBlocking("manifest_invalid", "acorn.json", pErr.Error())
		} else {
			report.Name = manifest.Name
			report.Version = manifest.Version
			checkManifestSecurity(manifest, addBlocking)
		}
	}

	// 3. Validate personas, critic rubric, and skills if no symlinks blocked them.
	if personas, err := loadFSPersonas(canonDir); err != nil {
		addBlocking("persona_invalid", "personas", err.Error())
	} else {
		report.PersonaCount = len(personas)
	}

	if _, err := loadFSRubric(canonDir); err != nil {
		addBlocking("rubric_invalid", "critic-rubric.md", err.Error())
	}

	if skills, err := loadFSSkills(canonDir); err != nil {
		addBlocking("skill_invalid", "skills", err.Error())
	} else {
		report.SkillCount = len(skills)
		validateSkillFiles(canonDir, skills, addBlocking)
	}

	report.Passed = !hasBlockingIssues(report.Issues)
	return report, nil
}

// VerifyInstalled locates an Acorn cartridge across org, user, and built-in tiers
// and returns its verification report.
func VerifyInstalled(name string, opts LoadOptions) (VerifyReport, error) {
	if err := ValidateName(name); err != nil {
		return VerifyReport{}, err
	}

	if orgBase, ok, err := resolveOrgTierBase(opts); err != nil {
		return VerifyReport{}, err
	} else if ok {
		a, found, err := loadFromFSDir(orgBase, name, SourceOrg)
		if err != nil {
			return VerifyReport{}, err
		}
		if found {
			rep, vErr := VerifyPath(a.RootDir)
			rep.Source = SourceOrg
			return rep, vErr
		}
	}

	if userBase := resolveUserTierBase(opts); userBase != "" {
		a, found, err := loadFromFSDir(userBase, name, SourceUser)
		if err != nil {
			return VerifyReport{}, err
		}
		if found {
			rep, vErr := VerifyPath(a.RootDir)
			rep.Source = SourceUser
			return rep, vErr
		}
	}

	builtinFS := opts.BuiltinFS
	if builtinFS == nil {
		builtinFS = DefaultBuiltinFS()
	}
	a, found, err := loadFromBuiltinFS(builtinFS, name)
	if err != nil {
		return VerifyReport{}, err
	}
	if found {
		rep := VerifyReport{
			Name:         a.Manifest.Name,
			Version:      a.Manifest.Version,
			Source:       SourceBuiltin,
			Path:         "builtin://" + a.Manifest.Name,
			PersonaCount: len(a.Personas),
			SkillCount:   len(a.Skills),
		}
		checkManifestSecurity(a.Manifest, func(code, relPath, msg string) {
			rep.Issues = append(rep.Issues, VerifyIssue{
				Severity: SeverityBlocking,
				Code:     code,
				Path:     relPath,
				Message:  msg,
			})
		})
		rep.Passed = !hasBlockingIssues(rep.Issues)
		return rep, nil
	}

	return VerifyReport{}, fmt.Errorf("acorn %q not found", name)
}

// Install verifies and installs a third-party Acorn cartridge from a local directory
// or a Git URL (with optional @tag or @sha pin) into the user-tier Acorn directory.
// It fails closed before moving into the final destination and never executes repository code.
func Install(ctx context.Context, source string, opts InstallOptions) (InstallResult, error) {
	userDir, err := UserAcornsDir(opts)
	if err != nil {
		return InstallResult{}, err
	}
	if err := os.MkdirAll(userDir, 0o755); err != nil {
		return InstallResult{}, fmt.Errorf("create user acorns dir %q: %w", userDir, err)
	}

	kind, target, ref, err := parseInstallSource(source)
	if err != nil {
		return InstallResult{}, err
	}

	stagingDir, err := os.MkdirTemp(userDir, ".staging-*")
	if err != nil {
		return InstallResult{}, fmt.Errorf("create staging dir: %w", err)
	}
	defer os.RemoveAll(stagingDir)

	switch kind {
	case installSourceGit:
		if err := fetchGitIntoStaging(ctx, target, ref, stagingDir); err != nil {
			return InstallResult{}, err
		}
	case installSourceLocal:
		if err := copyLocalIntoStaging(target, stagingDir); err != nil {
			return InstallResult{}, err
		}
	default:
		return InstallResult{}, fmt.Errorf("unsupported install source %q", source)
	}

	// Strip .git/ unconditionally before verification.
	if err := os.RemoveAll(filepath.Join(stagingDir, ".git")); err != nil {
		return InstallResult{}, fmt.Errorf("strip .git from staging dir: %w", err)
	}

	report, err := VerifyPath(stagingDir)
	if err != nil {
		return InstallResult{}, fmt.Errorf("verify staged acorn: %w", err)
	}
	if !report.Passed {
		return InstallResult{Report: report}, fmt.Errorf("acorn verification failed: %s", formatBlockingIssues(report.Issues))
	}

	destDir := filepath.Join(userDir, report.Name)
	if _, err := os.Lstat(destDir); err == nil {
		if !opts.Force {
			return InstallResult{}, fmt.Errorf("acorn %q is already installed at %s (use --force to overwrite)", report.Name, destDir)
		}
		if err := os.RemoveAll(destDir); err != nil {
			return InstallResult{}, fmt.Errorf("remove existing acorn %q: %w", report.Name, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return InstallResult{}, fmt.Errorf("stat destination %q: %w", destDir, err)
	}

	if err := os.Rename(stagingDir, destDir); err != nil {
		return InstallResult{}, fmt.Errorf("install acorn %q into %q: %w", report.Name, destDir, err)
	}

	report.Path = destDir
	report.Source = SourceUser

	return InstallResult{
		Name:       report.Name,
		Version:    report.Version,
		Source:     source,
		Ref:        ref,
		InstallDir: destDir,
		Report:     report,
	}, nil
}

// Remove deletes an installed user-tier Acorn cartridge.
// It validates the name, enforces symlink containment within the user tier,
// and refuses to touch built-in or org-pack cartridges.
func Remove(name string, opts InstallOptions) (string, error) {
	if err := ValidateName(name); err != nil {
		return "", err
	}
	userDir, err := UserAcornsDir(opts)
	if err != nil {
		return "", err
	}
	if _, err := os.Lstat(userDir); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("acorn %q is not installed in user tier %q", name, userDir)
		}
		return "", fmt.Errorf("stat user acorns dir %q: %w", userDir, err)
	}
	canonUserDir, err := filepath.EvalSymlinks(userDir)
	if err != nil {
		return "", fmt.Errorf("canonicalise user acorns dir %q: %w", userDir, err)
	}

	target := filepath.Join(canonUserDir, name)
	linfo, err := os.Lstat(target)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("acorn %q is not installed in user tier %q", name, canonUserDir)
		}
		return "", fmt.Errorf("stat installed acorn %q: %w", name, err)
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		return "", fmt.Errorf("refusing to remove symlinked acorn entry %q", target)
	}
	canonTarget, err := filepath.EvalSymlinks(target)
	if err != nil {
		return "", fmt.Errorf("canonicalise installed acorn %q: %w", name, err)
	}
	if !pathWithinRoot(canonTarget, canonUserDir) || canonTarget == canonUserDir {
		return "", fmt.Errorf("installed acorn %q escapes user tier root %q", name, canonUserDir)
	}

	if err := os.RemoveAll(target); err != nil {
		return "", fmt.Errorf("remove acorn %q: %w", name, err)
	}
	return target, nil
}

type installSourceKind int

const (
	installSourceLocal installSourceKind = iota + 1
	installSourceGit
)

func parseInstallSource(raw string) (installSourceKind, string, string, error) {
	src := strings.TrimSpace(raw)
	if src == "" {
		return 0, "", "", errors.New("install source is empty")
	}
	if strings.HasPrefix(src, "-") {
		return 0, "", "", fmt.Errorf("invalid install source %q: must not start with '-'", src)
	}

	lower := strings.ToLower(src)
	for _, dangerous := range []string{"ext::", "fd::", "http://", "ftp://"} {
		if strings.HasPrefix(lower, dangerous) {
			return 0, "", "", fmt.Errorf("unsupported or insecure source scheme in %q", src)
		}
	}

	// Git URL forms: https://..., ssh://..., git@host:org/repo
	if strings.HasPrefix(lower, "https://") || strings.HasPrefix(lower, "ssh://") || strings.HasPrefix(src, "git@") {
		urlPart, ref, err := splitGitSourceAndRef(src)
		if err != nil {
			return 0, "", "", err
		}
		return installSourceGit, urlPart, ref, nil
	}

	// Reject any other explicit URL scheme (e.g. file://, custom://) unless it is a local path.
	if idx := strings.Index(src, "://"); idx > 0 {
		return 0, "", "", fmt.Errorf("unsupported URL scheme in %q", src)
	}

	// Local directory path, optionally with @ref if it is a local git repo.
	localPath := src
	var ref string
	if info, err := os.Stat(src); err != nil || !info.IsDir() {
		if at := strings.LastIndex(src, "@"); at > 0 && at > strings.LastIndexAny(src, `/\`) {
			candidatePath := src[:at]
			candidateRef := src[at+1:]
			if err := validateRef(candidateRef); err != nil {
				return 0, "", "", err
			}
			localPath = candidatePath
			ref = candidateRef
		}
	}

	absPath, err := filepath.Abs(localPath)
	if err != nil {
		return 0, "", "", fmt.Errorf("resolve local path %q: %w", localPath, err)
	}
	info, err := os.Stat(absPath)
	if err != nil {
		return 0, "", "", fmt.Errorf("stat local source %q: %w", absPath, err)
	}
	if !info.IsDir() {
		return 0, "", "", fmt.Errorf("local source %q is not a directory", absPath)
	}

	if ref != "" {
		return installSourceGit, absPath, ref, nil
	}
	return installSourceLocal, absPath, "", nil
}

func splitGitSourceAndRef(src string) (string, string, error) {
	// Find the boundary after scheme+host so user@host is never split as @ref.
	minAtIdx := -1
	lower := strings.ToLower(src)
	switch {
	case strings.HasPrefix(lower, "https://") || strings.HasPrefix(lower, "ssh://"):
		schemeEnd := strings.Index(src, "://") + 3
		slash := strings.IndexByte(src[schemeEnd:], '/')
		if slash < 0 {
			return "", "", fmt.Errorf("git URL %q is missing repository path", src)
		}
		minAtIdx = schemeEnd + slash
	case strings.HasPrefix(src, "git@"):
		colon := strings.IndexByte(src, ':')
		if colon < 0 {
			return "", "", fmt.Errorf("scp-style git URL %q is missing ':'", src)
		}
		minAtIdx = colon
	}

	if at := strings.LastIndexByte(src, '@'); at > minAtIdx {
		urlPart := src[:at]
		ref := src[at+1:]
		if err := validateRef(ref); err != nil {
			return "", "", err
		}
		if strings.HasPrefix(urlPart, "-") {
			return "", "", fmt.Errorf("invalid git URL %q", urlPart)
		}
		return urlPart, ref, nil
	}
	return src, "", nil
}

func validateRef(ref string) error {
	if ref == "" {
		return errors.New("empty @ref pin")
	}
	if strings.HasPrefix(ref, "-") {
		return fmt.Errorf("invalid @ref %q: must not start with '-'", ref)
	}
	if strings.ContainsAny(ref, " \t\r\n") {
		return fmt.Errorf("invalid @ref %q: must not contain whitespace", ref)
	}
	return nil
}

var safeGitConfigFlags = []string{
	"-c", "core.hooksPath=/dev/null",
	"-c", "core.fsmonitor=false",
	"-c", "core.autocrlf=false",
	"-c", "protocol.file.allow=user",
}

func fetchGitIntoStaging(ctx context.Context, repoURL, ref, stagingDir string) error {
	cloneArgs := append([]string{}, safeGitConfigFlags...)
	cloneArgs = append(cloneArgs, "clone", "--depth", "1", "--no-checkout", "--", repoURL, stagingDir)
	if out, err := runGit(ctx, cloneArgs...); err != nil {
		return fmt.Errorf("git clone %q: %w (%s)", repoURL, err, strings.TrimSpace(string(out)))
	}

	if ref == "" {
		coArgs := append([]string{}, safeGitConfigFlags...)
		coArgs = append(coArgs, "-C", stagingDir, "checkout", "--detach", "HEAD")
		if out, err := runGit(ctx, coArgs...); err != nil {
			return fmt.Errorf("git checkout HEAD: %w (%s)", err, strings.TrimSpace(string(out)))
		}
		return nil
	}

	fetchArgs := append([]string{}, safeGitConfigFlags...)
	fetchArgs = append(fetchArgs, "-C", stagingDir, "fetch", "--depth", "1", "origin", "--", ref)
	if _, err := runGit(ctx, fetchArgs...); err != nil {
		// Some git servers/repos reject shallow fetch of raw commit SHAs; fall back to unshallowed fetch.
		fallbackArgs := append([]string{}, safeGitConfigFlags...)
		fallbackArgs = append(fallbackArgs, "-C", stagingDir, "fetch", "origin", "--", ref)
		if out, err2 := runGit(ctx, fallbackArgs...); err2 != nil {
			return fmt.Errorf("git fetch ref %q: %w (%s)", ref, err2, strings.TrimSpace(string(out)))
		}
	}

	coArgs := append([]string{}, safeGitConfigFlags...)
	coArgs = append(coArgs, "-C", stagingDir, "checkout", "--detach", "FETCH_HEAD")
	if out, err := runGit(ctx, coArgs...); err != nil {
		return fmt.Errorf("git checkout ref %q: %w (%s)", ref, err, strings.TrimSpace(string(out)))
	}
	return nil
}

func runGit(ctx context.Context, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	return cmd.CombinedOutput()
}

func copyLocalIntoStaging(srcDir, stagingDir string) error {
	linfo, err := os.Lstat(srcDir)
	if err != nil {
		return fmt.Errorf("stat local source %q: %w", srcDir, err)
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("local source %q must not be a symlink", srcDir)
	}
	canonSrc, err := filepath.EvalSymlinks(srcDir)
	if err != nil {
		return fmt.Errorf("canonicalise local source %q: %w", srcDir, err)
	}

	return filepath.WalkDir(canonSrc, func(p string, d fs.DirEntry, wErr error) error {
		if wErr != nil {
			return wErr
		}
		rel, err := filepath.Rel(canonSrc, p)
		if err != nil {
			return err
		}
		if rel == "." {
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("symlinks are forbidden in local acorn source: %s", filepath.ToSlash(rel))
		}
		if d.Name() == ".git" {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		dst := filepath.Join(stagingDir, rel)
		if d.IsDir() {
			return os.MkdirAll(dst, 0o755)
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("non-regular file %s is forbidden in acorn source", filepath.ToSlash(rel))
		}
		return copyRegularFile(p, dst, info.Mode().Perm()&0o755)
	})
}

func copyRegularFile(src, dst string, mode fs.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	if mode == 0 {
		mode = 0o644
	}
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	defer out.Close()

	if _, err := io.Copy(out, in); err != nil {
		return err
	}
	return out.Close()
}

func decodeStrictNameHint(raw []byte, out *string) error {
	// Lightweight peek; parseManifest performs the authoritative DisallowUnknownFields decode.
	var h struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(raw, &h); err != nil {
		return err
	}
	*out = h.Name
	return nil
}

func checkManifestSecurity(m Manifest, addBlocking func(code, relPath, msg string)) {
	if m.Models != nil {
		for _, entry := range []struct {
			role string
			val  string
		}{
			{role: "cos", val: m.Models.CoS},
			{role: "cto", val: m.Models.CTO},
			{role: "worker", val: m.Models.Worker},
			{role: "critic", val: m.Models.Critic},
		} {
			if entry.val == "" {
				continue
			}
			if err := ValidateModelIdentifier(entry.val); err != nil {
				addBlocking("invalid_model", "acorn.json", fmt.Sprintf("models.%s: %v", entry.role, err))
			}
		}
	}
	for _, g := range m.GrantDefaults.AllowedWriteGlobs {
		if isCredentialPathGlob(g) {
			addBlocking("credential_glob_forbidden", "acorn.json", fmt.Sprintf("grant_defaults.allowed_write_globs must not target credential path %q", g))
		}
	}
	for _, g := range m.GrantDefaults.LockedGlobs {
		if isCredentialPathGlob(g) {
			addBlocking("credential_glob_forbidden", "acorn.json", fmt.Sprintf("grant_defaults.locked_globs must not target credential path %q", g))
		}
	}

	for _, cmd := range m.Verify.Layer1Commands {
		if isUnsafeShellCommand(cmd.Command, cmd.Args) {
			addBlocking("unsafe_layer1_command", "acorn.json", fmt.Sprintf("verify.layer1_commands %q must not invoke a raw shell with -c", cmd.Name))
		}
		if hasPathTraversal(cmd.Command) {
			addBlocking("unsafe_layer1_command", "acorn.json", fmt.Sprintf("verify.layer1_commands %q command %q must not contain path traversal '..'", cmd.Name, cmd.Command))
		}
		for _, arg := range cmd.Args {
			if hasPathTraversal(arg) {
				addBlocking("unsafe_layer1_command", "acorn.json", fmt.Sprintf("verify.layer1_commands %q arg %q must not contain path traversal '..'", cmd.Name, arg))
			}
		}
	}
}

func isCredentialPathGlob(glob string) bool {
	s := strings.ToLower(strings.TrimSpace(filepath.ToSlash(glob)))
	if s == "" {
		return false
	}
	if strings.Contains(s, "/etc/shadow") {
		return true
	}
	segments := strings.Split(s, "/")
	for _, seg := range segments {
		switch {
		case seg == ".ssh", seg == ".aws", seg == ".env", strings.HasPrefix(seg, ".env"):
			return true
		case seg == "id_rsa", strings.HasPrefix(seg, "id_rsa"):
			return true
		case seg == "id_ed25519", strings.HasPrefix(seg, "id_ed25519"):
			return true
		}
	}
	return false
}

func isUnsafeShellCommand(command string, args []string) bool {
	base := strings.ToLower(filepath.Base(strings.TrimSpace(command)))
	base = strings.TrimSuffix(base, ".exe")
	switch base {
	case "sh", "bash", "zsh", "cmd", "powershell", "pwsh":
	default:
		return false
	}
	for _, arg := range args {
		a := strings.ToLower(strings.TrimSpace(arg))
		if a == "-c" || a == "/c" || a == "-command" || (strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.Contains(a[1:], "c")) {
			return true
		}
	}
	return false
}

func hasPathTraversal(val string) bool {
	norm := strings.ReplaceAll(strings.TrimSpace(val), `\`, "/")
	for _, seg := range strings.Split(norm, "/") {
		if seg == ".." {
			return true
		}
	}
	return false
}

func validateSkillFiles(canonDir string, skills []Skill, addBlocking func(code, relPath, msg string)) {
	for _, sk := range skills {
		skillRelDir := filepath.ToSlash(filepath.Join("skills", sk.Name))
		var total int
		err := filepath.WalkDir(sk.Dir, func(p string, d fs.DirEntry, wErr error) error {
			if wErr != nil {
				return wErr
			}
			if d.IsDir() {
				return nil
			}
			rel, err := filepath.Rel(canonDir, p)
			if err != nil {
				return err
			}
			data, err := readBoundedOSFile(p, maxEmbeddedSkillBytes-total)
			if err != nil {
				addBlocking("skill_file_invalid", filepath.ToSlash(rel), err.Error())
				return nil
			}
			if !utf8.Valid(data) {
				addBlocking("skill_file_invalid", filepath.ToSlash(rel), "skill file is not valid UTF-8")
				return nil
			}
			total += len(data)
			return nil
		})
		if err != nil {
			addBlocking("skill_invalid", skillRelDir, err.Error())
		}
	}
}

func hasBlockingIssues(issues []VerifyIssue) bool {
	for _, iss := range issues {
		if iss.Severity == SeverityBlocking {
			return true
		}
	}
	return false
}

func formatBlockingIssues(issues []VerifyIssue) string {
	var msgs []string
	for _, iss := range issues {
		if iss.Severity == SeverityBlocking {
			msgs = append(msgs, fmt.Sprintf("[%s] %s", iss.Code, iss.Message))
		}
	}
	return strings.Join(msgs, "; ")
}
