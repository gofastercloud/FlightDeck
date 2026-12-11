package dash

import (
	"context"
	"time"
)

const (
	// DefaultPollInterval is the fallback polling interval used when no
	// event-wakeup trigger channel is configured.
	DefaultPollInterval = 2 * time.Second

	// DefaultReconcileInterval is the slow safety-net reconciliation interval
	// used when an EventTrigger channel is active.
	DefaultReconcileInterval = 30 * time.Second

	// DefaultEventDebounce is the leading-window debounce duration used to
	// coalesce bursts of EventTrigger signals into a single refresh.
	DefaultEventDebounce = 25 * time.Millisecond
)

// RefreshLoopOptions configures RunRefreshLoop.
type RefreshLoopOptions struct {
	// PollInterval is used when EventTrigger is nil (defaults to DefaultPollInterval).
	PollInterval time.Duration

	// ReconcileInterval is the slow safety-net interval used when EventTrigger
	// is non-nil (defaults to DefaultReconcileInterval).
	ReconcileInterval time.Duration

	// Debounce coalesces rapid bursts on EventTrigger into one refresh.
	// Zero defaults to DefaultEventDebounce; negative values disable debouncing.
	Debounce time.Duration

	// EventTrigger optionally wakes the loop for an immediate (debounced) refresh.
	EventTrigger <-chan struct{}

	// ImmediateTrigger optionally wakes the loop without debouncing (e.g. SIGWINCH).
	ImmediateTrigger <-chan struct{}

	// SkipInitial skips the initial refresh before entering the wait loop.
	SkipInitial bool
}

// EffectiveInterval returns the active background ticker interval based on
// whether EventTrigger is configured.
func (o RefreshLoopOptions) EffectiveInterval() time.Duration {
	if o.EventTrigger != nil {
		if o.ReconcileInterval > 0 {
			return o.ReconcileInterval
		}
		return DefaultReconcileInterval
	}
	if o.PollInterval > 0 {
		return o.PollInterval
	}
	return DefaultPollInterval
}

// NotifyTrigger performs a non-blocking send on ch so event producers can wake
// a refresh loop without blocking if a wakeup is already pending.
func NotifyTrigger(ch chan<- struct{}) {
	if ch == nil {
		return
	}
	select {
	case ch <- struct{}{}:
	default:
	}
}

// RunRefreshLoop runs onRefresh immediately (unless SkipInitial is true) and
// then on every EventTrigger, ImmediateTrigger, or background ticker tick
// until ctx is cancelled or onRefresh returns a non-nil error.
func RunRefreshLoop(ctx context.Context, opts RefreshLoopOptions, onRefresh func(context.Context) error) error {
	if onRefresh == nil {
		return nil
	}
	if !opts.SkipInitial {
		if err := onRefresh(ctx); err != nil {
			return err
		}
	}

	pollFallback := opts.PollInterval
	if pollFallback <= 0 {
		pollFallback = DefaultPollInterval
	}

	debounce := opts.Debounce
	if debounce == 0 {
		debounce = DefaultEventDebounce
	} else if debounce < 0 {
		debounce = 0
	}

	ticker := time.NewTicker(opts.EffectiveInterval())
	defer ticker.Stop()

	var debounceTimer *time.Timer
	var debounceCh <-chan time.Time
	defer stopRefreshTimer(&debounceTimer, &debounceCh)

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case _, ok := <-opts.ImmediateTrigger:
			if !ok {
				opts.ImmediateTrigger = nil
				continue
			}
			stopRefreshTimer(&debounceTimer, &debounceCh)
			if err := onRefresh(ctx); err != nil {
				return err
			}
		case _, ok := <-opts.EventTrigger:
			if !ok {
				// Event source closed: fall back to normal polling interval.
				opts.EventTrigger = nil
				stopRefreshTimer(&debounceTimer, &debounceCh)
				ticker.Reset(pollFallback)
				continue
			}
			if debounce == 0 {
				if err := onRefresh(ctx); err != nil {
					return err
				}
				continue
			}
			// Leading-window coalesce: arm once per burst so rapid events trigger
			// one fast refresh without starving CPU or delaying indefinitely.
			if debounceTimer == nil {
				debounceTimer = time.NewTimer(debounce)
				debounceCh = debounceTimer.C
			}
		case <-debounceCh:
			debounceTimer = nil
			debounceCh = nil
			if err := onRefresh(ctx); err != nil {
				return err
			}
		case <-ticker.C:
			stopRefreshTimer(&debounceTimer, &debounceCh)
			if err := onRefresh(ctx); err != nil {
				return err
			}
		}
	}
}

func stopRefreshTimer(timer **time.Timer, ch *<-chan time.Time) {
	if *timer != nil {
		if !(*timer).Stop() {
			select {
			case <-(*timer).C:
			default:
			}
		}
		*timer = nil
	}
	*ch = nil
}
