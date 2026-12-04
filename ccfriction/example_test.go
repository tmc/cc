package ccfriction_test

import (
	"encoding/json"
	"fmt"

	"github.com/tmc/cc"
	"github.com/tmc/cc/ccfriction"
)

func Example() {
	e := cc.Entry{Type: "assistant", Message: &cc.Message{Role: "assistant",
		Content: json.RawMessage(`[{"type":"tool_use","id":"example","name":"Read"}]`)}}
	counts := ccfriction.Count(ccfriction.FromEntries("claude-code", []cc.Entry{e}))
	r, _ := counts.Rate("unanswered")
	fmt.Printf("%d/%d calls unanswered\n", r.Numerator, r.Denominator)
	// Output: 1/1 calls unanswered
}

func ExampleFromEntries() {
	e := cc.Entry{Type: "system", Subtype: "compact_boundary", UUID: "example"}
	for _, v := range ccfriction.FromEntries("claude-code", []cc.Entry{e}) {
		fmt.Println(v.Kind, v.EntryUUID)
	}
	// Output: compaction example
}

func ExampleCount() {
	counts := ccfriction.Count([]ccfriction.Event{{Kind: "failed"}, {Kind: "retry"}, {Kind: "ok"}})
	fmt.Println(counts["retry"])
	// Output: 1
}

func ExampleCounts_ToolCalls() {
	fmt.Println(ccfriction.Counts{"ok": 2, "unanswered": 1, "interrupt": 1}.ToolCalls())
	// Output: 3
}

func ExampleCounts_Rate() {
	r, _ := (ccfriction.Counts{"failed": 2, "retry": 1}).Rate("retry")
	fmt.Printf("%d/%d\n", r.Numerator, r.Denominator)
	// Output: 1/2
}
