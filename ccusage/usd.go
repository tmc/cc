package ccusage

import (
	_ "embed"
	"encoding/json"
	"strings"
	"sync"
	"time"
)

//go:generate go run genprices.go

//go:embed prices.json
var priceFile []byte

type usdRates struct {
	MaxContext int      `json:"max_context"`
	Input      *float64 `json:"input"`
	Output     *float64 `json:"output"`
	CacheRead  *float64 `json:"cache_read"`
	Write5m    *float64 `json:"cache_write_5m"`
	Write1h    *float64 `json:"cache_write_1h"`
}

type priceSheet struct {
	Provider string                `json:"provider"`
	From     string                `json:"from"`
	Models   map[string][]usdRates `json:"usd_per_million_tokens"`
}

var priceSheets = sync.OnceValue(func() []priceSheet {
	var sheets []priceSheet
	if err := json.Unmarshal(priceFile, &sheets); err != nil {
		panic("ccusage: invalid embedded prices: " + err.Error())
	}
	return sheets
})

// USDUsage is the standard list-price equivalent of the priced tokens in one
// request. UnpricedRequests is 1 when the model has no applicable price or
// when any tokens lack a rate. The zero value is an empty sum.
type USDUsage struct {
	USD              float64 `json:"usd"`
	PricedTokens     int     `json:"priced_tokens"`
	UnpricedTokens   int     `json:"unpriced_tokens"`
	UnpricedRequests int     `json:"unpriced_requests"`
}

// PriceUSD prices r at the most recent published standard rate in the catalog
// on or before the UTC day of the request. It matches exact model IDs and their
// provider-qualified forms. A missing timestamp, an unknown model or missing
// rates leave the affected tokens unpriced. Cache writes of unknown duration
// always remain unpriced. USD excludes taxes, discounts and service-tier fees.
//
// The embedded prices.json records the source URL, retrieval date and first
// applicable date of each price sheet. The generator reads pinned extracts
// from prices/ offline.
func PriceUSD(r Record) USDUsage {
	cost := USDUsage{UnpricedTokens: r.Total()}
	rates, ok := requestRates(r)
	if !ok {
		cost.UnpricedRequests = 1
		return cost
	}
	add := func(n int, perMillion *float64) {
		if perMillion != nil {
			cost.USD += float64(n) * *perMillion / 1e6
			cost.PricedTokens += n
			cost.UnpricedTokens -= n
		}
	}
	add(r.Input, rates.Input)
	add(r.Output, rates.Output)
	add(r.CacheRead, rates.CacheRead)
	if r.CacheCreate5m >= 0 && r.CacheCreate1h >= 0 && r.CacheCreate5m <= r.CacheCreate-r.CacheCreate1h {
		add(r.CacheCreate5m, rates.Write5m)
		add(r.CacheCreate1h, rates.Write1h)
	}
	if cost.UnpricedTokens != 0 {
		cost.UnpricedRequests = 1
	}
	return cost
}

func requestRates(r Record) (usdRates, bool) {
	model, vendor := r.Model, r.Vendor
	// Older indexes label bare o-series IDs "other". The exact model
	// ID in the price sheet identifies the provider for such rows.
	if vendor == "other" && Vendor(model) == "other" {
		vendor = ""
	}
	if prefix, id, ok := strings.Cut(model, "/"); ok {
		if vendor != "" && vendor != prefix {
			return usdRates{}, false
		}
		model, vendor = id, prefix
	}
	date := r.Time.UTC().Format(time.DateOnly)
	for _, sheet := range priceSheets() {
		if sheet.From > date || (vendor != "" && vendor != sheet.Provider) {
			continue
		}
		tiers, ok := sheet.Models[model]
		if !ok {
			continue
		}
		for _, rate := range tiers {
			if rate.MaxContext == 0 || r.Context() <= rate.MaxContext {
				return rate, true
			}
		}
		break
	}
	return usdRates{}, false
}
