package acorn

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

const defaultDevOpsCmdTimeout = 15 * time.Second

// DevOpsCheckOptions configures optional external dry-run validator hooks for CheckDevOpsWithOptions.
type DevOpsCheckOptions struct {
	LookPath       func(string) (string, error)
	RunCommand     func(ctx context.Context, dir, bin string, args ...string) ([]byte, error)
	CommandTimeout time.Duration
}

var (
	awsAccessKeyRe       = regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`)
	privateKeyHeaderRe   = regexp.MustCompile(`-----BEGIN (?:RSA |EC |OPENSSH |DSA |PGP )?PRIVATE KEY-----`)
	bearerTokenLiteralRe = regexp.MustCompile(`(?i)\bbearer\s+([A-Za-z0-9._\-]{16,})`)
	secretAssignRe       = regexp.MustCompile(`(?i)^\s*(?:-\s*)?["']?([a-z0-9_.-]*(?:password|passwd|secret|api_key|apikey|access_key|auth_token|private_key|client_secret)[a-z0-9_.-]*)["']?\s*[:=]\s*(.+?)\s*$`)
	dockerFromRe         = regexp.MustCompile(`(?i)^\s*FROM\s+(?:--platform=\S+\s+)?(\S+)`)
	dockerUserRe         = regexp.MustCompile(`(?i)^\s*USER\s+(\S+)`)
	dockerEnvArgSecretRe = regexp.MustCompile(`(?i)^\s*(?:ENV|ARG)\s+([A-Z0-9_]*(?:PASSWORD|PASSWD|SECRET|TOKEN|PRIVATE_KEY|API_KEY|ACCESS_KEY)[A-Z0-9_]*)(?:=(.*)|\s+(.*))?$`)
	curlPipeShellRe      = regexp.MustCompile(`(?i)\b(?:curl|wget)\b[^|\n]*\|\s*(?:sh|bash|zsh)\b`)
	ghaUsesRe            = regexp.MustCompile(`^\s*(?:-\s*)?uses:\s*["']?([^"'\s#]+)["']?`)
	ghaWriteAllRe        = regexp.MustCompile(`(?i)^\s*permissions:\s*write-all\b`)
	ghaTopPermsRe        = regexp.MustCompile(`^permissions\s*:`)
	tomlAppNameRe        = regexp.MustCompile(`^\s*app\s*=\s*["']([^"']+)["']`)
	tomlWranglerNameRe   = regexp.MustCompile(`^\s*name\s*=\s*["']([^"']+)["']`)
)

// CheckDevOps runs deterministic Layer-1 verification on infrastructure, container,
// platform manifest, and CI/CD files under repoRoot.
func CheckDevOps(repoRoot string) ([]string, error) {
	return CheckDevOpsWithOptions(repoRoot, DevOpsCheckOptions{})
}

// CheckDevOpsWithOptions runs CheckDevOps with injectable command lookup and execution
// for deterministic offline testing.
func CheckDevOpsWithOptions(repoRoot string, opts DevOpsCheckOptions) ([]string, error) {
	trimmed := strings.TrimSpace(repoRoot)
	if trimmed == "" {
		trimmed = "."
	}
	absRoot, err := filepath.Abs(trimmed)
	if err != nil {
		return nil, fmt.Errorf("resolve repo root %q: %w", repoRoot, err)
	}
	canonRoot, err := filepath.EvalSymlinks(absRoot)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("canonicalise repo root %q: %w", absRoot, err)
	}
	info, err := os.Stat(canonRoot)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, fmt.Errorf("stat repo root %q: %w", canonRoot, err)
	}
	if !info.IsDir() {
		return nil, nil
	}

	var (
		diags         []string
		dockerfiles   []string
		workflows     []string
		tfDirs        = map[string]bool{}
		tofuDirs      = map[string]bool{}
		hasFlyToml    bool
		wranglerFiles []string
	)

	walkErr := filepath.WalkDir(canonRoot, func(p string, d fs.DirEntry, wErr error) error {
		if wErr != nil {
			return wErr
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", ".agents", ".claude", "node_modules", "vendor", ".terraform", ".venv", "dist", "build":
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			resolved, err := filepath.EvalSymlinks(p)
			if err != nil {
				return fmt.Errorf("resolve symlink %q: %w", p, err)
			}
			if !pathWithinRoot(resolved, canonRoot) {
				return fmt.Errorf("path %q escapes repo root %q via symlink", p, canonRoot)
			}
		}

		rel, err := filepath.Rel(canonRoot, p)
		if err != nil {
			return err
		}
		relSlash := filepath.ToSlash(rel)
		if !isDevOpsTargetFile(relSlash, d.Name()) {
			return nil
		}

		data, err := readBoundedCheckFile(p, maxCheckFileBytes)
		if err != nil {
			return fmt.Errorf("read %s: %w", relSlash, err)
		}
		content := string(data)

		// 1. Secret scanning across all infra/CI files.
		diags = append(diags, checkDevOpsSecrets(relSlash, content)...)

		// 2. File-type specific checks.
		name := d.Name()
		lowerName := strings.ToLower(name)
		switch {
		case isDockerfileName(name):
			dockerfiles = append(dockerfiles, relSlash)
			diags = append(diags, checkDockerfileHygiene(relSlash, content)...)
		case isWorkflowFile(relSlash, lowerName):
			workflows = append(workflows, relSlash)
			diags = append(diags, checkWorkflowHygiene(relSlash, content)...)
		case strings.HasSuffix(lowerName, ".tf"):
			tfDirs[filepath.Dir(p)] = true
		case strings.HasSuffix(lowerName, ".tofu"):
			tofuDirs[filepath.Dir(p)] = true
		}

		// 3. Manifest validity.
		switch relSlash {
		case "vercel.json", "railway.json", "cdk.json", "wrangler.json":
			if !json.Valid(data) {
				diags = append(diags, formatBlockingDiag(relSlash, 1, "invalid JSON syntax"))
			}
			if relSlash == "wrangler.json" {
				wranglerFiles = append(wranglerFiles, relSlash)
			}
		case "wrangler.jsonc":
			wranglerFiles = append(wranglerFiles, relSlash)
			stripped := stripJSONCComments(data)
			if !json.Valid(stripped) {
				diags = append(diags, formatBlockingDiag(relSlash, 1, "invalid JSONC syntax"))
			}
		case "fly.toml":
			hasFlyToml = true
			if !hasTOMLNonEmptyKey(content, tomlAppNameRe) {
				diags = append(diags, formatBlockingDiag(relSlash, 1, "fly.toml must declare a non-empty `app = \"...\"`"))
			}
		case "wrangler.toml":
			wranglerFiles = append(wranglerFiles, relSlash)
			if !hasTOMLNonEmptyKey(content, tomlWranglerNameRe) {
				diags = append(diags, formatBlockingDiag(relSlash, 1, "wrangler.toml must declare a non-empty `name = \"...\"`"))
			}
		}

		return nil
	})
	if walkErr != nil {
		return nil, walkErr
	}

	// 4. Optional external dry-run validator hooks (graceful skip when absent).
	diags = append(diags, runOptionalDevOpsValidators(canonRoot, opts, optionalValidatorTargets{
		dockerfiles:   dockerfiles,
		workflows:     workflows,
		tfDirs:        tfDirs,
		tofuDirs:      tofuDirs,
		hasFlyToml:    hasFlyToml,
		wranglerFiles: wranglerFiles,
	})...)

	if len(diags) == 0 {
		return nil, nil
	}
	sort.Strings(diags)
	return diags, nil
}

func isDockerfileName(name string) bool {
	return name == "Dockerfile" || strings.HasPrefix(name, "Dockerfile.")
}

func isWorkflowFile(relSlash, lowerName string) bool {
	return strings.HasPrefix(relSlash, ".github/workflows/") &&
		(strings.HasSuffix(lowerName, ".yml") || strings.HasSuffix(lowerName, ".yaml"))
}

func isDevOpsTargetFile(relSlash, name string) bool {
	lowerName := strings.ToLower(name)
	if isDockerfileName(name) || isWorkflowFile(relSlash, lowerName) {
		return true
	}
	if strings.HasSuffix(lowerName, ".tf") || strings.HasSuffix(lowerName, ".tofu") || strings.HasSuffix(lowerName, ".tfvars") {
		return true
	}
	switch relSlash {
	case "fly.toml", "wrangler.toml", "wrangler.json", "wrangler.jsonc", "vercel.json", "railway.json", "railway.toml", "cdk.json", "template.yaml", "samconfig.toml":
		return true
	}
	if (strings.HasPrefix(lowerName, "docker-compose") || strings.HasPrefix(lowerName, "compose")) &&
		(strings.HasSuffix(lowerName, ".yml") || strings.HasSuffix(lowerName, ".yaml")) {
		return true
	}
	for _, prefix := range []string{"infra/", "deploy/", "terraform/", "tofu/", "cdk/"} {
		if strings.HasPrefix(relSlash, prefix) {
			switch filepath.Ext(lowerName) {
			case ".yml", ".yaml", ".json", ".toml", ".tf", ".tofu", ".sh":
				return true
			}
		}
	}
	return false
}

func checkDevOpsSecrets(relFile, content string) []string {
	var diags []string
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	for idx, line := range lines {
		lineNum := idx + 1
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") || strings.HasPrefix(trimmed, "//") {
			continue
		}
		if awsAccessKeyRe.MatchString(line) {
			diags = append(diags, formatBlockingDiag(relFile, lineNum, "hardcoded AWS access key detected"))
			continue
		}
		if privateKeyHeaderRe.MatchString(line) {
			diags = append(diags, formatBlockingDiag(relFile, lineNum, "private key material detected"))
			continue
		}
		if m := bearerTokenLiteralRe.FindStringSubmatch(line); len(m) == 2 && !isTemplateOrPlaceholder(m[1]) {
			diags = append(diags, formatBlockingDiag(relFile, lineNum, "hardcoded bearer token detected"))
			continue
		}
		if m := secretAssignRe.FindStringSubmatch(line); len(m) == 3 {
			val := strings.TrimSpace(m[2])
			val = strings.TrimSuffix(val, ",")
			val = strings.Trim(val, `"'`)
			if val != "" && !isTemplateOrPlaceholder(val) {
				diags = append(diags, formatBlockingDiag(relFile, lineNum, fmt.Sprintf("hardcoded secret value for %q; use OIDC, secret manager, or env/secret reference", m[1])))
			}
		}
	}
	return diags
}

func isTemplateOrPlaceholder(val string) bool {
	v := strings.TrimSpace(val)
	if v == "" {
		return true
	}
	lower := strings.ToLower(v)
	switch lower {
	case "null", "true", "false", "none", "redacted", "example", "changeme", "todo":
		return true
	}
	if strings.Contains(v, "${{") || strings.Contains(v, "${") || strings.HasPrefix(v, "$") {
		return true
	}
	if strings.HasPrefix(v, "<") && strings.HasSuffix(v, ">") {
		return true
	}
	if strings.HasPrefix(lower, "var.") || strings.HasPrefix(lower, "local.") || strings.HasPrefix(lower, "data.") || strings.HasPrefix(lower, "secrets.") {
		return true
	}
	// Reference to a parameter/secret name rather than a literal credential.
	if strings.HasPrefix(lower, "arn:") || strings.HasPrefix(lower, "ssm:") || strings.HasPrefix(lower, "secretsmanager:") {
		return true
	}
	return false
}

func checkDockerfileHygiene(relFile, content string) []string {
	var diags []string
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	hasFrom := false
	lastUser := ""
	lastUserLine := 1

	for idx, rawLine := range lines {
		lineNum := idx + 1
		trimmed := strings.TrimSpace(rawLine)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if m := dockerFromRe.FindStringSubmatch(rawLine); len(m) == 2 {
			hasFrom = true
			image := m[1]
			if strings.HasSuffix(strings.ToLower(image), ":latest") {
				diags = append(diags, formatBlockingDiag(relFile, lineNum, fmt.Sprintf("unpinned base image %q; pin an explicit version tag or digest instead of :latest", image)))
			}
		}
		if m := dockerUserRe.FindStringSubmatch(rawLine); len(m) == 2 {
			lastUser = strings.TrimSpace(m[1])
			lastUserLine = lineNum
		}
		if m := dockerEnvArgSecretRe.FindStringSubmatch(rawLine); len(m) >= 2 {
			key := m[1]
			val := strings.TrimSpace(m[2])
			if val == "" {
				val = strings.TrimSpace(m[3])
			}
			// Flag both hardcoded values and secret-named ARG/ENV declarations in Dockerfile layers.
			if val == "" || !isTemplateOrPlaceholder(val) || strings.Contains(strings.ToUpper(rawLine), "ENV ") {
				diags = append(diags, formatBlockingDiag(relFile, lineNum, fmt.Sprintf("secret-bearing %s in Dockerfile persists in image layers; use BuildKit --mount=type=secret or runtime secret injection", key)))
			}
		}
		if curlPipeShellRe.MatchString(rawLine) {
			diags = append(diags, formatBlockingDiag(relFile, lineNum, "piping remote script directly to shell (`curl|wget ... | sh`) is unsafe"))
		}
	}

	if hasFrom {
		lowerUser := strings.ToLower(lastUser)
		if lastUser == "" {
			diags = append(diags, formatBlockingDiag(relFile, 1, "Dockerfile must specify a non-root USER"))
		} else if lowerUser == "root" || lowerUser == "0" || strings.HasPrefix(lowerUser, "0:") || strings.HasPrefix(lowerUser, "root:") {
			diags = append(diags, formatBlockingDiag(relFile, lastUserLine, fmt.Sprintf("Dockerfile final USER %q runs as root; use a non-root user", lastUser)))
		}
	}
	return diags
}

func checkWorkflowHygiene(relFile, content string) []string {
	var diags []string
	lines := strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n")
	hasTopPerms := false

	for idx, rawLine := range lines {
		lineNum := idx + 1
		trimmed := strings.TrimSpace(rawLine)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		if ghaWriteAllRe.MatchString(rawLine) {
			diags = append(diags, formatBlockingDiag(relFile, lineNum, "GitHub Actions `permissions: write-all` is forbidden; declare minimal explicit permissions"))
			hasTopPerms = true
		} else if ghaTopPermsRe.MatchString(rawLine) {
			hasTopPerms = true
		}
		if m := ghaUsesRe.FindStringSubmatch(rawLine); len(m) == 2 {
			ref := m[1]
			if !strings.HasPrefix(ref, "./") && !strings.HasPrefix(ref, "docker://") {
				if atIdx := strings.LastIndex(ref, "@"); atIdx >= 0 {
					tag := strings.ToLower(ref[atIdx+1:])
					if tag == "main" || tag == "master" {
						diags = append(diags, formatBlockingDiag(relFile, lineNum, fmt.Sprintf("unpinned GitHub Action %q; pin to a commit SHA or release tag", ref)))
					}
				}
			}
		}
	}

	if !hasTopPerms {
		diags = append(diags, formatBlockingDiag(relFile, 1, "GitHub Actions workflow must declare an explicit top-level `permissions:` block"))
	}
	return diags
}

func hasTOMLNonEmptyKey(content string, re *regexp.Regexp) bool {
	for _, line := range strings.Split(strings.ReplaceAll(content, "\r\n", "\n"), "\n") {
		if m := re.FindStringSubmatch(line); len(m) == 2 && strings.TrimSpace(m[1]) != "" {
			return true
		}
	}
	return false
}

func stripJSONCComments(src []byte) []byte {
	var out bytes.Buffer
	inString := false
	escaped := false
	inLineComment := false
	inBlockComment := false

	for i := 0; i < len(src); i++ {
		c := src[i]
		if inLineComment {
			if c == '\n' {
				inLineComment = false
				out.WriteByte(c)
			}
			continue
		}
		if inBlockComment {
			if c == '*' && i+1 < len(src) && src[i+1] == '/' {
				inBlockComment = false
				i++
			}
			continue
		}
		if inString {
			out.WriteByte(c)
			if escaped {
				escaped = false
			} else if c == '\\' {
				escaped = true
			} else if c == '"' {
				inString = false
			}
			continue
		}
		if c == '"' {
			inString = true
			out.WriteByte(c)
			continue
		}
		if c == '/' && i+1 < len(src) {
			if src[i+1] == '/' {
				inLineComment = true
				i++
				continue
			}
			if src[i+1] == '*' {
				inBlockComment = true
				i++
				continue
			}
		}
		out.WriteByte(c)
	}
	return out.Bytes()
}

type optionalValidatorTargets struct {
	dockerfiles   []string
	workflows     []string
	tfDirs        map[string]bool
	tofuDirs      map[string]bool
	hasFlyToml    bool
	wranglerFiles []string
}

func runOptionalDevOpsValidators(canonRoot string, opts DevOpsCheckOptions, targets optionalValidatorTargets) []string {
	lookPath := opts.LookPath
	if lookPath == nil {
		lookPath = exec.LookPath
	}
	runCmd := opts.RunCommand
	if runCmd == nil {
		runCmd = defaultDevOpsCommandRunner
	}
	timeout := opts.CommandTimeout
	if timeout <= 0 {
		timeout = defaultDevOpsCmdTimeout
	}

	var diags []string

	if len(targets.workflows) > 0 {
		if bin, err := lookPath("actionlint"); err == nil && bin != "" {
			args := append([]string{"-oneline"}, targets.workflows...)
			if out, err := runWithTimeout(timeout, canonRoot, bin, runCmd, args...); err != nil {
				diags = append(diags, formatExternalToolDiag(targets.workflows[0], "actionlint", out, err))
			}
		}
	}

	if len(targets.dockerfiles) > 0 {
		if bin, err := lookPath("hadolint"); err == nil && bin != "" {
			args := append([]string{"--no-color"}, targets.dockerfiles...)
			if out, err := runWithTimeout(timeout, canonRoot, bin, runCmd, args...); err != nil {
				diags = append(diags, formatExternalToolDiag(targets.dockerfiles[0], "hadolint", out, err))
			}
		}
	}

	for _, dir := range sortedMapKeys(targets.tfDirs) {
		if _, err := os.Stat(filepath.Join(dir, ".terraform")); err != nil {
			continue
		}
		if bin, err := lookPath("terraform"); err == nil && bin != "" {
			if out, err := runWithTimeout(timeout, dir, bin, runCmd, "validate", "-no-color"); err != nil {
				relDir, _ := filepath.Rel(canonRoot, dir)
				diags = append(diags, formatExternalToolDiag(filepath.ToSlash(relDir), "terraform validate", out, err))
			}
		}
	}

	for _, dir := range sortedMapKeys(targets.tofuDirs) {
		if _, err := os.Stat(filepath.Join(dir, ".terraform")); err != nil {
			continue
		}
		if bin, err := lookPath("tofu"); err == nil && bin != "" {
			if out, err := runWithTimeout(timeout, dir, bin, runCmd, "validate", "-no-color"); err != nil {
				relDir, _ := filepath.Rel(canonRoot, dir)
				diags = append(diags, formatExternalToolDiag(filepath.ToSlash(relDir), "tofu validate", out, err))
			}
		}
	}

	if targets.hasFlyToml {
		if bin, err := lookPath("flyctl"); err == nil && bin != "" {
			if out, err := runWithTimeout(timeout, canonRoot, bin, runCmd, "config", "validate", "--config", "fly.toml"); err != nil {
				diags = append(diags, formatExternalToolDiag("fly.toml", "flyctl config validate", out, err))
			}
		}
	}

	if len(targets.wranglerFiles) > 0 {
		if bin, err := lookPath("wrangler"); err == nil && bin != "" {
			tmpOut, mkErr := os.MkdirTemp("", "bsq-wrangler-dryrun-*")
			if mkErr == nil {
				out, err := runWithTimeout(timeout, canonRoot, bin, runCmd, "deploy", "--dry-run", "--outdir", tmpOut)
				_ = os.RemoveAll(tmpOut)
				if err != nil {
					diags = append(diags, formatExternalToolDiag(targets.wranglerFiles[0], "wrangler deploy --dry-run", out, err))
				}
			}
		}
	}

	return diags
}

func runWithTimeout(
	timeout time.Duration,
	dir, bin string,
	runCmd func(ctx context.Context, dir, bin string, args ...string) ([]byte, error),
	args ...string,
) ([]byte, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	return runCmd(ctx, dir, bin, args...)
}

func defaultDevOpsCommandRunner(ctx context.Context, dir, bin string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	return cmd.CombinedOutput()
}

func formatExternalToolDiag(relFile, tool string, out []byte, err error) string {
	if relFile == "" {
		relFile = "."
	}
	msg := strings.TrimSpace(string(out))
	if msg == "" {
		msg = err.Error()
	}
	if firstLine, _, ok := strings.Cut(msg, "\n"); ok {
		msg = strings.TrimSpace(firstLine)
	}
	return formatBlockingDiag(relFile, 1, fmt.Sprintf("%s failed: %s", tool, msg))
}

func sortedMapKeys(m map[string]bool) []string {
	if len(m) == 0 {
		return nil
	}
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
