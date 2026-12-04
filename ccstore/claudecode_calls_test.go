package ccstore

import (
	"encoding/json"
	"math"
	"reflect"
	"testing"

	"github.com/tmc/cc"
)

func TestClaudeCalls(t *testing.T) {
	row := func(uuid, msg, req, model string, usage *cc.Usage) cc.Entry {
		return cc.Entry{Type: "assistant", UUID: uuid, RequestID: req, Message: &cc.Message{
			Role: "assistant", ID: msg, Model: model, Usage: usage,
		}}
	}
	missing := row("empty", "", "", "", nil)
	missing.Message.StopReason = "end_turn"
	first := row("first", "msg", "req", "", nil)
	last := row("last", "msg", "req", "claude-test", &cc.Usage{InputTokens: 7, OutputTokens: 2})
	last.Message.StopReason = "tool_use"
	progress := row("progress", "msg", "req", "claude-test", &cc.Usage{InputTokens: 6, OutputTokens: 1})
	reported := row("failure", "", "", "claude-test", &cc.Usage{InputTokens: 100})
	reported.IsAPIErrorMessage = true
	entries := []cc.Entry{
		missing, first, row("second", "m2", "", "claude-small", nil), progress,
		row("third", "", "", "", &cc.Usage{InputTokens: -1, CacheReadInputTokens: 3}), last,
		row("", "", "", "unknown-request", nil), row("notice", "", "", "<synthetic>", &cc.Usage{}), reported,
	}

	calls, known := claudeCalls(entries)
	// The returned data belongs to the trace, even if a caller updates a
	// streaming message after normalization.
	last.Message.Model = "changed"
	last.Message.Usage.InputTokens = 123
	var want []LLMCall
	if err := json.Unmarshal([]byte(`[
		{"id":"req","model":"claude-test","usage":{"input_tokens":7,"output_tokens":2},"stop_reason":"tool_use","request_id":"req"},
		{"id":"m2","model":"claude-small"},
		{"id":"third","usage":{"output_tokens":0,"cache_read_input_tokens":3}}
	]`), &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(calls, want) {
		got, _ := json.Marshal(calls)
		expected, _ := json.Marshal(want)
		t.Errorf("calls = %s, want %s", got, expected)
	}
	if !reflect.DeepEqual(known, map[string]bool{"req": true, "m2": true, "third": true}) {
		t.Errorf("known IDs = %v", known)
	}
	input, output, cached := 7, 2, 3
	summary := &TokenUsage{InputTokens: &input, OutputTokens: &output, CacheReadInputTokens: &cached}
	if got := claudeUsageSummary(calls); !reflect.DeepEqual(got, summary) {
		t.Errorf("summary = %+v, want %+v", got, summary)
	}
}

func TestClaudeUsageSummaryUnavailable(t *testing.T) {
	maxCount, one := math.MaxInt, 1
	for _, tt := range []struct {
		name  string
		calls []LLMCall
	}{
		{"absent", []LLMCall{{ID: "model-only"}}},
		{"overflow", []LLMCall{{Usage: &TokenUsage{InputTokens: &maxCount}}, {Usage: &TokenUsage{InputTokens: &one}}}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if u := claudeUsageSummary(tt.calls); u != nil {
				t.Errorf("summary = %+v, want nil", u)
			}
		})
	}
}
