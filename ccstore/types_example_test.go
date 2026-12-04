package ccstore_test

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/tmc/cc/ccstore"
)

func readObject(name string, v any) {
	b, err := os.ReadFile("testdata/objects/" + name + ".json")
	if err != nil {
		panic(err)
	}
	if err := json.Unmarshal(b, v); err != nil {
		panic(err)
	}
}

func ExampleMarker() {
	var m ccstore.Marker
	readObject("layout", &m)
	fmt.Println(m.Schema, m.TraceSchema)
	// Output: seshi/layout/1 seshi/trace/1
}

func ExampleMetadata() {
	var m ccstore.Metadata
	readObject("metadata.stored", &m)
	fmt.Println(m.Format, m.Status, m.Head == m.Traces[0].ContentHash)
	// Output: claude-code stored true
}

func ExampleTraceRef() {
	var m ccstore.Metadata
	readObject("metadata.stored", &m)
	ref := m.Traces[0]
	fmt.Println(ref.Records, ref.Continuation == nil)
	// Output: 5 true
}

func ExampleContinuation() {
	tail := ccstore.Continuation{FromRecord: 5}
	fmt.Println(tail.FromRecord)
	// Output: 5
}

func ExampleNormalizedState() {
	var m ccstore.Metadata
	readObject("metadata.stored", &m)
	fmt.Println(m.Normalized.Records)
	// Output: 5
}

func ExampleDroppedPrefix() {
	prefix := ccstore.DroppedPrefix{Bytes: 128, Records: 3}
	fmt.Println(prefix.Bytes, prefix.Records)
	// Output: 128 3
}

func ExampleAppliedEnvelope() {
	var m ccstore.Metadata
	readObject("metadata.stored", &m)
	fmt.Println(m.Applied[0].Status)
	// Output: stored
}

func ExampleWriter() {
	var m ccstore.Metadata
	readObject("metadata.stored", &m)
	fmt.Println(m.Writer.Kind, m.Writer.SourceID)
	// Output: device upload
}

func ExampleClaims() {
	name := "alice"
	claims := ccstore.Claims{Username: &name}
	fmt.Println(*claims.Username)
	// Output: alice
}

func ExampleProvenance() {
	var tr ccstore.Trace
	readObject("trace.claude-code", &tr)
	fmt.Println(tr.Provenance.Source, tr.Provenance.SourceID)
	// Output: hook upload
}

func ExampleSourceLocation() {
	key := "batch/001.json"
	loc := ccstore.SourceLocation{ObjectKey: &key}
	fmt.Println(*loc.ObjectKey)
	// Output: batch/001.json
}

func ExampleNormalizer() {
	var m ccstore.Metadata
	readObject("metadata.stored", &m)
	fmt.Println(m.Normalizer.Name)
	// Output: @dosu/seshi
}

func ExampleRedactionSummary() {
	var m ccstore.Metadata
	readObject("metadata.stored", &m)
	fmt.Println(m.Redaction.Counts["github-token"])
	// Output: 1
}

func ExampleTrace() {
	var tr ccstore.Trace
	readObject("trace.claude-code", &tr)
	fmt.Println(tr.Source, len(tr.Records), len(tr.Events))
	// Output: claude-code 5 4
}

func ExampleEvent() {
	var tr ccstore.Trace
	readObject("trace.claude-code", &tr)
	for _, event := range tr.Events {
		fmt.Println(event.Index, event.Role)
	}
	// Output:
	// 0 user
	// 1 assistant
	// 2 tool_call
	// 3 tool_result
}

func ExampleToolResultSize() {
	bytes := 14
	result := ccstore.ToolResultSize{Chars: 10, Bytes: &bytes}
	fmt.Println(result.Chars, *result.Bytes)
	// Output: 10 14
}

func ExampleLLMCall() {
	var tr ccstore.Trace
	readObject("trace.claude-code", &tr)
	fmt.Println(tr.LLMCalls[0].ID, *tr.LLMCalls[0].Model)
	// Output: call_1 claude-sonnet-4-5
}

func ExampleTokenUsage() {
	var tr ccstore.Trace
	readObject("trace.claude-code", &tr)
	u := tr.LLMCalls[0].Usage
	fmt.Println(*u.InputTokens, *u.OutputTokens, u.TotalTokens == nil)
	// Output: 1200 80 true
}

func ExampleChange() {
	var c ccstore.Change
	readObject("change.tombstone", &c)
	fmt.Println(c.Kind, c.Reason)
	// Output: tombstone retracted
}

func ExampleEnvelope() {
	var e ccstore.Envelope
	readObject("envelope.spans", &e)
	fmt.Println(e.Format)
	// Output: otlp-genai
}

func ExampleCaller() {
	var e ccstore.Envelope
	readObject("envelope.log", &e)
	fmt.Println(e.Caller.Kind)
	// Output: device
}

func ExampleShippedPrefix() {
	prefix := ccstore.ShippedPrefix{Records: 17}
	fmt.Println(prefix.Records)
	// Output: 17
}
