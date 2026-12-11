package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
)

// RunFunc executes a `rex` CLI command and returns its combined output.
type RunFunc func(ctx context.Context, args []string) ([]byte, error)

// RexDriverOptions configures NewRexDriver.
type RexDriverOptions struct {
	Host   string
	Runner RunFunc
}

// RexDriver implements Driver by delegating to the `rex` CLI.
type RexDriver struct {
	host   string
	runner RunFunc
}

// NewRexDriver constructs a RexDriver, defaulting to `exec.CommandContext("rex", ...)`
// when Runner is nil.
func NewRexDriver(opts RexDriverOptions) *RexDriver {
	runner := opts.Runner
	if runner == nil {
		runner = defaultRexRunner
	}
	return &RexDriver{
		host:   strings.TrimSpace(opts.Host),
		runner: runner,
	}
}

func defaultRexRunner(ctx context.Context, args []string) ([]byte, error) {
	return exec.CommandContext(ctx, "rex", args...).CombinedOutput()
}

// Name returns RuntimeRex ("rex").
func (d *RexDriver) Name() string {
	return RuntimeRex
}

func (d *RexDriver) baseArgs(autostartFalse bool) []string {
	var args []string
	if d.host != "" {
		args = append(args, "-S", d.host)
	}
	if autostartFalse {
		args = append(args, "--autostart=false")
	}
	return args
}

// EnsureSession ensures the named Rex session exists, creating it if absent.
func (d *RexDriver) EnsureSession(ctx context.Context, name, workdir string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return errors.New("rex driver: session name must not be empty")
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	lsArgs := append(d.baseArgs(true), "ls", "--json")
	out, err := d.runner(ctx, lsArgs)
	if err == nil {
		var resp struct {
			Sessions []struct {
				Name    string `json:"name"`
				Session string `json:"session"`
				ID      string `json:"id"`
			} `json:"sessions"`
		}
		if json.Unmarshal(out, &resp) == nil {
			for _, s := range resp.Sessions {
				if s.Name == name || s.Session == name || s.ID == name {
					return nil
				}
			}
		}
	}

	newArgs := append(d.baseArgs(false), "new", name, "--window", name)
	if wd := strings.TrimSpace(workdir); wd != "" {
		newArgs = append(newArgs, "--cwd", wd)
	}
	newArgs = append(newArgs, "--json")

	out, err = d.runner(ctx, newArgs)
	if err != nil {
		return fmt.Errorf("rex new %q failed: %w: %s", name, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// SpawnBlock launches a new block inside spec.Session and returns its block ID.
func (d *RexDriver) SpawnBlock(ctx context.Context, spec BlockSpec) (string, error) {
	session := strings.TrimSpace(spec.Session)
	if session == "" {
		return "", errors.New("rex driver: block session must not be empty")
	}
	if len(spec.Argv) == 0 {
		return "", errors.New("rex driver: block argv must not be empty")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}

	args := append(d.baseArgs(false),
		"run",
		"-s", session,
		"--focus=false",
		"--shell=none",
	)
	if label := strings.TrimSpace(spec.Label); label != "" {
		args = append(args, "--label", label)
	}
	if wd := strings.TrimSpace(spec.Workdir); wd != "" {
		args = append(args, "-c", wd)
	}
	if len(spec.Env) > 0 {
		keys := make([]string, 0, len(spec.Env))
		for k := range spec.Env {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			args = append(args, "--env", k+"="+spec.Env[k])
		}
	}
	args = append(args, "--json", "--")
	args = append(args, spec.Argv...)

	out, err := d.runner(ctx, args)
	if err != nil {
		return "", fmt.Errorf("rex run in session %q failed: %w: %s", session, err, strings.TrimSpace(string(out)))
	}

	var resp struct {
		BlockID string `json:"block_id"`
		ID      string `json:"id"`
	}
	if json.Unmarshal(out, &resp) == nil {
		if resp.BlockID != "" {
			return resp.BlockID, nil
		}
		if resp.ID != "" {
			return resp.ID, nil
		}
	}
	trimmed := strings.TrimSpace(string(out))
	if trimmed == "" {
		return "", errors.New("rex run returned empty block id")
	}
	return trimmed, nil
}

// CloseBlock closes the specified block in session.
func (d *RexDriver) CloseBlock(ctx context.Context, session, blockID string) error {
	session = strings.TrimSpace(session)
	blockID = strings.TrimSpace(blockID)
	if session == "" || blockID == "" {
		return errors.New("rex driver: session and blockID must not be empty")
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	args := append(d.baseArgs(true), "block", "close", "-s", session, blockID)
	out, err := d.runner(ctx, args)
	if err != nil {
		return fmt.Errorf("rex block close %q failed: %w: %s", blockID, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// ListBlocks returns all blocks in session.
func (d *RexDriver) ListBlocks(ctx context.Context, session string) ([]BlockStatus, error) {
	session = strings.TrimSpace(session)
	if session == "" {
		return nil, errors.New("rex driver: session must not be empty")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	args := append(d.baseArgs(true), "block", "ls", "-s", session, "--json")
	out, err := d.runner(ctx, args)
	if err != nil {
		return nil, fmt.Errorf("rex block ls for session %q failed: %w: %s", session, err, strings.TrimSpace(string(out)))
	}

	var resp struct {
		Blocks []struct {
			BlockID string `json:"block_id"`
			Label   string `json:"label"`
			PID     int    `json:"pid"`
			PGID    int    `json:"pgid"`
			Alive   *bool  `json:"alive"`
			Status  string `json:"status"`
			OSC7501 string `json:"osc7501"`
		} `json:"blocks"`
	}
	if err := json.Unmarshal(out, &resp); err != nil {
		return nil, fmt.Errorf("parse rex block ls output: %w", err)
	}

	blocks := make([]BlockStatus, 0, len(resp.Blocks))
	for _, b := range resp.Blocks {
		alive := b.PID > 0
		if b.Alive != nil {
			alive = *b.Alive
		}
		osc := b.OSC7501
		if osc == "" {
			osc = b.Status
		}
		blocks = append(blocks, BlockStatus{
			BlockID: b.BlockID,
			Label:   b.Label,
			PID:     b.PID,
			PGID:    b.PGID,
			Alive:   alive,
			OSC7501: normaliseProgramStatus(osc),
		})
	}
	return blocks, nil
}

// SendInput sends raw input bytes to blockID in session.
func (d *RexDriver) SendInput(ctx context.Context, session, blockID string, data []byte) error {
	session = strings.TrimSpace(session)
	blockID = strings.TrimSpace(blockID)
	if session == "" || blockID == "" {
		return errors.New("rex driver: session and blockID must not be empty")
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	args := append(d.baseArgs(true), "send", "-s", session, "-b", blockID, "--", string(data))
	out, err := d.runner(ctx, args)
	if err != nil {
		return fmt.Errorf("rex send to %q failed: %w: %s", blockID, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// CaptureTail captures recent output from blockID in session, returning at most
// the last lines lines when lines > 0.
func (d *RexDriver) CaptureTail(ctx context.Context, session, blockID string, lines int) (string, error) {
	session = strings.TrimSpace(session)
	blockID = strings.TrimSpace(blockID)
	if session == "" || blockID == "" {
		return "", errors.New("rex driver: session and blockID must not be empty")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}

	args := append(d.baseArgs(true), "capture", "-s", session, "-b", blockID, "--trim")
	out, err := d.runner(ctx, args)
	if err != nil {
		return "", fmt.Errorf("rex capture %q failed: %w: %s", blockID, err, strings.TrimSpace(string(out)))
	}
	text := string(out)
	if lines > 0 {
		return tailLines(text, lines), nil
	}
	return strings.TrimRight(text, "\r\n"), nil
}

// TransferFile copies src to dst via `rex cp` when Host is configured, or via
// an atomic local rename when running locally.
func (d *RexDriver) TransferFile(ctx context.Context, src, dst string) error {
	src = strings.TrimSpace(src)
	dst = strings.TrimSpace(dst)
	if src == "" || dst == "" {
		return errors.New("rex driver: src and dst must not be empty")
	}
	if err := ctx.Err(); err != nil {
		return err
	}

	if d.host != "" {
		args := append(d.baseArgs(true), "cp", src, dst)
		out, err := d.runner(ctx, args)
		if err != nil {
			return fmt.Errorf("rex cp %q -> %q failed: %w: %s", src, dst, err, strings.TrimSpace(string(out)))
		}
		return nil
	}
	return atomicCopyFile(src, dst)
}

func atomicCopyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("open source %q: %w", src, err)
	}
	defer in.Close()

	info, err := in.Stat()
	if err != nil {
		return fmt.Errorf("stat source %q: %w", src, err)
	}

	dstDir := filepath.Dir(dst)
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return fmt.Errorf("create destination directory %q: %w", dstDir, err)
	}

	tmp, err := os.CreateTemp(dstDir, ".bsq-copy-*")
	if err != nil {
		return fmt.Errorf("create temp file in %q: %w", dstDir, err)
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := io.Copy(tmp, in); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("copy %q to %q: %w", src, tmpPath, err)
	}
	if err := tmp.Chmod(info.Mode().Perm()); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("chmod %q: %w", tmpPath, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close %q: %w", tmpPath, err)
	}
	if err := os.Rename(tmpPath, dst); err != nil {
		return fmt.Errorf("rename %q to %q: %w", tmpPath, dst, err)
	}
	cleanup = false
	return nil
}

func normaliseProgramStatus(raw string) ProgramStatus {
	switch ProgramStatus(strings.ToLower(strings.TrimSpace(raw))) {
	case StatusIdle:
		return StatusIdle
	case StatusWorking:
		return StatusWorking
	case StatusBlocked:
		return StatusBlocked
	case StatusDone:
		return StatusDone
	case StatusError:
		return StatusError
	default:
		return StatusUnknown
	}
}
