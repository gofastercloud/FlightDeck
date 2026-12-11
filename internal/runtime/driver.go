// Package runtime defines the execution runtime seam for BorderSquirrel sessions,
// blocks, terminal I/O, and file transfers.
package runtime

import (
	"context"
	"fmt"
	"strings"
)

const (
	// RuntimeRex is the default local/remote Rex terminal multiplexer runtime.
	RuntimeRex = "rex"
	// RuntimeHeadless is the Linux headless PTY runtime without Rex.
	RuntimeHeadless = "headless"
)

// ProgramStatus represents the OSC 7501 lifecycle state of a running block.
type ProgramStatus string

const (
	StatusUnknown ProgramStatus = ""
	StatusIdle    ProgramStatus = "idle"
	StatusWorking ProgramStatus = "working"
	StatusBlocked ProgramStatus = "blocked"
	StatusDone    ProgramStatus = "done"
	StatusError   ProgramStatus = "error"
)

// BlockSpec describes a process to launch inside a runtime session block.
type BlockSpec struct {
	Session string
	Label   string            // "orchestrator", "dash", "prs", "tests", or worker ID
	Workdir string
	Argv    []string
	Env     map[string]string // non-secret runtime env (ports, role, scratch dir)
}

// BlockStatus reports the current process and OSC 7501 state of a block.
type BlockStatus struct {
	BlockID string
	Label   string
	PID     int
	PGID    int
	Alive   bool
	OSC7501 ProgramStatus // idle | working | blocked | done | error
}

// Driver abstracts session, block, terminal I/O, and file transfer operations
// across Rex and headless Linux PTY backends.
type Driver interface {
	Name() string // "rex" (default) | "headless"
	EnsureSession(ctx context.Context, name, workdir string) error
	SpawnBlock(ctx context.Context, spec BlockSpec) (blockID string, err error)
	CloseBlock(ctx context.Context, session, blockID string) error
	ListBlocks(ctx context.Context, session string) ([]BlockStatus, error)
	SendInput(ctx context.Context, session, blockID string, data []byte) error
	CaptureTail(ctx context.Context, session, blockID string, lines int) (string, error)
	TransferFile(ctx context.Context, src, dst string) error
}

// DriverOptions configures NewDriver.
type DriverOptions struct {
	Runtime         string
	Host            string
	Runner          RunFunc
	RingBufferBytes int
}

// NewDriver constructs the requested runtime Driver ("rex" or "headless").
// An empty Runtime defaults to RuntimeRex.
func NewDriver(opts DriverOptions) (Driver, error) {
	rt := strings.ToLower(strings.TrimSpace(opts.Runtime))
	if rt == "" {
		rt = RuntimeRex
	}
	switch rt {
	case RuntimeRex:
		return NewRexDriver(RexDriverOptions{
			Host:   opts.Host,
			Runner: opts.Runner,
		}), nil
	case RuntimeHeadless:
		return NewHeadlessPTYDriver(HeadlessOptions{
			RingBufferBytes: opts.RingBufferBytes,
		})
	default:
		return nil, fmt.Errorf("unknown runtime %q: must be %q or %q", opts.Runtime, RuntimeRex, RuntimeHeadless)
	}
}
