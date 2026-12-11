package bsq

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/ledger"
)

// RexBlockInfo represents a single block entry from `rex block ls --json`.
type RexBlockInfo struct {
	BlockID  string `json:"block_id"`
	Label    string `json:"label"`
	WindowID string `json:"window_id,omitempty"`
	PID      int    `json:"pid,omitempty"`
	PGID     int    `json:"pgid,omitempty"`
}

// WindowAwareResetRunner is an optional interface implemented by ResetRunner
// implementations that can scope block listing to a specific window in a
// multi-window Rex session.
type WindowAwareResetRunner interface {
	ListWindowBlocks(session, window string) ([]RexBlockInfo, error)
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
	return r.ListWindowBlocks(session, "")
}

func (r *rexResetRunner) ListWindowBlocks(session, window string) ([]RexBlockInfo, error) {
	args := []string{"block", "ls", "-s", session}
	if strings.TrimSpace(window) != "" {
		args = append(args, "-w", window)
	}
	args = append(args, "--json")
	out, err := exec.Command("rex", args...).CombinedOutput()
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

// OrchestratorResetEvent describes an ORCHESTRATOR_RESET event emitted when an
// orchestrator pane is reset while in-flight work exists in .bsq/ledger.jsonl.
type OrchestratorResetEvent struct {
	Session      string `json:"session"`
	Project      string `json:"project,omitempty"`
	Pane         string `json:"pane"`
	WaveID       string `json:"wave_id,omitempty"`
	Attempt      int    `json:"attempt"`
	Reason       string `json:"reason,omitempty"`
	BriefingPath string `json:"briefing_path,omitempty"`
	BriefingHash string `json:"briefing_hash,omitempty"`
}

// ResetOptions configures RunReset.
type ResetOptions struct {
	Session          string
	Window           string // optional Rex window ID or label for multi-window project sessions
	Block            string // orchestrator | agents | fleet | prs | issues | tests (defaults to orchestrator)
	Project          string // optional project override (falls back to meta.Project / BSQ_PROJECT)
	StateDir         string
	HomeDir          string
	SelfBin          string
	Workdir          string // optional fallback when SessionMeta has no workspace
	Runner           ResetRunner
	Reason           string
	WaveID           string
	Goal             string
	PortStateDir     string
	ScratchRoot      string
	ProtectedPGIDs   []int
	MaxBriefingBytes int
	SkipBriefing     bool
	SkipReap         bool
	YOLO             bool // optional explicit YOLO override combined with meta.Yolo and BSQ_YOLO
	Getenv           func(string) string
	Reaper           func(leaseOpts PortLeaseOptions, lease PortLease, protectedPGIDs []int) (ReapResult, error)
	GitOutput        func(workdir string, args ...string) (string, error)
	OnResetEvent     func(OrchestratorResetEvent)
	NotifyPMFn       func(project, from, to, text string) error
	WakePaneFn       func(rexSession, window, block, briefingPath string) error
	ReapOrphansFn    func(ctx context.Context, workdir string, snap ledger.SnapshotState) error
}

var validResetBlocks = map[string]bool{
	"orchestrator": true,
	"agents":       true,
	"fleet":        true,
	"prs":          true,
	"issues":       true,
	"tests":        true,
}

// RunReset cleanly replaces a single bsq pane in-place via Rex without
// disturbing any other pane in the session.
func RunReset(opts ResetOptions) error {
	block := strings.TrimSpace(opts.Block)
	if block == "" {
		block = "orchestrator"
	}
	if !validResetBlocks[block] {
		return fmt.Errorf("invalid block %q: must be one of orchestrator, agents, fleet, prs, issues, tests", block)
	}

	getenv := resolveGetenv(opts.Getenv)

	session := strings.TrimSpace(opts.Session)
	if session == "" {
		session = ResolveSessionEnv(getenv)
	}
	if session == "" {
		return errors.New("session name is required (pass --session or set BSQ_SESSION)")
	}

	stateDir := strings.TrimSpace(opts.StateDir)
	if stateDir == "" {
		stateDir = SessionMetaDir()
	}
	meta, err := loadSessionMetaForReset(stateDir, session)
	if err != nil {
		return err
	}

	rexSession := session
	targetWindow := strings.TrimSpace(opts.Window)
	if parent := strings.TrimSpace(meta.ParentSession); parent != "" {
		rexSession = parent
		if targetWindow == "" {
			if wid := strings.TrimSpace(meta.WindowID); wid != "" {
				targetWindow = wid
			} else {
				targetWindow = strings.TrimSpace(meta.WindowName)
			}
		}
	} else if targetWindow != "" {
		for _, cand := range ReadSessionMetaDir(stateDir) {
			if cand.ParentSession == session && ((cand.WindowID != "" && cand.WindowID == targetWindow) || (cand.WindowName != "" && cand.WindowName == targetWindow)) {
				meta = cand
				session = cand.Session
				break
			}
		}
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
		if IsPMSessionName(session) {
			role = "pm"
		} else {
			role = "orchestrator"
		}
	}

	project := strings.TrimSpace(opts.Project)
	if project == "" {
		project = strings.TrimSpace(meta.Project)
	}
	if project == "" && role == "pm" {
		if p, ok := TrimPMSessionPrefix(session); ok {
			project = p
		}
	}
	if project == "" {
		project = strings.TrimSpace(getenv("BSQ_PROJECT"))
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
			selfBin = "bsq"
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

	yolo := meta.Yolo || opts.YOLO || ResolveYOLOEnv(getenv)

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
		YOLO:        yolo,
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

	var blocks []RexBlockInfo
	if targetWindow != "" {
		if wa, ok := runner.(WindowAwareResetRunner); ok {
			blocks, err = wa.ListWindowBlocks(rexSession, targetWindow)
		} else {
			var allBlocks []RexBlockInfo
			allBlocks, err = runner.ListBlocks(rexSession)
			if err == nil {
				for _, blk := range allBlocks {
					if blk.WindowID == "" || blk.WindowID == targetWindow {
						blocks = append(blocks, blk)
					}
				}
			}
		}
	} else {
		blocks, err = runner.ListBlocks(rexSession)
	}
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

	portStateDir := resolveResetPortStateDir(opts.PortStateDir, opts.StateDir, getenv)
	leaseOpts := PortLeaseOptions{
		StateDir:    portStateDir,
		ScratchRoot: opts.ScratchRoot,
		Getenv:      getenv,
	}

	var leases []PortLease
	if !opts.SkipReap || (block == "orchestrator" && !opts.SkipBriefing) {
		if listed, listErr := ListPortLeases(leaseOpts); listErr == nil {
			leases = listed
		}
	}

	var (
		ledgerStore *ledger.Store
		snap        ledger.SnapshotState
	)
	if workdir != "" {
		fsyncPolicy := ledger.ParseFsyncPolicy(ResolveStringConfig("", workdir, EnvLedgerFsync, DefaultLedgerFsync, getenv))
		compactEvery := int(ResolveInt64Config(0, workdir, EnvLedgerCompactEvery, DefaultLedgerCompactEvery, getenv))
		if st, _, openErr := ledger.Open(ledger.Options{
			Dir:          ResolveLedgerDir(workdir),
			Fsync:        fsyncPolicy,
			CompactEvery: compactEvery,
		}); openErr == nil {
			ledgerStore = st
			defer func() { _ = ledgerStore.Close() }()
			if replayed, _, _, replayErr := ledgerStore.Replay(); replayErr == nil {
				snap = replayed
			}
		}
	}

	attempt := snap.PaneResets[block] + 1
	waveID := strings.TrimSpace(opts.WaveID)
	if waveID == "" {
		waveID = strings.TrimSpace(snap.ActiveWave)
	}

	var (
		briefingPath string
		briefingHash string
	)
	if block == "orchestrator" && !opts.SkipBriefing && workdir != "" {
		briefing := BuildRecoveryBriefing(RecoveryBriefingOptions{
			Session:      session,
			Role:         role,
			Pane:         block,
			ResetAttempt: attempt,
			MergePolicy:  string(mergePolicy),
			YOLO:         yolo,
			WaveID:       waveID,
			Goal:         opts.Goal,
			Reason:       opts.Reason,
			Workdir:      workdir,
			MaxBytes:     opts.MaxBriefingBytes,
			Snapshot:     &snap,
			PortLeases:   leases,
			Getenv:       getenv,
			GitOutput:    opts.GitOutput,
		})
		writtenPath, writeErr := WriteRecoveryBriefing(workdir, block, briefing)
		if writeErr != nil {
			return fmt.Errorf("write recovery briefing: %w", writeErr)
		}
		briefingPath = writtenPath
		briefingHash = briefing.Hash
		if spec.Options.Env == nil {
			spec.Options.Env = make(map[string]string)
		}
		spec.Options.Env["BSQ_RESET_BRIEFING"] = briefingPath
	}

	spawnArgs := buildResetSpawnArgs(rexSession, oldBlockID, block, spec)
	if err := runner.SpawnBlock(spawnArgs); err != nil {
		return err
	}
	if err := runner.CloseBlock(rexSession, oldBlockID); err != nil {
		return err
	}

	var reapedSlots []int
	if !opts.SkipReap && len(leases) > 0 {
		protectedPGIDs := collectProtectedPGIDs(blocks, opts.ProtectedPGIDs)
		reaper := opts.Reaper
		if reaper == nil {
			reaper = ReapAndReleaseLease
		}
		for _, lease := range leases {
			if !leaseMatchesResetTarget(lease, session, workdir) {
				continue
			}
			if lease.PGID <= 1 || isProtectedPGID(lease.PGID, protectedPGIDs) {
				continue
			}
			res, reapErr := reaper(leaseOpts, lease, protectedPGIDs)
			if reapErr != nil {
				if res.SkippedProtected {
					continue
				}
				return fmt.Errorf("reap port lease slot %d (pgid %d): %w", lease.Slot, lease.PGID, reapErr)
			}
			reapedSlots = append(reapedSlots, lease.Slot)
		}
	}

	if ledgerStore != nil {
		payload := struct {
			Pane         string `json:"pane"`
			OldBlockID   string `json:"old_block_id"`
			Attempt      int    `json:"attempt"`
			Reason       string `json:"reason,omitempty"`
			BriefingPath string `json:"briefing_path,omitempty"`
			BriefingHash string `json:"briefing_hash,omitempty"`
			ReapedSlots  []int  `json:"reaped_slots,omitempty"`
		}{
			Pane:         block,
			OldBlockID:   oldBlockID,
			Attempt:      attempt,
			Reason:       strings.TrimSpace(opts.Reason),
			BriefingPath: briefingPath,
			BriefingHash: briefingHash,
			ReapedSlots:  reapedSlots,
		}
		if rawPayload, marshalErr := json.Marshal(payload); marshalErr == nil {
			_, _ = ledgerStore.Append(ledger.Envelope{
				Type:    ledger.EventPaneReset,
				Session: session,
				Pane:    block,
				TaskID:  waveID,
				Payload: rawPayload,
			})
		}
	}

	if block == "orchestrator" && hasInFlightWork(snap) {
		resetEv := OrchestratorResetEvent{
			Session:      session,
			Project:      project,
			Pane:         block,
			WaveID:       waveID,
			Attempt:      attempt,
			Reason:       strings.TrimSpace(opts.Reason),
			BriefingPath: briefingPath,
			BriefingHash: briefingHash,
		}
		if ledgerStore != nil {
			if rawPayload, marshalErr := json.Marshal(resetEv); marshalErr == nil {
				_, _ = ledgerStore.Append(ledger.Envelope{
					Type:    ledger.EventOrchestratorReset,
					Session: session,
					Pane:    block,
					TaskID:  waveID,
					Payload: rawPayload,
				})
			}
		}
		if opts.OnResetEvent != nil {
			opts.OnResetEvent(resetEv)
		}

		reapOrphans := opts.ReapOrphansFn
		if reapOrphans == nil {
			reapOrphans = func(ctx context.Context, wd string, s ledger.SnapshotState) error {
				return defaultResetReapOrphans(ctx, wd, s, getenv)
			}
		}
		if err := reapOrphans(context.Background(), workdir, snap); err != nil {
			fmt.Fprintf(os.Stderr, "bsq reset warning: reap orphan worktrees: %v\n", err)
		}

		if project != "" {
			notifyPM := opts.NotifyPMFn
			if notifyPM == nil {
				notifyPM = defaultResetNotifyPM
			}
			msg := formatOrchestratorResetPMStatus(session, waveID, attempt, opts.Reason)
			if err := notifyPM(project, session, "BS-PM-"+project, msg); err != nil {
				fmt.Fprintf(os.Stderr, "bsq reset warning: notify project PM: %v\n", err)
			}
		}

		wakePane := opts.WakePaneFn
		if wakePane == nil {
			wakePane = defaultResetWakePane
		}
		if err := wakePane(rexSession, targetWindow, block, briefingPath); err != nil {
			fmt.Fprintf(os.Stderr, "bsq reset warning: wake orchestrator pane: %v\n", err)
		}
	}

	return nil
}

func hasInFlightWork(snap ledger.SnapshotState) bool {
	if strings.TrimSpace(snap.ActiveWave) != "" {
		return true
	}
	if len(snap.Worktrees) > 0 ||
		len(snap.MQEnqueued) > 0 ||
		len(snap.OpenEscalations) > 0 ||
		len(snap.OpenApprovals) > 0 {
		return true
	}
	for pane, expected := range snap.ExpectedPanes {
		if expected && pane != "" && pane != "orchestrator" {
			return true
		}
	}
	return false
}

func formatOrchestratorResetPMStatus(session, waveID string, attempt int, reason string) string {
	var parts []string
	parts = append(parts, fmt.Sprintf("[status] orchestrator reset (attempt #%d) on session %s", attempt, session))
	if strings.TrimSpace(waveID) != "" {
		parts = append(parts, "wave="+strings.TrimSpace(waveID))
	}
	if strings.TrimSpace(reason) != "" {
		parts = append(parts, "reason="+strings.TrimSpace(reason))
	}
	parts = append(parts, "auto-resuming from recovery briefing")
	return strings.Join(parts, "; ")
}

func defaultResetNotifyPM(project, from, to, text string) error {
	_, err := AppendFleetMessage(project, from, to, text)
	return err
}

func defaultResetWakePane(rexSession, window, block, briefingPath string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	msg := "Execute your Recovery Briefing immediately and resume in-flight work."
	if strings.TrimSpace(briefingPath) != "" {
		msg = fmt.Sprintf("Execute your Recovery Briefing at %s immediately and resume in-flight work.", briefingPath)
	}
	sendArgs := []string{"send", "-s", rexSession}
	if strings.TrimSpace(window) != "" {
		sendArgs = append(sendArgs, "-w", window)
	}
	sendArgs = append(sendArgs, "-b", block, "--", msg)
	if out, err := exec.CommandContext(ctx, "rex", sendArgs...).CombinedOutput(); err != nil {
		return fmt.Errorf("rex %s failed: %w: %s", strings.Join(sendArgs, " "), err, strings.TrimSpace(string(out)))
	}

	keyArgs := []string{"send-key", "-s", rexSession}
	if strings.TrimSpace(window) != "" {
		keyArgs = append(keyArgs, "-w", window)
	}
	keyArgs = append(keyArgs, "-b", block, "enter")
	if out, err := exec.CommandContext(ctx, "rex", keyArgs...).CombinedOutput(); err != nil {
		return fmt.Errorf("rex %s failed: %w: %s", strings.Join(keyArgs, " "), err, strings.TrimSpace(string(out)))
	}
	return nil
}

func defaultResetReapOrphans(ctx context.Context, workdir string, _ ledger.SnapshotState, getenv func(string) string) error {
	if strings.TrimSpace(workdir) == "" {
		return nil
	}
	canonMain := canonicalPath(workdir)
	leaseOpts := WorktreeLeaseOptions{
		Workdir: workdir,
		Getenv:  getenv,
	}
	if leases, err := ListActiveWorktreeLeases(leaseOpts, time.Now()); err == nil {
		for _, lease := range leases {
			canonWT := canonicalPath(lease.WorktreePath)
			if canonWT == "" || canonWT == canonMain {
				continue
			}
			dirty, dirtyErr := isGitWorktreeDirty(ctx, lease.WorktreePath)
			if dirtyErr != nil || dirty {
				// Never release or clobber a dirty worktree with uncommitted edits.
				continue
			}
			_ = ReleaseWorktreeLease(leaseOpts, lease.WorktreePath)
		}
	}

	if _, err := SweepDeferredCleanups(ctx, PostMergeCleanupOptions{
		Workdir: workdir,
		Getenv:  getenv,
	}); err != nil {
		return err
	}
	return nil
}

func resolveResetPortStateDir(explicitPortStateDir, stateDir string, getenv func(string) string) string {
	if trimmed := strings.TrimSpace(explicitPortStateDir); trimmed != "" {
		return trimmed
	}
	if trimmed := strings.TrimSpace(stateDir); trimmed != "" {
		return filepath.Dir(trimmed)
	}
	return ResolveStateFile(getenv)
}

func collectProtectedPGIDs(blocks []RexBlockInfo, extra []int) []int {
	seen := make(map[int]bool)
	var out []int
	add := func(pgid int) {
		if pgid > 1 && !seen[pgid] {
			seen[pgid] = true
			out = append(out, pgid)
		}
	}
	add(syscall.Getpgrp())
	for _, pgid := range extra {
		add(pgid)
	}
	for _, blk := range blocks {
		if !isProtectedRexBlockLabel(blk.Label) {
			continue
		}
		if blk.PGID > 1 {
			add(blk.PGID)
			continue
		}
		if blk.PID > 1 {
			if pgid, err := syscall.Getpgid(blk.PID); err == nil {
				add(pgid)
			}
		}
	}
	return out
}

func isProtectedRexBlockLabel(label string) bool {
	switch strings.TrimSpace(label) {
	case "orchestrator", "agents", "dash", "prs", "issues", "tests", "fleet":
		return true
	default:
		return false
	}
}

func leaseMatchesResetTarget(lease PortLease, session, workdir string) bool {
	if strings.TrimSpace(lease.Session) != "" && lease.Session == session {
		return true
	}
	if workdir != "" && strings.TrimSpace(lease.WorktreePath) != "" {
		return filepath.Clean(lease.WorktreePath) == filepath.Clean(workdir)
	}
	return false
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
