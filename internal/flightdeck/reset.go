package flightdeck

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// RexBlockInfo represents a single block entry from `rex block ls --json`.
type RexBlockInfo struct {
	BlockID string `json:"block_id"`
	Label   string `json:"label"`
}

// ResetRunner abstracts the Rex CLI operations used by RunReset so tests can
// verify block lookup, split-spawn arguments, and old-block closure without a
// live Rex server.
type ResetRunner interface {
	ListBlocks(session string) ([]RexBlockInfo, error)
	SpawnBlock(args []string) error
	CloseBlock(session, blockID string) error
}

type rexResetRunner struct{}

func (r *rexResetRunner) ListBlocks(session string) ([]RexBlockInfo, error) {
	out, err := exec.Command("rex", "block", "ls", "-s", session, "--json").CombinedOutput()
	if err != nil {
		return nil, fmt.Errorf("rex block ls failed for session %q: %w: %s", session, err, strings.TrimSpace(string(out)))
	}
	var resp struct {
		Blocks []RexBlockInfo `json:"blocks"`
	}
	if err := json.Unmarshal(out, &resp); err != nil {
		return nil, fmt.Errorf("parse rex block ls output: %w", err)
	}
	return resp.Blocks, nil
}

func (r *rexResetRunner) SpawnBlock(args []string) error {
	out, err := exec.Command("rex", args...).CombinedOutput()
	if err != nil {
		return fmt.Errorf("rex %s failed: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

func (r *rexResetRunner) CloseBlock(session, blockID string) error {
	out, err := exec.Command("rex", "block", "close", "-s", session, blockID).CombinedOutput()
	if err != nil {
		return fmt.Errorf("rex block close %s failed: %w: %s", blockID, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// ResetOptions configures RunReset.
type ResetOptions struct {
	Session  string
	Block    string // orchestrator | agents | fleet | prs | tests (defaults to orchestrator)
	StateDir string
	HomeDir  string
	SelfBin  string
	Workdir  string // optional fallback when SessionMeta has no workspace
	Runner   ResetRunner
}

var validResetBlocks = map[string]bool{
	"orchestrator": true,
	"agents":       true,
	"fleet":        true,
	"prs":          true,
	"tests":        true,
}

// RunReset cleanly replaces a single FlightDeck pane in-place via Rex without
// disturbing any other pane in the session.
func RunReset(opts ResetOptions) error {
	block := strings.TrimSpace(opts.Block)
	if block == "" {
		block = "orchestrator"
	}
	if !validResetBlocks[block] {
		return fmt.Errorf("invalid block %q: must be one of orchestrator, agents, fleet, prs, tests", block)
	}

	session := strings.TrimSpace(opts.Session)
	if session == "" {
		session = ResolveSessionEnv(os.Getenv)
	}
	if session == "" {
		return errors.New("session name is required (pass --session or set FLIGHTDECK_SESSION)")
	}

	stateDir := strings.TrimSpace(opts.StateDir)
	if stateDir == "" {
		stateDir = SessionMetaDir()
	}
	meta, err := loadSessionMetaForReset(stateDir, session)
	if err != nil {
		return err
	}

	backend, err := ResolveBackend(meta.Backend)
	if err != nil {
		return err
	}
	mergePolicy, err := ResolveMergePolicy(meta.MergePolicy)
	if err != nil {
		return err
	}

	role := strings.TrimSpace(meta.Role)
	if role == "" {
		if strings.HasPrefix(session, "FD-PM-") {
			role = "pm"
		} else {
			role = "orchestrator"
		}
	}

	project := strings.TrimSpace(meta.Project)
	if project == "" && role == "pm" && strings.HasPrefix(session, "FD-PM-") {
		project = strings.TrimPrefix(session, "FD-PM-")
	}

	workdir := strings.TrimSpace(meta.Workspace)
	if workdir == "" {
		workdir = strings.TrimSpace(opts.Workdir)
	}
	if workdir == "" {
		if wd, err := os.Getwd(); err == nil {
			workdir = wd
		}
	}

	selfBin := strings.TrimSpace(opts.SelfBin)
	if selfBin == "" {
		if exe, err := os.Executable(); err == nil {
			selfBin = exe
		} else {
			selfBin = "flightdeck"
		}
	}

	home := strings.TrimSpace(opts.HomeDir)
	if home == "" {
		if h, err := os.UserHomeDir(); err == nil {
			home = h
		}
	}

	defCos, defCto, defWorker := DefaultModelsForBackend(backend)
	cosModel := strings.TrimSpace(meta.CosModel)
	if cosModel == "" {
		cosModel = defCos
	}
	ctoModel := strings.TrimSpace(meta.CtoModel)
	if ctoModel == "" {
		ctoModel = defCto
	}
	workerModel := strings.TrimSpace(meta.WorkerModel)
	if workerModel == "" {
		workerModel = defWorker
	}

	upOpts := UpOptions{
		Session:     session,
		Project:     project,
		Role:        role,
		PM:          role == "pm",
		Workdir:     workdir,
		Repos:       meta.Repos,
		Backend:     backend,
		MergePolicy: mergePolicy,
		CosModel:    cosModel,
		CtoModel:    ctoModel,
		WorkerModel: workerModel,
		YOLO:        meta.Yolo,
		SelfBin:     selfBin,
	}

	var req RexSessionCreateRequest
	if role == "pm" {
		var pmRulesPath string
		if backend == BackendClaude && home != "" {
			pmRulesPath, err = EnsureClaudePMRules(home)
			if err != nil {
				return fmt.Errorf("write Claude PM rules: %w", err)
			}
		} else if home != "" {
			_, _ = EnsurePMRules(home)
		}
		req = BuildPMSessionCreateRequest(upOpts, session, workdir, selfBin, cosModel, pmRulesPath, backend)
	} else {
		var cosRulesPath string
		if backend == BackendClaude && home != "" {
			cosRulesPath, err = EnsureClaudeCosRules(home)
			if err != nil {
				return fmt.Errorf("write Claude CoS rules: %w", err)
			}
		} else if home != "" {
			_, _ = EnsureCosRules(home)
		}
		req = BuildSessionCreateRequest(upOpts, session, workdir, selfBin, cosModel, ctoModel, workerModel, cosRulesPath, backend, mergePolicy)
	}

	var spec *RexBlockSpec
	if len(req.InitialWindows) > 0 {
		spec = findBlockSpec(&req.InitialWindows[0].Layout, block)
	}
	if spec == nil {
		return fmt.Errorf("block %q is not part of %s session %q", block, role, session)
	}

	runner := opts.Runner
	if runner == nil {
		runner = &rexResetRunner{}
	}

	blocks, err := runner.ListBlocks(session)
	if err != nil {
		return err
	}
	var oldBlockID string
	for _, blk := range blocks {
		if blk.Label == block && blk.BlockID != "" {
			oldBlockID = blk.BlockID
			break
		}
	}
	if oldBlockID == "" {
		return fmt.Errorf("block %q not found in Rex session %q", block, session)
	}

	spawnArgs := buildResetSpawnArgs(session, oldBlockID, block, spec)
	if err := runner.SpawnBlock(spawnArgs); err != nil {
		return err
	}
	if err := runner.CloseBlock(session, oldBlockID); err != nil {
		return err
	}
	return nil
}

func loadSessionMetaForReset(stateDir, session string) (SessionMeta, error) {
	if strings.ContainsAny(session, `/\`) || session == "." || session == ".." {
		return SessionMeta{}, fmt.Errorf("invalid session name %q", session)
	}
	path := filepath.Join(stateDir, session+".json")
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return SessionMeta{Session: session}, nil
		}
		return SessionMeta{}, fmt.Errorf("read session metadata %s: %w", path, err)
	}
	var meta SessionMeta
	if err := json.Unmarshal(data, &meta); err != nil {
		return SessionMeta{}, fmt.Errorf("parse session metadata %s: %w", path, err)
	}
	if strings.TrimSpace(meta.Session) == "" {
		meta.Session = session
	}
	return meta, nil
}

func findBlockSpec(node *RexLayoutNode, label string) *RexBlockSpec {
	if node == nil {
		return nil
	}
	if node.Block != nil && node.Block.Label == label {
		return node.Block
	}
	if node.Split != nil {
		if found := findBlockSpec(node.Split.Before, label); found != nil {
			return found
		}
		if found := findBlockSpec(node.Split.After, label); found != nil {
			return found
		}
	}
	return nil
}

func buildResetSpawnArgs(session, oldBlockID, label string, spec *RexBlockSpec) []string {
	focus := label == "orchestrator"
	args := []string{
		"run",
		"-s", session,
		"-b", oldBlockID,
		"--split=left",
		"--ratio", "50",
		fmt.Sprintf("--focus=%t", focus),
		"--shell=none",
		"--label", label,
	}
	if spec.Options.Cwd != "" {
		args = append(args, "-c", spec.Options.Cwd)
	}
	if len(spec.Options.Env) > 0 {
		keys := make([]string, 0, len(spec.Options.Env))
		for k := range spec.Options.Env {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			args = append(args, "--env", k+"="+spec.Options.Env[k])
		}
	}
	args = append(args, "--")
	args = append(args, spec.Options.Command...)
	return args
}
