package cc_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/tmc/cc"
	"github.com/tmc/cc/ccusage"
)

func ExampleWriteNative() {
	r := strings.NewReader(`{"type":"thread.started","thread_id":"demo"}`)
	es, err := cc.ReadAll(context.Background(), r)
	if err == nil {
		err = cc.WriteNative(os.Stdout, es)
	}
	if err != nil {
		fmt.Println(err)
	}
	// Output:
	// {"type":"thread.started","thread_id":"demo"}
}

func TestNativeStreams(t *testing.T) {
	for _, tt := range []struct {
		file, harness    string
		models           []string
		tokens, requests int
	}{
		{"codex-exec.jsonl", "codex", nil, 225, 0},
		{"claude-stream.jsonl", "claude", []string{"a", "b"}, 221, 2},
		{"gemini-stream.jsonl", "gemini", []string{"flash", "pro"}, 366, 0},
	} {
		t.Run(tt.file, func(t *testing.T) {
			path := filepath.Join("testdata", tt.file)
			raw, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			entries, err := cc.ReadFile(t.Context(), path)
			if err != nil {
				t.Fatal(err)
			}
			if h := cc.Harness(path); h != tt.harness {
				t.Fatalf("Harness = %q", h)
			}
			s, err := cc.SummarizeFile(t.Context(), path)
			if err != nil || s.ToolUses != 1 || !slices.Equal(s.ModelHistory, tt.models) {
				t.Fatalf("summary %+v, %v", s, err)
			}
			var tokens, requests int
			for _, run := range ccusage.ModelRuns(tt.harness, entries) {
				tokens += run.TotalTokens
				requests += run.Requests
			}
			if tokens != tt.tokens || requests != tt.requests {
				t.Errorf("%d tokens in %d requests, want %d and %d", tokens, requests, tt.tokens, tt.requests)
			}
			var normalized, native bytes.Buffer
			enc := json.NewEncoder(&normalized)
			for _, e := range entries {
				if e.Source != tt.harness || e.SessionID != "demo" {
					t.Errorf("identity: %+v", e)
				}
				if err := enc.Encode(e); err != nil {
					t.Fatal(err)
				}
			}
			again, err := cc.ReadAll(t.Context(), &normalized)
			if err != nil {
				t.Fatal(err)
			}
			if err := cc.WriteNative(&native, again); err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(raw, native.Bytes()) {
				t.Fatal("native stream changed")
			}
			tail, err := cc.NewTail(path)
			if err != nil {
				t.Fatal(err)
			}
			if u, err := tail.Poll(t.Context()); err != nil || !u.Replace || len(u.Entries) != len(entries) || u.Summary.ToolUses != 1 {
				t.Fatalf("snapshot: %d entries, %v", len(u.Entries), err)
			}
		})
	}
}

func TestClaudeInterleavedUsage(t *testing.T) {
	const raw = `{"type":"system","subtype":"init","session_id":"s","model":"selected"}
{"type":"assistant","session_id":"s","message":{"role":"assistant","model":"main","id":"one","usage":{"input_tokens":7,"output_tokens":1}}}
{"type":"assistant","parent_tool_use_id":"task","session_id":"s","message":{"role":"assistant","model":"sub","id":"two","usage":{"input_tokens":9,"output_tokens":1}}}
{"type":"stream_event","session_id":"s","event":{"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":12}}}
{"type":"stream_event","parent_tool_use_id":"task","session_id":"s","event":{"type":"message_delta","usage":{"output_tokens":8}}}
{"type":"stream_event","session_id":"s","api_message_id":"other","event":{"type":"message_delta","usage":{"output_tokens":50}}}
`
	es, err := cc.ReadAll(t.Context(), strings.NewReader(raw))
	if err != nil || len(es) != 6 {
		t.Fatalf("%d entries: %v", len(es), err)
	}
	if es[1].Message.StopReason != "end_turn" || es[1].Message.Usage.InputTokens != 7 || es[1].Message.Usage.OutputTokens != 12 {
		t.Errorf("parent %+v", es[1].Message)
	}
	if !es[2].IsSidechain || es[2].ParentToolUseID != "task" || es[2].Message.Usage.OutputTokens != 8 {
		t.Errorf("child %+v", es[2])
	}
}

func TestExecItems(t *testing.T) {
	for _, tt := range []struct {
		name, item string
		failed     bool
	}{
		{"Bash", `"type":"command_execution","command":"false","exit_code":1,"status":"failed"`, true},
		{"apply_patch", `"type":"file_change","changes":[{"path":"sample","kind":"add"}],"status":"completed"`, false},
		{"mcp__local__read", `"type":"mcp_tool_call","server":"local","tool":"read","arguments":{"n":1},"error":{"message":"missing"},"status":"failed"`, true},
		{"send_message", `"type":"collab_tool_call","tool":"send_message","agents_states":{"child":{"status":"completed"}},"status":"completed"`, false},
		{"WebSearch", `"type":"web_search","query":"examples","results":[]`, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := `{"type":"thread.started","thread_id":"t"}
{"type":"item.completed","item":{"id":"i",` + tt.item + "}}\n" + `{"type":"turn.failed","error":{"message":"stopped"}}`
			es, err := cc.ReadAll(t.Context(), strings.NewReader(s))
			if err != nil || len(es) != 3 {
				t.Fatalf("got %d entries, %v", len(es), err)
			}
			calls, results := es[1].Message.ToolUses(), es[1].Message.ToolResults()
			if len(calls) != 1 || len(results) != 1 || calls[0].Name != tt.name || results[0].ToolUseID != calls[0].ID || results[0].IsError != tt.failed {
				t.Errorf("%+v, %+v", calls, results)
			}
			if es[2].Content != "stopped" || !es[2].IsAPIErrorMessage {
				t.Errorf("failure: %+v", es[2])
			}
		})
	}
}

func TestWriteNativeInvalid(t *testing.T) {
	if err := cc.WriteNative(io.Discard, []cc.Entry{{Type: "user"}}); !errors.Is(err, cc.ErrNoNative) {
		t.Fatalf("error = %v", err)
	}
	for _, bad := range []cc.Entry{
		{Source: "claude", SessionID: "demo", Data: json.RawMessage(`{"type":"system"}`)},
		{Source: "codex", SessionID: "other", Data: json.RawMessage(`{"type":"turn.started"}`)},
		{Source: "codex", SessionID: "demo", Data: json.RawMessage(`{}`)},
		{Source: "codex", SessionID: "demo", Data: json.RawMessage(`{"type":"thread.started","thread_id":"other"}`)},
	} {
		es := []cc.Entry{{Source: "codex", SessionID: "demo", Data: json.RawMessage(`{"type":"thread.started","thread_id":"demo"}`)}, bad}
		var buf bytes.Buffer
		if err := cc.WriteNative(&buf, es); err == nil || buf.Len() != 0 {
			t.Errorf("invalid record produced output %q, %v", buf.String(), err)
		}
	}
}

func TestLongStreamHeader(t *testing.T) {
	f := filepath.Join(t.TempDir(), "run.ndjson")
	h := `{"type":"system","subtype":"init","session_id":"id","tools":["` + strings.Repeat("x", 70<<10) + `"]}`
	if err := os.WriteFile(f, []byte(h+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := cc.Harness(f); got != "claude" {
		t.Fatalf("Harness = %q, want claude", got)
	}
	es, err := cc.ReadFile(t.Context(), f)
	if err != nil || len(es) != 1 || es[0].SessionID != "id" {
		t.Fatalf("read %d entries, err %v", len(es), err)
	}
}
