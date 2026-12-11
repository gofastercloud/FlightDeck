package dash

import (
	"fmt"
	"os"
	"strconv"
	"strings"
)

const (
	// EnvCacheHitMinPct configures the minimum per-turn cache-hit percentage
	// before a cache-hit regression alert is raised.
	EnvCacheHitMinPct = "BSQ_CACHE_HIT_MIN_PCT"

	// DefaultCacheHitMinPct is the default minimum cache-hit percentage threshold.
	DefaultCacheHitMinPct = 65.0

	// cacheRegressionBaselineMinPct requires the rolling baseline to be healthy
	// (>= 70%) before flagging a regression, avoiding cold-start false positives.
	cacheRegressionBaselineMinPct = 70.0

	// cacheRegressionDropMinPP triggers an alert when the recent turn drops by
	// at least 20 percentage points from the rolling baseline.
	cacheRegressionDropMinPP = 20.0

	// cacheRegressionMinTurns requires at least 3 non-trivial turns before
	// evaluating regression.
	cacheRegressionMinTurns = 3

	// cacheRegressionMinTurnTokens ignores tiny prompts (< 500 input+cached tokens)
	// that naturally have noisy cache ratios.
	cacheRegressionMinTurnTokens int64 = 500

	// maxStoredTurnCacheSamples caps per-agent retained turn samples in memory.
	maxStoredTurnCacheSamples = 64
)

// TurnCacheSample records uncached and cached input tokens for a single turn.
type TurnCacheSample struct {
	Agent           string `json:"agent,omitempty"`
	InputTokens     int64  `json:"input_tokens"`
	CacheReadTokens int64  `json:"cache_read_tokens"`
}

// CacheRegressionAlert describes a detected drop in per-turn prompt cache hit rate.
type CacheRegressionAlert struct {
	Agent           string  `json:"agent,omitempty"`
	BaselinePct     float64 `json:"baseline_pct"`
	RecentPct       float64 `json:"recent_pct"`
	DropPct         float64 `json:"drop_pct"`
	MinThresholdPct float64 `json:"min_threshold_pct"`
	TurnsEvaluated  int     `json:"turns_evaluated"`
	Reason          string  `json:"reason"`
}

// ResolveCacheHitMinPct parses BSQ_CACHE_HIT_MIN_PCT using getenv (defaulting to os.Getenv
// when nil) and falls back to DefaultCacheHitMinPct on empty or invalid values.
func ResolveCacheHitMinPct(getenv func(string) string) float64 {
	if getenv == nil {
		getenv = os.Getenv
	}
	raw := strings.TrimSpace(getenv(EnvCacheHitMinPct))
	if raw == "" {
		return DefaultCacheHitMinPct
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil || v <= 0 || v > 100 {
		return DefaultCacheHitMinPct
	}
	return v
}

// AppendTurnCacheSample appends a sample while keeping the slice bounded.
func AppendTurnCacheSample(samples []TurnCacheSample, s TurnCacheSample) []TurnCacheSample {
	samples = append(samples, s)
	if len(samples) > maxStoredTurnCacheSamples {
		samples = append([]TurnCacheSample(nil), samples[len(samples)-maxStoredTurnCacheSamples:]...)
	}
	return samples
}

// DetectCacheRegression compares the rolling baseline cache-hit rate across prior
// non-trivial turns against the most recent non-trivial turn. Returns nil when
// insufficient turns exist, baseline is below 70%, or no regression occurred.
func DetectCacheRegression(turns []TurnCacheSample, agent string, minPct float64) *CacheRegressionAlert {
	if minPct <= 0 || minPct > 100 {
		minPct = DefaultCacheHitMinPct
	}

	valid := make([]TurnCacheSample, 0, len(turns))
	for _, t := range turns {
		if t.InputTokens+t.CacheReadTokens < cacheRegressionMinTurnTokens {
			continue
		}
		valid = append(valid, t)
	}
	if len(valid) < cacheRegressionMinTurns {
		return nil
	}

	var baseIn, baseCached int64
	for _, t := range valid[:len(valid)-1] {
		baseIn += t.InputTokens
		baseCached += t.CacheReadTokens
	}
	baseTotal := baseIn + baseCached
	if baseTotal <= 0 {
		return nil
	}
	baselinePct := float64(baseCached) * 100.0 / float64(baseTotal)
	if baselinePct < cacheRegressionBaselineMinPct {
		return nil
	}

	last := valid[len(valid)-1]
	recentTotal := last.InputTokens + last.CacheReadTokens
	if recentTotal <= 0 {
		return nil
	}
	recentPct := float64(last.CacheReadTokens) * 100.0 / float64(recentTotal)
	dropPct := baselinePct - recentPct

	if recentPct >= minPct && dropPct < cacheRegressionDropMinPP {
		return nil
	}

	if agent == "" {
		agent = last.Agent
	}
	var reason string
	switch {
	case recentPct < minPct && dropPct >= cacheRegressionDropMinPP:
		reason = fmt.Sprintf("cache hit dropped %.1fpp (%.1f%% -> %.1f%%, below %.0f%% min)", dropPct, baselinePct, recentPct, minPct)
	case recentPct < minPct:
		reason = fmt.Sprintf("cache hit %.1f%% below %.0f%% min (baseline %.1f%%)", recentPct, minPct, baselinePct)
	default:
		reason = fmt.Sprintf("cache hit dropped %.1fpp (%.1f%% -> %.1f%%)", dropPct, baselinePct, recentPct)
	}

	return &CacheRegressionAlert{
		Agent:           agent,
		BaselinePct:     baselinePct,
		RecentPct:       recentPct,
		DropPct:         dropPct,
		MinThresholdPct: minPct,
		TurnsEvaluated:  len(valid),
		Reason:          reason,
	}
}
