package telemetry

import (
	"errors"
	"fmt"
	"math"
	"strings"
)

// Usage is the token usage of one model call.
type Usage struct {
	Prompt     int
	Cached     int
	Completion int
	Total      int
}

// PriceEntry is one model's price list, in yuan per million tokens. Because
// one yuan per million tokens is exactly one micro-yuan per token, the values
// are also the per-token cost in micro-yuan.
type PriceEntry struct {
	Name           string
	InputCacheHit  float64
	InputCacheMiss float64
	Output         float64
}

// price is the validated in-memory form of one PriceEntry.
type price struct {
	inputCacheHit  float64
	inputCacheMiss float64
	output         float64
}

// PriceTable maps model names to prices and converts usage into micro-yuan.
// A nil table is valid and treats every model as unpriced.
type PriceTable struct {
	currency string
	version  string
	prices   map[string]price
}

// NewPriceTable validates and indexes the configured prices. An empty entry
// list is allowed: every model is then unpriced.
func NewPriceTable(currency, version string, entries []PriceEntry) (*PriceTable, error) {
	currency = strings.TrimSpace(currency)
	version = strings.TrimSpace(version)
	if currency == "" {
		return nil, errors.New("pricing currency is required")
	}
	if len(entries) > 0 && version == "" {
		return nil, errors.New("pricing version is required when models are configured")
	}
	prices := make(map[string]price, len(entries))
	for i, entry := range entries {
		name := strings.TrimSpace(entry.Name)
		if name == "" {
			return nil, fmt.Errorf("pricing entry %d: model name is required", i)
		}
		if _, exists := prices[name]; exists {
			return nil, fmt.Errorf("pricing entry %d: model %q is duplicated", i, name)
		}
		for _, field := range []struct {
			label string
			value float64
		}{
			{"input_cache_hit", entry.InputCacheHit},
			{"input_cache_miss", entry.InputCacheMiss},
			{"output", entry.Output},
		} {
			if math.IsNaN(field.value) || math.IsInf(field.value, 0) || field.value < 0 {
				return nil, fmt.Errorf("pricing entry %d: model %q %s must be a non-negative number", i, name, field.label)
			}
		}
		prices[name] = price{
			inputCacheHit:  entry.InputCacheHit,
			inputCacheMiss: entry.InputCacheMiss,
			output:         entry.Output,
		}
	}
	return &PriceTable{currency: currency, version: version, prices: prices}, nil
}

// DefaultCurrency is reported when no price table is configured. It matches the
// config default so a response always names a currency.
const DefaultCurrency = "CNY"

// Currency is the billing currency of the table, e.g. "CNY".
func (t *PriceTable) Currency() string {
	if t == nil {
		return ""
	}
	return t.currency
}

// Version is the configured price version recorded on every priced call.
func (t *PriceTable) Version() string {
	if t == nil {
		return ""
	}
	return t.version
}

// Cost converts usage into micro-yuan. It reports false when the model is not
// in the table, so callers can persist an unpriced record instead of zero.
func (t *PriceTable) Cost(model string, usage Usage) (int64, bool) {
	if t == nil {
		return 0, false
	}
	p, ok := t.prices[strings.TrimSpace(model)]
	if !ok {
		return 0, false
	}

	prompt := clampTokens(usage.Prompt)
	cached := clampTokens(usage.Cached)
	if cached > prompt {
		cached = prompt
	}
	completion := clampTokens(usage.Completion)
	missed := prompt - cached

	total := float64(cached)*p.inputCacheHit +
		float64(missed)*p.inputCacheMiss +
		float64(completion)*p.output
	// Saturate instead of converting an out-of-range float, which yields an
	// implementation-dependent value (often MinInt64 on amd64) and would make
	// the persisted cost negative.
	rounded := math.Round(total)
	if rounded >= math.MaxInt64 { // float64(math.MaxInt64) is 2^63
		return math.MaxInt64, true
	}
	return int64(rounded), true
}

func clampTokens(value int) int {
	if value < 0 {
		return 0
	}
	return value
}
