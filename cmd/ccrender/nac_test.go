package main

import (
	"database/sql"
	"path/filepath"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	_ "modernc.org/sqlite"
)

func TestNACFollowReplacesSnapshotAndRetainsEpisodes(t *testing.T) {
	store := filepath.Join(t.TempDir(), "store.db")
	db, err := sql.Open("sqlite", store)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.Exec(`PRAGMA journal_mode=WAL;
CREATE TABLE sessions (session_id TEXT, cwd TEXT, model TEXT, created_at TEXT, updated_at TEXT, messages_json TEXT);
CREATE TABLE episodes (id INTEGER, thread_name TEXT, session_id TEXT, action TEXT, content TEXT, created_at TEXT);
INSERT INTO sessions VALUES ('one','/workspace','fixture','2026-10-05 22:00:00','2026-10-05 22:01:00','[{"role":"user","content":"before"}]');
INSERT INTO episodes VALUES (1,'worker','one','inspect','retained episode','2026-10-05 22:00:30');`)
	if err != nil {
		t.Fatal(err)
	}
	m, err := newModel(store + "#nac:one")
	if err != nil {
		t.Fatal(err)
	}
	if m.tail != nil {
		t.Fatal("SQLite treated as append-only JSONL")
	}
	initial, _ := m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m = initial.(model)
	m.follow = true
	if _, err := db.Exec(`UPDATE sessions SET messages_json='[{"role":"user","content":"after"}]'`); err != nil {
		t.Fatal(err)
	}
	next, _ := m.Update(tickMsg{})
	m = next.(model)
	if len(m.entries) != 4 || m.entries[1].Message.TextContent() != "after" || m.entries[2].Message.TextContent() != "retained episode" {
		t.Fatalf("snapshot=%+v", m.entries)
	}
}
