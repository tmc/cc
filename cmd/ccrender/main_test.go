package main

import (
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

func TestRefreshDatabase(t *testing.T) {
	path := filepath.Join(t.TempDir(), "opencode.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	schema, err := os.ReadFile("../../testdata/opencode.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("PRAGMA journal_mode=WAL;\n" + string(schema)); err != nil {
		t.Fatal(err)
	}
	m, err := newModel(path + "#ses_parent")
	if err != nil {
		t.Fatal(err)
	}
	if changed, err := m.refresh(t.Context()); err != nil || changed {
		t.Fatalf("idle refresh %t, %v", changed, err)
	}
	n := len(m.entries)
	if _, err := db.Exec(`INSERT INTO session_message VALUES
		('msg_new', 'ses_child', 'user', 4, '{"time":{"created":1200},"text":"more"}')`); err != nil {
		t.Fatal(err)
	}
	if changed, err := m.refresh(t.Context()); err != nil || !changed || len(m.entries) != n+1 {
		t.Fatalf("child update %t, %d entries, want %d, %v", changed, len(m.entries), n+1, err)
	}
}

func put(t *testing.T, path, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0600); err != nil {
		t.Fatal(err)
	}
}

func TestRefreshWorker(t *testing.T) {
	brain := filepath.Join(t.TempDir(), "brain")
	root := filepath.Join(brain, "lead")
	worker := filepath.Join(brain, "worker", ".system_generated/logs/transcript_full.jsonl")
	put(t, filepath.Join(root, ".system_generated/subagents/worker.json"), `{"conversationId":"worker"}`)
	put(t, filepath.Join(root, ".system_generated/logs/transcript_full.jsonl"), `{"type":"USER_INPUT","step_index":0,"content":"start","created_at":"2026-12-01T10:00:00Z"}`)
	const a = `{"type":"PLANNER_RESPONSE","source":"MODEL","model":"one","step_index":1,"created_at":"2026-12-01T10:00:01Z"}`
	const b = `{"type":"PLANNER_RESPONSE","source":"MODEL","model":"two","step_index":2,"created_at":"2026-12-01T10:00:07Z"}`
	put(t, worker, a+"\n")
	m, err := newModel(root)
	if err != nil {
		t.Fatal(err)
	}
	if changed, err := m.refresh(t.Context()); err != nil || changed {
		t.Fatalf("idle refresh %t, %v", changed, err)
	}
	put(t, worker, a+"\n"+b+"\n")
	if changed, err := m.refresh(t.Context()); err != nil || !changed {
		t.Fatalf("worker refresh %t, %v", changed, err)
	}
	var models []string
	for _, e := range m.entries {
		if e.IsSidechain && e.Message != nil && e.Message.Role == "assistant" {
			models = append(models, e.Message.Model)
		}
	}
	if len(models) != 2 || models[0] != "one" || models[1] != "two" {
		t.Errorf("worker models %v", models)
	}
}

func TestRefreshUsage(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CODEX_HOME", root)
	f := filepath.Join(root, "sessions", "2026", "12", "16", "rollout-test.jsonl")
	const first = `{"type":"session_meta","payload":{"id":"x","source":"cli"}}
{"type":"turn_context","payload":{"model":"a"}}
{"type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hi"}]}}
`
	put(t, f, first)
	m, err := newModel(f)
	if err != nil {
		t.Fatal(err)
	}
	out, err := os.OpenFile(f, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = out.WriteString(`{"type":"event_msg","payload":{"type":"token_count","info":{"last_token_usage":{"input_tokens":11}}}}` + "\n")
	out.Close()
	if err != nil {
		t.Fatal(err)
	}
	if changed, err := m.refresh(t.Context()); err != nil || !changed {
		t.Fatalf("usage refresh %t, %v", changed, err)
	}
	last := m.entries[len(m.entries)-1].Message
	if last == nil || last.Model != "a" || last.Usage == nil || last.Usage.InputTokens != 11 {
		t.Errorf("after count: %+v", last)
	}
	put(t, f, `{"type":"user","message":{"role":"user","content":"new"}}`+"\n")
	if changed, err := m.refresh(t.Context()); err != nil || !changed || len(m.entries) != 1 {
		t.Fatalf("after replacement: %d, %v", len(m.entries), err)
	}
}
