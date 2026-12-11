package dash

import (
	"context"
	"errors"
	"math"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

const realAgyUsageFixture = `{"status":"SUCCESS","command":{"name":"usage","data":{"groups":[
  {"name":"Gemini Models","buckets":[
    {"id":"gemini-weekly","name":"Weekly Limit Remaining","window":"weekly","remaining_fraction":0.8975207209587097,"reset_time":"2026-12-13T00:55:28Z"},
    {"id":"gemini-5h","name":"Five Hour Limit Remaining","window":"5h","remaining_fraction":0.9556424617767334,"reset_time":"2026-12-08T05:38:31Z"}
  ]},
  {"name":"Claude and GPT models","buckets":[
    {"id":"3p-weekly","name":"Weekly Limit Remaining","window":"weekly","remaining_fraction":1,"reset_time":"1970-01-01T00:00:00Z"},
    {"id":"3p-5h","name":"Five Hour Limit Remaining","window":"5h","remaining_fraction":1,"reset_time":"1970-01-01T00:00:00Z"}
  ]}
]}}}`

func TestParseAgyUsageJSON_RealFixture(t *testing.T) {
	now := time.Date(2026, 12, 8, 3, 41, 31, 0, time.UTC)
	snap, err := ParseAgyUsageJSON([]byte(realAgyUsageFixture), now)
	if err != nil {
		t.Fatalf("ParseAgyUsageJSON failed: %v", err)
	}
	if len(snap.Groups) != 2 {
		t.Fatalf("expected 2 groups, got %d", len(snap.Groups))
	}

	gem := snap.Groups[0]
	if gem.Name != "Gemini Models" || len(gem.Buckets) != 2 {
		t.Fatalf("unexpected Gemini group: %+v", gem)
	}

	wk := gem.Buckets[0]
	if wk.ID != "gemini-weekly" || wk.Window != WindowWeekly {
		t.Fatalf("unexpected weekly bucket metadata: %+v", wk)
	}
	if math.Abs(wk.UsedPct-10.2479) > 0.01 {
		t.Fatalf("expected weekly UsedPct ~10.25, got %.4f", wk.UsedPct)
	}
	if wk.BurnRateLive {
		t.Fatalf("expected BurnRateLive=false on initial parse")
	}
	if wk.BurnRatePerHour <= 0 {
		t.Fatalf("expected positive window-average burn rate, got %f", wk.BurnRatePerHour)
	}
	if wk.WillExhaust {
		t.Fatalf("expected weekly WillExhaust=false, got true")
	}

	b5h := gem.Buckets[1]
	if b5h.ID != "gemini-5h" || b5h.Window != Window5h {
		t.Fatalf("unexpected 5h bucket metadata: %+v", b5h)
	}
	if b5h.TimeUntilReset != 1*time.Hour+57*time.Minute {
		t.Fatalf("expected 1h57m until reset, got %v", b5h.TimeUntilReset)
	}
	if b5h.BurnRatePerHour <= 0 {
		t.Fatalf("expected positive 5h window-average burn rate, got %f", b5h.BurnRatePerHour)
	}

	// 3p epoch-reset buckets must have zero ResetTime and zero burn rate
	tp := snap.Groups[1]
	for _, b := range tp.Buckets {
		if !b.ResetTime.IsZero() {
			t.Errorf("expected zero ResetTime for epoch bucket %s, got %v", b.ID, b.ResetTime)
		}
		if b.TimeUntilReset != 0 {
			t.Errorf("expected zero TimeUntilReset for %s, got %v", b.ID, b.TimeUntilReset)
		}
		if b.BurnRatePerHour != 0 {
			t.Errorf("expected zero BurnRatePerHour for %s, got %f", b.ID, b.BurnRatePerHour)
		}
		if b.WillExhaust {
			t.Errorf("expected WillExhaust=false for %s", b.ID)
		}
	}
}

func TestComputeBucketMetrics_DepletionAndProjection(t *testing.T) {
	now := time.Date(2026, 12, 8, 4, 0, 0, 0, time.UTC)

	// High live burn rate that will exhaust before reset
	b := QuotaBucket{
		ID:                "gemini-5h",
		Window:            Window5h,
		RemainingFraction: 0.60,
		UsedPct:           40,
		ResetTime:         now.Add(2 * time.Hour),
		TimeUntilReset:    2 * time.Hour,
	}
	computeBucketMetrics(&b, 40.0) // 40%/h => 1h30m to empty < 2h reset
	if !b.BurnRateLive || b.BurnRatePerHour != 40.0 {
		t.Fatalf("expected live burn rate 40.0, got %v (live=%v)", b.BurnRatePerHour, b.BurnRateLive)
	}
	if !b.WillExhaust {
		t.Fatalf("expected WillExhaust=true")
	}
	if b.TimeToEmpty != 90*time.Minute {
		t.Fatalf("expected TimeToEmpty=1h30m, got %v", b.TimeToEmpty)
	}
	if b.ProjectedEndPct != 100 {
		t.Fatalf("expected ProjectedEndPct=100, got %.1f", b.ProjectedEndPct)
	}

	// Lower live burn rate that will NOT exhaust before reset
	b2 := QuotaBucket{
		ID:                "gemini-5h",
		Window:            Window5h,
		RemainingFraction: 0.80,
		UsedPct:           20,
		ResetTime:         now.Add(2 * time.Hour),
		TimeUntilReset:    2 * time.Hour,
	}
	computeBucketMetrics(&b2, 5.0) // 5%/h * 2h = +10% => 30% projected
	if b2.WillExhaust {
		t.Fatalf("expected WillExhaust=false")
	}
	if math.Abs(b2.ProjectedEndPct-30.0) > 0.01 {
		t.Fatalf("expected ProjectedEndPct=30, got %.2f", b2.ProjectedEndPct)
	}
}

func TestQuotaTracker_LiveBurnAndRollover(t *testing.T) {
	tracker := NewQuotaTracker()
	t0 := time.Date(2026, 12, 8, 4, 0, 0, 0, time.UTC)
	reset1 := t0.Add(3 * time.Hour)

	snap1 := &QuotaSnapshot{
		FetchedAt: t0,
		Groups: []QuotaGroup{{
			Name: "Gemini Models",
			Buckets: []QuotaBucket{{
				ID:                "gemini-5h",
				Window:            Window5h,
				RemainingFraction: 0.90,
				UsedPct:           10,
				ResetTime:         reset1,
				TimeUntilReset:    3 * time.Hour,
			}},
		}},
	}
	tracker.Record(snap1, t0)
	if snap1.Groups[0].Buckets[0].BurnRateLive {
		t.Fatalf("expected first sample not to produce live burn rate")
	}

	// 10 minutes later, remaining dropped from 0.90 to 0.85 (5% in 1/6 hour = 30%/h)
	t1 := t0.Add(10 * time.Minute)
	snap2 := &QuotaSnapshot{
		FetchedAt: t1,
		Groups: []QuotaGroup{{
			Name: "Gemini Models",
			Buckets: []QuotaBucket{{
				ID:                "gemini-5h",
				Window:            Window5h,
				RemainingFraction: 0.85,
				UsedPct:           15,
				ResetTime:         reset1,
				TimeUntilReset:    reset1.Sub(t1),
			}},
		}},
	}
	tracker.Record(snap2, t1)
	b2 := snap2.Groups[0].Buckets[0]
	if !b2.BurnRateLive {
		t.Fatalf("expected BurnRateLive=true after 10m")
	}
	if math.Abs(b2.BurnRatePerHour-30.0) > 0.01 {
		t.Fatalf("expected live burn rate 30.0%%/h, got %.3f", b2.BurnRatePerHour)
	}

	// Window rollover: ResetTime advances by >1m
	t2 := t1.Add(5 * time.Minute)
	reset2 := reset1.Add(5 * time.Hour)
	snap3 := &QuotaSnapshot{
		FetchedAt: t2,
		Groups: []QuotaGroup{{
			Name: "Gemini Models",
			Buckets: []QuotaBucket{{
				ID:                "gemini-5h",
				Window:            Window5h,
				RemainingFraction: 0.99,
				UsedPct:           1,
				ResetTime:         reset2,
				TimeUntilReset:    reset2.Sub(t2),
			}},
		}},
	}
	tracker.Record(snap3, t2)
	b3 := snap3.Groups[0].Buckets[0]
	if b3.BurnRateLive {
		t.Fatalf("expected BurnRateLive=false after window rollover")
	}
}

func TestQuotaPoller_MockAndStaleFallback(t *testing.T) {
	now := time.Date(2026, 12, 8, 4, 0, 0, 0, time.UTC)
	shouldFail := false

	poller := NewQuotaPoller()
	poller.FetchFunc = func(ctx context.Context) (*QuotaSnapshot, error) {
		if shouldFail {
			return nil, errors.New("agy timeout")
		}
		return ParseAgyUsageJSON([]byte(realAgyUsageFixture), now)
	}

	s1 := poller.FetchOnce(context.Background())
	if s1 == nil || s1.Err != "" || s1.Stale || len(s1.Groups) != 2 {
		t.Fatalf("expected healthy first snapshot, got %+v", s1)
	}

	shouldFail = true
	s2 := poller.FetchOnce(context.Background())
	if s2 == nil || !s2.Stale || !strings.Contains(s2.Err, "agy timeout") || len(s2.Groups) != 2 {
		t.Fatalf("expected stale fallback preserving groups + err, got %+v", s2)
	}
	if snap := poller.Snapshot(); snap == nil || !snap.Stale {
		t.Fatalf("expected poller.Snapshot() to reflect stale state, got %+v", snap)
	}
}

var ansiRe = regexp.MustCompile(`\x1b\[[0-9;]*m`)

func stripANSI(s string) string {
	return ansiRe.ReplaceAllString(s, "")
}

func TestRender_WithQuotaAndBackwardCompat(t *testing.T) {
	now := time.Date(2026, 12, 8, 3, 41, 31, 0, time.UTC)
	baseSnap := Snapshot{
		GeneratedAt:     now,
		ActivityBuckets: make([]int, 20),
	}

	// Backward compatibility when Quota == nil
	plainOut := Render(baseSnap, RenderOptions{Session: "BS-Test", Width: 80})
	if strings.Contains(plainOut, "Quota") {
		t.Fatalf("expected no Quota output when s.Quota == nil:\n%s", plainOut)
	}

	// Quota populated with normal projection + exhaustion warning + stale flag
	q, err := ParseAgyUsageJSON([]byte(realAgyUsageFixture), now)
	if err != nil {
		t.Fatal(err)
	}
	// Force 5h bucket into exhaustion warning to test empty ~... rendering
	q.Groups[0].Buckets[1].UsedPct = 86
	q.Groups[0].Buckets[1].RemainingFraction = 0.14
	q.Groups[0].Buckets[1].BurnRatePerHour = 35
	q.Groups[0].Buckets[1].WillExhaust = true
	q.Groups[0].Buckets[1].TimeToEmpty = 24 * time.Minute
	q.Stale = true

	withQuota := baseSnap
	withQuota.Quota = q

	out := Render(withQuota, RenderOptions{Session: "BS-Test", Width: 80})
	stripped := stripANSI(out)

	for _, want := range []string{"Quota (Gemini)", "5h:", "Wk:", "empty ~24m", "proj ", "rst ", "(stale)"} {
		if !strings.Contains(stripped, want) {
			t.Errorf("expected rendered quota output to contain %q:\n%s", want, stripped)
		}
	}
	if strings.Contains(stripped, "Claude") {
		t.Errorf("expected unused Claude/GPT group to be hidden:\n%s", stripped)
	}

	// Verify every quota line is <= 80 visible columns
	for _, line := range strings.Split(stripped, "\n") {
		if strings.Contains(line, "Quota (") || strings.Contains(line, "Wk:") || strings.Contains(line, "5h:") {
			if w := utf8.RuneCountInString(line); w > 80 {
				t.Errorf("quota line exceeds 80 visible columns (%d): %q", w, line)
			}
		}
	}
}
