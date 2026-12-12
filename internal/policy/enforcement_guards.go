package policy

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
)

const (
	// DefaultMaxPRLines is the default maximum diff line count before PRs are flagged as oversized.
	DefaultMaxPRLines = 500
	// EnvMaxPRLines overrides DefaultMaxPRLines.
	EnvMaxPRLines = "BSQ_MAX_PR_LINES"
	// EnvAllowLargePR explicitly overrides the PR size gate when set to 1/true.
	EnvAllowLargePR = "BSQ_ALLOW_LARGE_PR"
	// EnvActiveBuilders supplies the current active builder count to PreToolUse.
	EnvActiveBuilders = "BSQ_ACTIVE_BUILDERS"
	// EnvCriticStatus supplies the bsq/critic commit status state ("success", "failure", "pending").
	EnvCriticStatus = "BSQ_CRITIC_STATUS"
	// EnvRequireCriticStatus requires bsq/critic status to be "success" before gh pr merge.
	EnvRequireCriticStatus = "BSQ_REQUIRE_CRITIC_STATUS"
	// EnvCriticHeadSHA is the head_sha attested by the latest bsq/critic run.
	EnvCriticHeadSHA = "BSQ_CRITIC_HEAD_SHA"
	// EnvPRHeadSHA is the current PR head_sha.
	EnvPRHeadSHA = "BSQ_PR_HEAD_SHA"
	// EnvPRLines supplies the current PR diff line count.
	EnvPRLines = "BSQ_PR_LINES"
	// EnvPrivateRepos supplies comma/space-separated private repo slugs (owner/repo).
	EnvPrivateRepos = "BSQ_PRIVATE_REPOS"
	// EnvPersonalHostnames supplies comma/space-separated personal hostnames to block in public payloads.
	EnvPersonalHostnames = "BSQ_PERSONAL_HOSTNAMES"
)

var (
	homePathLeakRe      = regexp.MustCompile(`/(?:Users|home)/[A-Za-z0-9._-]+`)
	localHostnameLeakRe = regexp.MustCompile(`\b[a-zA-Z0-9][a-zA-Z0-9-]*\.(?:local|lan|tail[a-z0-9]*\.ts\.net)\b`)

	ghIssueMutations = []string{"create", "edit", "comment", "close", "reopen", "develop", "lock", "unlock", "pin", "unpin"}
	ghPRMutations    = []string{"create", "edit", "comment", "review", "merge", "close", "reopen", "ready"}
)

// evaluateEnforcementGuards runs all mechanical efficiency, governance, and privacy guards
// in-process with zero child processes.
func evaluateEnforcementGuards(req PolicyRequest, act ToolAction, prog *ShellProgram) PolicyDecision {
	switch act.Kind {
	case ActionSwarmSpawn:
		if err := checkParallelBuilderCap(req, act); err != nil {
			return denyDecision(err.Error())
		}
		return allowDecision()
	case ActionShellExec:
		if prog == nil {
			return allowDecision()
		}
		for _, cmd := range prog.AllCommands() {
			if req.Role == RoleCTO {
				if err := checkCTOLeanGuard(cmd); err != nil {
					return denyDecision(err.Error())
				}
				if err := checkCTOMergeGate(cmd, req); err != nil {
					return denyDecision(err.Error())
				}
			}
			if isGHPRMerge(cmd.Args) {
				if err := checkMergeDeleteBranch(cmd.Args); err != nil {
					return denyDecision(err.Error())
				}
			}
			if isGHPRCreateOrMerge(cmd.Args) {
				if err := checkPRSizeGuard(req); err != nil {
					return denyDecision(err.Error())
				}
			}
			if req.Role == RoleBuilder {
				if err := checkBuilderEfficiencyGuard(cmd); err != nil {
					return denyDecision(err.Error())
				}
			}
			if err := checkPublicRepoPrivacy(cmd, req); err != nil {
				return denyDecision(err.Error())
			}
		}
		return allowDecision()
	default:
		return allowDecision()
	}
}

func checkCTOLeanGuard(cmd ShellCommand) error {
	if len(cmd.Args) == 0 {
		return nil
	}
	if ghArgs, ok := ghArgsFromCommand(cmd.Args); ok {
		if len(ghArgs) >= 3 && ghArgs[1] == "pr" && ghArgs[2] == "diff" {
			return fmt.Errorf("cto cannot run gh pr diff: run 'bsq review --mode critic' or delegate to a zero-context Critic (critic-*)")
		}
	}
	bin := filepath.Base(cmd.Args[0])
	switch bin {
	case "git":
		if gitSubcommand(cmd.Args) == "diff" {
			return fmt.Errorf("cto cannot run git diff: run 'bsq review --mode critic' or delegate to a zero-context Critic (critic-*)")
		}
	case "go":
		if len(cmd.Args) >= 2 && cmd.Args[1] == "test" {
			return fmt.Errorf("cto cannot run go test: delegate verification to a zero-context Critic (critic-*) or Verifier (qa-builder)")
		}
	case "make":
		if slices.Contains(cmd.Args[1:], "test") {
			return fmt.Errorf("cto cannot run make test: delegate verification to a zero-context Critic (critic-*) or Verifier (qa-builder)")
		}
	}
	return nil
}

func checkCTOMergeGate(cmd ShellCommand, req PolicyRequest) error {
	if !isGHPRMerge(cmd.Args) {
		return nil
	}
	if req.CriticHeadSHA != "" && req.PRHeadSHA != "" && !strings.EqualFold(req.CriticHeadSHA, req.PRHeadSHA) {
		return fmt.Errorf("cto cannot run gh pr merge: bsq/critic head_sha %s does not match PR head_sha %s (re-run 'bsq review --mode critic' or 'bsq review land')", req.CriticHeadSHA, req.PRHeadSHA)
	}
	status := strings.ToLower(strings.TrimSpace(req.CriticStatus))
	if status != "" {
		if status != "success" && status != "pass" {
			return fmt.Errorf("cto cannot run gh pr merge: bsq/critic status is %q (run 'bsq review --mode critic' or 'bsq review land' first)", req.CriticStatus)
		}
		return nil
	}
	if req.RequireCriticStatus {
		return fmt.Errorf("cto cannot run gh pr merge: bsq/critic status PASS is required (use 'bsq review land' or run 'bsq review --mode critic' first)")
	}
	if prNum := extractGHPRNumber(cmd.Args); prNum > 0 && strings.TrimSpace(req.Cwd) != "" {
		if failVerdict, ok := latestLocalPRVerdictFail(req.Cwd, prNum); ok {
			return fmt.Errorf("cto cannot run gh pr merge: latest local critic verdict for PR #%d is %s (bounce to builder or re-run 'bsq review land %d')", prNum, failVerdict, prNum)
		}
	}
	return nil
}

func extractGHPRNumber(args []string) int {
	ghArgs, ok := ghArgsFromCommand(args)
	if !ok || len(ghArgs) < 4 {
		return 0
	}
	for _, a := range ghArgs[3:] {
		if strings.HasPrefix(a, "-") {
			continue
		}
		if n, err := strconv.Atoi(a); err == nil && n > 0 {
			return n
		}
	}
	return 0
}

func latestLocalPRVerdictFail(workdir string, prNum int) (string, bool) {
	verdictsDir := bsq.ResolveRepoStatePath(workdir, "verdicts")
	entries, err := os.ReadDir(verdictsDir)
	if err != nil {
		return "", false
	}
	prefix := fmt.Sprintf("pr-%d-attempt-", prNum)
	bestAttempt := -1
	var latestVerdict string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		rest, ok := strings.CutPrefix(e.Name(), prefix)
		if !ok {
			continue
		}
		attemptStr := strings.TrimSuffix(rest, ".json")
		attempt, err := strconv.Atoi(attemptStr)
		if err != nil || attempt <= 0 || attempt <= bestAttempt {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(verdictsDir, e.Name()))
		if err != nil {
			continue
		}
		var v struct {
			Verdict string `json:"verdict"`
		}
		if json.Unmarshal(raw, &v) == nil && v.Verdict != "" {
			bestAttempt = attempt
			latestVerdict = strings.ToUpper(strings.TrimSpace(v.Verdict))
		}
	}
	if latestVerdict == "FAIL" {
		return latestVerdict, true
	}
	return "", false
}

func checkMergeDeleteBranch(args []string) error {
	ghArgs, ok := ghArgsFromCommand(args)
	if !ok || len(ghArgs) < 3 {
		return nil
	}
	for _, a := range ghArgs[3:] {
		if a == "--delete-branch" || strings.HasPrefix(a, "--delete-branch=") || a == "-d" {
			return fmt.Errorf("cannot pass %s on gh pr merge: protects workspace: \"share\" worktrees (let swarm kill clean up the worktree)", a)
		}
	}
	return nil
}

func isGHPRCreateOrMerge(args []string) bool {
	ghArgs, ok := ghArgsFromCommand(args)
	return ok && len(ghArgs) >= 3 && ghArgs[1] == "pr" && (ghArgs[2] == "create" || ghArgs[2] == "merge")
}

func checkPRSizeGuard(req PolicyRequest) error {
	if req.PRLines <= 0 || req.AllowLargePR {
		return nil
	}
	limit := req.MaxPRLines
	if limit <= 0 {
		limit = DefaultMaxPRLines
	}
	if req.PRLines > limit {
		return fmt.Errorf("PR diff has %d lines, exceeding %s=%d (split into smaller PRs or set %s=1)", req.PRLines, EnvMaxPRLines, limit, EnvAllowLargePR)
	}
	return nil
}

func isBuilderSpawnName(name string) bool {
	return strings.HasPrefix(name, "builder-") || strings.HasSuffix(name, "-builder") || name == "qa-builder"
}

func builderSpawnCount(args map[string]any) int {
	if args == nil {
		return 1
	}
	if tasks, ok := args["tasks"].([]any); ok && len(tasks) > 0 {
		return len(tasks)
	}
	if tasks, ok := args["tasks"].([]string); ok && len(tasks) > 0 {
		return len(tasks)
	}
	if nVal, ok := args["n"]; ok {
		switch v := nVal.(type) {
		case int:
			if v > 1 {
				return v
			}
		case int64:
			if v > 1 {
				return int(v)
			}
		case float64:
			if int(v) > 1 {
				return int(v)
			}
		}
	}
	return 1
}

func checkParallelBuilderCap(req PolicyRequest, act ToolAction) error {
	if req.Role != RoleCTO || req.MaxParallelBuilders <= 0 {
		return nil
	}
	name := strings.TrimSpace(act.SpawnName)
	if !isBuilderSpawnName(name) {
		return nil
	}
	requested := builderSpawnCount(req.Args)
	if req.ActiveBuilders+requested > req.MaxParallelBuilders {
		return fmt.Errorf("parallel builder cap reached (%d active + %d requested > %s=%d): wait for an active builder to finish or kill idle builders", req.ActiveBuilders, requested, bsq.EnvMaxParallelBuilders, req.MaxParallelBuilders)
	}
	return nil
}

func checkBuilderEfficiencyGuard(cmd ShellCommand) error {
	if len(cmd.Args) == 0 {
		return nil
	}
	bin := filepath.Base(cmd.Args[0])
	switch bin {
	case "grep":
		if hasRecursiveGrepFlag(cmd.Args[1:]) && isUnboundedSearchTarget(cmd.Args[1:]) {
			return fmt.Errorf("builder should use 'bsq lsp syms' / 'bsq lsp refs' or 'Grep' instead of unbounded 'grep -r'")
		}
	case "find":
		if isUnboundedFind(cmd.Args[1:]) {
			return fmt.Errorf("builder should use 'bsq repomap' or 'Glob' instead of unbounded 'find'")
		}
	case "cat":
		if isUnboundedCat(cmd) {
			return fmt.Errorf("builder should use 'read_file' (with StartLine/EndLine) or 'bsq lsp' instead of 'cat' file dumps")
		}
	}
	return nil
}

func hasRecursiveGrepFlag(args []string) bool {
	for _, a := range args {
		if a == "--" {
			break
		}
		if a == "--recursive" || a == "-r" || a == "-R" {
			return true
		}
		if strings.HasPrefix(a, "-") && !strings.HasPrefix(a, "--") && strings.ContainsAny(a[1:], "rR") {
			return true
		}
	}
	return false
}

func isUnboundedSearchTarget(args []string) bool {
	var paths []string
	skipNext := false
	for _, a := range args {
		if skipNext {
			skipNext = false
			continue
		}
		if a == "--" {
			continue
		}
		if strings.HasPrefix(a, "-") {
			if slices.Contains([]string{"-e", "-f", "-m", "-A", "-B", "-C", "--include", "--exclude", "--exclude-dir"}, a) {
				skipNext = true
			}
			continue
		}
		paths = append(paths, a)
	}
	// First non-flag arg in grep is pattern; subsequent args are paths.
	if len(paths) <= 1 {
		return true
	}
	for _, p := range paths[1:] {
		clean := filepath.Clean(p)
		if clean == "." || clean == ".." || clean == "/" || p == "*" {
			return true
		}
	}
	return false
}

func isUnboundedFind(args []string) bool {
	hasBoundedDepth := false
	var roots []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "-maxdepth" && i+1 < len(args) {
			if d, err := strconv.Atoi(args[i+1]); err == nil && d <= 2 {
				hasBoundedDepth = true
			}
			i++
			continue
		}
		if strings.HasPrefix(a, "-") || a == "(" || a == ")" || a == "!" {
			break
		}
		roots = append(roots, a)
	}
	if hasBoundedDepth {
		return false
	}
	if len(roots) == 0 {
		return true
	}
	for _, r := range roots {
		clean := filepath.Clean(r)
		if clean == "." || clean == ".." || clean == "/" {
			return true
		}
	}
	return false
}

func isUnboundedCat(cmd ShellCommand) bool {
	// Allow heredoc cat (`cat <<EOF`) and output redirections (`cat ... > file`).
	for _, r := range cmd.Redirections {
		if r.Op == "<<" || r.Op == "<<-" || r.Op == ">" || r.Op == ">>" {
			return false
		}
	}
	for _, a := range cmd.Args[1:] {
		if !strings.HasPrefix(a, "-") {
			return true
		}
	}
	return false
}

func checkPublicRepoPrivacy(cmd ShellCommand, req PolicyRequest) error {
	ghArgs, ok := ghArgsFromCommand(cmd.Args)
	if !ok || len(ghArgs) < 3 {
		return nil
	}
	sub, act := ghArgs[1], ghArgs[2]
	isMutation := (sub == "issue" && slices.Contains(ghIssueMutations, act)) ||
		(sub == "pr" && slices.Contains(ghPRMutations, act))
	if !isMutation {
		return nil
	}
	// Known private repo: allow. Unknown or public repo: fail closed and scan payload.
	if req.TargetRepoPrivate {
		return nil
	}

	targetRepo := bsq.FirstNonEmpty(extractGHRepoFlagValue(ghArgs[3:]), strings.TrimSpace(req.TargetRepo))
	payload := collectGHMutationPayload(ghArgs[3:], req.Cwd)
	if payload == "" {
		return nil
	}

	if m := homePathLeakRe.FindString(payload); m != "" {
		return fmt.Errorf("public-repo privacy guardrail blocked %q: local home path %q must not leak to public GitHub", sub+" "+act, m)
	}

	if m := localHostnameLeakRe.FindString(payload); m != "" && !strings.EqualFold(m, "localhost.local") {
		return fmt.Errorf("public-repo privacy guardrail blocked %q: personal/local hostname %q must not leak to public GitHub", sub+" "+act, m)
	}
	for _, host := range req.PersonalHostnames {
		h := strings.TrimSpace(host)
		if len(h) < 4 || strings.EqualFold(h, "localhost") {
			continue
		}
		if containsCaseInsensitiveToken(payload, h) {
			return fmt.Errorf("public-repo privacy guardrail blocked %q: personal hostname %q must not leak to public GitHub", sub+" "+act, h)
		}
	}

	privateRepos := req.PrivateRepos
	if len(privateRepos) == 0 {
		privateRepos = DiscoverPrivateRepos(req.HomeDir, req.XDGConfigHome)
	}
	for _, repo := range privateRepos {
		r := strings.TrimSpace(repo)
		if r == "" || strings.EqualFold(r, targetRepo) {
			continue
		}
		if strings.Contains(strings.ToLower(payload), strings.ToLower(r)) {
			return fmt.Errorf("public-repo privacy guardrail blocked %q: sibling private repository %q must not leak to public GitHub", sub+" "+act, r)
		}
	}
	return nil
}

func extractGHRepoFlagValue(args []string) string {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "-R" || a == "--repo" {
			if i+1 < len(args) {
				return strings.TrimSpace(args[i+1])
			}
		}
		if val, ok := strings.CutPrefix(a, "--repo="); ok {
			return strings.TrimSpace(val)
		}
		if val, ok := strings.CutPrefix(a, "-R="); ok {
			return strings.TrimSpace(val)
		}
	}
	return ""
}

func collectGHMutationPayload(args []string, cwd string) string {
	var parts []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if (a == "--body-file" || a == "-F") && i+1 < len(args) {
			if body := readBodyFilePayload(args[i+1], cwd); body != "" {
				parts = append(parts, body)
			}
			i++
			continue
		}
		if val, ok := strings.CutPrefix(a, "--body-file="); ok {
			if body := readBodyFilePayload(val, cwd); body != "" {
				parts = append(parts, body)
			}
			continue
		}
		if val, ok := strings.CutPrefix(a, "-F="); ok {
			if body := readBodyFilePayload(val, cwd); body != "" {
				parts = append(parts, body)
			}
			continue
		}
		parts = append(parts, a)
	}
	return strings.Join(parts, "\n")
}

func readBodyFilePayload(rawPath, cwd string) string {
	path := resolveTargetPath(rawPath, cwd, "")
	if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() && info.Size() <= 256*1024 {
		if raw, err := os.ReadFile(path); err == nil {
			return string(raw)
		}
	}
	return ""
}

func containsCaseInsensitiveToken(haystack, needle string) bool {
	lowerH := strings.ToLower(haystack)
	lowerN := strings.ToLower(needle)
	idx := 0
	for {
		pos := strings.Index(lowerH[idx:], lowerN)
		if pos == -1 {
			return false
		}
		start := idx + pos
		end := start + len(lowerN)
		leftOK := start == 0 || !isHostnameIdentChar(lowerH[start-1])
		rightOK := end == len(lowerH) || !isHostnameIdentChar(lowerH[end])
		if leftOK && rightOK {
			return true
		}
		idx = start + 1
	}
}

func isHostnameIdentChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= '0' && b <= '9') || b == '-' || b == '_'
}

// DiscoverPrivateRepos scans $XDG_CONFIG_HOME/bsq/projects/*.env (or ~/.config/bsq/projects/*.env)
// for sibling repository slugs configured under BSQ_PRIVATE_REPOS or BSQ_REPOS.
func DiscoverPrivateRepos(homeDir, xdgConfigHome string) []string {
	var configRoot string
	if xdg := strings.TrimSpace(xdgConfigHome); xdg != "" {
		configRoot = filepath.Join(xdg, "bsq", "projects")
	} else if home := resolveHomeDir(homeDir); home != "" {
		configRoot = filepath.Join(home, ".config", "bsq", "projects")
	}
	if configRoot == "" {
		return nil
	}
	entries, err := os.ReadDir(configRoot)
	if err != nil {
		return nil
	}
	var repos []string
	seen := make(map[string]struct{})
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".env") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(configRoot, e.Name()))
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(raw), "\n") {
			line = strings.TrimSpace(strings.TrimPrefix(line, "export "))
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			k, v, ok := strings.Cut(line, "=")
			if !ok {
				continue
			}
			k = strings.TrimSpace(k)
			if k != EnvPrivateRepos && k != "BSQ_REPOS" {
				continue
			}
			v = strings.Trim(strings.TrimSpace(v), `"'`)
			for _, tok := range strings.FieldsFunc(v, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' }) {
				tok = strings.TrimSpace(tok)
				if strings.Contains(tok, "/") {
					lower := strings.ToLower(tok)
					if _, exists := seen[lower]; !exists {
						seen[lower] = struct{}{}
						repos = append(repos, tok)
					}
				}
			}
		}
	}
	return repos
}
