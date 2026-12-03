package ccotel

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func ExampleExportFile() {
	var spans, items bytes.Buffer
	if err := ExportFile(context.Background(), "testdata/snapshots.jsonl", Linked, &spans, &items); err != nil {
		panic(err)
	}
	a, err := ReadLinked(&spans, &items)
	if err != nil {
		panic(err)
	}
	source, err := a.InputSource("synthetic-snapshots", 0)
	if err != nil {
		panic(err)
	}
	fmt.Println(source)
	// Output: captured
}

func TestSubagentFiles(t *testing.T) {
	_, opts, err := readSession(context.Background(), "testdata/team.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	if len(opts.Subagents) != 1 {
		t.Fatalf("read %d subagents, want 1", len(opts.Subagents))
	}
	c := opts.Subagents[0]
	if c.ToolUseID != "tool-task" || c.AgentID != "helper" || c.Meta.AgentType != "counter" {
		t.Fatalf("wrong subagent linkage: %+v", c)
	}
	var m struct{ UUID string }
	if err := json.Unmarshal(opts.RawSubagentRequests[c.AgentID][1], &m); err != nil || m.UUID != "helper-answer" {
		t.Fatalf("child raw entry UUID = %q, err = %v", m.UUID, err)
	}
}

func TestStandaloneCodex(t *testing.T) {
	path := filepath.Join(t.TempDir(), "copied.jsonl")
	if err := os.WriteFile(path, []byte(`{"type":"session_meta","payload":{"id":"fixture","source":"cli"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	_, opts, err := readSession(context.Background(), path)
	if err != nil || opts.Harness != "codex" || len(opts.Subagents) != 0 {
		t.Fatalf("harness = %q, children = %d, err = %v", opts.Harness, len(opts.Subagents), err)
	}
}

func TestObjectOrigin(t *testing.T) {
	path := filepath.Join(t.TempDir(), "parent.jsonl")
	data := `{"type":"user","sessionId":"fixture","uuid":"a","message":{"role":"user","content":"before"}}
{"type":"user","sessionId":"fixture","uuid":"b","origin":{"type":"fixture"},"message":{"role":"user","content":"retained"}}
{"type":"system","uuid":"c","subtype":"compact_boundary"}
{"type":"user","uuid":"d","message":{"role":"user","content":"after"}}
`
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	entries, opts, err := readSession(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 4 || entries[1].UUID != "b" || entries[2].UUID != "c" {
		t.Fatal("missing or misplaced user message before compaction")
	}
	if got := entries[1].Message.TextContent(); got != "retained" {
		t.Errorf("user content = %q", got)
	}
	if !bytes.Contains(opts.RawRequests[1], []byte(`"origin":{"type":"fixture"}`)) {
		t.Error("lost native user record")
	}
}
