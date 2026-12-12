package cli

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"github.com/gofastercloud/bordersquirrel/internal/policy"
	"github.com/gofastercloud/bordersquirrel/internal/spec"
)

const defaultGrantTTL = 4 * time.Hour

func grantUsage(w io.Writer) {
	fmt.Fprintln(w, `Usage: bsq grant <subcommand> [flags]

Subcommands:
  init-key  Initialise or verify the host-scoped HMAC signing key (--key <path>, --workdir <dir>)
  issue     Sign and write .bsq/worktree-grant.json (--worktree <dir> --role <builder|critic|cto> --task <id> --agent <id>)
  verify    Verify a signed worktree grant (--worktree <dir>, --cwd <dir>, --key <path>, --json)
  show      Display a worktree grant manifest (--worktree <dir>, --json)`)
}

func runGrantCmd(args []string, stdout, stderr io.Writer) int {
	stdout, stderr = defaultStdio(stdout, stderr)
	if len(args) == 0 {
		grantUsage(stderr)
		return 2
	}
	sub, rest := args[0], args[1:]

	switch sub {
	case "init-key":
		fs := newFlagSet("grant init-key", stderr)
		keyFlag := fs.String("key", "", "override grant signing key path")
		workdirFlag := fs.String("workdir", ".", "working directory for bsq.env config resolution")
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		keyPath := policy.ResolveGrantKeyPath(strings.TrimSpace(*keyFlag), strings.TrimSpace(*workdirFlag), os.Getenv)
		if _, err := policy.LoadOrCreateGrantKey(keyPath); err != nil {
			return errExit(stderr, "bsq grant init-key", err)
		}
		fmt.Fprintf(stdout, "Grant key ready: %s\n", keyPath)
		return 0

	case "issue":
		fs := newFlagSet("grant issue", stderr)
		worktreeFlag := fs.String("worktree", "", "target worktree root directory (required)")
		roleFlag := fs.String("role", "", "agent role: builder, critic, or cto (required)")
		taskFlag := fs.String("task", "", "task ID (required)")
		agentFlag := fs.String("agent", "", "agent ID (required)")
		runFlag := fs.String("run", "", "run ID (defaults to BSQ_RUN_ID or generated ID)")
		sessionFlag := fs.String("session", bsq.ResolveSessionEnv(os.Getenv), "BorderSquirrel session name")
		criticFlag := fs.String("critic", "", "optional critic ID")
		allowFlag := fs.String("allow", "", "comma-separated allowed file globs")
		denyFlag := fs.String("deny", "", "comma-separated denied file globs")
		specFlag := fs.String("spec", "", "path to .bsq/spec.json contract to bind into the grant")
		ttlFlag := fs.Duration("ttl", defaultGrantTTL, "grant validity duration")
		keyFlag := fs.String("key", "", "override grant signing key path")
		versionFlag := fs.Int("version", 0, "grant schema version (1 or 2; defaults to 2 when v2 flags are set)")
		subFlag := fs.String("sub", "", "v2 human principal (RFC 8693 sub)")
		audFlag := fs.String("aud", "", "v2 comma-separated target audience/resources (RFC 8707 aud)")
		allowedToolsFlag := fs.String("allowed-tools", "", "v2 comma-separated allowed tool names/globs")
		allowedMCPToolsFlag := fs.String("allowed-mcp-tools", "", "v2 comma-separated allowed MCP tool names/globs")
		allowedBinariesFlag := fs.String("allowed-binaries", "", "v2 comma-separated allowed shell binaries")
		networkPolicyFlag := fs.String("network-policy", "", "v2 network policy: none, loopback, or allowlist")
		egressAllowlistFlag := fs.String("egress-allowlist", "", "v2 comma-separated host:port egress allowlist")
		syscallProfileFlag := fs.String("syscall-profile", "", "v2 syscall profile: strict, builder, or network")
		if err := fs.Parse(rest); err != nil {
			return 2
		}

		worktree, role, taskID, agentID := strings.TrimSpace(*worktreeFlag), strings.TrimSpace(*roleFlag), strings.TrimSpace(*taskFlag), strings.TrimSpace(*agentFlag)
		allowedGlobs, deniedGlobs := splitCSVList(*allowFlag), splitCSVList(*denyFlag)
		var specDigest string
		if specPath := strings.TrimSpace(*specFlag); specPath != "" {
			s, err := spec.Load(specPath)
			if err != nil {
				return errExit(stderr, "bsq grant issue", err)
			}
			report := spec.Validate(s, spec.ValidateOptions{})
			if !report.Valid {
				fmt.Fprintf(stderr, "bsq grant issue: spec %s failed validation (%d blocking finding(s))\n", specPath, len(report.Blocking))
				return 1
			}
			if taskID == "" {
				taskID = strings.TrimSpace(s.TaskID)
			}
			allowedGlobs = mergeUniqueGlobs(allowedGlobs, s.OwnedGlobs)
			deniedGlobs = mergeUniqueGlobs(deniedGlobs, s.DeniedGlobs)
			specDigest = report.Digest
		}

		if worktree == "" || role == "" || taskID == "" || agentID == "" {
			fmt.Fprintln(stderr, "bsq grant issue: --worktree, --role, --task (or --spec), and --agent are required")
			return 2
		}
		switch role {
		case policy.RoleBuilder, policy.RoleCritic, policy.RoleCTO:
		default:
			fmt.Fprintf(stderr, "bsq grant issue: invalid role %q (want builder, critic, or cto)\n", role)
			return 2
		}
		if *ttlFlag <= 0 {
			fmt.Fprintln(stderr, "bsq grant issue: --ttl must be > 0")
			return 2
		}

		now := time.Now().UTC()
		runID := strings.TrimSpace(*runFlag)
		if runID == "" {
			runID = bsq.LookupEnv(nil, "BSQ_RUN_ID")
		}
		if runID == "" {
			runID = "run-" + strconv.FormatInt(now.UnixNano(), 10)
		}
		session := strings.TrimSpace(*sessionFlag)
		if session == "" {
			session = "default"
		}

		key, err := policy.LoadOrCreateGrantKey(policy.ResolveGrantKeyPath(strings.TrimSpace(*keyFlag), worktree, os.Getenv))
		if err != nil {
			return errExit(stderr, "bsq grant issue", err)
		}
		audList := splitCSVList(*audFlag)
		allowedTools := splitCSVList(*allowedToolsFlag)
		allowedMCPTools := splitCSVList(*allowedMCPToolsFlag)
		allowedBinaries := splitCSVList(*allowedBinariesFlag)
		egressAllowlist := splitCSVList(*egressAllowlistFlag)
		subVal := strings.TrimSpace(*subFlag)
		netPol := strings.TrimSpace(*networkPolicyFlag)
		sysProf := strings.TrimSpace(*syscallProfileFlag)
		ver := *versionFlag
		if ver == 0 {
			if subVal != "" || len(audList) > 0 || len(allowedTools) > 0 || len(allowedMCPTools) > 0 ||
				len(allowedBinaries) > 0 || netPol != "" || len(egressAllowlist) > 0 || sysProf != "" {
				ver = policy.WorktreeGrantVersion2
			} else {
				ver = policy.WorktreeGrantVersion
			}
		}
		g := policy.WorktreeGrant{
			Version: ver, RunID: runID, Session: session, Role: role, TaskID: taskID, AgentID: agentID,
			CriticID: strings.TrimSpace(*criticFlag), SpecDigest: specDigest,
			AllowedGlobs: nonNilSlice(allowedGlobs), DeniedGlobs: nonNilSlice(deniedGlobs),
			IssuedAt: now.Format(time.RFC3339), ExpiresAt: now.Add(*ttlFlag).Format(time.RFC3339),
			Sub: subVal, Aud: audList, AllowedTools: allowedTools, AllowedMCPTools: allowedMCPTools,
			AllowedBinaries: allowedBinaries, NetworkPolicy: netPol, EgressAllowlist: egressAllowlist,
			SyscallProfile: sysProf,
		}
		if ver == policy.WorktreeGrantVersion2 {
			g = policy.NormaliseGrantV2Defaults(g)
		}
		grantPath, err := policy.WriteWorktreeGrant(worktree, g, key)
		if err != nil {
			return errExit(stderr, "bsq grant issue", err)
		}
		fmt.Fprintf(stdout, "Issued grant: %s (role=%s task=%s agent=%s)\n", grantPath, role, taskID, agentID)
		return 0

	case "verify":
		fs := newFlagSet("grant verify", stderr)
		worktreeFlag := fs.String("worktree", "", "worktree directory to inspect")
		cwdFlag := fs.String("cwd", "", "working directory to verify against grant worktree_root")
		keyFlag := fs.String("key", "", "override grant signing key path")
		jsonOut := fs.Bool("json", false, "output verification result as JSON")
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		searchDir := strings.TrimSpace(*cwdFlag)
		if searchDir == "" {
			searchDir = strings.TrimSpace(*worktreeFlag)
		}
		if searchDir == "" {
			searchDir = "."
		}
		grantPath, ok := policy.FindWorktreeGrant(searchDir)
		if !ok {
			return emitGrantVerifyResult(stdout, stderr, *jsonOut, "", nil, fmt.Errorf("no %s found from %q", policy.WorktreeGrantRelPath, searchDir))
		}
		grant, err := readGrantFile(grantPath)
		if err != nil {
			return emitGrantVerifyResult(stdout, stderr, *jsonOut, grantPath, nil, err)
		}
		keyPath := policy.ResolveGrantKeyPath(strings.TrimSpace(*keyFlag), filepath.Dir(filepath.Dir(grantPath)), os.Getenv)
		key, err := os.ReadFile(keyPath)
		if err != nil {
			return emitGrantVerifyResult(stdout, stderr, *jsonOut, grantPath, &grant, fmt.Errorf("read grant key %s: %w", keyPath, err))
		}
		canonicalCwd, err := canonicaliseGrantCwd(searchDir)
		if err != nil {
			return emitGrantVerifyResult(stdout, stderr, *jsonOut, grantPath, &grant, fmt.Errorf("canonicalise cwd %q: %w", searchDir, err))
		}
		return emitGrantVerifyResult(stdout, stderr, *jsonOut, grantPath, &grant, policy.VerifyWorktreeGrant(grant, canonicalCwd, key, time.Now().UTC()))

	case "show":
		fs := newFlagSet("grant show", stderr)
		worktreeFlag := fs.String("worktree", ".", "worktree directory to inspect")
		jsonOut := fs.Bool("json", false, "output grant manifest as JSON")
		if err := fs.Parse(rest); err != nil {
			return 2
		}
		searchDir := strings.TrimSpace(*worktreeFlag)
		if searchDir == "" {
			searchDir = "."
		}
		grantPath, ok := policy.FindWorktreeGrant(searchDir)
		if !ok {
			fmt.Fprintf(stderr, "bsq grant show: no %s found from %q\n", policy.WorktreeGrantRelPath, searchDir)
			return 1
		}
		grant, err := readGrantFile(grantPath)
		if err != nil {
			return errExit(stderr, "bsq grant show", err)
		}
		if *jsonOut {
			return writeJSON(stdout, stderr, "bsq grant show", grant)
		}
		fmt.Fprintf(stdout, "Grant: %s\nVersion: %d\nRole: %s\nTask: %s\nAgent: %s\nSession: %s\nRun: %s\nWorktree: %s\nAllowed: %s\nDenied: %s\nExpires: %s\n",
			grantPath, grant.Version, grant.Role, grant.TaskID, grant.AgentID, grant.Session, grant.RunID,
			grant.WorktreeRoot, strings.Join(grant.AllowedGlobs, ","), strings.Join(grant.DeniedGlobs, ","), grant.ExpiresAt)
		if grant.Version >= policy.WorktreeGrantVersion2 {
			fmt.Fprintf(stdout, "NetworkPolicy: %s\nSyscallProfile: %s\n", grant.NetworkPolicy, grant.SyscallProfile)
		}
		return 0

	case "-h", "--help", "help":
		grantUsage(stderr)
		return 0

	default:
		fmt.Fprintf(stderr, "unknown grant subcommand %q\n", sub)
		grantUsage(stderr)
		return 2
	}
}

func nonNilSlice(in []string) []string {
	if in == nil {
		return []string{}
	}
	return in
}

func mergeUniqueGlobs(base, extra []string) []string {
	seen := make(map[string]struct{}, len(base)+len(extra))
	out := make([]string, 0, len(base)+len(extra))
	for _, list := range [][]string{base, extra} {
		for _, item := range list {
			if trimmed := strings.TrimSpace(item); trimmed != "" {
				if _, ok := seen[trimmed]; !ok {
					seen[trimmed] = struct{}{}
					out = append(out, trimmed)
				}
			}
		}
	}
	return out
}

func readGrantFile(path string) (policy.WorktreeGrant, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return policy.WorktreeGrant{}, fmt.Errorf("read grant %s: %w", path, err)
	}
	var grant policy.WorktreeGrant
	if err := json.Unmarshal(raw, &grant); err != nil {
		return policy.WorktreeGrant{}, fmt.Errorf("parse grant %s: %w", path, err)
	}
	return grant, nil
}

func canonicaliseGrantCwd(dir string) (string, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	return filepath.Clean(resolved), nil
}

func emitGrantVerifyResult(stdout, stderr io.Writer, jsonOut bool, grantPath string, grant *policy.WorktreeGrant, verifyErr error) int {
	if jsonOut {
		payload := struct {
			Valid     bool                  `json:"valid"`
			GrantPath string                `json:"grant_path,omitempty"`
			Grant     *policy.WorktreeGrant `json:"grant,omitempty"`
			Error     string                `json:"error,omitempty"`
		}{Valid: verifyErr == nil, GrantPath: grantPath, Grant: grant}
		if verifyErr != nil {
			payload.Error = verifyErr.Error()
		}
		if code := writeJSON(stdout, stderr, "bsq grant verify", payload); code != 0 {
			return code
		}
		if verifyErr != nil {
			return 1
		}
		return 0
	}
	if verifyErr != nil {
		fmt.Fprintf(stderr, "bsq grant verify: INVALID: %v\n", verifyErr)
		return 1
	}
	fmt.Fprintf(stdout, "Grant valid: %s (role=%s task=%s agent=%s expires=%s)\n",
		grantPath, grant.Role, grant.TaskID, grant.AgentID, grant.ExpiresAt)
	return 0
}
