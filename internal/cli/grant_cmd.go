package cli

import (
	"encoding/json"
	"flag"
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
	if stdout == nil {
		stdout = os.Stdout
	}
	if stderr == nil {
		stderr = os.Stderr
	}
	if len(args) == 0 {
		grantUsage(stderr)
		return 2
	}

	sub := args[0]
	rest := args[1:]

	switch sub {
	case "init-key":
		fs := flag.NewFlagSet("grant init-key", flag.ContinueOnError)
		fs.SetOutput(stderr)
		keyFlag := fs.String("key", "", "override grant signing key path")
		workdirFlag := fs.String("workdir", ".", "working directory for bsq.env config resolution")
		if err := fs.Parse(rest); err != nil {
			return 2
		}

		keyPath := policy.ResolveGrantKeyPath(strings.TrimSpace(*keyFlag), strings.TrimSpace(*workdirFlag), os.Getenv)
		if _, err := policy.LoadOrCreateGrantKey(keyPath); err != nil {
			fmt.Fprintf(stderr, "bsq grant init-key: %v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "Grant key ready: %s\n", keyPath)
		return 0

	case "issue":
		fs := flag.NewFlagSet("grant issue", flag.ContinueOnError)
		fs.SetOutput(stderr)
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
		if err := fs.Parse(rest); err != nil {
			return 2
		}

		worktree := strings.TrimSpace(*worktreeFlag)
		role := strings.TrimSpace(*roleFlag)
		taskID := strings.TrimSpace(*taskFlag)
		agentID := strings.TrimSpace(*agentFlag)
		allowedGlobs := splitCSVList(*allowFlag)
		deniedGlobs := splitCSVList(*denyFlag)
		var specDigest string

		if specPath := strings.TrimSpace(*specFlag); specPath != "" {
			s, err := spec.Load(specPath)
			if err != nil {
				fmt.Fprintf(stderr, "bsq grant issue: %v\n", err)
				return 1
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

		keyPath := policy.ResolveGrantKeyPath(strings.TrimSpace(*keyFlag), worktree, os.Getenv)
		key, err := policy.LoadOrCreateGrantKey(keyPath)
		if err != nil {
			fmt.Fprintf(stderr, "bsq grant issue: %v\n", err)
			return 1
		}

		grant := policy.WorktreeGrant{
			Version:      1,
			RunID:        runID,
			Session:      session,
			Role:         role,
			TaskID:       taskID,
			AgentID:      agentID,
			CriticID:     strings.TrimSpace(*criticFlag),
			SpecDigest:   specDigest,
			AllowedGlobs: nonNilSlice(allowedGlobs),
			DeniedGlobs:  nonNilSlice(deniedGlobs),
			IssuedAt:     now.Format(time.RFC3339),
			ExpiresAt:    now.Add(*ttlFlag).Format(time.RFC3339),
		}
		grantPath, err := policy.WriteWorktreeGrant(worktree, grant, key)
		if err != nil {
			fmt.Fprintf(stderr, "bsq grant issue: %v\n", err)
			return 1
		}
		fmt.Fprintf(stdout, "Issued grant: %s (role=%s task=%s agent=%s)\n", grantPath, role, taskID, agentID)
		return 0

	case "verify":
		fs := flag.NewFlagSet("grant verify", flag.ContinueOnError)
		fs.SetOutput(stderr)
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

		worktreeDir := filepath.Dir(filepath.Dir(grantPath))
		keyPath := policy.ResolveGrantKeyPath(strings.TrimSpace(*keyFlag), worktreeDir, os.Getenv)
		key, err := os.ReadFile(keyPath)
		if err != nil {
			return emitGrantVerifyResult(stdout, stderr, *jsonOut, grantPath, &grant, fmt.Errorf("read grant key %s: %w", keyPath, err))
		}

		canonicalCwd, err := canonicaliseGrantCwd(searchDir)
		if err != nil {
			return emitGrantVerifyResult(stdout, stderr, *jsonOut, grantPath, &grant, fmt.Errorf("canonicalise cwd %q: %w", searchDir, err))
		}

		if err := policy.VerifyWorktreeGrant(grant, canonicalCwd, key, time.Now().UTC()); err != nil {
			return emitGrantVerifyResult(stdout, stderr, *jsonOut, grantPath, &grant, err)
		}
		return emitGrantVerifyResult(stdout, stderr, *jsonOut, grantPath, &grant, nil)

	case "show":
		fs := flag.NewFlagSet("grant show", flag.ContinueOnError)
		fs.SetOutput(stderr)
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
			fmt.Fprintf(stderr, "bsq grant show: %v\n", err)
			return 1
		}
		if *jsonOut {
			return writeJSON(stdout, stderr, "bsq grant show", grant)
		}
		fmt.Fprintf(stdout, "Grant: %s\nRole: %s\nTask: %s\nAgent: %s\nSession: %s\nRun: %s\nWorktree: %s\nAllowed: %s\nDenied: %s\nExpires: %s\n",
			grantPath, grant.Role, grant.TaskID, grant.AgentID, grant.Session, grant.RunID,
			grant.WorktreeRoot, strings.Join(grant.AllowedGlobs, ","), strings.Join(grant.DeniedGlobs, ","), grant.ExpiresAt)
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
			trimmed := strings.TrimSpace(item)
			if trimmed == "" {
				continue
			}
			if _, ok := seen[trimmed]; ok {
				continue
			}
			seen[trimmed] = struct{}{}
			out = append(out, trimmed)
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
		}{
			Valid:     verifyErr == nil,
			GrantPath: grantPath,
			Grant:     grant,
		}
		if verifyErr != nil {
			payload.Error = verifyErr.Error()
		}
		code := writeJSON(stdout, stderr, "bsq grant verify", payload)
		if code != 0 {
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
