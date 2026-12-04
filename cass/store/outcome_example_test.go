package store_test

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/tmc/cc/cass"
	"github.com/tmc/cc/cass/store"
	"github.com/tmc/cc/ccusage"
)

func ExampleDB_UsageByOutcome() {
	db, err := store.New(":memory:")
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()

	ctx := context.Background()
	at := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	session := cass.Session{
		ID: "session-1", Agent: "claude-code", StartedAt: at,
		Skills: []cass.SkillUse{{Name: "review", Kind: "loaded"}},
		Usage: cass.UsageEvents([]ccusage.Record{
			{Time: at, Model: "claude-sonnet-4-6", Input: 1_000_000},
			{Time: at, Model: "custom", Output: 20},
		}),
	}
	if err := db.BatchIndex(ctx, []cass.Session{session}); err != nil {
		log.Fatal(err)
	}
	report, err := db.UsageByOutcome(ctx, store.UsageFilter{}, "skill")
	if err != nil {
		log.Fatal(err)
	}
	for _, row := range report.Rows {
		if row.USD != nil {
			fmt.Printf("%v: $%.2f, %d priced tokens, %d unpriced\n",
				row.Outcomes, *row.USD, row.PricedTokens, row.UnpricedTokens)
		}
	}
	// Output:
	// [review]: $3.00, 1000000 priced tokens, 20 unpriced
}
