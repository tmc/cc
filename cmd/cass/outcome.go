package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/tmc/cc/cass/service"
	"github.com/tmc/cc/cass/store"
)

func runOutcomeUsage(ctx context.Context, svc *service.Service, opts usageOpts) error {
	report, err := svc.UsageByOutcome(ctx, opts.filter, opts.by)
	if err != nil {
		return err
	}
	const basis = "API list-price equivalent"
	if opts.jsonOut {
		return json.NewEncoder(os.Stdout).Encode(struct {
			Basis  string    `json:"basis"`
			After  time.Time `json:"after,omitzero"`
			Before time.Time `json:"before,omitzero"`
			store.OutcomeReport
		}{basis, opts.filter.After, opts.filter.Before, report})
	}
	fmt.Printf("%s (USD)", basis)
	if !opts.filter.After.IsZero() {
		fmt.Printf(" from %s", opts.filter.After.Format(time.RFC3339))
	}
	if !opts.filter.Before.IsZero() {
		fmt.Printf(" before %s", opts.filter.Before.Format(time.RFC3339))
	}
	fmt.Println()
	if report.Total.Requests == 0 {
		fmt.Println("no usage in this window")
		return nil
	}

	w := tabwriter.NewWriter(os.Stdout, 0, 4, 2, ' ', 0)
	lastColumn := opts.by
	if lastColumn == "" {
		lastColumn = "scope"
	}
	fmt.Fprintf(w, "USD\tpriced tokens\tunpriced tokens\tunpriced requests\trequests\t%s\n", lastColumn)
	write := func(s store.Spend, label string) {
		dollars := "unpriced"
		if s.USD != nil {
			// Some input tokens cost less than one millionth of a dollar.
			whole, fraction, _ := strings.Cut(strconv.FormatFloat(*s.USD, 'f', 9, 64), ".")
			dollars = whole + "." + fraction[:2] + strings.TrimRight(fraction[2:], "0")
		}
		fmt.Fprintf(w, "%s\t%d\t%d\t%d\t%d\t%s\n", dollars, s.PricedTokens, s.UnpricedTokens, s.UnpricedRequests, s.Requests, label)
	}
	for _, row := range report.Rows {
		label := "unlinked"
		if len(row.Outcomes) != 0 {
			names, err := json.Marshal(row.Outcomes)
			if err != nil {
				return err
			}
			label = string(names)
			if row.SessionID != "" {
				label += " (session " + strconv.Quote(row.SessionID) + ")"
			}
		}
		write(row.Spend, label)
	}
	write(report.Total, "total")
	return w.Flush()
}
