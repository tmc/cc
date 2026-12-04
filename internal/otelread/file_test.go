package otelread_test

import (
	"context"
	"fmt"

	"github.com/tmc/cc/internal/otelread"
)

func ExampleIsSessionPath() {
	fmt.Println(otelread.IsSessionPath("run/spans.ndjson"))
	fmt.Println(otelread.IsSessionPath("run/items.ndjson"))
	// Output:
	// true
	// false
}

func ExampleReadFile() {
	entries, err := otelread.ReadFile(context.Background(), "testdata/exclusive.otlp.json")
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(entries[0].SessionID, entries[0].Message.ID)
	// Output: fixture-exclusive answer-3
}
