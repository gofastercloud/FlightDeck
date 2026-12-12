package telemetry

import (
	"fmt"
	"strings"
)

type modelTokenRates struct {
	inputMicrosPer1M  int64
	cachedMicrosPer1M int64
	outputMicrosPer1M int64
}

func lookupModelTokenRates(model string) (modelTokenRates, bool) {
	m := strings.ToLower(strings.TrimSpace(model))
	if m == "" {
		return modelTokenRates{}, false
	}
	switch {
	case strings.Contains(m, "opus"):
		return modelTokenRates{inputMicrosPer1M: 15_000_000, cachedMicrosPer1M: 1_500_000, outputMicrosPer1M: 75_000_000}, true
	case strings.Contains(m, "sonnet"):
		return modelTokenRates{inputMicrosPer1M: 3_000_000, cachedMicrosPer1M: 300_000, outputMicrosPer1M: 15_000_000}, true
	case strings.Contains(m, "haiku"):
		return modelTokenRates{inputMicrosPer1M: 800_000, cachedMicrosPer1M: 80_000, outputMicrosPer1M: 4_000_000}, true
	case strings.Contains(m, "neon"), strings.Contains(m, "gemini-2.5-pro"), strings.Contains(m, "gemini-3"):
		return modelTokenRates{inputMicrosPer1M: 1_250_000, cachedMicrosPer1M: 312_500, outputMicrosPer1M: 10_000_000}, true
	case strings.Contains(m, "hydrogen"), strings.Contains(m, "flash"):
		return modelTokenRates{inputMicrosPer1M: 300_000, cachedMicrosPer1M: 75_000, outputMicrosPer1M: 2_500_000}, true
	case strings.Contains(m, "gpt-4o"), strings.Contains(m, "gpt-5"):
		return modelTokenRates{inputMicrosPer1M: 2_500_000, cachedMicrosPer1M: 1_250_000, outputMicrosPer1M: 10_000_000}, true
	default:
		return modelTokenRates{}, false
	}
}

// EstimateCostMicrosUSD calculates an estimated API-equivalent cost in
// micro-USD (1 USD = 1,000,000 micros) for the given model and token counts.
// Returns 0 when the model is unrecognised or no positive token counts exist.
func EstimateCostMicrosUSD(model string, uncachedIn, cachedIn, out int64) int64 {
	rates, ok := lookupModelTokenRates(model)
	if !ok {
		return 0
	}
	var total int64
	if uncachedIn > 0 {
		total += (uncachedIn * rates.inputMicrosPer1M) / 1_000_000
	}
	if cachedIn > 0 {
		total += (cachedIn * rates.cachedMicrosPer1M) / 1_000_000
	}
	if out > 0 {
		total += (out * rates.outputMicrosPer1M) / 1_000_000
	}
	return total
}

// FormatMicrosUSD formats micro-USD as a concise human-readable dollar string.
func FormatMicrosUSD(micros int64) string {
	if micros <= 0 {
		return "$0.00"
	}
	if micros < 10_000 {
		return "<$0.01"
	}
	return fmt.Sprintf("$%.2f", float64(micros)/1_000_000)
}

// CacheHitPct returns the prompt cache hit percentage [0, 100] for the given
// uncached and cached input token counts.
func CacheHitPct(uncachedIn, cachedIn int64) float64 {
	total := uncachedIn + cachedIn
	if total <= 0 || cachedIn <= 0 {
		return 0
	}
	return float64(cachedIn) * 100.0 / float64(total)
}
