package main

import (
	"database/sql"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSearchAntigravityIndex(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	root := filepath.Join(home, "agy")
	t.Setenv("ANTIGRAVITY_HOME", root)
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(root, "conversation_summaries.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	const id = "6583909a-e53c-48cb-baf2-c0613215986e"
	workspace := url.URL{Scheme: "file", Path: home}
	uris, err := json.Marshal([]string{workspace.String()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`
		CREATE TABLE conversation_summaries (
			conversation_id TEXT PRIMARY KEY, title TEXT, workspace_uris TEXT, last_modified_time TEXT
		);
		CREATE VIRTUAL TABLE conversations_fts USING fts5(conversation_id UNINDEXED, user_body, agent_body);
	`); err != nil {
		t.Fatal(err)
	}
	modified := time.Now().Add(-2 * time.Hour).UTC().Format("2006-01-02 15:04:05.999999-07:00")
	if _, err := db.Exec("INSERT INTO conversation_summaries VALUES (?, ?, ?, ?)", id, "Agent Brief", string(uris), modified); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO conversations_fts VALUES (?, ?, ?)", id, "Read the brief", "Sent the request to integrator"); err != nil {
		t.Fatal(err)
	}

	for _, tt := range []struct {
		name, query string
		since       time.Duration
		paths       bool
		want        int
	}{
		{"agent text fragment", "ENT the request to inte", 24 * time.Hour, false, 1},
		{"user text", "read the brief", 24 * time.Hour, false, 1},
		{"prefixed ID", "ag-" + id, 24 * time.Hour, false, 1},
		{"outside time window", "Sent the request", time.Hour, false, 0},
		{"no transcript path", "Sent the request", 24 * time.Hour, true, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			old := *pathsFlag
			*pathsFlag = tt.paths
			t.Cleanup(func() { *pathsFlag = old })
			matches, err := (searchSpec{query: tt.query, harness: "antigravity"}).run(tt.since)
			if err != nil {
				t.Fatal(err)
			}
			if len(matches) != tt.want {
				t.Fatalf("got %d matches, want %d", len(matches), tt.want)
			}
			if tt.want == 0 {
				return
			}
			m := matches[0]
			r := resolveMatch(tt.query, m)
			bin, args := resumeInvocation(m)
			if got, want := renderResumeCommand(r.target, bin, args), "cd ~ && agy --conversation "+id; got != want {
				t.Fatalf("resume command = %q, want %q", got, want)
			}
		})
	}
}
