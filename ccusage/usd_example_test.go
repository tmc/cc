package ccusage_test

import (
	"fmt"
	"time"

	"github.com/tmc/cc/ccusage"
)

func ExamplePriceUSD() {
	r := ccusage.Record{
		Time: time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC), Model: "claude-sonnet-4-6",
		Input: 1000, CacheCreate: 200, CacheCreate5m: 100,
	}
	p := ccusage.PriceUSD(r)
	fmt.Printf("$%.6f for %d priced tokens; %d unpriced\n", p.USD, p.PricedTokens, p.UnpricedTokens)
	// Output: $0.003375 for 1100 priced tokens; 100 unpriced
}
