package bsq

import (
	"encoding/json"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// ActionKind classifies a normalised tool invocation across agy and claude backends.
type ActionKind string

const (
	ActionFileRead   ActionKind = "file_read"
	ActionFileWrite  ActionKind = "file_write"
	ActionShellExec  ActionKind = "shell_exec"
	ActionSwarmSpawn ActionKind = "swarm_spawn"
	ActionOther      ActionKind = "other"
)

// ToolAction is the backend-agnostic representation of a tool call.
type ToolAction struct {
	Kind        ActionKind
	ToolName    string
	Path        string
	Paths       []string
	Command     string
	SwarmAction string
	SpawnName   string
}

// PolicyRequest holds all inputs required for strictly in-process PreToolUse evaluation.
type PolicyRequest struct {
	Role              string
	Grant             *WorktreeGrant
	FailClosed        bool
	DenyReason        string
	Cwd               string
	ToolName          string
	Args              map[string]any
	MergePolicy       MergePolicy
	AllowWildcardBind bool
	ScratchDir        string
	ArtifactDir       string
	GrantKeyPath      string
	HomeDir                string
	XDGStateHome           string
	OrgForbiddenGlobs      []string
	AcornReadOnlyRepo      bool
	AcornAllowedWriteGlobs []string
	AcornLockedGlobs       []string
	AcornAllowWebResearch  bool
}

// PolicyDecision is the deterministic outcome of EvaluatePolicy.
type PolicyDecision struct {
	Allowed bool
	Reason  string
}

func allowDecision() PolicyDecision {
	return PolicyDecision{Allowed: true}
}

func denyDecision(reason string) PolicyDecision {
	return PolicyDecision{Allowed: false, Reason: reason}
}

// NormaliseToolCall maps both Antigravity (agy) and Claude Code tool names and
// arguments into a canonical ToolAction.
func NormaliseToolCall(toolName string, args map[string]any) ToolAction {
	name := strings.TrimSpace(toolName)
	act := ToolAction{
		Kind:     ActionOther,
		ToolName: name,
	}

	switch name {
	case "read_file", "Read", "Grep", "Glob":
		act.Kind = ActionFileRead
		act.Path = firstStringArg(args, "Path", "file_path", "path", "target_file")
		if act.Path != "" {
			act.Paths = []string{act.Path}
		}

	case "edit_file", "write_file", "Edit", "Write", "MultiEdit", "NotebookEdit":
		act.Kind = ActionFileWrite
		act.Path = firstStringArg(args, "Path", "file_path", "notebook_path", "path", "target_file")
		if act.Path != "" {
			act.Paths = []string{act.Path}
		}

	case "run_command", "Bash":
		act.Kind = ActionShellExec
		act.Command = firstStringArg(args, "CommandLine", "command", "cmd")

	case "swarm":
		act.SwarmAction = strings.ToLower(firstStringArg(args, "action"))
		act.SpawnName = firstStringArg(args, "name")
		if act.SwarmAction == "add" || act.SwarmAction == "" {
			act.Kind = ActionSwarmSpawn
		}

	case "Agent", "TeamCreate":
		act.Kind = ActionSwarmSpawn
		act.SwarmAction = "add"
		act.SpawnName = firstStringArg(args, "name", "subagent_type", "team_name")
	}

	return act
}

func firstStringArg(args map[string]any, keys ...string) string {
	for _, k := range keys {
		if v, ok := args[k]; ok {
			if s, ok := v.(string); ok && strings.TrimSpace(s) != "" {
				return strings.TrimSpace(s)
			}
		}
	}
	return ""
}

// EvaluatePolicy enforces RFC-001 Section 3.2 and 3.6 role, path, credential,
// and loopback-only rules strictly in-process with zero child processes.
func EvaluatePolicy(req PolicyRequest) PolicyDecision {
	if req.FailClosed {
		reason := strings.TrimSpace(req.DenyReason)
		if reason == "" {
			reason = "worktree grant verification failed (fail closed)"
		}
		return denyDecision(reason)
	}

	// Non-FlightDeck session: no grant and no FLIGHTDECK_ROLE.
	if strings.TrimSpace(req.Role) == "" {
		return allowDecision()
	}

	act := NormaliseToolCall(req.ToolName, req.Args)
	home := resolveHomeDir(req.HomeDir)

	switch act.Kind {
	case ActionFileRead:
		return evalFileRead(req, act, home)
	case ActionFileWrite:
		return evalFileWrite(req, act, home)
	case ActionShellExec:
		return evalShellExec(req, act, home)
	case ActionSwarmSpawn:
		return evalSwarmSpawn(req, act)
	default:
		return allowDecision()
	}
}

func resolveHomeDir(explicit string) string {
	if h := strings.TrimSpace(explicit); h != "" {
		return h
	}
	if h, err := os.UserHomeDir(); err == nil && h != "" {
		return h
	}
	return ""
}

func evalFileRead(req PolicyRequest, act ToolAction, home string) PolicyDecision {
	for _, p := range act.Paths {
		if isDeniedCredentialPath(p, req, home, true) {
			return denyDecision(fmt.Sprintf("credential path %q is denied for all roles", p))
		}
	}
	return allowDecision()
}

func evalFileWrite(req PolicyRequest, act ToolAction, home string) PolicyDecision {
	for _, p := range act.Paths {
		if isDeniedCredentialPath(p, req, home, false) {
			return denyDecision(fmt.Sprintf("credential path %q is denied for all roles", p))
		}
	}

	switch req.Role {
	case RolePM, RoleCritic, RoleCTO:
		for _, p := range act.Paths {
			if isWithinWritableTempArea(p, req, home) {
				continue
			}
			return denyDecision(fmt.Sprintf("role %q cannot write %q (repo writes are denied)", req.Role, p))
		}
		return allowDecision()

	case RoleCoS:
		for _, p := range act.Paths {
			if isWithinWritableTempArea(p, req, home) {
				continue
			}
			return denyDecision(fmt.Sprintf("role %q cannot write %q (CoS is read-only on repo)", req.Role, p))
		}
		return allowDecision()

	case RoleBuilder:
		if req.Grant == nil {
			return denyDecision("builder write requires a valid worktree grant")
		}
		for _, p := range act.Paths {
			if isWithinScratchDir(p, req, home) {
				continue
			}
			if err := checkBuilderWritePath(p, req, home); err != nil {
				return denyDecision(err.Error())
			}
		}
		return allowDecision()

	default:
		return denyDecision(fmt.Sprintf("unknown role %q cannot write", req.Role))
	}
}

func evalSwarmSpawn(req PolicyRequest, act ToolAction) PolicyDecision {
	name := strings.TrimSpace(act.SpawnName)
	switch req.Role {
	case RolePM, RoleCritic, RoleBuilder:
		return denyDecision(fmt.Sprintf("role %q is not permitted to spawn swarm workers", req.Role))
	case RoleCoS:
		if isCTOName(name) {
			return allowDecision()
		}
		return denyDecision(fmt.Sprintf("role %q may only spawn cto or cto-<n> (got %q)", req.Role, name))
	case RoleCTO:
		if strings.HasPrefix(name, "builder-") || strings.HasSuffix(name, "-builder") ||
			strings.HasPrefix(name, "critic-") || name == "qa-builder" {
			return allowDecision()
		}
		return denyDecision(fmt.Sprintf("role %q may only spawn builder-*, *-builder, critic-*, or qa-builder (got %q)", req.Role, name))
	default:
		return denyDecision(fmt.Sprintf("unknown role %q cannot spawn swarm workers", req.Role))
	}
}

func evalShellExec(req PolicyRequest, act ToolAction, home string) PolicyDecision {
	prog, err := LexShell(act.Command)
	if err != nil {
		return denyDecision(fmt.Sprintf("shell command parse failed: %v", err))
	}
	if opaque, reason := prog.HasOpaque(); opaque {
		return denyDecision(fmt.Sprintf("opaque shell construct denied: %s", reason))
	}

	cmds := prog.AllCommands()

	// Universal checks across all FlightDeck roles: credentials + wildcard bind.
	for _, cmd := range cmds {
		if err := checkCommandCredentials(cmd, req, home); err != nil {
			return denyDecision(err.Error())
		}
		if !req.AllowWildcardBind {
			if err := checkWildcardBind(cmd); err != nil {
				return denyDecision(err.Error())
			}
		}
	}

	switch req.Role {
	case RolePM:
		for _, cmd := range cmds {
			if err := checkPMOrCoSShell(cmd, true); err != nil {
				return denyDecision(err.Error())
			}
		}
		return allowDecision()

	case RoleCoS:
		for _, cmd := range cmds {
			if err := checkPMOrCoSShell(cmd, false); err != nil {
				return denyDecision(err.Error())
			}
		}
		return allowDecision()

	case RoleCritic:
		for _, cmd := range cmds {
			if err := checkCriticShell(cmd); err != nil {
				return denyDecision(err.Error())
			}
		}
		return allowDecision()

	case RoleCTO:
		for _, cmd := range cmds {
			if err := checkCTOShell(cmd, req.MergePolicy); err != nil {
				return denyDecision(err.Error())
			}
		}
		return allowDecision()

	case RoleBuilder:
		if req.Grant == nil {
			return denyDecision("builder shell execution requires a valid worktree grant")
		}
		for _, cmd := range cmds {
			if err := checkBuilderShell(cmd, req, home); err != nil {
				return denyDecision(err.Error())
			}
		}
		return allowDecision()

	default:
		return denyDecision(fmt.Sprintf("unknown role %q cannot execute shell commands", req.Role))
	}
}

func checkCommandCredentials(cmd ShellCommand, req PolicyRequest, home string) error {
	isSource := len(cmd.Args) > 0 && (cmd.Args[0] == "." || cmd.Args[0] == "source")
	for _, arg := range cmd.Args {
		if strings.HasPrefix(arg, "-") {
			continue
		}
		if isDeniedCredentialPath(arg, req, home, isSource || !isMutatorCommand(cmd.Args)) {
			return fmt.Errorf("shell command references denied credential path %q", arg)
		}
	}
	for _, redir := range cmd.Redirections {
		if redir.IsDup || redir.Op == "<<" || redir.Op == "<<-" {
			continue
		}
		allowEnvFD := redir.Op == "<"
		if isDeniedCredentialPath(redir.Target, req, home, allowEnvFD) {
			return fmt.Errorf("shell redirection targets denied credential path %q", redir.Target)
		}
	}
	return nil
}

func checkWildcardBind(cmd ShellCommand) error {
	for i, arg := range cmd.Args {
		lower := strings.ToLower(arg)
		if lower == "--host=0.0.0.0" || lower == "--bind=0.0.0.0" || lower == "-h=0.0.0.0" ||
			lower == "--host=::" || lower == "--bind=::" || lower == "--host=[::]" || lower == "--bind=[::]" {
			return fmt.Errorf("wildcard bind %q is denied (loopback-only policy)", arg)
		}
		if (arg == "--host" || arg == "--bind" || arg == "-H") && i+1 < len(cmd.Args) {
			next := cmd.Args[i+1]
			if next == "0.0.0.0" || next == "::" || next == "[::]" {
				return fmt.Errorf("wildcard bind %s %s is denied (loopback-only policy)", arg, next)
			}
		}
		if strings.HasPrefix(lower, "0.0.0.0:") || strings.HasPrefix(lower, "[::]:") {
			return fmt.Errorf("wildcard bind %q is denied (loopback-only policy)", arg)
		}
	}
	return nil
}

// ghArgsFromCommand returns the normalised `gh ...` argument slice when args
// invokes `gh ...`, `bsq gh ...`, or `flightdeck gh ...`.
func ghArgsFromCommand(args []string) ([]string, bool) {
	if len(args) == 0 {
		return nil, false
	}
	bin := filepath.Base(args[0])
	if bin == "gh" {
		return args, true
	}
	if (bin == "bsq" || bin == "flightdeck") && len(args) >= 2 && args[1] == "gh" {
		return args[1:], true
	}
	return nil, false
}

func isGHPRMerge(args []string) bool {
	ghArgs, ok := ghArgsFromCommand(args)
	return ok && len(ghArgs) >= 3 && ghArgs[1] == "pr" && ghArgs[2] == "merge"
}

func checkPMOrCoSShell(cmd ShellCommand, allowGHIssue bool) error {
	if len(cmd.Args) == 0 {
		return nil
	}
	for _, r := range cmd.Redirections {
		if !r.IsDup && r.Op != "<" && r.Op != "<<" && r.Op != "<<-" && r.Target != "/dev/null" {
			return fmt.Errorf("read-only role cannot redirect output to %q", r.Target)
		}
	}
	if ghArgs, ok := ghArgsFromCommand(cmd.Args); ok {
		if len(ghArgs) >= 3 {
			sub, act := ghArgs[1], ghArgs[2]
			if sub == "pr" && (act == "list" || act == "view" || act == "status") {
				return nil
			}
			if allowGHIssue {
				if sub == "issue" && isAllowedPMGHIssueAction(act) {
					return nil
				}
				if sub == "label" && isAllowedPMGHLabelAction(act) {
					return nil
				}
				if sub == "api" && isAllowedPMGHAPICall(ghArgs[2:]) {
					return nil
				}
			}
		}
		return fmt.Errorf("gh subcommand %v is not permitted for this role", ghArgs[1:])
	}
	bin := filepath.Base(cmd.Args[0])
	switch bin {
	case "bsq", "flightdeck", "rex":
		return nil
	case "git":
		sub := gitSubcommand(cmd.Args)
		if sub == "status" || sub == "log" || sub == "diff" {
			return nil
		}
		return fmt.Errorf("git %q is not permitted for this role", sub)
	default:
		return fmt.Errorf("command %q is not permitted for this role", bin)
	}
}

func isAllowedPMGHIssueAction(act string) bool {
	switch act {
	case "list", "view", "status", "create", "edit", "comment",
		"close", "reopen", "lock", "unlock", "pin", "unpin", "develop":
		return true
	default:
		return false
	}
}

func isAllowedPMGHLabelAction(act string) bool {
	switch act {
	case "list", "create", "edit", "clone", "delete":
		return true
	default:
		return false
	}
}

func isAllowedPMGHAPICall(args []string) bool {
	var endpoints []string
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
			switch a {
			case "-X", "--method", "-f", "--field", "-F", "--raw-field",
				"-H", "--header", "-q", "--jq", "-t", "--template",
				"--cache", "--hostname", "--input", "-p", "--preview":
				skipNext = true
			}
			continue
		}
		endpoints = append(endpoints, a)
	}
	if len(endpoints) != 1 {
		return false
	}
	return isAllowedPMGHAPIEndpoint(endpoints[0])
}

func isAllowedPMGHAPIEndpoint(raw string) bool {
	ep := strings.TrimSpace(raw)
	if idx := strings.IndexByte(ep, '?'); idx >= 0 {
		ep = ep[:idx]
	}
	ep = strings.Trim(ep, "/")
	if ep == "" {
		return false
	}
	parts := strings.Split(ep, "/")
	if len(parts) < 4 || parts[0] != "repos" {
		return false
	}
	for _, seg := range parts {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	switch parts[3] {
	case "milestones", "issues", "labels":
		return true
	default:
		return false
	}
}

func checkCriticShell(cmd ShellCommand) error {
	if len(cmd.Args) == 0 {
		return nil
	}
	for _, r := range cmd.Redirections {
		if !r.IsDup && r.Op != "<" && r.Op != "<<" && r.Op != "<<-" && r.Target != "/dev/null" {
			return fmt.Errorf("critic cannot redirect output to %q", r.Target)
		}
	}
	if isMutatorCommand(cmd.Args) {
		return fmt.Errorf("critic cannot run mutator command %q", cmd.Args[0])
	}
	if isGHPRMerge(cmd.Args) {
		return fmt.Errorf("critic cannot run gh pr merge")
	}
	bin := filepath.Base(cmd.Args[0])
	if bin == "git" {
		sub := gitSubcommand(cmd.Args)
		switch sub {
		case "status", "log", "diff", "show", "rev-parse", "branch", "ls-files":
			return nil
		default:
			return fmt.Errorf("critic cannot run git %q", sub)
		}
	}
	return nil
}

func checkCTOShell(cmd ShellCommand, mergePolicy MergePolicy) error {
	if len(cmd.Args) == 0 {
		return nil
	}
	bin := filepath.Base(cmd.Args[0])
	if bin == "git" {
		sub := gitSubcommand(cmd.Args)
		if sub == "push" && hasForceFlag(cmd.Args) {
			return fmt.Errorf("cto cannot run git push --force")
		}
		if sub == "reset" && hasArg(cmd.Args, "--hard") {
			return fmt.Errorf("cto cannot run git reset --hard")
		}
	}
	if isGHPRMerge(cmd.Args) {
		if mergePolicy == MergePolicyHumanApproval {
			return fmt.Errorf("cto cannot run gh pr merge when FLIGHTDECK_MERGE_POLICY=human-approval")
		}
	}
	return nil
}

func checkBuilderShell(cmd ShellCommand, req PolicyRequest, home string) error {
	for _, r := range cmd.Redirections {
		if r.IsDup || r.Op == "<" || r.Op == "<<" || r.Op == "<<-" || r.Target == "/dev/null" {
			continue
		}
		if isWithinScratchDir(r.Target, req, home) {
			continue
		}
		if err := checkBuilderWritePath(r.Target, req, home); err != nil {
			return fmt.Errorf("redirection to %q denied: %w", r.Target, err)
		}
	}

	if len(cmd.Args) == 0 {
		return nil
	}

	if isGHPRMerge(cmd.Args) {
		return fmt.Errorf("builder cannot run gh pr merge")
	}
	bin := filepath.Base(cmd.Args[0])
	if bin == "git" {
		sub := gitSubcommand(cmd.Args)
		if sub == "reset" && hasArg(cmd.Args, "--hard") {
			return fmt.Errorf("builder cannot run git reset --hard")
		}
		if sub == "push" {
			if hasForceFlag(cmd.Args) {
				return fmt.Errorf("builder cannot run git push --force")
			}
			if pushesToProtectedBranch(cmd.Args) {
				return fmt.Errorf("builder cannot push directly to main/master")
			}
		}
	}

	if isMutatorCommand(cmd.Args) {
		for _, target := range mutatorTargetPaths(cmd.Args) {
			if isWithinScratchDir(target, req, home) {
				continue
			}
			if err := checkBuilderWritePath(target, req, home); err != nil {
				return fmt.Errorf("mutator %q target %q denied: %w", bin, target, err)
			}
		}
	}

	return nil
}

func isMutatorCommand(args []string) bool {
	if len(args) == 0 {
		return false
	}
	bin := filepath.Base(args[0])
	switch bin {
	case "tee", "mv", "cp", "rm", "chmod", "ln", "dd", "truncate", "touch", "mkdir":
		return true
	case "sed":
		for _, a := range args[1:] {
			if a == "-i" || strings.HasPrefix(a, "-i") || a == "--in-place" || strings.HasPrefix(a, "--in-place=") {
				return true
			}
		}
		return false
	default:
		return false
	}
}

func mutatorTargetPaths(args []string) []string {
	if len(args) <= 1 {
		return nil
	}
	bin := filepath.Base(args[0])
	var paths []string
	skipNext := false
	seenScript := false
	seenChmodMode := false
	seenChmodRef := false
	for _, a := range args[1:] {
		if skipNext {
			skipNext = false
			continue
		}
		if bin == "dd" {
			if strings.HasPrefix(a, "of=") {
				paths = append(paths, strings.TrimPrefix(a, "of="))
			}
			continue
		}
		if (bin == "cp" || bin == "mv" || bin == "ln") && strings.HasPrefix(a, "--target-directory=") {
			if dir := strings.TrimPrefix(a, "--target-directory="); dir != "" {
				paths = append(paths, dir)
			}
			continue
		}
		if (bin == "cp" || bin == "mv" || bin == "ln") && strings.HasPrefix(a, "-t") && len(a) > 2 {
			paths = append(paths, a[2:])
			continue
		}
		if bin == "chmod" && strings.HasPrefix(a, "--reference=") {
			seenChmodRef = true
			continue
		}
		if strings.HasPrefix(a, "-") && a != "-" {
			if bin == "sed" && (a == "-e" || a == "-f") {
				skipNext = true
				seenScript = true
			}
			if bin == "chmod" && a == "--reference" {
				skipNext = true
				seenChmodRef = true
			}
			if bin == "truncate" && (a == "-s" || a == "--size" || a == "-r" || a == "--reference") {
				skipNext = true
			}
			continue
		}
		if bin == "sed" && !seenScript {
			seenScript = true
			continue
		}
		if bin == "chmod" && !seenChmodRef && !seenChmodMode && isChmodMode(a) {
			seenChmodMode = true
			continue
		}
		paths = append(paths, a)
	}
	return paths
}

func isChmodMode(s string) bool {
	if s == "" {
		return false
	}
	// Octal mode: e.g. 755, 0755, 0600
	if len(s) >= 3 && len(s) <= 4 {
		allOctal := true
		for _, r := range s {
			if r < '0' || r > '7' {
				allOctal = false
				break
			}
		}
		if allOctal {
			return true
		}
	}
	// Symbolic mode: e.g. +x, u+x, go-w, a=rx, u+rwX,g+r
	for _, clause := range strings.Split(s, ",") {
		if clause == "" {
			return false
		}
		opIdx := strings.IndexAny(clause, "+-=")
		if opIdx < 0 {
			return false
		}
		who := clause[:opIdx]
		perms := clause[opIdx+1:]
		for _, r := range who {
			if !strings.ContainsRune("ugoa", r) {
				return false
			}
		}
		if perms == "" {
			return false
		}
		for _, r := range perms {
			if !strings.ContainsRune("rwxXstugo", r) {
				return false
			}
		}
	}
	return true
}

func gitSubcommand(args []string) string {
	skipNext := false
	for i := 1; i < len(args); i++ {
		a := args[i]
		if skipNext {
			skipNext = false
			continue
		}
		if a == "-C" || a == "-c" || a == "--git-dir" || a == "--work-tree" {
			skipNext = true
			continue
		}
		if strings.HasPrefix(a, "-") {
			continue
		}
		return a
	}
	return ""
}

func hasArg(args []string, target string) bool {
	for _, a := range args {
		if a == target {
			return true
		}
	}
	return false
}

func hasForceFlag(args []string) bool {
	for _, a := range args {
		if a == "-f" || a == "--force" || a == "--force-with-lease" ||
			strings.HasPrefix(a, "--force=") || strings.HasPrefix(a, "--force-with-lease=") {
			return true
		}
	}
	return false
}

func pushesToProtectedBranch(args []string) bool {
	for _, a := range args[1:] {
		if strings.HasPrefix(a, "-") {
			continue
		}
		// Check refspecs like main, master, HEAD:main, refs/heads/main
		target := a
		if colon := strings.IndexByte(a, ':'); colon >= 0 {
			target = a[colon+1:]
		}
		target = strings.TrimPrefix(target, "refs/heads/")
		if target == "main" || target == "master" {
			return true
		}
	}
	return false
}

func resolveTargetPath(raw, cwd, home string) string {
	p := strings.TrimSpace(raw)
	if p == "" {
		return ""
	}
	if p == "~" && home != "" {
		p = home
	} else if strings.HasPrefix(p, "~/") && home != "" {
		p = filepath.Join(home, p[2:])
	}
	if !filepath.IsAbs(p) {
		base := strings.TrimSpace(cwd)
		if base == "" {
			if wd, err := os.Getwd(); err == nil {
				base = wd
			}
		}
		if base != "" {
			p = filepath.Join(base, p)
		}
	}
	if canonical, err := canonicalisePathOrAncestor(p); err == nil {
		return canonical
	}
	return filepath.Clean(p)
}

func isWithinScratchDir(raw string, req PolicyRequest, home string) bool {
	if strings.TrimSpace(req.ScratchDir) == "" {
		return false
	}
	target := resolveTargetPath(raw, req.Cwd, home)
	scratch := resolveTargetPath(req.ScratchDir, req.Cwd, home)
	return pathWithinRoot(target, scratch)
}

func isWithinWritableTempArea(raw string, req PolicyRequest, home string) bool {
	target := resolveTargetPath(raw, req.Cwd, home)
	if req.ScratchDir != "" {
		if pathWithinRoot(target, resolveTargetPath(req.ScratchDir, req.Cwd, home)) {
			return true
		}
	}
	if req.ArtifactDir != "" {
		if pathWithinRoot(target, resolveTargetPath(req.ArtifactDir, req.Cwd, home)) {
			return true
		}
	}
	return false
}

var protectedControlPlaneGlobs = []string{
	".github/workflows/**",
	".githooks/**",
	".agents/**",
	".claude/**",
	".bsq/**",
	".flightdeck/**",
}

func checkBuilderWritePath(raw string, req PolicyRequest, home string) error {
	target := resolveTargetPath(raw, req.Cwd, home)
	root, err := canonicalisePathOrAncestor(req.Grant.WorktreeRoot)
	if err != nil {
		root = filepath.Clean(req.Grant.WorktreeRoot)
	}
	if !pathWithinRoot(target, root) {
		return fmt.Errorf("path %q (%s) is outside worktree_root %s", raw, target, root)
	}
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return err
	}
	relSlash := filepath.ToSlash(rel)

	for _, prot := range protectedControlPlaneGlobs {
		if matchGlob(prot, relSlash) {
			return fmt.Errorf("path %q matches protected control-plane pattern %q", relSlash, prot)
		}
	}
	for _, orgGlob := range req.OrgForbiddenGlobs {
		if matchGlob(orgGlob, relSlash) {
			return fmt.Errorf("path %q matches org-pack forbidden_globs %q", relSlash, orgGlob)
		}
	}
	for _, denied := range req.Grant.DeniedGlobs {
		if matchGlob(denied, relSlash) {
			return fmt.Errorf("path %q matches denied_globs %q", relSlash, denied)
		}
	}
	for _, locked := range req.AcornLockedGlobs {
		if matchGlob(locked, relSlash) {
			return fmt.Errorf("path %q matches acorn locked_globs %q", relSlash, locked)
		}
	}
	if len(req.Grant.AllowedGlobs) == 0 {
		return fmt.Errorf("path %q not permitted: allowed_globs is empty", relSlash)
	}
	grantAllowed := false
	for _, allowed := range req.Grant.AllowedGlobs {
		if matchGlob(allowed, relSlash) {
			grantAllowed = true
			break
		}
	}
	if !grantAllowed {
		return fmt.Errorf("path %q does not match any allowed_globs", relSlash)
	}
	if req.AcornReadOnlyRepo {
		if len(req.AcornAllowedWriteGlobs) == 0 {
			return fmt.Errorf("path %q denied: acorn read_only_repo is enabled with no allowed_write_globs", relSlash)
		}
		for _, allowed := range req.AcornAllowedWriteGlobs {
			if matchGlob(allowed, relSlash) {
				return nil
			}
		}
		return fmt.Errorf("path %q denied: acorn read_only_repo restricts writes to allowed_write_globs", relSlash)
	}
	if len(req.AcornAllowedWriteGlobs) > 0 {
		for _, allowed := range req.AcornAllowedWriteGlobs {
			if matchGlob(allowed, relSlash) {
				return nil
			}
		}
		return fmt.Errorf("path %q does not match any acorn allowed_write_globs", relSlash)
	}
	return nil
}

func isDeniedCredentialPath(raw string, req PolicyRequest, home string, allowEnvFlightdeck bool) bool {
	if strings.TrimSpace(raw) == "" {
		return false
	}
	target := resolveTargetPath(raw, req.Cwd, home)
	slash := filepath.ToSlash(target)
	base := path.Base(slash)

	// Explicitly allow .env.flightdeck for read/source per RFC-001 Section 3.6.
	if allowEnvFlightdeck && base == ".env.flightdeck" {
		return false
	}

	// Host-scoped credential paths.
	if home != "" {
		canonHome := filepath.ToSlash(resolveTargetPath(home, "", home))
		if pathWithinRoot(slash, canonHome+"/.ssh") ||
			pathWithinRoot(slash, canonHome+"/.aws") ||
			slash == canonHome+"/.config/gh/hosts.yml" ||
			slash == canonHome+"/.netrc" {
			return true
		}
	}
	if strings.HasPrefix(raw, "~/.ssh/") || raw == "~/.ssh" ||
		strings.HasPrefix(raw, "~/.aws/") || raw == "~/.aws" ||
		raw == "~/.config/gh/hosts.yml" || raw == "~/.netrc" {
		return true
	}

	// Configured GrantKeyPath and $XDG_STATE_HOME/flightdeck/grant.key.
	if req.GrantKeyPath != "" {
		if target == resolveTargetPath(req.GrantKeyPath, req.Cwd, home) {
			return true
		}
	}
	if req.XDGStateHome != "" {
		for _, app := range []string{"bsq", "flightdeck"} {
			xdgKey := resolveTargetPath(filepath.Join(req.XDGStateHome, app, "grant.key"), req.Cwd, home)
			if target == xdgKey {
				return true
			}
		}
	} else if home != "" {
		for _, app := range []string{"bsq", "flightdeck"} {
			defaultKey := resolveTargetPath(filepath.Join(home, ".local", "state", app, "grant.key"), req.Cwd, home)
			if target == defaultKey {
				return true
			}
		}
	}

	// Secret extensions & .env* files.
	if strings.HasSuffix(base, ".pem") || strings.HasSuffix(base, ".key") {
		return true
	}
	if strings.HasPrefix(base, ".env") {
		return true
	}
	return false
}

// matchGlob matches a slash-separated path against a glob pattern supporting '**'.
func matchGlob(pattern, relPath string) bool {
	p := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(pattern)), "./")
	s := strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(relPath)), "./")
	if p == "" {
		return false
	}
	pSegs := strings.Split(p, "/")
	sSegs := strings.Split(s, "/")
	return matchSegments(pSegs, sSegs)
}

func matchSegments(pSegs, sSegs []string) bool {
	if len(pSegs) == 0 {
		return len(sSegs) == 0
	}
	if pSegs[0] == "**" {
		// Collapse consecutive ** segments.
		for len(pSegs) > 1 && pSegs[1] == "**" {
			pSegs = pSegs[1:]
		}
		if len(pSegs) == 1 {
			return true
		}
		for i := 0; i <= len(sSegs); i++ {
			if matchSegments(pSegs[1:], sSegs[i:]) {
				return true
			}
		}
		return false
	}
	if len(sSegs) == 0 {
		return false
	}
	matched, err := path.Match(pSegs[0], sSegs[0])
	if err != nil || !matched {
		return false
	}
	return matchSegments(pSegs[1:], sSegs[1:])
}

func formatReasonWithPrefix(reason string) string {
	r := strings.TrimSpace(reason)
	if r == "" {
		return "[FlightDeck] action denied by policy"
	}
	if strings.HasPrefix(r, "[FlightDeck]") {
		return r
	}
	return "[FlightDeck] " + r
}

// FormatAgyPreToolUseOutput formats a PolicyDecision for Antigravity's PreToolUse hook.
// Allow -> "{}\n"; Deny -> {"decision":"deny","reason":"[FlightDeck] ..."} with static fallback.
func FormatAgyPreToolUseOutput(d PolicyDecision) []byte {
	if d.Allowed {
		return []byte("{}\n")
	}
	out := struct {
		Decision string `json:"decision"`
		Reason   string `json:"reason"`
	}{
		Decision: "deny",
		Reason:   formatReasonWithPrefix(d.Reason),
	}
	b, err := json.Marshal(out)
	if err != nil {
		return []byte("{\"decision\":\"deny\",\"reason\":\"[FlightDeck] internal serialisation error\"}\n")
	}
	return append(b, '\n')
}

// FormatClaudePreToolUseOutput formats a PolicyDecision for Claude Code's PreToolUse hook.
// Allow with empty updatedCommand -> empty slice (canonical zero-opinion allow).
// Allow with non-empty updatedCommand -> hookSpecificOutput with updatedInput.
// Deny -> hookSpecificOutput with permissionDecision: "deny".
func FormatClaudePreToolUseOutput(d PolicyDecision, updatedCommand string) []byte {
	if d.Allowed {
		if strings.TrimSpace(updatedCommand) == "" {
			return nil
		}
		out := map[string]any{
			"hookSpecificOutput": map[string]any{
				"hookEventName":      "PreToolUse",
				"permissionDecision": "allow",
				"updatedInput": map[string]any{
					"command": updatedCommand,
				},
			},
		}
		b, err := json.Marshal(out)
		if err != nil {
			return nil
		}
		return append(b, '\n')
	}

	out := map[string]any{
		"hookSpecificOutput": map[string]any{
			"hookEventName":            "PreToolUse",
			"permissionDecision":       "deny",
			"permissionDecisionReason": formatReasonWithPrefix(d.Reason),
		},
	}
	b, err := json.Marshal(out)
	if err != nil {
		return []byte("{\"hookSpecificOutput\":{\"hookEventName\":\"PreToolUse\",\"permissionDecision\":\"deny\",\"permissionDecisionReason\":\"[FlightDeck] internal serialisation error\"}}\n")
	}
	return append(b, '\n')
}
