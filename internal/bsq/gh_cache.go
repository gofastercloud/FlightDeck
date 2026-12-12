package bsq

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const (
	// DefaultGHCacheTTL is the default freshness window for cached GitHub REST GET responses.
	DefaultGHCacheTTL = 60 * time.Second

	// DefaultGHLowQuotaThreshold is the remaining-quota floor below which proactive backoff engages.
	DefaultGHLowQuotaThreshold = 50

	// defaultGHRateLimitFallbackBackoff is used when a 403/429 rate-limit response omits reset headers.
	defaultGHRateLimitFallbackBackoff = 60 * time.Second
)

type ghForceRefreshCtxKey struct{}

// WithGHForceRefresh returns a context that bypasses cache TTL freshness checks
// while still sending If-None-Match ETags and respecting active rate-limit backoff.
func WithGHForceRefresh(ctx context.Context) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, ghForceRefreshCtxKey{}, true)
}

// IsGHForceRefresh reports whether ctx requests bypassing cache TTL freshness checks.
func IsGHForceRefresh(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	v, _ := ctx.Value(ghForceRefreshCtxKey{}).(bool)
	return v
}

// GHRateLimitError indicates that GitHub REST API quota is exhausted or rate-limited.
type GHRateLimitError struct {
	ResetAt    time.Time
	Remaining  int
	Limit      int
	RetryAfter time.Duration
	Message    string
}

// Error implements the error interface.
func (e *GHRateLimitError) Error() string {
	if e == nil {
		return "GitHub API rate-limited"
	}
	status := FormatRateLimitStatus(e.ResetAt)
	if msg := strings.TrimSpace(e.Message); msg != "" {
		return fmt.Sprintf("GitHub API %s: %s", status, msg)
	}
	return fmt.Sprintf("GitHub API %s", status)
}

// FormatRateLimitStatus formats a concise user-facing rate-limit banner string.
func FormatRateLimitStatus(resetAt time.Time) string {
	if resetAt.IsZero() {
		return "rate-limited"
	}
	return fmt.Sprintf("rate-limited — resets %s", resetAt.Local().Format("15:04"))
}

// IsGHRateLimitError reports whether err is or wraps *GHRateLimitError.
func IsGHRateLimitError(err error) (*GHRateLimitError, bool) {
	var rlErr *GHRateLimitError
	if errors.As(err, &rlErr) && rlErr != nil {
		return rlErr, true
	}
	return nil, false
}

// GHCacheEntry stores a cached GitHub REST GET response on disk.
type GHCacheEntry struct {
	URL        string    `json:"url"`
	ETag       string    `json:"etag,omitempty"`
	Body       []byte    `json:"body,omitempty"`
	FetchedAt  time.Time `json:"fetched_at"`
	StatusCode int       `json:"status_code"`
	Remaining  int       `json:"remaining"`
	ResetAt    time.Time `json:"reset_at,omitempty"`
}

// GHRateLimitState stores shared per-host rate-limit metadata across panes and processes.
type GHRateLimitState struct {
	Bucket       string        `json:"bucket"`
	Remaining    int           `json:"remaining"`
	Limit        int           `json:"limit"`
	ResetAt      time.Time     `json:"reset_at,omitempty"`
	RetryAfter   time.Duration `json:"retry_after,omitempty"`
	BlockedUntil time.Time     `json:"blocked_until,omitempty"`
	UpdatedAt    time.Time     `json:"updated_at"`
	Reason       string        `json:"reason,omitempty"`
}

// GHCacheOptions configures a shared local GHCache.
type GHCacheOptions struct {
	Dir               string
	TTL               time.Duration
	LowQuotaThreshold int
	Now               func() time.Time
}

// GHCache provides an atomic, cross-process local cache and rate-limit state store
// for GitHub REST GET requests.
type GHCache struct {
	dir               string
	ttl               time.Duration
	lowQuotaThreshold int
	now               func() time.Time
}

// DefaultGHCacheDir returns the default shared cache directory under the bsq state root.
func DefaultGHCacheDir() string {
	return ResolveStateFile(nil, "gh-cache")
}

// NewGHCache constructs a GHCache with sensible defaults.
func NewGHCache(opts GHCacheOptions) *GHCache {
	dir := strings.TrimSpace(opts.Dir)
	if dir == "" {
		dir = DefaultGHCacheDir()
	}
	ttl := opts.TTL
	if ttl <= 0 {
		ttl = DefaultGHCacheTTL
	}
	lowQuota := opts.LowQuotaThreshold
	if lowQuota <= 0 {
		lowQuota = DefaultGHLowQuotaThreshold
	}
	nowFn := opts.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	return &GHCache{
		dir:               dir,
		ttl:               ttl,
		lowQuotaThreshold: lowQuota,
		now:               nowFn,
	}
}

// Dir returns the cache root directory.
func (c *GHCache) Dir() string {
	if c == nil {
		return ""
	}
	return c.dir
}

// TTL returns the configured cache freshness duration.
func (c *GHCache) TTL() time.Duration {
	if c == nil {
		return 0
	}
	return c.ttl
}

// IsFresh reports whether entry is still within the cache TTL at now.
func (c *GHCache) IsFresh(entry GHCacheEntry, now time.Time) bool {
	if c == nil || entry.FetchedAt.IsZero() {
		return false
	}
	age := now.Sub(entry.FetchedAt)
	return age >= 0 && age < c.ttl
}

// GetEntry loads a cached GET entry for canonicalURL. Corrupt or missing files return (zero, false).
func (c *GHCache) GetEntry(canonicalURL string) (GHCacheEntry, bool) {
	if c == nil || strings.TrimSpace(c.dir) == "" || strings.TrimSpace(canonicalURL) == "" {
		return GHCacheEntry{}, false
	}
	data, err := os.ReadFile(c.entryPath(canonicalURL))
	if err != nil {
		return GHCacheEntry{}, false
	}
	var entry GHCacheEntry
	if err := json.Unmarshal(data, &entry); err != nil {
		return GHCacheEntry{}, false
	}
	if entry.FetchedAt.IsZero() {
		return GHCacheEntry{}, false
	}
	return entry, true
}

// PutEntry atomically persists a cached GET entry for canonicalURL.
func (c *GHCache) PutEntry(canonicalURL string, entry GHCacheEntry) error {
	if c == nil || strings.TrimSpace(c.dir) == "" || strings.TrimSpace(canonicalURL) == "" {
		return nil
	}
	entry.URL = canonicalURL
	target := c.entryPath(canonicalURL)
	if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
		return err
	}
	return WriteJSONAtomic(target, entry, 0o600)
}

// GetRateLimit loads the shared rate-limit state for the bucket of baseURL.
func (c *GHCache) GetRateLimit(baseURL string) (GHRateLimitState, bool) {
	if c == nil || strings.TrimSpace(c.dir) == "" {
		return GHRateLimitState{}, false
	}
	bucket := rateLimitBucketKey(baseURL)
	data, err := os.ReadFile(c.rateLimitPath(bucket))
	if err != nil {
		return GHRateLimitState{}, false
	}
	var state GHRateLimitState
	if err := json.Unmarshal(data, &state); err != nil {
		return GHRateLimitState{}, false
	}
	return state, true
}

// IsBlocked reports whether the bucket for baseURL is currently backed off.
func (c *GHCache) IsBlocked(baseURL string, now time.Time) (GHRateLimitState, bool) {
	state, ok := c.GetRateLimit(baseURL)
	if !ok || state.BlockedUntil.IsZero() {
		return GHRateLimitState{}, false
	}
	if now.Before(state.BlockedUntil) {
		return state, true
	}
	return state, false
}

// UpdateRateLimitFromResponse parses GitHub rate-limit headers from resp (and error body if rate-limited)
// and atomically updates the shared rate-limit state for baseURL.
// It returns the updated state and whether this response represents a rate-limit condition (403/429 or low/zero quota).
func (c *GHCache) UpdateRateLimitFromResponse(baseURL string, resp *http.Response, respBody []byte, now time.Time) (GHRateLimitState, bool, error) {
	if c == nil || resp == nil {
		return GHRateLimitState{}, false, nil
	}
	bucket := rateLimitBucketKey(baseURL)
	state, _ := c.GetRateLimit(baseURL)
	state.Bucket = bucket
	state.UpdatedAt = now

	var hasRemaining bool
	if remStr := strings.TrimSpace(resp.Header.Get("X-RateLimit-Remaining")); remStr != "" {
		if rem, err := strconv.Atoi(remStr); err == nil {
			state.Remaining = rem
			hasRemaining = true
		}
	}
	if limStr := strings.TrimSpace(resp.Header.Get("X-RateLimit-Limit")); limStr != "" {
		if lim, err := strconv.Atoi(limStr); err == nil {
			state.Limit = lim
		}
	}
	if resetStr := strings.TrimSpace(resp.Header.Get("X-RateLimit-Reset")); resetStr != "" {
		if sec, err := strconv.ParseInt(resetStr, 10, 64); err == nil && sec > 0 {
			state.ResetAt = time.Unix(sec, 0).UTC()
		}
	}
	if retryStr := strings.TrimSpace(resp.Header.Get("Retry-After")); retryStr != "" {
		if d, ok := parseRetryAfter(retryStr, now); ok {
			state.RetryAfter = d
		}
	}

	isHTTP429 := resp.StatusCode == http.StatusTooManyRequests
	isHTTP403RateLimit := resp.StatusCode == http.StatusForbidden && isRateLimit403(resp, respBody, hasRemaining, state.Remaining)
	lowQuota := hasRemaining && state.Remaining <= c.lowQuotaThreshold

	rateLimited := isHTTP429 || isHTTP403RateLimit || lowQuota
	if isHTTP429 || isHTTP403RateLimit {
		state.Reason = fmt.Sprintf("HTTP %d", resp.StatusCode)
		state.BlockedUntil = computeBlockedUntil(now, state.ResetAt, state.RetryAfter)
	} else if lowQuota {
		state.Reason = fmt.Sprintf("low quota (%d remaining)", state.Remaining)
		if state.ResetAt.After(now) {
			state.BlockedUntil = state.ResetAt
		} else {
			state.BlockedUntil = now.Add(defaultGHRateLimitFallbackBackoff)
		}
	} else if hasRemaining && state.Remaining > c.lowQuotaThreshold {
		// Quota recovered; clear any stale block.
		state.BlockedUntil = time.Time{}
		state.RetryAfter = 0
		state.Reason = ""
	}

	rlTarget := c.rateLimitPath(bucket)
	if err := os.MkdirAll(filepath.Dir(rlTarget), 0o700); err != nil {
		return state, rateLimited, err
	}
	if err := WriteJSONAtomic(rlTarget, state, 0o600); err != nil {
		return state, rateLimited, err
	}
	return state, isHTTP429 || isHTTP403RateLimit, nil
}

// CurrentGHRateLimitStatus returns the most recently updated active rate-limit state
// across any bucket in cacheDir (defaulting to DefaultGHCacheDir when cacheDir is empty).
func CurrentGHRateLimitStatus(cacheDir string) (GHRateLimitState, bool) {
	return CurrentGHRateLimitStatusAt(cacheDir, time.Now())
}

// CurrentGHRateLimitStatusAt is like CurrentGHRateLimitStatus using an explicit timestamp.
func CurrentGHRateLimitStatusAt(cacheDir string, now time.Time) (GHRateLimitState, bool) {
	dir := strings.TrimSpace(cacheDir)
	if dir == "" {
		dir = DefaultGHCacheDir()
	}
	rlDir := filepath.Join(dir, "ratelimit")
	entries, err := os.ReadDir(rlDir)
	if err != nil {
		return GHRateLimitState{}, false
	}
	var active GHRateLimitState
	found := false
	for _, ent := range entries {
		if ent.IsDir() || !strings.HasSuffix(ent.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(rlDir, ent.Name()))
		if err != nil {
			continue
		}
		var st GHRateLimitState
		if err := json.Unmarshal(data, &st); err != nil {
			continue
		}
		if st.BlockedUntil.IsZero() || !now.Before(st.BlockedUntil) {
			continue
		}
		if !found || st.BlockedUntil.After(active.BlockedUntil) {
			active = st
			found = true
		}
	}
	return active, found
}

// JitteredInterval returns base +/- (frac * base) to spread out polling across panes.
// If base <= 0 it returns 0; if frac <= 0 it returns base unchanged.
func JitteredInterval(base time.Duration, frac float64, rng ...*rand.Rand) time.Duration {
	if base <= 0 {
		return 0
	}
	if frac <= 0 {
		return base
	}
	if frac > 0.9 {
		frac = 0.9
	}
	var u float64
	if len(rng) > 0 && rng[0] != nil {
		u = rng[0].Float64()
	} else {
		u = rand.Float64()
	}
	// Map u in [0,1) to [-frac, +frac).
	offset := (u*2 - 1) * frac
	jittered := time.Duration(float64(base) * (1 + offset))
	if jittered < time.Millisecond {
		return time.Millisecond
	}
	return jittered
}

func (c *GHCache) entryPath(canonicalURL string) string {
	sum := sha256.Sum256([]byte(canonicalURL))
	return filepath.Join(c.dir, "entries", hex.EncodeToString(sum[:])+".json")
}

func (c *GHCache) rateLimitPath(bucket string) string {
	sum := sha256.Sum256([]byte(bucket))
	return filepath.Join(c.dir, "ratelimit", hex.EncodeToString(sum[:])+".json")
}

func rateLimitBucketKey(baseURL string) string {
	trimmed := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if trimmed == "" {
		return "api.github.com"
	}
	if u, err := url.Parse(trimmed); err == nil && u.Host != "" {
		return strings.ToLower(u.Host)
	}
	return strings.ToLower(trimmed)
}

func parseRetryAfter(val string, now time.Time) (time.Duration, bool) {
	if secs, err := strconv.Atoi(val); err == nil && secs > 0 {
		return time.Duration(secs) * time.Second, true
	}
	if t, err := http.ParseTime(val); err == nil {
		if d := t.Sub(now); d > 0 {
			return d, true
		}
	}
	return 0, false
}

func isRateLimit403(resp *http.Response, body []byte, hasRemaining bool, remaining int) bool {
	if hasRemaining && remaining == 0 {
		return true
	}
	if strings.TrimSpace(resp.Header.Get("Retry-After")) != "" {
		return true
	}
	msg := strings.ToLower(extractGHAPIErrorMessage(body))
	return strings.Contains(msg, "rate limit")
}

func computeBlockedUntil(now, resetAt time.Time, retryAfter time.Duration) time.Time {
	if retryAfter > 0 {
		candidate := now.Add(retryAfter)
		if resetAt.After(candidate) {
			return resetAt
		}
		return candidate
	}
	if resetAt.After(now) {
		return resetAt
	}
	return now.Add(defaultGHRateLimitFallbackBackoff)
}
