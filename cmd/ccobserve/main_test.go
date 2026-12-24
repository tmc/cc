package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"rsc.io/script"
	"rsc.io/script/scripttest"
)

func TestMain(m *testing.M) {
	if os.Getenv("CCOBSERVE_TEST_COMMAND") == "1" {
		main()
		return
	}
	os.Exit(m.Run())
}

func TestCommand(t *testing.T) {
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	env := []string{"CCOBSERVE=" + bin, "CCOBSERVE_TEST_COMMAND=1"}
	scripttest.Test(t, t.Context(), script.NewEngine(), env, "testdata/*.txtar")
}

func TestWatch(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "rollout.jsonl")
	var events []event
	w := watcher{emit: func(e event) { events = append(events, e) }}
	scan := func(baseline bool) {
		t.Helper()
		if err := w.scan(t.Context(), []string{dir, path}, baseline); err != nil {
			t.Fatal(err)
		}
	}
	var size int64
	add := func(text string) {
		t.Helper()
		f, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString(text); err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		size += int64(len(text))
	}
	add(`{"type":"session_meta","payload":{"id":"example","cwd":"/project"}}
{"type":"turn_context","payload":{"turn_id":"turn","cwd":"/project"}}
{"type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"private prompt"}]}}
`)
	prompt := size
	add(`{"type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"c","arguments":"{\"cmd\":\"pwd\"}"}}
`)
	scan(true)
	add(`{"type":"response_item","payload":{"type":"function_call_output","call_id":"c","output":"result"}}`)
	scan(false)
	if len(events) != 0 {
		t.Fatalf("premature events: %+v", events)
	}
	add("\n")
	output := size
	add(`{"type":"event_msg","payload":{"type":"user_message","message":"mirror"}}
{"type":"response_item","payload":{"type":"message","role":"assistant","phase":"final_answer","content":[{"type":"output_text","text":"private reply"}]}}
`)
	scan(false)
	scan(false)
	if len(events) != 2 {
		t.Fatalf("events: %+v", events)
	}
	a, b := events[0], events[1]
	if a.Event != "PostToolUse" || a.Tool != "Bash" || a.ID != "c" || a.Offset != output || a.Response != "result" || !strings.Contains(string(a.Input), "pwd") {
		t.Errorf("tool: %+v", a)
	}
	if b.Event != "Stop" || b.Agent != "codex" || b.Session != "example" || b.CWD != "/project" || b.PromptOffset != prompt || b.Offset != size || b.Turn != "turn" || b.Last != "private reply" {
		t.Errorf("stop: %+v", b)
	}
	desc, err := json.Marshal(b.position)
	if err != nil || strings.Contains(string(desc), "private") {
		t.Errorf("description: %s, %v", desc, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "new.jsonl"), []byte("{\"type\":\"user\",\"sessionId\":\"new\",\"message\":{\"role\":\"user\",\"content\":\"hi\"}}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	scan(false)
	if len(events) != 4 || events[2].Event != "SessionStart" || events[3].Prompt != "hi" {
		t.Fatalf("new file: %+v", events)
	}
}

func TestReplacement(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	n := 0
	w := watcher{emit: func(e event) { n++ }}
	const line = `{"type":"user","sessionId":"s","message":{"role":"user","content":"hello"}}` + "\n"
	for i, contents := range []string{line + line, line, line + line} {
		if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
		if err := w.scan(t.Context(), []string{dir}, i == 0); err != nil {
			t.Fatal(err)
		}
	}
	if n != 1 {
		t.Errorf("got %d events after truncation, want only new prompt", n)
	}
}

func TestCheckpointDirectory(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(t.TempDir(), "alias")
	if err := os.Symlink(dir, link); err != nil {
		t.Skip(err)
	}
	if !sameDir(link, dir) || sameDir(link, filepath.Dir(dir)) || sameDir(link, ".") {
		t.Error("checkpoint must match only the configured directory or its alias")
	}
}
