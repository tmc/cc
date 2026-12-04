package ccusage

import (
	"bytes"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestPriceUSD(t *testing.T) {
	day := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		r    Record
		want USDUsage
	}{
		{"five categories", Record{Time: day, Model: "claude-sonnet-4-6", Input: 100, Output: 20, CacheRead: 200, CacheCreate: 60, CacheCreate5m: 50, CacheCreate1h: 10},
			USDUsage{USD: .0009075, PricedTokens: 380}},
		{"unsplit writes", Record{Time: day, Model: "claude-sonnet-4-6", CacheCreate: 100, CacheCreate5m: 10, CacheCreate1h: 50},
			USDUsage{USD: .0003375, PricedTokens: 60, UnpricedTokens: 40, UnpricedRequests: 1}},
		{"inconsistent writes", Record{Time: day, Model: "claude-sonnet-4-6", CacheCreate: 2, CacheCreate1h: 3},
			USDUsage{UnpricedTokens: 2, UnpricedRequests: 1}},
		{"UnpricedUnknownModel", Record{Time: day, Model: "claude-sonnet-unknown", Input: 600, Output: 30, CacheRead: 7, CacheCreate: 10, CacheCreate5m: 5, CacheCreate1h: 5},
			USDUsage{UnpricedTokens: 647, UnpricedRequests: 1}},
		{"unknown empty request", Record{Time: day, Model: "unknown"}, USDUsage{UnpricedRequests: 1}},
		{"missing timestamp", Record{Model: "gpt-5.2", Input: 5}, USDUsage{UnpricedTokens: 5, UnpricedRequests: 1}},
		{"before first price", Record{Time: day.AddDate(0, 0, -1), Model: "claude-opus-5-5", Input: 50},
			USDUsage{UnpricedTokens: 50, UnpricedRequests: 1}},
		{"dated price", Record{Time: day.AddDate(0, -1, 0), Model: "claude-opus-4-8", Input: 1_000, CacheCreate: 1_000, CacheCreate1h: 1_000},
			USDUsage{USD: .015, PricedTokens: 2_000}},
		{"documented alias", Record{Time: day, Model: "claude-opus-4-5-20251101", Output: 4},
			USDUsage{USD: .0001, PricedTokens: 4}},
		{"provider prefix", Record{Time: day, Model: "openai/gpt-5.2", Input: 1_000, CacheRead: 1_000, Output: 1_000, CacheCreate: 200},
			USDUsage{USD: .015925, PricedTokens: 3_000, UnpricedTokens: 200, UnpricedRequests: 1}},
		{"vendor mismatch", Record{Time: day, Model: "gpt-5.2", Vendor: "google", Input: 1}, USDUsage{UnpricedTokens: 1, UnpricedRequests: 1}},
		{"unknown prefix", Record{Time: day, Model: "other/o3", Vendor: "other", Input: 1}, USDUsage{UnpricedTokens: 1, UnpricedRequests: 1}},
		{"legacy o-series vendor", Record{Time: day, Model: "o3", Vendor: "other", Input: 1_000},
			USDUsage{USD: .002, PricedTokens: 1_000}},
		{"day before launch", Record{Time: time.Date(2024, 9, 30, 23, 59, 59, 0, time.UTC), Model: "gpt-4o-2024-08-06", Input: 4},
			USDUsage{UnpricedTokens: 4, UnpricedRequests: 1}},
		{"launch date UTC", Record{Time: time.Date(2024, 9, 30, 17, 0, 0, 0, time.FixedZone("PDT", -7*3600)), Model: "gpt-4o-2024-08-06", Input: 4},
			USDUsage{USD: .00001, PricedTokens: 4}},
		{"haiku short", Record{Time: day, Model: "claude-haiku-5-5", Input: 99_999, CacheRead: 1},
			USDUsage{USD: .00999991, PricedTokens: 100_000}},
		{"haiku long", Record{Time: day, Model: "claude-haiku-5-5", Input: 100_000, CacheRead: 1},
			USDUsage{USD: .05000005, PricedTokens: 100_001}},
		{"gpt short", Record{Time: day, Model: "gpt-6.2-sol", Input: 272_000},
			USDUsage{USD: .544, PricedTokens: 272_000}},
		{"gpt long", Record{Time: day, Model: "gpt-6.2-sol", Input: 272_000, CacheCreate: 1},
			USDUsage{USD: 1.088, PricedTokens: 272_000, UnpricedTokens: 1, UnpricedRequests: 1}},
		{"unsupported cache read", Record{Time: day, Model: "gpt-5.2-pro", Output: 2, CacheRead: 8},
			USDUsage{USD: .000336, PricedTokens: 2, UnpricedTokens: 8, UnpricedRequests: 1}},
		{"gemini", Record{Time: day, Model: "gemini-4-hydrogen", Input: 100, CacheRead: 1_000, Output: 10},
			USDUsage{USD: .0003, PricedTokens: 1_110}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := PriceUSD(tc.r)
			if math.Abs(got.USD-tc.want.USD) > 1e-12 || got.PricedTokens != tc.want.PricedTokens ||
				got.UnpricedTokens != tc.want.UnpricedTokens || got.UnpricedRequests != tc.want.UnpricedRequests {
				t.Errorf("PriceUSD = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestGeneratedPrices(t *testing.T) {
	out := filepath.Join(t.TempDir(), "prices.json")
	if log, err := exec.Command("go", "run", "genprices.go", "-o", out).CombinedOutput(); err != nil {
		t.Fatalf("generate prices: %s: %v", log, err)
	}
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, priceFile) {
		t.Fatal("prices.json is stale; run go generate ./ccusage")
	}
}
