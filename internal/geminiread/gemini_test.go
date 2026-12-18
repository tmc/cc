package geminiread

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestIsSessionPath(t *testing.T) {
	tests := []struct {
		path string
		want bool
	}{
		{"/Users/u/.gemini/tmp/proj/chats/session-2026-04-03T22-56-d00a4143.json", true},
		{"session-2026-04-03T22-56-d00a4143.json", true},
		{"session-state.json", false},
		{"/Users/u/.gemini/tmp/proj/logs.json", false},
		{"/Users/u/.gemini/projects/-proj/abc.jsonl", false},
		{"/Users/u/.gemini/tmp/proj/chats/other.json", false},
	}
	for _, tt := range tests {
		if got := IsSessionPath(tt.path); got != tt.want {
			t.Errorf("IsSessionPath(%q) = %v, want %v", tt.path, got, tt.want)
		}
	}
}

func TestReadFile(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("GEMINI_HOME", tmp)

	projDir := filepath.Join(tmp, "tmp", "myproj")
	chatsDir := filepath.Join(projDir, "chats")
	if err := os.MkdirAll(chatsDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(projDir, ".project_root"), []byte("/work/myproj\n"), 0644); err != nil {
		t.Fatal(err)
	}

	sessionJSON := `{
  "sessionId": "d00a4143-e123-42c2-a19f-874687c50621",
  "projectHash": "abc",
  "startTime": "2026-04-03T22:57:32.508Z",
  "lastUpdated": "2026-04-03T22:59:00.000Z",
  "messages": [
    {
      "id": "m0",
      "timestamp": "2026-04-03T22:57:32.508Z",
      "type": "info",
      "content": "Gemini CLI update available"
    },
    {
      "id": "m1",
      "timestamp": "2026-04-03T22:58:00.000Z",
      "type": "user",
      "content": [{"text": "hello gemini"}]
    },
    {
      "id": "m2",
      "timestamp": "2026-04-03T22:58:10.000Z",
      "type": "gemini",
      "model": "gemini-3.1-pro",
      "thoughts": [{"subject": "Plan", "description": "Read the file"}],
      "content": "Reading file now.",
      "toolCalls": [
        {
          "id": "tc-1",
          "name": "read_file",
          "args": {"file_path": "/work/myproj/main.go"},
          "result": [{"functionResponse": {"response": {"output": "package main"}}}],
          "status": "success"
        }
      ],
      "tokens": {"input": 100, "output": 20, "cached": 40, "thoughts": 15}
    }
  ]
}`
	sessionPath := filepath.Join(chatsDir, "session-2026-04-03T22-57-d00a4143.json")
	if err := os.WriteFile(sessionPath, []byte(sessionJSON), 0644); err != nil {
		t.Fatal(err)
	}

	entries, err := ReadFile(context.Background(), sessionPath)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	if len(entries) != 5 || entries[1].Subtype != "info" || entries[1].Content != "Gemini CLI update available" {
		t.Fatalf("want meta, info, user, assistant, tool_result, got %+v", entries)
	}
	if entries[0].CWD != "/work/myproj" || entries[0].SessionID != "d00a4143-e123-42c2-a19f-874687c50621" {
		t.Errorf("meta entry = %+v", entries[0])
	}
	if entries[2].Message.TextContent() != "hello gemini" {
		t.Errorf("user text = %q", entries[2].Message.TextContent())
	}
	asst := entries[3]
	if asst.Message.Model != "gemini-3.1-pro" {
		t.Errorf("model = %q, want gemini-3.1-pro", asst.Message.Model)
	}
	if asst.Message.Usage == nil || asst.Message.Usage.InputTokens != 100 || asst.Message.Usage.OutputTokens != 35 || asst.Message.Usage.CacheReadInputTokens != 40 {
		t.Errorf("usage = %+v", asst.Message.Usage)
	}
	tus := asst.Message.ToolUses()
	if len(tus) != 1 || tus[0].Name != "View" {
		t.Errorf("toolUses = %+v", tus)
	}
	trs := entries[4].Message.ToolResults()
	if len(trs) != 1 || trs[0].Content != "package main" || trs[0].IsError {
		t.Errorf("toolResults = %+v", trs)
	}
}

func TestReadNestedContent(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("GEMINI_HOME", dir)
	path := filepath.Join(dir, "session.json")
	const session = `{
		"sessionId":"s1",
		"messages":[
			{"type":"user","content":{"parts":[{"text":"first"},{"inlineData":{}},{"text":"second"}]}},
			{"type":"gemini","content":{"parts":[{"text":"answer"}]}}
		]
	}`
	if err := os.WriteFile(path, []byte(session), 0600); err != nil {
		t.Fatal(err)
	}
	entries, err := ReadFile(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("got %d entries, want 2", len(entries))
	}
	for i, want := range []string{"first\nsecond", "answer"} {
		if got := entries[i].Message.TextContent(); got != want {
			t.Errorf("entry %d text = %q, want %q", i, got, want)
		}
	}
}

func TestWorkspaceHashTakesPriority(t *testing.T) {
	home := t.TempDir()
	t.Setenv("GEMINI_HOME", home)
	path := filepath.Join(home, "tmp", "alias", "chats", "session.json")
	const hashed = "/work/hashed"
	cfg := struct {
		Projects map[string]string `json:"projects"`
	}{Projects: map[string]string{"/other/alias": "alias", "/another/alias": "alias", hashed: "different-alias"}}
	data, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "projects.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	hash := fmt.Sprintf("%x", sha256.Sum256([]byte(hashed)))
	if got := workspaceFromPath(path, ""); got != "" {
		t.Errorf("ambiguous alias resolved to %q", got)
	}
	if got := workspaceFromPath(path, hash); got != hashed {
		t.Errorf("workspace = %q, want %q", got, hashed)
	}
}

func TestToolResultStatuses(t *testing.T) {
	raw := json.RawMessage(`{"type":"gemini","toolCalls":[
		{"id":"ok","name":"read_file","status":"success","result":null},
		{"id":"bad","name":"read_file","status":"error"},
		{"id":"details","name":"read_file","status":"error","result":[{"functionResponse":{"response":{"error":"missing"}}}]},
		{"id":"cancel","name":"read_file","status":"cancelled","result":[{"functionResponse":{"response":{"output":"partial"}}}]},
		{"id":"pending","name":"read_file","status":"executing","result":null},
		{"id":"legacy","name":"read_file","result":[{"functionResponse":{"response":{"output":"done"}}}]}
	]}`)
	entries, err := DecodeMessage(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 || len(entries[0].Message.ToolUses()) != 6 {
		t.Fatalf("incomplete tool batch: %+v", entries)
	}
	results := entries[1].Message.ToolResults()
	want := []struct {
		id, status, text string
		failed           bool
	}{
		{"ok", "success", "", false},
		{"bad", "error", "", true},
		{"details", "error", "missing", true},
		{"cancel", "cancelled", "partial", true},
		{"legacy", "", "done", false},
	}
	if len(results) != len(want) {
		t.Fatalf("got %d results, want %d", len(results), len(want))
	}
	for i, w := range want {
		r := results[i]
		if r.ToolUseID != w.id || r.Status != w.status || r.Content != w.text || r.IsError != w.failed {
			t.Errorf("result %d = %+v, want %+v", i, r, w)
		}
	}
}

func TestCallOutcomesAndDiagnostics(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session-2026-04-01T09-30-abcd.json")
	data := `{"sessionId":"gem","messages":[
 {"type":"info","content":"start"},
 {"type":"gemini","model":"a","toolCalls":[{"name":"read_file","args":{"file_path":"a"},"status":"success"},{"id":"call","name":"replace","status":"cancelled"}]},
 {"type":"gemini","model":"b","tokens":{"input":12,"cached":7,"output":3,"thoughts":2},"toolCalls":[{"name":"read_file","status":"executing"}]},
 {"type":"error","content":"quota"}
]}`
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	es, err := ReadFile(t.Context(), path)
	if err != nil || len(es) != 5 {
		t.Fatalf("read %d entries: %v", len(es), err)
	}
	uses, results := es[1].Message.ToolUses(), es[2].Message.ToolResults()
	if len(uses) != 2 || len(results) != 2 || uses[0].InputPath() != "a" || uses[0].ID == "" || uses[0].ID != results[0].ToolUseID || results[0].IsError || results[1].ToolUseID != "call" || !results[1].IsError {
		t.Errorf("uses = %+v, results = %+v", uses, results)
	}
	if es[0].Subtype != "info" || es[3].Message.ToolUses()[0].ID == uses[0].ID || es[3].Message.Usage.OutputTokens != 5 || !es[4].IsAPIErrorMessage {
		t.Errorf("diagnostics or usage = %+v", es)
	}
}
