package dash

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"
)

func TestEffectiveIntervalAndNotifyTrigger(t *testing.T) {
	t.Parallel()
	ch := make(chan struct{}, 1)

	if got := (RefreshLoopOptions{}).EffectiveInterval(); got != DefaultPollInterval {
		t.Fatalf("nil trigger default = %v, want %v", got, DefaultPollInterval)
	}
	if got := (RefreshLoopOptions{PollInterval: 5 * time.Second}).EffectiveInterval(); got != 5*time.Second {
		t.Fatalf("nil trigger custom = %v, want 5s", got)
	}
	if got := (RefreshLoopOptions{EventTrigger: ch, PollInterval: 2 * time.Second}).EffectiveInterval(); got != DefaultReconcileInterval {
		t.Fatalf("active trigger default = %v, want %v", got, DefaultReconcileInterval)
	}
	if got := (RefreshLoopOptions{EventTrigger: ch, ReconcileInterval: 45 * time.Second}).EffectiveInterval(); got != 45*time.Second {
		t.Fatalf("active trigger custom = %v, want 45s", got)
	}

	// NotifyTrigger must never block on nil or full channels.
	NotifyTrigger(nil)
	NotifyTrigger(ch)
	NotifyTrigger(ch)
	if len(ch) != 1 {
		t.Fatalf("expected coalesced buffered signal len=1, got %d", len(ch))
	}
}

func TestRunRefreshLoopEventTriggerImmediate(t *testing.T) {
	t.Parallel()
	trigger := make(chan struct{}, 4)
	refreshed := make(chan time.Time, 8)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- RunRefreshLoop(ctx, RefreshLoopOptions{
			ReconcileInterval: 30 * time.Second,
			Debounce:          5 * time.Millisecond,
			EventTrigger:      trigger,
			SkipInitial:       true,
		}, func(context.Context) error {
			refreshed <- time.Now()
			return nil
		})
	}()

	start := time.Now()
	NotifyTrigger(trigger)

	select {
	case ts := <-refreshed:
		if elapsed := ts.Sub(start); elapsed > 500*time.Millisecond {
			t.Fatalf("expected fast event refresh, took %v", elapsed)
		}
	case <-time.After(1 * time.Second):
		t.Fatal("timed out waiting for EventTrigger refresh")
	}

	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
}

func TestRunRefreshLoopDebounceCoalescesBurst(t *testing.T) {
	t.Parallel()
	trigger := make(chan struct{}, 32)
	var count atomic.Int32
	refreshed := make(chan struct{}, 16)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- RunRefreshLoop(ctx, RefreshLoopOptions{
			ReconcileInterval: 30 * time.Second,
			Debounce:          30 * time.Millisecond,
			EventTrigger:      trigger,
			SkipInitial:       true,
		}, func(context.Context) error {
			count.Add(1)
			refreshed <- struct{}{}
			return nil
		})
	}()

	for i := 0; i < 20; i++ {
		NotifyTrigger(trigger)
		time.Sleep(500 * time.Microsecond)
	}

	select {
	case <-refreshed:
	case <-time.After(1 * time.Second):
		t.Fatal("timed out waiting for coalesced refresh")
	}

	// Allow any stray timers to settle; burst must not produce 20 refreshes.
	time.Sleep(60 * time.Millisecond)
	if got := count.Load(); got < 1 || got > 2 {
		t.Fatalf("expected burst to coalesce into 1-2 refreshes, got %d", got)
	}

	cancel()
	<-done
}

func TestRunRefreshLoopNilEventTriggerPreservesPolling(t *testing.T) {
	t.Parallel()
	var count atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- RunRefreshLoop(ctx, RefreshLoopOptions{
			PollInterval: 15 * time.Millisecond,
			EventTrigger: nil,
		}, func(context.Context) error {
			if count.Add(1) >= 3 {
				cancel()
			}
			return nil
		})
	}()

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
	case <-time.After(1 * time.Second):
		t.Fatal("timed out waiting for polling loop")
	}
	if got := count.Load(); got < 3 {
		t.Fatalf("expected at least 3 poll refreshes, got %d", got)
	}
}

func TestRunRefreshLoopEventTriggerCloseFallsBackToPoll(t *testing.T) {
	t.Parallel()
	trigger := make(chan struct{})
	var count atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- RunRefreshLoop(ctx, RefreshLoopOptions{
			PollInterval:      15 * time.Millisecond,
			ReconcileInterval: 30 * time.Second,
			EventTrigger:      trigger,
			SkipInitial:       true,
		}, func(context.Context) error {
			if count.Add(1) >= 2 {
				cancel()
			}
			return nil
		})
	}()

	close(trigger)

	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
	case <-time.After(1 * time.Second):
		t.Fatal("timed out waiting for fallback polling after trigger close")
	}
	if got := count.Load(); got < 2 {
		t.Fatalf("expected fallback poll refreshes, got %d", got)
	}
}

func TestRunRefreshLoopImmediateTrigger(t *testing.T) {
	t.Parallel()
	immediate := make(chan struct{}, 1)
	refreshed := make(chan struct{}, 4)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- RunRefreshLoop(ctx, RefreshLoopOptions{
			ReconcileInterval: 30 * time.Second,
			Debounce:          500 * time.Millisecond,
			ImmediateTrigger:  immediate,
			SkipInitial:       true,
		}, func(context.Context) error {
			refreshed <- struct{}{}
			return nil
		})
	}()

	NotifyTrigger(immediate)
	select {
	case <-refreshed:
	case <-time.After(200 * time.Millisecond):
		t.Fatal("expected ImmediateTrigger to bypass debounce")
	}

	cancel()
	<-done
}
