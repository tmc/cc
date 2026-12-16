package ccusage_test

import (
	"fmt"
	"testing"

	"github.com/tmc/cc"
	"github.com/tmc/cc/ccusage"
)

func TestGeminiStreamTotals(t *testing.T) {
	es, err := cc.ReadFile(t.Context(), "../testdata/gemini-stream.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	if got := ccusage.FromEntries("gemini", es); len(got) != 0 {
		t.Fatalf("stream totals reported as individual requests: %+v", got)
	}
	runs := ccusage.ModelRuns("gemini", es)
	if len(runs) != 2 || !runs[0].Aggregate || runs[0].Requests != 0 || runs[0].Model != "flash" ||
		runs[0].TotalTokens != 243 || runs[0].Input != 163 || runs[0].CacheRead != 60 || runs[0].Output != 20 ||
		!runs[1].Aggregate || runs[1].Model != "pro" || runs[1].TotalTokens != 123 {
		t.Errorf("runs = %+v", runs)
	}
}

func ExampleModelRuns() {
	var entries []cc.Entry
	for _, model := range []string{"a", "a", "b", "a"} {
		entries = append(entries, cc.Entry{Message: &cc.Message{Role: "assistant", Model: model}})
	}
	for _, run := range ccusage.ModelRuns("pi", entries) {
		fmt.Println(run.Model, run.Messages)
	}
	// Output:
	// a 2
	// b 1
	// a 1
}

func TestModelRuns(t *testing.T) {
	entry := func(step int, model string, input int) cc.Entry {
		return cc.Entry{
			Antigravity: &cc.AntigravityStep{StepIndex: step},
			Message: &cc.Message{Role: "assistant", Model: model,
				Usage: &cc.Usage{InputTokens: input, OutputTokens: 1, CacheReadInputTokens: 50}},
		}
	}
	entries := []cc.Entry{
		entry(0, "a", 1),
		{Type: "system", Subtype: "model_switch", TurnModel: "failed"},
		{Type: "assistant", IsAPIErrorMessage: true, Message: &cc.Message{Role: "assistant", Model: "failed"}},
		entry(3, "a", 2),
		{Type: "system", Subtype: "compact_boundary", Source: "antigravity", Usage: &cc.Usage{InputTokens: 11}},
		entry(6, "b", 3),
		entry(7, "a", 4),
	}
	runs := ccusage.ModelRuns("antigravity", entries)
	if len(runs) != 4 || runs[0].Model != "a" || runs[0].Messages != 2 || runs[0].Requests != 2 ||
		runs[0].TotalTokens != 105 || *runs[0].FirstStep != 0 || *runs[0].LastStep != 3 ||
		runs[1].Model != "" || runs[1].Messages != 0 || runs[1].TotalTokens != 11 ||
		runs[2].Model != "b" || runs[3].Model != "a" {
		t.Fatalf("runs = %+v", runs)
	}
}

func TestCodexUsageRecords(t *testing.T) {
	entries, err := cc.ReadFile(t.Context(), "../testdata/codex-usage-record.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	recs := ccusage.FromEntries("codex", entries)
	if len(recs) != 3 {
		t.Fatalf("got %d records, want 3: %+v", len(recs), recs)
	}
	for i, want := range []struct {
		model, id string
		total     int
	}{
		{"one", "resp-1", 16}, {"one", "resp-2", 32}, {"two", "resp-3", 11},
	} {
		got := recs[i]
		if got.Model != want.model || got.RequestID != want.id || got.Total() != want.total || got.OutputEstimated {
			t.Errorf("request %d = %+v, want %+v", i, got, want)
		}
	}
	if recs[0].Input != 8 || recs[0].CacheRead != 3 || recs[0].CacheCreate != 1 {
		t.Errorf("request 0 = %+v", recs[0])
	}
	if got := ccusage.FromEntries("", entries)[0].Input; got != 12 {
		t.Errorf("provider input = %d, want 12", got)
	}
	runs := ccusage.ModelRuns("codex", entries)
	if len(runs) != 2 || runs[0].Requests != 2 || runs[0].Messages != 1 || runs[0].TotalTokens != 48 || runs[1].TotalTokens != 11 {
		t.Errorf("model runs = %+v", runs)
	}
}

func TestModelRunsUseFirstRequestBlock(t *testing.T) {
	var entries []cc.Entry
	for i, model := range []string{"a", "b", "a"} {
		entries = append(entries, cc.Entry{Message: &cc.Message{Role: "assistant", ID: model, Model: model, Usage: &cc.Usage{InputTokens: 1, OutputTokens: i + 2}}})
	}
	runs := ccusage.ModelRuns("claude", entries)
	if len(runs) != 3 || runs[0].TotalTokens != 5 || runs[1].TotalTokens != 4 || runs[2].Requests != 0 {
		t.Fatalf("runs = %+v", runs)
	}
}

func ExampleModelRun() {
	msg := &cc.Message{Role: "assistant", Model: "m", Usage: &cc.Usage{InputTokens: 10, OutputTokens: 3}}
	runs := ccusage.ModelRuns("pi", []cc.Entry{{Type: "assistant", Message: msg}})
	fmt.Println(runs[0].Model, runs[0].Requests, runs[0].TotalTokens)
	// Output: m 1 13
}
