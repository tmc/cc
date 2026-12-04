package service_test

import (
	"context"
	"fmt"
	"log"

	"github.com/tmc/cc/cass/service"
	"github.com/tmc/cc/cass/store"
)

func ExampleService_UsageByOutcome() {
	svc, err := service.New(service.Config{DBPath: ":memory:"})
	if err != nil {
		log.Fatal(err)
	}
	defer svc.Close()
	report, err := svc.UsageByOutcome(context.Background(), store.UsageFilter{}, "goal")
	if err != nil {
		log.Fatal(err)
	}
	if report.Total.USD == nil {
		fmt.Printf("%d requests with %d unpriced tokens\n",
			report.Total.Requests, report.Total.UnpricedTokens)
	}
	// Output:
	// 0 requests with 0 unpriced tokens
}
