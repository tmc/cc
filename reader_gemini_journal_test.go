package cc

import (
	"bytes"
	"encoding/json"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func TestGeminiContext(t *testing.T) {
	const journal = `{"sessionId":"s","projectHash":"p","kind":"main"}
{"id":"context","type":"user","content":[{"text":"<session_context>\nWorkspace\n</session_context>"}]}
{"id":"hook","type":"user","content":"<hook_context>\nUpdate\n</hook_context>"}
{"id":"prompt","type":"user","content":"expanded file contents","displayContent":[{"text":"Read @file"}]}
`
	es, err := ReadAll(t.Context(), strings.NewReader(journal))
	if err != nil || len(es) != 4 {
		t.Fatalf("got %d entries: %v", len(es), err)
	}
	if es[1].Subtype != "session_context" || es[2].Subtype != "hook_context" || string(es[3].Data) != `"expanded file contents"` {
		t.Errorf("context entries = %+v", es)
	}
	if s := Summarize("", es); s.FirstPrompt != "Read @file" || s.UserMessages != 1 {
		t.Errorf("summary = %+v", s)
	}
}

func TestGeminiStream(t *testing.T) {
	const path = "testdata/gemini-stream.jsonl"
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	es, err := ReadFile(t.Context(), path)
	if err != nil || Harness(path) != "gemini" || len(es) != 11 {
		t.Fatalf("harness %q, %d entries, %v", Harness(path), len(es), err)
	}
	if s := Summarize(path, es); s.UserMessages != 2 || s.AsstMessages != 3 || !slices.Equal(s.ModelHistory, []string{"flash", "pro"}) {
		t.Errorf("summary = %+v", s)
	}
	if got := es[4].Message.TextContent(); got != "The color is blue." || es[5].Message != nil {
		t.Errorf("deltas produced %q", got)
	}
	uses, results := es[2].Message.ToolUses(), es[3].Message.ToolResults()
	if len(uses) != 1 || len(results) != 1 || uses[0].Name != "View" || results[0].ToolUseID != uses[0].ID || results[0].Content != "blue" {
		t.Errorf("calls = %+v, results = %+v", uses, results)
	}
	var normalized bytes.Buffer
	enc := json.NewEncoder(&normalized)
	for _, e := range es {
		if err := enc.Encode(e); err != nil {
			t.Fatal(err)
		}
	}
	again, err := ReadAll(t.Context(), &normalized)
	if err != nil || !reflect.DeepEqual(again, es) {
		t.Fatalf("normalized read changed entries: %v", err)
	}
	for i, line := range bytes.Split(bytes.TrimSpace(raw), []byte("\n")) {
		if !bytes.Equal(line, again[i].Data) {
			t.Errorf("changed event %d", i)
		}
	}
}

func TestGeminiStreamUncertainModel(t *testing.T) {
	const init = `{"type":"init","session_id":"s","model":"auto"}
{"type":"tool_use","tool_name":"read_file","tool_id":"x","parameters":{}}
{"type":"tool_result","tool_id":"x","status":"error","error":{"message":"missing file"}}
{"type":"message","role":"assistant","content":"partial","delta":true}
`
	for _, end := range []string{"", `{"type":"result","status":"error","stats":{"models":{"a":{},"b":{}}},"error":{"message":"stopped"}}`} {
		es, err := ReadAll(t.Context(), strings.NewReader(init+end))
		if err != nil || len(es) < 4 {
			t.Fatalf("entries %d, %v", len(es), err)
		}
		if results := es[2].Message.ToolResults(); len(results) != 1 || !results[0].IsError || results[0].Content != "missing file" {
			t.Errorf("tool error = %+v", results)
		}
		if es[3].Message.TextContent() != "partial" || Summarize("", es).Model != "" {
			t.Errorf("inferred response = %+v", es[3])
		}
		if end != "" && (len(es) != 5 || !es[4].IsAPIErrorMessage || es[4].Content != "stopped") {
			t.Errorf("end = %+v", es[len(es)-1])
		}
	}
}

func TestGeminiJournal(t *testing.T) {
	t.Setenv("GEMINI_HOME", t.TempDir())
	path := "testdata/gemini-journal/chats/session-2026-12-16T10-00-parent.jsonl"
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	got, err := ReadFile(t.Context(), path)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := ReadAll(t.Context(), bytes.NewReader(raw))
	if err != nil || !reflect.DeepEqual(got, stream) {
		t.Fatalf("journal stream differs: %v", err)
	}
	if len(got) != 6 || got[0].CustomTitle != "Draft review" || got[2].Subtype != "warning" || got[2].Content != "check sources" {
		t.Fatalf("metadata or order: %+v", got)
	}
	if m := got[3].Message; len(m.ContentBlocks()) != 2 || m.ContentBlocks()[0].Text != "reviewing" || m.Usage.InputTokens != 13 || m.Usage.OutputTokens != 5 || m.Usage.CacheReadInputTokens != 5 {
		t.Errorf("patched message: %+v", m)
	}
	if r := got[4].Message.ToolResults(); len(r) != 1 || r[0].Content != "passed" {
		t.Errorf("tool result: %+v", r)
	}
	if models := Summarize(path, got).ModelHistory; !slices.Equal(models, []string{"b", "a"}) {
		t.Errorf("models: %v", models)
	}
	children, err := Subagents(t.Context(), path)
	if err != nil || len(children) != 1 {
		t.Fatalf("children: %d, %v", len(children), err)
	}
	child := children[0]
	if child.ToolUseID != "call" || child.AgentID != "worker" || child.ParentSessionID != "parent" || len(child.Entries) != 4 || !child.Entries[1].IsSidechain || child.Entries[1].ParentThreadID != "parent" {
		t.Fatalf("child: %+v", child)
	}
	merged, err := ReadFileWithSubagents(t.Context(), path)
	if err != nil || len(merged) != 10 {
		t.Fatalf("merged: %d, %v", len(merged), err)
	}
}
