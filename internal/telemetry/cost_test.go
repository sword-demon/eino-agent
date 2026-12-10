package telemetry

import (
	"math"
	"strings"
	"testing"
)

func newTestTable(t *testing.T) *PriceTable {
	t.Helper()
	table, err := NewPriceTable("CNY", "2026-01", []PriceEntry{{
		Name:           "deepseek-flash",
		InputCacheHit:  0.025,
		InputCacheMiss: 0.15,
		Output:         0.6,
	}})
	if err != nil {
		t.Fatalf("NewPriceTable: %v", err)
	}
	return table
}

func TestCostSplitsCachedAndMissedPrompt(t *testing.T) {
	table := newTestTable(t)

	// 400 cached × 0.025 + 600 missed × 0.15 + 100 output × 0.6
	// = 10 + 90 + 60 = 160 micro-yuan.
	micros, priced := table.Cost("deepseek-flash", Usage{
		Prompt: 1000, Cached: 400, Completion: 100, Total: 1100,
	})
	if !priced {
		t.Fatal("known model was reported as unpriced")
	}
	if micros != 160 {
		t.Fatalf("micros = %d, want 160", micros)
	}
}

func TestCostRoundsToNearestMicro(t *testing.T) {
	table, err := NewPriceTable("CNY", "v", []PriceEntry{{
		Name: "rounding", InputCacheMiss: 0.5, Output: 0.49,
	}})
	if err != nil {
		t.Fatalf("NewPriceTable: %v", err)
	}

	micros, priced := table.Cost("rounding", Usage{Prompt: 1, Completion: 1})
	if !priced {
		t.Fatal("known model was reported as unpriced")
	}
	// 1×0.5 → 0.5 rounds to 1; 1×0.49 → 0.49 rounds to 0.
	if micros != 1 {
		t.Fatalf("micros = %d, want 1", micros)
	}
}

func TestCostSaturatesAtMaxInt64(t *testing.T) {
	table, err := NewPriceTable("CNY", "v", []PriceEntry{{
		Name: "overflow", InputCacheMiss: 1e19,
	}})
	if err != nil {
		t.Fatalf("NewPriceTable: %v", err)
	}

	// 1000 × 1e19 micro-yuan far exceeds int64; the result must saturate
	// rather than wrap into a negative cost.
	micros, priced := table.Cost("overflow", Usage{Prompt: 1000})
	if !priced {
		t.Fatal("known model was reported as unpriced")
	}
	if micros != math.MaxInt64 {
		t.Fatalf("micros = %d, want %d", micros, int64(math.MaxInt64))
	}
}

func TestCostClampsNegativeAndExcessCachedTokens(t *testing.T) {
	table := newTestTable(t)

	// Negative cached tokens are clamped to 0: the whole prompt is a miss.
	micros, _ := table.Cost("deepseek-flash", Usage{Prompt: 100, Cached: -10})
	if want := int64(15); micros != want {
		t.Fatalf("negative cached micros = %d, want %d", micros, want)
	}

	// Cached tokens cannot exceed the prompt: the whole prompt is a hit.
	micros, _ = table.Cost("deepseek-flash", Usage{Prompt: 100, Cached: 150})
	if want := int64(3); micros != want {
		t.Fatalf("excess cached micros = %d, want %d", micros, want)
	}
}

func TestCostReportsUnknownModelAsUnpriced(t *testing.T) {
	table := newTestTable(t)

	if micros, priced := table.Cost("unknown", Usage{Prompt: 1000}); priced || micros != 0 {
		t.Fatalf("unknown model = (%d, %v), want (0, false)", micros, priced)
	}

	var nilTable *PriceTable
	if micros, priced := nilTable.Cost("deepseek-flash", Usage{Prompt: 1000}); priced || micros != 0 {
		t.Fatalf("nil table = (%d, %v), want (0, false)", micros, priced)
	}
}

func TestNewPriceTableValidatesEntries(t *testing.T) {
	tests := []struct {
		name    string
		entries []PriceEntry
		wantErr string
	}{
		{
			name:    "duplicate model",
			entries: []PriceEntry{{Name: "m"}, {Name: "m"}},
			wantErr: "duplicated",
		},
		{
			name:    "negative price",
			entries: []PriceEntry{{Name: "m", Output: -1}},
			wantErr: "non-negative",
		},
		{
			name:    "not a number",
			entries: []PriceEntry{{Name: "m", Output: math.NaN()}},
			wantErr: "non-negative",
		},
		{
			name:    "empty name",
			entries: []PriceEntry{{Name: "  "}},
			wantErr: "name",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := NewPriceTable("CNY", "v", tt.entries)
			if err == nil || !strings.Contains(strings.ToLower(err.Error()), tt.wantErr) {
				t.Fatalf("error = %v, want containing %q", err, tt.wantErr)
			}
		})
	}

	if _, err := NewPriceTable("CNY", "", []PriceEntry{{Name: "m"}}); err == nil {
		t.Fatal("NewPriceTable accepted entries without a version")
	}
	if _, err := NewPriceTable("", "v", nil); err == nil {
		t.Fatal("NewPriceTable accepted an empty currency")
	}
	if table, err := NewPriceTable("CNY", "", nil); err != nil || table.Currency() != "CNY" {
		t.Fatalf("empty table = (%v, %v), want a usable CNY table", table, err)
	}
}

// Hot reload replaces the table behind the recorder; every new call must be
// priced with the live table, not the one captured at startup.
func TestPriceForUsesLiveTable(t *testing.T) {
	first := newTestTable(t)
	second, err := NewPriceTable("USD", "2026-02", []PriceEntry{{
		Name:           "deepseek-flash",
		InputCacheHit:  0.5,
		InputCacheMiss: 2,
		Output:         8,
	}})
	if err != nil {
		t.Fatalf("NewPriceTable: %v", err)
	}
	usage := Usage{Prompt: 1000, Cached: 0, Completion: 0, Total: 1000}

	r := &Recorder{}
	r.prices.Store(first)
	micros, currency, version, priced := r.priceFor("deepseek-flash", usage)
	if !priced || micros != 150 || currency != "CNY" || version != "2026-01" {
		t.Fatalf("first table = (%d,%q,%q,%v), want (150,CNY,2026-01,true)", micros, currency, version, priced)
	}

	r.SetPriceTable(second)
	micros, currency, version, priced = r.priceFor("deepseek-flash", usage)
	if !priced || micros != 2000 || currency != "USD" || version != "2026-02" {
		t.Fatalf("after reload = (%d,%q,%q,%v), want (2000,USD,2026-02,true)", micros, currency, version, priced)
	}

	// An empty table means "unpriced" rather than falling back to the old one.
	r.SetPriceTable(nil)
	if _, _, _, priced := r.priceFor("deepseek-flash", usage); priced {
		t.Fatal("nil table still reported a price")
	}
}
