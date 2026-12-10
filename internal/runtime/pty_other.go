//go:build !linux

package runtime

import (
	"context"
	"errors"
)

// ErrHeadlessUnsupported indicates that the headless PTY runtime is only
// implemented on Linux hosts.
var ErrHeadlessUnsupported = errors.New("headless PTY runtime is only supported on Linux")

// HeadlessOptions configures NewHeadlessPTYDriver.
type HeadlessOptions struct {
	RingBufferBytes int
}

// HeadlessPTYDriver is a non-Linux stub returning ErrHeadlessUnsupported.
type HeadlessPTYDriver struct{}

// NewHeadlessPTYDriver returns ErrHeadlessUnsupported on non-Linux platforms.
func NewHeadlessPTYDriver(_ HeadlessOptions) (Driver, error) {
	return nil, ErrHeadlessUnsupported
}

// Name returns RuntimeHeadless ("headless").
func (d *HeadlessPTYDriver) Name() string {
	return RuntimeHeadless
}

// EnsureSession returns ErrHeadlessUnsupported on non-Linux platforms.
func (d *HeadlessPTYDriver) EnsureSession(_ context.Context, _, _ string) error {
	return ErrHeadlessUnsupported
}

// SpawnBlock returns ErrHeadlessUnsupported on non-Linux platforms.
func (d *HeadlessPTYDriver) SpawnBlock(_ context.Context, _ BlockSpec) (string, error) {
	return "", ErrHeadlessUnsupported
}

// CloseBlock returns ErrHeadlessUnsupported on non-Linux platforms.
func (d *HeadlessPTYDriver) CloseBlock(_ context.Context, _, _ string) error {
	return ErrHeadlessUnsupported
}

// ListBlocks returns ErrHeadlessUnsupported on non-Linux platforms.
func (d *HeadlessPTYDriver) ListBlocks(_ context.Context, _ string) ([]BlockStatus, error) {
	return nil, ErrHeadlessUnsupported
}

// SendInput returns ErrHeadlessUnsupported on non-Linux platforms.
func (d *HeadlessPTYDriver) SendInput(_ context.Context, _, _ string, _ []byte) error {
	return ErrHeadlessUnsupported
}

// CaptureTail returns ErrHeadlessUnsupported on non-Linux platforms.
func (d *HeadlessPTYDriver) CaptureTail(_ context.Context, _, _ string, _ int) (string, error) {
	return "", ErrHeadlessUnsupported
}

// TransferFile returns ErrHeadlessUnsupported on non-Linux platforms.
func (d *HeadlessPTYDriver) TransferFile(_ context.Context, _, _ string) error {
	return ErrHeadlessUnsupported
}
