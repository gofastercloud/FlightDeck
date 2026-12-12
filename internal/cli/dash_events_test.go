package cli

import (
	"context"
	"errors"
	"github.com/gofastercloud/bordersquirrel/internal/fleet"
	"io"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gofastercloud/bordersquirrel/internal/dash"
)

func TestDashRexEventClientWakesRefreshLoop(t *testing.T) {
	pr, pw := io.Pipe()
	defer func() { _ = pw.Close() }()

	client := fleet.NewRexEventClient(fleet.RexEventClientOptions{
		Session:           "BS-demo",
		ReconcileInterval: -1,
		InitialBackoff:    10 * time.Millisecond,
		MaxBackoff:        20 * time.Millisecond,
		Opener: func(ctx context.Context, host, session string, all bool) (io.ReadCloser, error) {
			if session != "BS-demo" || all {
				t.Errorf("unexpected opener args: session=%q all=%v", session, all)
			}
			return pr, nil
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	evCh, unsub := client.Subscribe()
	defer unsub()
	go func() {
		_ = client.Run(ctx)
	}()

	eventTrigger := make(chan struct{}, 1)
	go func() {
		defer close(eventTrigger)
		for {
			select {
			case <-ctx.Done():
				return
			case ev, ok := <-evCh:
				if !ok {
					return
				}
				if ev.Kind != fleet.RexEventStreamError {
					dash.NotifyTrigger(eventTrigger)
				}
			}
		}
	}()

	var ticks atomic.Int32
	ticked := make(chan int32, 4)
	done := make(chan error, 1)
	go func() {
		done <- dash.RunRefreshLoop(ctx, dash.RefreshLoopOptions{
			PollInterval:      10 * time.Second,
			ReconcileInterval: 30 * time.Second,
			Debounce:          5 * time.Millisecond,
			EventTrigger:      eventTrigger,
		}, func(context.Context) error {
			n := ticks.Add(1)
			select {
			case ticked <- n:
			default:
			}
			return nil
		})
	}()

	// Initial refresh.
	select {
	case n := <-ticked:
		if n != 1 {
			t.Fatalf("initial tick = %d, want 1", n)
		}
	case <-time.After(1 * time.Second):
		t.Fatal("timed out waiting for initial refresh")
	}

	// Write a Rex event for BS-demo and verify immediate wakeup.
	if _, err := io.WriteString(pw, `{"type":"session.changed","session":"BS-demo"}`+"\n"); err != nil {
		t.Fatalf("write event: %v", err)
	}

	select {
	case n := <-ticked:
		if n < 2 {
			t.Fatalf("expected tick >= 2 after Rex event, got %d", n)
		}
	case <-time.After(1 * time.Second):
		t.Fatal("timed out waiting for Rex event wakeup")
	}

	cancel()
	_ = pw.Close()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("RunRefreshLoop() error = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for RunRefreshLoop exit")
	}
}

func TestDashRexEventClientFallbackOnStreamError(t *testing.T) {
	client := fleet.NewRexEventClient(fleet.RexEventClientOptions{
		Session:           "BS-demo",
		ReconcileInterval: -1,
		InitialBackoff:    10 * time.Millisecond,
		MaxBackoff:        20 * time.Millisecond,
		Opener: func(ctx context.Context, host, session string, all bool) (io.ReadCloser, error) {
			return nil, errors.New("rex unavailable")
		},
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	evCh, unsub := client.Subscribe()
	defer unsub()
	go func() {
		_ = client.Run(ctx)
	}()

	pollInterval := 25 * time.Millisecond
	eventTrigger := make(chan struct{}, 1)
	go func() {
		defer close(eventTrigger)
		streamHealthy := false
		fallbackTicker := time.NewTicker(pollInterval)
		defer fallbackTicker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case ev, ok := <-evCh:
				if !ok {
					return
				}
				if ev.Kind == fleet.RexEventStreamError {
					streamHealthy = false
				} else {
					streamHealthy = true
					dash.NotifyTrigger(eventTrigger)
				}
			case <-fallbackTicker.C:
				if !streamHealthy {
					dash.NotifyTrigger(eventTrigger)
				}
			}
		}
	}()

	var ticks atomic.Int32
	done := make(chan error, 1)
	go func() {
		done <- dash.RunRefreshLoop(ctx, dash.RefreshLoopOptions{
			PollInterval:      pollInterval,
			ReconcileInterval: 10 * time.Second,
			Debounce:          5 * time.Millisecond,
			EventTrigger:      eventTrigger,
		}, func(context.Context) error {
			if ticks.Add(1) >= 3 {
				cancel()
			}
			return nil
		})
	}()

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("RunRefreshLoop() error = %v, want context.Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for fallback ticks")
	}
	if got := ticks.Load(); got < 3 {
		t.Fatalf("ticks = %d, want >= 3", got)
	}
}

func TestFleetDashHubResolvesLocalAndRemote(t *testing.T) {
	hosts := ResolveWebRexEventHosts(context.Background(), WebRexEventHubOptions{
		Hosts: []string{"local", "hobby-pi"},
	})
	if len(hosts) != 2 || hosts[0] != "local" || hosts[1] != "hobby-pi" {
		t.Fatalf("hosts = %v, want [local hobby-pi]", hosts)
	}

	pr, pw := io.Pipe()
	defer func() { _ = pw.Close() }()

	hub := fleet.NewRexEventHub(fleet.RexEventClientOptions{
		All:               true,
		ReconcileInterval: -1,
		InitialBackoff:    10 * time.Millisecond,
		MaxBackoff:        20 * time.Millisecond,
		Opener: func(ctx context.Context, host, session string, all bool) (io.ReadCloser, error) {
			if host == "hobby-pi" {
				return pr, nil
			}
			return nil, errors.New("local unavailable")
		},
	})
	for _, h := range hosts {
		hub.AddHost(h)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	rendered := make(chan int32, 4)
	var count atomic.Int32
	done := make(chan error, 1)
	go func() {
		done <- fleet.RunFleetDash(ctx, fleet.FleetDashOptions{
			Interval:          10 * time.Second,
			ReconcileInterval: 30 * time.Second,
			Debounce:          5 * time.Millisecond,
			EventHub:          hub,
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
	if _, err := io.WriteString(pw, `{"type":"window.created","session":"BS-pi-app"}`+"\n"); err != nil {
		t.Fatalf("write remote event: %v", err)
	}

	select {
	case n := <-rendered:
		if n < 2 {
			t.Fatalf("expected remote event wakeup, got %d", n)
		}
	case <-time.After(1 * time.Second):
		t.Fatal("timed out waiting for remote host wakeup")
	}

	cancel()
	_ = pw.Close()
	<-done
}
