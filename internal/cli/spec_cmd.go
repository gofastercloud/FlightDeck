package cli

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/bsq"
	"github.com/gofastercloud/bordersquirrel/internal/policy"
	"github.com/gofastercloud/bordersquirrel/internal/spec"
)

func specUsage(w io.Writer) {
	fmt.Fprintln(w, `Usage: bsq spec <subcommand> [flags]

Subcommands:
  init         Generate and validate .bsq/spec.json from flags
  check        Validate a spec file against structural rules
  validate     Alias for check
  show         Display a spec contract in human-readable or JSON form
  digest       Compute and print the canonical SHA-256 digest of a spec file
  verify-diff  Check changed files against a spec contract's owned and denied globs`)
}

func runSpecCmd(args []string, stdout, stderr io.Writer) int {
	stdout, stderr = defaultStdio(stdout, stderr)
	if len(args) == 0 {
		specUsage(stderr)
		return 2
	}
	sub, rest := args[0], args[1:]
	switch sub {
	case "init":
		return runSpecInitCmd(rest, stdout, stderr)
	case "check", "validate":
		return runSpecCheckCmd(sub, rest, stdout, stderr)
	case "show":
		return runSpecShowCmd(rest, stdout, stderr)
	case "digest":
		return runSpecDigestCmd(rest, stdout, stderr)
	case "verify-diff":
		return runSpecVerifyDiffCmd(rest, stdout, stderr)
	case "-h", "--help", "help":
		specUsage(stderr)
		return 0
	default:
		fmt.Fprintf(stderr, "unknown spec subcommand %q\n", sub)
		specUsage(stderr)
		return 2
	}
}

func runSpecInitCmd(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("spec init", stderr)
	outFlag := fs.String("out", spec.DefaultRelPath, "output path for spec JSON")
	taskFlag := fs.String("task", "", "task identifier")
	goalFlag := fs.String("goal", "", "task goal")
	strictFlag := fs.Bool("strict", false, "treat advisory findings as blocking")
	jsonOut := fs.Bool("json", false, "output spec and validation report as JSON")
	noGrantFlag := fs.Bool("no-grant", false, "skip auto-issuing signed .bsq/worktree-grant.json")
	grantKeyFlag := fs.String("grant-key", "", "override grant signing key path for auto-issued grant")

	var ownFlags, denyFlags, nonGoalFlags, verifyFlags, ifaceFlags stringSliceFlag
	fs.Var(&ownFlags, "own", "owned file glob (repeatable)")
	fs.Var(&denyFlags, "deny", "denied file glob (repeatable)")
	fs.Var(&nonGoalFlags, "non-goal", "explicit non-goal (repeatable)")
	fs.Var(&verifyFlags, "verify", "verification command (repeatable)")
	fs.Var(&ifaceFlags, "interface", "interface contract <name>:<sig> or <name>|<target>|<sig> (repeatable)")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	var ifaces []spec.InterfaceContract
	for _, raw := range ifaceFlags {
		ic, ok := spec.ParseInterfaceFlag(raw)
		if !ok {
			fmt.Fprintf(stderr, "bsq spec init: invalid --interface %q (want <name>:<signature>)\n", raw)
			return 2
		}
		ifaces = append(ifaces, ic)
	}

	s, report := spec.Init(spec.InitOptions{
		TaskID: *taskFlag, Goal: *goalFlag, OwnedGlobs: ownFlags,
		DeniedGlobs: denyFlags, Interfaces: ifaces, NonGoals: nonGoalFlags, VerifyCommands: verifyFlags,
	})
	if *strictFlag {
		report = spec.Validate(s, spec.ValidateOptions{Strict: true})
		s.Ambiguities = append([]spec.Finding(nil), report.Findings...)
	}

	outPath := strings.TrimSpace(*outFlag)
	if outPath == "" {
		outPath = spec.DefaultRelPath
	}
	if err := spec.Write(outPath, s); err != nil {
		fmt.Fprintf(stderr, "bsq spec init: %v\n", err)
		return 2
	}

	if report.Valid && !*noGrantFlag {
		if err := autoIssueSpecGrant(outPath, s, report.Digest, strings.TrimSpace(*grantKeyFlag)); err != nil {
			fmt.Fprintf(stderr, "bsq spec init: auto-issue grant: %v\n", err)
			return 2
		}
	}

	if *jsonOut {
		payload := struct {
			Path   string                `json:"path"`
			Spec   *spec.Spec            `json:"spec"`
			Report spec.ValidationReport `json:"report"`
		}{Path: outPath, Spec: s, Report: report}
		if code := writeJSON(stdout, stderr, "bsq spec init", payload); code != 0 {
			return code
		}
	} else {
		fmt.Fprintf(stdout, "Wrote spec: %s (task=%s digest=%s valid=%v)\n", outPath, s.TaskID, s.Digest, report.Valid)
		printValidationFindings(stderr, report)
	}
	if !report.Valid {
		return 1
	}
	return 0
}

func autoIssueSpecGrant(specOutPath string, s *spec.Spec, digest, explicitKeyPath string) error {
	specDir := filepath.Dir(specOutPath)
	worktreeRoot := specDir
	if filepath.Base(specDir) == ".bsq" {
		worktreeRoot = filepath.Dir(specDir)
	}
	if worktreeRoot == "" {
		worktreeRoot = "."
	}
	keyPath := policy.ResolveGrantKeyPath(explicitKeyPath, worktreeRoot, os.Getenv)
	key, err := policy.LoadOrCreateGrantKey(keyPath)
	if err != nil {
		return err
	}
	now := time.Now().UTC()
	runID := bsq.LookupEnv(nil, "BSQ_RUN_ID")
	if runID == "" {
		runID = "run-" + strconv.FormatInt(now.UnixNano(), 10)
	}
	sessionName := bsq.ResolveSessionEnv(os.Getenv)
	if sessionName == "" {
		sessionName = "default"
	}
	g := policy.NormaliseGrantV2Defaults(policy.WorktreeGrant{
		Version:      policy.WorktreeGrantVersion2,
		RunID:        runID,
		Session:      sessionName,
		Role:         policy.RoleBuilder,
		TaskID:       s.TaskID,
		AgentID:      "spec-handoff",
		SpecDigest:   digest,
		Aud:          []string{worktreeRoot},
		AllowedGlobs: nonNilSlice(s.OwnedGlobs),
		DeniedGlobs:  nonNilSlice(s.DeniedGlobs),
		IssuedAt:     now.Format(time.RFC3339),
		ExpiresAt:    now.Add(defaultGrantTTL).Format(time.RFC3339),
	})
	_, err = policy.WriteWorktreeGrant(worktreeRoot, g, key)
	return err
}

func runSpecCheckCmd(sub string, args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("spec "+sub, stderr)
	strictFlag := fs.Bool("strict", false, "promote advisory findings to blocking")
	jsonOut := fs.Bool("json", false, "output validation report as JSON")
	path, s, code := loadSpecFromFlags(fs, args, stderr, "bsq spec "+sub)
	if code != 0 {
		return code
	}

	report := spec.Validate(s, spec.ValidateOptions{Strict: *strictFlag})
	if *jsonOut {
		if code := writeJSON(stdout, stderr, "bsq spec "+sub, report); code != 0 {
			return code
		}
	} else if report.Valid {
		fmt.Fprintf(stdout, "Spec valid: %s (task=%s digest=%s advisories=%d)\n", path, s.TaskID, report.Digest, len(report.Advisory))
		printValidationFindings(stderr, report)
	} else {
		fmt.Fprintf(stderr, "Spec invalid: %s (blocking=%d advisory=%d)\n", path, len(report.Blocking), len(report.Advisory))
		printValidationFindings(stderr, report)
	}
	if !report.Valid {
		return 1
	}
	return 0
}

func runSpecShowCmd(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("spec show", stderr)
	jsonOut := fs.Bool("json", false, "output spec as JSON")
	_, s, code := loadSpecFromFlags(fs, args, stderr, "bsq spec show")
	if code != 0 {
		return code
	}
	if *jsonOut {
		return writeJSON(stdout, stderr, "bsq spec show", s)
	}
	fmt.Fprint(stdout, spec.FormatCriticContract(s))
	return 0
}

func runSpecDigestCmd(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("spec digest", stderr)
	jsonOut := fs.Bool("json", false, "output digest as JSON")
	path, s, code := loadSpecFromFlags(fs, args, stderr, "bsq spec digest")
	if code != 0 {
		return code
	}
	digest, err := spec.ComputeDigest(s)
	if err != nil {
		fmt.Fprintf(stderr, "bsq spec digest: %v\n", err)
		return 2
	}
	if *jsonOut {
		return writeJSON(stdout, stderr, "bsq spec digest", struct {
			Path   string `json:"path"`
			Digest string `json:"digest"`
		}{Path: path, Digest: digest})
	}
	fmt.Fprintln(stdout, digest)
	return 0
}

func runSpecVerifyDiffCmd(args []string, stdout, stderr io.Writer) int {
	fs := newFlagSet("spec verify-diff", stderr)
	filesFlag := fs.String("files", "", "comma-separated list of changed repo-relative files")
	jsonOut := fs.Bool("json", false, "output diff verification result as JSON")
	path, s, code := loadSpecFromFlags(fs, args, stderr, "bsq spec verify-diff")
	if code != 0 {
		return code
	}

	var files []string
	if strings.TrimSpace(*filesFlag) != "" {
		files = splitCSVList(*filesFlag)
	} else {
		var err error
		if files, err = gitChangedFilesFromWD(); err != nil {
			fmt.Fprintf(stderr, "bsq spec verify-diff: %v\n", err)
			return 2
		}
	}

	findings := spec.CheckFiles(s, files)
	valid := len(findings) == 0
	if *jsonOut {
		payload := struct {
			Valid    bool           `json:"valid"`
			Files    []string       `json:"files"`
			Findings []spec.Finding `json:"findings,omitempty"`
		}{Valid: valid, Files: files, Findings: findings}
		if code := writeJSON(stdout, stderr, "bsq spec verify-diff", payload); code != 0 {
			return code
		}
	} else if valid {
		fmt.Fprintf(stdout, "Diff within spec scope: %d file(s) checked against %s\n", len(files), path)
	} else {
		fmt.Fprintf(stderr, "Diff scope violations (%d):\n", len(findings))
		for _, f := range findings {
			fmt.Fprintf(stderr, "  [%s] %s: %s\n", f.Severity, f.Code, f.Message)
		}
	}
	if !valid {
		return 1
	}
	return 0
}

func loadSpecFromFlags(fs *flag.FlagSet, args []string, stderr io.Writer, prefix string) (string, *spec.Spec, int) {
	rest, err := parseFlagsMixed(fs, args)
	if err != nil {
		if !errors.Is(err, flag.ErrHelp) {
			fmt.Fprintf(stderr, "%s: %v\n", prefix, err)
		}
		return "", nil, 2
	}
	if len(rest) > 1 {
		fmt.Fprintf(stderr, "%s: expected at most one positional spec path\n", prefix)
		return "", nil, 2
	}
	path := spec.DefaultRelPath
	if len(rest) == 1 && strings.TrimSpace(rest[0]) != "" {
		path = strings.TrimSpace(rest[0])
	}
	s, err := spec.Load(path)
	if err != nil {
		fmt.Fprintf(stderr, "%s: %v\n", prefix, err)
		return "", nil, 2
	}
	return path, s, 0
}

func printValidationFindings(w io.Writer, report spec.ValidationReport) {
	for _, f := range report.Findings {
		fmt.Fprintf(w, "  [%s] %s (%s): %s\n", f.Severity, f.Code, f.Field, f.Message)
	}
}

func gitChangedFilesFromWD() ([]string, error) {
	out, err := exec.Command("git", "diff", "--name-only", "HEAD").Output()
	if err != nil {
		return nil, fmt.Errorf("git diff --name-only HEAD: %w", err)
	}
	var files []string
	for _, line := range strings.Split(string(out), "\n") {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			files = append(files, trimmed)
		}
	}
	return files, nil
}
