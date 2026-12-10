//go:build linux

package runtime

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

const (
	defaultPTYCols   = 80
	defaultPTYRows   = 24
	ptyReadChunkSize = 4096
	closeGracePeriod = 2 * time.Second

	// Linux asm-generic/ioctls.h constants (shared across amd64 and arm64).
	ioctlTIOCGPTN   = 0x80045430
	ioctlTIOCSPTLCK = 0x40045431
	ioctlTIOCSWINSZ = 0x5413
)

type ptyWinSize struct {
	Rows   uint16
	Cols   uint16
	XPixel uint16
	YPixel uint16
}

// HeadlessOptions configures NewHeadlessPTYDriver.
type HeadlessOptions struct {
	RingBufferBytes int
}

type ptyBlock struct {
	id      string
	session string
	label   string
	pid     int
	pgid    int
	master  *os.File
	writeMu sync.Mutex
	tap     *OSCTap
	cmd     *exec.Cmd
	done    chan struct{}

	mu    sync.Mutex
	alive bool
}

// HeadlessPTYDriver implements Driver on Linux using native /dev/ptmx PTYs
// without requiring Rex.
type HeadlessPTYDriver struct {
	ringBytes int
	nextID    atomic.Uint64

	mu       sync.RWMutex
	sessions map[string]string
	blocks   map[string]*ptyBlock
}

// NewHeadlessPTYDriver constructs a Linux HeadlessPTYDriver.
func NewHeadlessPTYDriver(opts HeadlessOptions) (Driver, error) {
	ringBytes := opts.RingBufferBytes
	if ringBytes <= 0 {
		ringBytes = DefaultRingBufferBytes
	}
	return &HeadlessPTYDriver{
		ringBytes: ringBytes,
		sessions:  make(map[string]string),
		blocks:    make(map[string]*ptyBlock),
	}, nil
}

// Name returns RuntimeHeadless ("headless").
func (d *HeadlessPTYDriver) Name() string {
	return RuntimeHeadless
}

// EnsureSession registers the named headless session and optional working directory.
func (d *HeadlessPTYDriver) EnsureSession(ctx context.Context, name, workdir string) error {
	name = strings.TrimSpace(name)
	if name == "" {
		return errors.New("headless driver: session name must not be empty")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if _, exists := d.sessions[name]; !exists {
		d.sessions[name] = strings.TrimSpace(workdir)
	}
	return nil
}

// SpawnBlock allocates a Linux PTY, starts spec.Argv in its own session/process
// group, and streams output through an OSCTap.
func (d *HeadlessPTYDriver) SpawnBlock(ctx context.Context, spec BlockSpec) (string, error) {
	session := strings.TrimSpace(spec.Session)
	if session == "" {
		return "", errors.New("headless driver: block session must not be empty")
	}
	if len(spec.Argv) == 0 {
		return "", errors.New("headless driver: block argv must not be empty")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}

	master, slave, err := openLinuxPTY()
	if err != nil {
		return "", err
	}

	cmd := exec.Command(spec.Argv[0], spec.Argv[1:]...)
	if wd := strings.TrimSpace(spec.Workdir); wd != "" {
		cmd.Dir = wd
	}
	cmd.Env = buildBlockEnv(spec.Env)
	cmd.Stdin = slave
	cmd.Stdout = slave
	cmd.Stderr = slave
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setsid:  true,
		Setctty: true,
		Ctty:    0,
	}

	if err := cmd.Start(); err != nil {
		_ = slave.Close()
		_ = master.Close()
		return "", fmt.Errorf("headless driver: start %q: %w", spec.Argv[0], err)
	}
	_ = slave.Close()

	blockID := fmt.Sprintf("pty-%d", d.nextID.Add(1))
	pid := cmd.Process.Pid

	blk := &ptyBlock{
		id:      blockID,
		session: session,
		label:   strings.TrimSpace(spec.Label),
		pid:     pid,
		pgid:    pid,
		master:  master,
		cmd:     cmd,
		done:    make(chan struct{}),
		alive:   true,
	}
	blk.tap = NewOSCTap(d.ringBytes, nil, nil, func(reply []byte) {
		blk.writeMu.Lock()
		defer blk.writeMu.Unlock()
		_, _ = blk.master.Write(reply)
	})

	d.mu.Lock()
	if _, exists := d.sessions[session]; !exists {
		d.sessions[session] = strings.TrimSpace(spec.Workdir)
	}
	d.blocks[blockKey(session, blockID)] = blk
	d.mu.Unlock()

	go d.pumpAndReap(blk)
	return blockID, nil
}

func (d *HeadlessPTYDriver) pumpAndReap(blk *ptyBlock) {
	buf := make([]byte, ptyReadChunkSize)
	for {
		n, err := blk.master.Read(buf)
		if n > 0 {
			_, _ = blk.tap.Write(buf[:n])
		}
		if err != nil {
			break
		}
	}
	_ = blk.cmd.Wait()
	blk.mu.Lock()
	blk.alive = false
	blk.mu.Unlock()
	close(blk.done)
}

// CloseBlock terminates the block's process group (SIGTERM then SIGKILL), closes
// the PTY master descriptor, and waits for child reaping.
func (d *HeadlessPTYDriver) CloseBlock(ctx context.Context, session, blockID string) error {
	blk, err := d.lookupBlock(session, blockID)
	if err != nil {
		return err
	}

	blk.mu.Lock()
	stillAlive := blk.alive
	pgid := blk.pgid
	blk.mu.Unlock()

	if stillAlive && pgid > 0 {
		_ = syscall.Kill(-pgid, syscall.SIGTERM)
		timer := time.NewTimer(closeGracePeriod)
		select {
		case <-blk.done:
			timer.Stop()
		case <-timer.C:
			_ = syscall.Kill(-pgid, syscall.SIGKILL)
		case <-ctx.Done():
			timer.Stop()
			_ = syscall.Kill(-pgid, syscall.SIGKILL)
		}
	}

	_ = blk.master.Close()
	<-blk.done

	d.mu.Lock()
	delete(d.blocks, blockKey(session, blockID))
	d.mu.Unlock()
	return nil
}

// ListBlocks returns all blocks registered under session.
func (d *HeadlessPTYDriver) ListBlocks(ctx context.Context, session string) ([]BlockStatus, error) {
	session = strings.TrimSpace(session)
	if session == "" {
		return nil, errors.New("headless driver: session must not be empty")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	d.mu.RLock()
	var list []*ptyBlock
	for _, blk := range d.blocks {
		if blk.session == session {
			list = append(list, blk)
		}
	}
	d.mu.RUnlock()

	sort.Slice(list, func(i, j int) bool {
		return list[i].id < list[j].id
	})

	out := make([]BlockStatus, 0, len(list))
	for _, blk := range list {
		blk.mu.Lock()
		alive := blk.alive
		blk.mu.Unlock()
		out = append(out, BlockStatus{
			BlockID: blk.id,
			Label:   blk.label,
			PID:     blk.pid,
			PGID:    blk.pgid,
			Alive:   alive,
			OSC7501: blk.tap.Status(),
		})
	}
	return out, nil
}

// SendInput writes data to the block's PTY master.
func (d *HeadlessPTYDriver) SendInput(ctx context.Context, session, blockID string, data []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	blk, err := d.lookupBlock(session, blockID)
	if err != nil {
		return err
	}
	blk.writeMu.Lock()
	defer blk.writeMu.Unlock()
	if _, err := blk.master.Write(data); err != nil {
		return fmt.Errorf("headless driver: write to %q: %w", blockID, err)
	}
	return nil
}

// CaptureTail returns the last lines ANSI-stripped lines from the block's ring buffer.
func (d *HeadlessPTYDriver) CaptureTail(ctx context.Context, session, blockID string, lines int) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	blk, err := d.lookupBlock(session, blockID)
	if err != nil {
		return "", err
	}
	if lines <= 0 {
		return strings.TrimRight(blk.tap.String(), "\r\n"), nil
	}
	return blk.tap.TailLines(lines), nil
}

// TransferFile performs an atomic local file copy via temp file + os.Rename.
func (d *HeadlessPTYDriver) TransferFile(ctx context.Context, src, dst string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	src = strings.TrimSpace(src)
	dst = strings.TrimSpace(dst)
	if src == "" || dst == "" {
		return errors.New("headless driver: src and dst must not be empty")
	}
	return atomicCopyFile(src, dst)
}

func (d *HeadlessPTYDriver) lookupBlock(session, blockID string) (*ptyBlock, error) {
	session = strings.TrimSpace(session)
	blockID = strings.TrimSpace(blockID)
	if session == "" || blockID == "" {
		return nil, errors.New("headless driver: session and blockID must not be empty")
	}
	d.mu.RLock()
	blk, ok := d.blocks[blockKey(session, blockID)]
	d.mu.RUnlock()
	if !ok {
		return nil, fmt.Errorf("headless driver: block %q not found in session %q", blockID, session)
	}
	return blk, nil
}

func blockKey(session, blockID string) string {
	return session + "\x00" + blockID
}

func openLinuxPTY() (master, slave *os.File, err error) {
	master, err = os.OpenFile("/dev/ptmx", os.O_RDWR|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, nil, fmt.Errorf("headless driver: open /dev/ptmx: %w", err)
	}
	cleanupMaster := true
	defer func() {
		if cleanupMaster {
			_ = master.Close()
		}
	}()

	var unlock int32
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, master.Fd(), ioctlTIOCSPTLCK, uintptr(unsafe.Pointer(&unlock))); errno != 0 {
		return nil, nil, fmt.Errorf("headless driver: TIOCSPTLCK: %w", errno)
	}

	var ptn uint32
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, master.Fd(), ioctlTIOCGPTN, uintptr(unsafe.Pointer(&ptn))); errno != 0 {
		return nil, nil, fmt.Errorf("headless driver: TIOCGPTN: %w", errno)
	}

	ptsPath := "/dev/pts/" + strconv.FormatUint(uint64(ptn), 10)
	slave, err = os.OpenFile(ptsPath, os.O_RDWR|syscall.O_NOCTTY|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, nil, fmt.Errorf("headless driver: open %s: %w", ptsPath, err)
	}

	ws := ptyWinSize{
		Rows: defaultPTYRows,
		Cols: defaultPTYCols,
	}
	if _, _, errno := syscall.Syscall(syscall.SYS_IOCTL, master.Fd(), ioctlTIOCSWINSZ, uintptr(unsafe.Pointer(&ws))); errno != 0 {
		_ = slave.Close()
		return nil, nil, fmt.Errorf("headless driver: TIOCSWINSZ: %w", errno)
	}

	cleanupMaster = false
	return master, slave, nil
}

func buildBlockEnv(extra map[string]string) []string {
	merged := make(map[string]string)
	for _, entry := range os.Environ() {
		if k, v, ok := strings.Cut(entry, "="); ok {
			merged[k] = v
		}
	}
	if _, ok := merged["TERM"]; !ok {
		merged["TERM"] = "xterm-256color"
	}
	for k, v := range extra {
		merged[k] = v
	}
	keys := make([]string, 0, len(merged))
	for k := range merged {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, k+"="+merged[k])
	}
	return out
}
