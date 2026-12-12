package bsq

import (
	"math/rand"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestGHCache_EntryRoundTripAndTTL(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	cache := NewGHCache(GHCacheOptions{
		Dir: t.TempDir(),
		TTL: 60 * time.Second,
		Now: func() time.Time { return now },
	})

	const url = "https://api.github.com/repos/org/repo/pulls?state=open"
	if _, ok := cache.GetEntry(url); ok {
		t.Fatal("expected cache miss for empty store")
	}

	err := cache.PutEntry(url, GHCacheEntry{
		ETag:       `"abc123"`,
		Body:       []byte(`[{"number":1}]`),
		FetchedAt:  now,
		StatusCode: http.StatusOK,
		Remaining:  4500,
	})
	if err != nil {
		t.Fatalf("PutEntry: %v", err)
	}

	got, ok := cache.GetEntry(url)
	if !ok {
		t.Fatal("expected cache hit")
	}
	if got.ETag != `"abc123"` || string(got.Body) != `[{"number":1}]` {
		t.Fatalf("unexpected entry: %+v", got)
	}
	if !cache.IsFresh(got, now.Add(30*time.Second)) {
		t.Fatal("expected entry to be fresh at +30s")
	}
	if cache.IsFresh(got, now.Add(60*time.Second)) {
		t.Fatal("expected entry to be stale at +60s")
	}
}

func TestGHCache_CorruptFilesResilience(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	cache := NewGHCache(GHCacheOptions{Dir: dir})
	const url = "https://api.github.com/repos/org/repo/issues"

	entryPath := cache.entryPath(url)
	if err := os.MkdirAll(filepath.Dir(entryPath), 0o700); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if err := os.WriteFile(entryPath, []byte("{corrupt json"), 0o600); err != nil {
		t.Fatalf("write corrupt entry: %v", err)
	}
	if _, ok := cache.GetEntry(url); ok {
		t.Fatal("expected corrupt entry to return cache miss")
	}

	rlPath := cache.rateLimitPath("api.github.com")
	if err := os.MkdirAll(filepath.Dir(rlPath), 0o700); err != nil {
		t.Fatalf("mkdir rl: %v", err)
	}
	if err := os.WriteFile(rlPath, []byte("not-json"), 0o600); err != nil {
		t.Fatalf("write corrupt rl: %v", err)
	}
	if _, blocked := cache.IsBlocked("https://api.github.com", time.Now()); blocked {
		t.Fatal("expected corrupt rate-limit file not to block")
	}
}

func TestGHCache_RateLimitParsingAndCurrentStatus(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 11, 10, 0, 0, 0, time.UTC)
	resetAt := now.Add(25 * time.Minute)
	dir := t.TempDir()
	cache := NewGHCache(GHCacheOptions{
		Dir:               dir,
		LowQuotaThreshold: 50,
		Now:               func() time.Time { return now },
	})

	// 1. Non-rate-limit 403 must NOT trigger rate limit.
	respPerm := &http.Response{
		StatusCode: http.StatusForbidden,
		Header:     http.Header{},
	}
	_, limited, err := cache.UpdateRateLimitFromResponse("https://api.github.com", respPerm, []byte(`{"message":"Resource not accessible by integration"}`), now)
	if err != nil {
		t.Fatalf("UpdateRateLimitFromResponse(perm): %v", err)
	}
	if limited {
		t.Fatal("permission 403 should not be treated as rate-limited")
	}
	if _, blocked := cache.IsBlocked("https://api.github.com", now); blocked {
		t.Fatal("permission 403 should not block")
	}

	// 2. Low-quota 200 engages proactive backoff until ResetAt.
	respLow := &http.Response{
		StatusCode: http.StatusOK,
		Header: http.Header{
			"X-Ratelimit-Remaining": []string{"42"},
			"X-Ratelimit-Limit":     []string{"5000"},
			"X-Ratelimit-Reset":     []string{strconvFormatInt(resetAt.Unix())},
		},
	}
	st, limited, err := cache.UpdateRateLimitFromResponse("https://api.github.com", respLow, nil, now)
	if err != nil {
		t.Fatalf("UpdateRateLimitFromResponse(low): %v", err)
	}
	if limited {
		t.Fatal("200 OK with low quota should not report HTTP rate-limit failure")
	}
	if !st.BlockedUntil.Equal(resetAt) {
		t.Fatalf("BlockedUntil = %v, want %v", st.BlockedUntil, resetAt)
	}
	if _, blocked := cache.IsBlocked("https://api.github.com", now.Add(5*time.Minute)); !blocked {
		t.Fatal("expected low quota to block subsequent requests until reset")
	}

	active, ok := CurrentGHRateLimitStatusAt(dir, now.Add(5*time.Minute))
	if !ok || !active.ResetAt.Equal(resetAt) {
		t.Fatalf("CurrentGHRateLimitStatusAt = (%+v, %v), want active resetAt=%v", active, ok, resetAt)
	}

	// 3. Past ResetAt, block expires automatically.
	if _, blocked := cache.IsBlocked("https://api.github.com", resetAt.Add(time.Second)); blocked {
		t.Fatal("expected block to clear after resetAt")
	}
	if _, ok := CurrentGHRateLimitStatusAt(dir, resetAt.Add(time.Second)); ok {
		t.Fatal("expected CurrentGHRateLimitStatusAt to be false after resetAt")
	}
}

func TestFormatRateLimitStatus(t *testing.T) {
	t.Parallel()
	if got := FormatRateLimitStatus(time.Time{}); got != "rate-limited" {
		t.Fatalf("FormatRateLimitStatus(zero) = %q", got)
	}
	reset := time.Date(2026, 12, 11, 14, 5, 0, 0, time.Local)
	want := "rate-limited — resets 14:05"
	if got := FormatRateLimitStatus(reset); got != want {
		t.Fatalf("FormatRateLimitStatus = %q, want %q", got, want)
	}
	if !strings.Contains((&GHRateLimitError{ResetAt: reset}).Error(), want) {
		t.Fatalf("unexpected error string: %v", (&GHRateLimitError{ResetAt: reset}).Error())
	}
}

func TestJitteredInterval(t *testing.T) {
	t.Parallel()
	if got := JitteredInterval(0, 0.15); got != 0 {
		t.Fatalf("JitteredInterval(0) = %v, want 0", got)
	}
	if got := JitteredInterval(90*time.Second, 0); got != 90*time.Second {
		t.Fatalf("JitteredInterval(frac=0) = %v, want 90s", got)
	}
	rng := rand.New(rand.NewSource(42))
	base := 90 * time.Second
	minWant := time.Duration(float64(base) * 0.85)
	maxWant := time.Duration(float64(base) * 1.15)
	for i := 0; i < 50; i++ {
		got := JitteredInterval(base, 0.15, rng)
		if got < minWant || got > maxWant {
			t.Fatalf("JitteredInterval = %v outside [%v, %v]", got, minWant, maxWant)
		}
	}
}

func strconvFormatInt(v int64) string {
	return time.Unix(v, 0).Format("1136239445")[0:0] + func() string {
		// simple base-10 conversion without extra import
		if v == 0 {
			return "0"
		}
		var buf [20]byte
		i := len(buf)
		for v > 0 {
			i--
			buf[i] = byte('0' + v%10)
			v /= 10
		}
		return string(buf[i:])
	}()
}

func TestFleetRenderRateLimitBanner(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 11, 15, 0, 0, 0, time.UTC)
	reset := time.Date(2026, 12, 11, 15, 30, 0, 0, time.Local)
	report := FleetReport{
		Project:     "bordersquirrel",
		GeneratedAt: now,
		Sessions: []FleetSession{
			{
				Host:    "local",
				Session: "BS-bordersquirrel",
				Project: "bordersquirrel",
				Role:    "cos",
				State:   "idle",
				OpenPRs: 2,
			},
		},
	}

	dashOut := RenderFleetDashWithOptions(report, FleetDashRenderOptions{
		Width:            100,
		Now:              now,
		RateLimitResetAt: reset,
	})
	if !strings.Contains(dashOut, "rate-limited — resets 15:30") {
		t.Fatalf("expected rate-limit banner in fleet dash:\n%s", dashOut)
	}

	statusOut := RenderFleetStatusWithOptions(report, FleetStatusRenderOptions{
		Now:              now,
		RateLimitResetAt: reset,
	})
	if !strings.Contains(statusOut, "rate-limited — resets 15:30") {
		t.Fatalf("expected rate-limit banner in fleet status:\n%s", statusOut)
	}
}
