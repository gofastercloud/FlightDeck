package dash

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os/exec"
	"sync"
	"time"
)

// QuotaWindow identifies the reset cadence of a quota bucket.
type QuotaWindow string

const (
	Window5h     QuotaWindow = "5h"
	WindowWeekly QuotaWindow = "weekly"
)

// QuotaBucket holds usage and burn-rate metrics for a single quota bucket.
type QuotaBucket struct {
	ID                string
	Name              string
	Window            QuotaWindow
	RemainingFraction float64
	UsedPct           float64
	ResetTime         time.Time
	TimeUntilReset    time.Duration
	BurnRatePerHour   float64
	BurnRateLive      bool
	TimeToEmpty       time.Duration
	WillExhaust       bool
	ProjectedEndPct   float64
}

// QuotaGroup represents a model family group (e.g., Gemini Models).
type QuotaGroup struct {
	Name    string
	Buckets []QuotaBucket
}

// QuotaSnapshot is the parsed quota state at a point in time.
type QuotaSnapshot struct {
	FetchedAt time.Time
	Groups    []QuotaGroup
	Err       string
	Stale     bool
}

type agyUsageResponse struct {
	Status  string `json:"status"`
	Command struct {
		Name string `json:"name"`
		Data struct {
			Groups []struct {
				Name    string `json:"name"`
				Buckets []struct {
					ID                string  `json:"id"`
					Name              string  `json:"name"`
					Window            string  `json:"window"`
					RemainingFraction float64 `json:"remaining_fraction"`
					ResetTime         string  `json:"reset_time"`
				} `json:"buckets"`
			} `json:"groups"`
		} `json:"data"`
	} `json:"command"`
}

// ParseAgyUsageJSON parses the output of `agy usage --json` and computes initial metrics.
func ParseAgyUsageJSON(raw []byte, now time.Time) (*QuotaSnapshot, error) {
	if now.IsZero() {
		now = time.Now()
	}
	var resp agyUsageResponse
	if err := json.Unmarshal(raw, &resp); err != nil {
		return nil, fmt.Errorf("parse agy usage json: %w", err)
	}
	if resp.Status != "SUCCESS" {
		return nil, fmt.Errorf("agy usage status: %q", resp.Status)
	}

	snap := &QuotaSnapshot{
		FetchedAt: now,
		Groups:    make([]QuotaGroup, 0, len(resp.Command.Data.Groups)),
	}

	for _, g := range resp.Command.Data.Groups {
		qg := QuotaGroup{
			Name:    g.Name,
			Buckets: make([]QuotaBucket, 0, len(g.Buckets)),
		}
		for _, rb := range g.Buckets {
			rem := rb.RemainingFraction
			if rem < 0 {
				rem = 0
			} else if rem > 1 {
				rem = 1
			}

			var resetTime time.Time
			if rb.ResetTime != "" {
				if parsed, err := time.Parse(time.RFC3339, rb.ResetTime); err == nil && parsed.Year() > 1970 {
					resetTime = parsed
				}
			}

			var timeUntilReset time.Duration
			if !resetTime.IsZero() && resetTime.After(now) {
				timeUntilReset = resetTime.Sub(now)
			}

			b := QuotaBucket{
				ID:                rb.ID,
				Name:              rb.Name,
				Window:            QuotaWindow(rb.Window),
				RemainingFraction: rem,
				UsedPct:           (1 - rem) * 100,
				ResetTime:         resetTime,
				TimeUntilReset:    timeUntilReset,
			}
			computeBucketMetrics(&b, 0)
			qg.Buckets = append(qg.Buckets, b)
		}
		snap.Groups = append(snap.Groups, qg)
	}

	return snap, nil
}

func windowDuration(w QuotaWindow) time.Duration {
	switch w {
	case Window5h:
		return 5 * time.Hour
	case WindowWeekly:
		return 7 * 24 * time.Hour
	default:
		return 0
	}
}

func computeBucketMetrics(b *QuotaBucket, liveRatePerHour float64) {
	b.BurnRatePerHour = 0
	b.BurnRateLive = false
	b.TimeToEmpty = 0
	b.WillExhaust = false
	b.ProjectedEndPct = b.UsedPct

	winDur := windowDuration(b.Window)

	if liveRatePerHour > 0 {
		b.BurnRatePerHour = liveRatePerHour
		b.BurnRateLive = true
	} else if b.UsedPct > 0 && !b.ResetTime.IsZero() && winDur > 0 {
		elapsed := winDur - b.TimeUntilReset
		if elapsed >= 2*time.Minute {
			b.BurnRatePerHour = b.UsedPct / elapsed.Hours()
			b.BurnRateLive = false
		}
	}

	if b.BurnRatePerHour > 0 && b.TimeUntilReset > 0 {
		hoursToEmpty := (b.RemainingFraction * 100) / b.BurnRatePerHour
		b.TimeToEmpty = time.Duration(hoursToEmpty * float64(time.Hour))
		if b.TimeToEmpty < b.TimeUntilReset {
			b.WillExhaust = true
			b.ProjectedEndPct = 100
		} else {
			b.WillExhaust = false
			b.ProjectedEndPct = math.Min(100, b.UsedPct+b.BurnRatePerHour*b.TimeUntilReset.Hours())
		}
	}
}

type quotaSample struct {
	ts                time.Time
	remainingFraction float64
	resetTime         time.Time
}

// QuotaTracker maintains an in-memory rolling sample buffer per bucket ID
// to compute live burn rates across polls.
type QuotaTracker struct {
	MaxAge     time.Duration
	MaxSamples int

	mu      sync.Mutex
	samples map[string][]quotaSample
}

// NewQuotaTracker creates a QuotaTracker with default 30m retention and 120-sample cap.
func NewQuotaTracker() *QuotaTracker {
	return &QuotaTracker{
		MaxAge:     30 * time.Minute,
		MaxSamples: 120,
		samples:    make(map[string][]quotaSample),
	}
}

// Record ingests a QuotaSnapshot, detects window rollovers, prunes stale samples,
// and updates each bucket's live burn-rate metrics.
func (t *QuotaTracker) Record(snap *QuotaSnapshot, now time.Time) {
	if snap == nil {
		return
	}
	if now.IsZero() {
		now = time.Now()
	}

	maxAge := t.MaxAge
	if maxAge <= 0 {
		maxAge = 30 * time.Minute
	}
	maxSamples := t.MaxSamples
	if maxSamples <= 0 {
		maxSamples = 120
	}

	t.mu.Lock()
	defer t.mu.Unlock()
	if t.samples == nil {
		t.samples = make(map[string][]quotaSample)
	}

	for gi := range snap.Groups {
		for bi := range snap.Groups[gi].Buckets {
			b := &snap.Groups[gi].Buckets[bi]
			buf := t.samples[b.ID]

			// Detect window rollover: ResetTime advancing by >1m, or zero<->non-zero transition.
			if len(buf) > 0 {
				last := buf[len(buf)-1]
				zeroChanged := last.resetTime.IsZero() != b.ResetTime.IsZero()
				advanced := !last.resetTime.IsZero() && !b.ResetTime.IsZero() && b.ResetTime.Sub(last.resetTime) > time.Minute
				if zeroChanged || advanced {
					buf = nil
				}
			}

			buf = append(buf, quotaSample{
				ts:                now,
				remainingFraction: b.RemainingFraction,
				resetTime:         b.ResetTime,
			})

			// Prune samples older than MaxAge.
			cutoff := now.Add(-maxAge)
			keepFrom := 0
			for keepFrom < len(buf) && buf[keepFrom].ts.Before(cutoff) {
				keepFrom++
			}
			if keepFrom > 0 {
				buf = append([]quotaSample(nil), buf[keepFrom:]...)
			}

			// Enforce MaxSamples cap.
			if len(buf) > maxSamples {
				buf = append([]quotaSample(nil), buf[len(buf)-maxSamples:]...)
			}

			t.samples[b.ID] = buf

			liveRate := 0.0
			if len(buf) >= 2 {
				oldest := buf[0]
				curr := buf[len(buf)-1]
				dt := curr.ts.Sub(oldest.ts)
				consumed := oldest.remainingFraction - curr.remainingFraction
				if dt >= time.Minute && consumed > 0.001 {
					liveRate = (consumed * 100) / dt.Hours()
				}
			}

			computeBucketMetrics(b, liveRate)
		}
	}
}

// FetchAgyUsage executes `agy usage --json` and parses the resulting QuotaSnapshot.
func FetchAgyUsage(ctx context.Context, agyBin string, now time.Time) (*QuotaSnapshot, error) {
	if agyBin == "" {
		agyBin = "agy"
	}
	if now.IsZero() {
		now = time.Now()
	}
	cmd := exec.CommandContext(ctx, agyBin, "usage", "--json")
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("exec %s usage --json: %w", agyBin, err)
	}
	return ParseAgyUsageJSON(out, now)
}

// QuotaPoller periodically polls quota usage and maintains the latest snapshot.
type QuotaPoller struct {
	Interval  time.Duration
	Timeout   time.Duration
	FetchFunc func(ctx context.Context) (*QuotaSnapshot, error)

	tracker *QuotaTracker
	mu      sync.RWMutex
	last    *QuotaSnapshot
}

// NewQuotaPoller creates a QuotaPoller with 60s interval, 10s timeout, and FetchAgyUsage.
func NewQuotaPoller() *QuotaPoller {
	return &QuotaPoller{
		Interval: 60 * time.Second,
		Timeout:  10 * time.Second,
		FetchFunc: func(ctx context.Context) (*QuotaSnapshot, error) {
			return FetchAgyUsage(ctx, "agy", time.Now())
		},
		tracker: NewQuotaTracker(),
	}
}

// Start polls immediately and then on Interval until ctx is canceled.
func (p *QuotaPoller) Start(ctx context.Context) {
	interval := p.Interval
	if interval <= 0 {
		interval = 60 * time.Second
	}
	p.FetchOnce(ctx)

	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			p.FetchOnce(ctx)
		}
	}
}

// FetchOnce executes a single poll with Timeout, updates QuotaTracker, and stores the snapshot.
// On error, any previously successful snapshot is preserved with Stale=true and Err set.
func (p *QuotaPoller) FetchOnce(ctx context.Context) *QuotaSnapshot {
	timeout := p.Timeout
	if timeout <= 0 {
		timeout = 10 * time.Second
	}
	fetchFn := p.FetchFunc
	if fetchFn == nil {
		fetchFn = func(c context.Context) (*QuotaSnapshot, error) {
			return FetchAgyUsage(c, "agy", time.Now())
		}
	}
	if p.tracker == nil {
		p.tracker = NewQuotaTracker()
	}

	fetchCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	snap, err := fetchFn(fetchCtx)
	if err == nil && snap != nil {
		now := snap.FetchedAt
		if now.IsZero() {
			now = time.Now()
			snap.FetchedAt = now
		}
		p.tracker.Record(snap, now)
		snap.Stale = false
		snap.Err = ""

		p.mu.Lock()
		p.last = cloneQuotaSnapshot(snap)
		p.mu.Unlock()
		return snap
	}

	errMsg := "unknown error"
	if err != nil {
		errMsg = err.Error()
	} else if snap == nil {
		errMsg = "empty quota snapshot"
	}

	p.mu.Lock()
	defer p.mu.Unlock()
	if p.last != nil && len(p.last.Groups) > 0 {
		stale := cloneQuotaSnapshot(p.last)
		stale.Stale = true
		stale.Err = errMsg
		p.last = stale
		return cloneQuotaSnapshot(stale)
	}

	errSnap := &QuotaSnapshot{
		FetchedAt: time.Now(),
		Err:       errMsg,
	}
	p.last = errSnap
	return cloneQuotaSnapshot(errSnap)
}

// Snapshot returns the most recent QuotaSnapshot (or nil if none has been fetched yet).
func (p *QuotaPoller) Snapshot() *QuotaSnapshot {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return cloneQuotaSnapshot(p.last)
}

func cloneQuotaSnapshot(s *QuotaSnapshot) *QuotaSnapshot {
	if s == nil {
		return nil
	}
	cp := *s
	if s.Groups != nil {
		cp.Groups = make([]QuotaGroup, len(s.Groups))
		for i, g := range s.Groups {
			cp.Groups[i] = g
			if g.Buckets != nil {
				cp.Groups[i].Buckets = append([]QuotaBucket(nil), g.Buckets...)
			}
		}
	}
	return &cp
}
