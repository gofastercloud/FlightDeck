package fleet

import (
	"context"
	"errors"
	"io"
	"sync/atomic"
	"testing"
	"time"
)

func TestRunFleetDashWakesOnRexEventHub(t *testing.T) {
	t.Parallel()
	pr, pw := io.Pipe()
	defer func() { _ = pw.Close() }()

	hub := NewRexEventHub(RexEventClientOptions{
		All:               true,
		ReconcileInterval: -1,
		InitialBackoff:    10 * time.Millisecond,
		MaxBackoff:        20 * time.Millisecond,
		Opener: func(ctx context.Context, host, session string, all bool) (io.ReadCloser, error) {
			if host == "local" {
				return pr, nil
			}
			return nil, errors.New("unexpected host")
		},
	})
	hub.AddHost("local")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var renders atomic.Int32
	rendered := make(chan int32, 8)
	done := make(chan error, 1)
	go func() {
		done <- RunFleetDash(ctx, FleetDashOptions{
			Interval:          10 * time.Second,
			ReconcileInterval: 30 * time.Second,
			Debounce:          5 * time.Millisecond,
			EventHub:          hub,
			Render: func(context.Context) error {
				n := renders.Add(1)
				select {
				case rendered <- n:
				default:
				}
				return nil
			},
		})
	}()

	// Initial render arrives immediately.
	select {
	case n := <-rendered:
		if n != 1 {
			t.Fatalf("initial render count = %d, want 1", n)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for initial render")
	}

	// Emit a Rex event on the local stream; RunFleetDash should wake well before 10s.
	if _, err := io.WriteString(pw, `{"type":"block.custom","session":"BS-app","status":"working"}`+"\n"); err != nil {
		t.Fatalf("write event: %v", err)
	}

	select {
	case n := <-rendered:
		if n < 2 {
			t.Fatalf("expected second render after Rex event, got %d", n)
		}
	case <-time.After(1 * time.Second):
		t.Fatal("timed out waiting for event-driven fleet dash refresh")
	}

	cancel()
	_ = pw.Close()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("RunFleetDash() error = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for RunFleetDash to exit")
	}
}

func TestRunFleetDashFallsBackToPollingWhenStreamUnavailable(t *testing.T) {
	t.Parallel()
	hub := NewRexEventHub(RexEventClientOptions{
		All:               true,
		ReconcileInterval: -1,
		InitialBackoff:    10 * time.Millisecond,
		MaxBackoff:        20 * time.Millisecond,
		Opener: func(ctx context.Context, host, session string, all bool) (io.ReadCloser, error) {
			return nil, errors.New("rex daemon unavailable")
		},
	})
	hub.AddHost("local")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var renders atomic.Int32
	done := make(chan error, 1)
	go func() {
		done <- RunFleetDash(ctx, FleetDashOptions{
			Interval:          30 * time.Millisecond,
			ReconcileInterval: 10 * time.Second,
			Debounce:          5 * time.Millisecond,
			EventHub:          hub,
			Render: func(context.Context) error {
				if renders.Add(1) >= 3 {
					cancel()
				}
				return nil
			},
		})
	}()

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("RunFleetDash() error = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for fallback polling renders")
	}

	if got := renders.Load(); got < 3 {
		t.Fatalf("renders = %d, want >= 3 via polling fallback", got)
	}
}

func TestRunFleetDashImmediateTriggerAndOnce(t *testing.T) {
	t.Parallel()
	var onceCount atomic.Int32
	if err := RunFleetDash(context.Background(), FleetDashOptions{
		Once: true,
		Render: func(context.Context) error {
			onceCount.Add(1)
			return nil
		},
	}); err != nil {
		t.Fatalf("RunFleetDash(Once) error = %v", err)
	}
	if got := onceCount.Load(); got != 1 {
		t.Fatalf("Once render count = %d, want 1", got)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	immediate := make(chan struct{}, 1)
	rendered := make(chan int32, 4)
	var count atomic.Int32
	done := make(chan error, 1)
	go func() {
		done <- RunFleetDash(ctx, FleetDashOptions{
			Interval:         10 * time.Second,
			ImmediateTrigger: immediate,
			Render: func(context.Context) error {
				n := count.Add(1)
				select {
				case rendered <- n:
				default:
				}
				return nil
			},
		})
	}()

	<-rendered
	immediate <- struct{}{}
	select {
	case n := <-rendered:
		if n != 2 {
			t.Fatalf("render after ImmediateTrigger = %d, want 2", n)
		}
	case <-time.After(1 * time.Second):
		t.Fatal("timed out waiting for ImmediateTrigger render")
	}

	cancel()
	<-done
}
