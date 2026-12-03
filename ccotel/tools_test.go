package ccotel

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/tmc/cc"
	"github.com/tmc/cc/internal/otlpwire"
)

func TestToolResultSources(t *testing.T) {
	e := []cc.Entry{
		{UUID: "task-a", Message: &cc.Message{ID: "resp1", Role: "assistant", Content: json.RawMessage(`[{"type":"tool_use","id":"job","name":"Task","input":{"x":1}}]`)}},
		{UUID: "task-b", Message: &cc.Message{ID: "resp2", Role: "assistant", Content: json.RawMessage(`[{"type":"tool_use","id":"job","name":"Task","input":{"x":2}}]`)}},
		{UUID: "res1", SourceToolAssistantUUID: "task-a", Message: &cc.Message{Role: "user", Content: json.RawMessage(`[{"type":"tool_result","tool_use_id":"job","content":"ok"}]`)}},
		{UUID: "res2", SourceToolAssistantUUID: "task-b", Message: &cc.Message{Role: "user", Content: json.RawMessage(`[{"type":"tool_result","tool_use_id":"job","content":"ok"}]`)}},
	}
	g := graph{trace: traceID("s"), session: "s", mode: Linked}
	spawners, err := g.addTools(e, map[int]string{0: "chat1", 1: "chat2", 2: "chat2", 3: "chat2"}, "agent", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := spawners["job"]; ok {
		t.Error("ambiguous tool ID selected as a subagent parent")
	}
	if len(g.spans) != 3 || g.spans[2].Name != "tool_result" {
		t.Fatalf("got %d spans, want two calls and one result", len(g.spans))
	}
	result := g.spans[2]
	if len(result.Links) != 2 || result.Links[0].SpanID != g.spans[0].SpanID || result.Links[1].SpanID != g.spans[1].SpanID {
		t.Fatalf("result links = %v, want links to both identified producers", result.Links)
	}
}

func TestToolUnknownProducer(t *testing.T) {
	e := []cc.Entry{
		{UUID: "early", Message: &cc.Message{Role: "user", Content: json.RawMessage(`[{"type":"tool_result","tool_use_id":"job","content":"earlier context"}]`)}},
		{UUID: "new", Message: &cc.Message{ID: "resp", Role: "assistant", Content: json.RawMessage(`[{"type":"tool_use","id":"job","name":"Task","input":{}}]`)}},
		{UUID: "mismatch", SourceToolAssistantUUID: "lost", Message: &cc.Message{Role: "user", Content: json.RawMessage(`[{"type":"tool_result","tool_use_id":"job","content":"other task"}]`)}},
	}
	g := graph{mode: Linked}
	_, err := g.addTools(e, map[int]string{0: "", 1: "chat", 2: "chat"}, "agent", nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range g.spans {
		if s.Name == "tool_result" && len(s.Links) != 0 {
			t.Errorf("linked result to unrelated producer %v", s.Links)
		}
	}
}

func TestToolCaptureOnlyResult(t *testing.T) {
	e := []cc.Entry{
		{UUID: "call", Message: &cc.Message{Role: "assistant", Content: json.RawMessage(`[{"type":"tool_use","id":"a","name":"Echo","input":{}}]`)}},
		{UUID: "res", Message: &cc.Message{Role: "user", Content: json.RawMessage(`[{"type":"tool_result","tool_use_id":"a","content":"full"}]`)}},
	}
	msg := json.RawMessage(`{"role":"user","content":[{"type":"tool_result","tool_use_id":"a","content":"short"}]}`)
	calls := []modelCall{{First: 1, Input: []json.RawMessage{msg, msg}}}
	g := graph{trace: traceID("s"), session: "s", mode: Linked}
	_, err := g.addTools(e, map[int]string{0: "chat1", 1: "chat1"}, "agent", calls)
	if err != nil {
		t.Fatal(err)
	}
	if len(g.spans) != 3 {
		t.Fatalf("got %d spans, want one call and both distinct results", len(g.spans))
	}
	for _, s := range g.spans[1:] {
		if len(s.Links) != 1 || s.Links[0].SpanID != g.spans[0].SpanID || s.Links[0].TraceID != g.trace {
			t.Errorf("%s links = %v, want link to original tool call", s.SpanID, s.Links)
		}
	}
}

func TestToolAttributes(t *testing.T) {
	for _, tc := range []struct {
		name     string
		mode     ContentMode
		isError  bool
		wantBody bool
	}{
		{"inline", Inline, false, true},
		{"failed", Inline, true, false},
		{"none", None, false, false},
		{"linked", Linked, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &otlpwire.Span{StartTimeUnixNano: 1}
			g := graph{mode: tc.mode}
			e := cc.Entry{Timestamp: time.Unix(0, 100), ToolUseResult: &cc.ToolUseResult{Stdout: `{"updated":1}`, PersistedOutputPath: "/private/result", PersistedOutputSize: 64}}
			g.finishTool(s, e, toolBlock{Content: json.RawMessage(`""`), IsError: tc.isError})
			attrs := make(map[string]any)
			for _, attr := range s.Attributes {
				attrs[attr.Key] = attr.Value.Value()
			}
			if got := s.EndTimeUnixNano; got != 100 {
				t.Errorf("end = %d, want 100", got)
			}
			body, exists := attrs["gen_ai.tool.call.result"]
			if exists != tc.wantBody || exists && !reflect.DeepEqual(body, map[string]any{"updated": int64(1)}) {
				t.Errorf("result = %#v, want structured output present=%t", body, tc.wantBody)
			}
			if tc.isError && (s.Status == nil || s.Status.Code != 2 || attrs["error.type"] != "tool_error") {
				t.Error("missing tool error status")
			}
			if tc.mode == None && attrs["cc.tool.persisted_output_path"] != nil {
				t.Error("persisted output path present in none mode")
			}
		})
	}
}
