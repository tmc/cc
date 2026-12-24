package main

import (
	"database/sql"
	"encoding/json"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/tmc/cc"
)

func TestSearchAntigravityIndex(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	root := filepath.Join(home, "agy")
	t.Setenv("ANTIGRAVITY_HOMES", "")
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
		{"single word mid-word fragment", "egrat", 24 * time.Hour, false, 1},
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

func TestAntigravityFTSPrefilter(t *testing.T) {
	const defaultDDL = `CREATE VIRTUAL TABLE conversations_fts USING fts5(conversation_id UNINDEXED, user_body, agent_body, tokenize = 'unicode61 remove_diacritics 2')`
	const customTokenChars = `CREATE VIRTUAL TABLE conversations_fts USING fts5(user_body, agent_body, tokenize = "unicode61 tokenchars '-_'")`

	for _, tt := range []struct {
		name  string
		ddl   string
		query string
		want  string
		ok    bool
	}{
		{"multiword mid-word", defaultDDL, "ENT the request to inte", `{user_body agent_body} : "the" "request" "to" "inte"*`, true},
		{"single word", defaultDDL, "ccresume", "", false},
		{"leading separator", defaultDDL, "/ccresume", `{user_body agent_body} : "ccresume"*`, true},
		{"uuid", defaultDDL, "6583909a-e53c-48cb-baf2-c0613215986e", `{user_body agent_body} : "e53c" "48cb" "baf2" "c0613215986e"*`, true},
		{"custom tokenchars disabled", customTokenChars, "a-b-c", "", false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := antigravityFTSPrefilter(tt.ddl, tt.query)
			if ok != tt.ok || got != tt.want {
				t.Errorf("antigravityFTSPrefilter(%q) = (%q, %v), want (%q, %v)", tt.query, got, ok, tt.want, tt.ok)
			}
		})
	}
}

func TestAntigravitySubagentDetection(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("GEMINI_HOME", filepath.Join(home, ".gemini"))
	root := filepath.Join(home, ".gemini", "antigravity-cli")
	brain := filepath.Join(root, "brain")
	if err := os.MkdirAll(brain, 0o755); err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", filepath.Join(root, "conversation_summaries.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	const (
		coordID      = "7554355a-0694-4550-a14a-f215b0b3acb0"
		dbChildID    = "a34a72db-b167-4dad-a60f-77c7df03f8b6"
		rosterOnlyID = "3074cd1a-8486-44c0-9285-9da1ae875c6f"
	)
	if _, err := db.Exec(`
		CREATE TABLE conversation_summaries (
			conversation_id TEXT PRIMARY KEY,
			title TEXT NOT NULL DEFAULT '',
			workspace_uris TEXT NOT NULL DEFAULT '[]',
			last_modified_time TEXT NOT NULL DEFAULT '',
			parent_conversation_id TEXT NOT NULL DEFAULT '',
			nesting_depth INTEGER NOT NULL DEFAULT 0
		);
	`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(
		"INSERT INTO conversation_summaries (conversation_id, parent_conversation_id, nesting_depth) VALUES (?, ?, ?), (?, ?, ?)",
		coordID, "", 0,
		dbChildID, coordID, 1,
	); err != nil {
		t.Fatal(err)
	}

	// Add a swarm roster for rosterOnlyID (absent from the DB) to test the fallback.
	rosterPath := filepath.Join(brain, coordID, ".system_generated", "swarm", "members.json")
	writeTextFile(t, rosterPath, `{"members":{`+
		`"coordinator":{"conversation_id":"`+coordID+`","role":"coordinator"},`+
		`"worker-1":{"conversation_id":"`+rosterOnlyID+`","role":"worker"}`+
		`}}`)

	for _, tt := range []struct {
		name string
		id   string
		want bool
	}{
		{"coordinator", coordID, false},
		{"db child", dbChildID, true},
		{"roster fallback worker", rosterOnlyID, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			entry := cc.IndexEntry{
				SessionID: "ag-" + tt.id,
				FullPath:  filepath.Join(brain, tt.id),
			}
			if got := isSubagentSession(entry); got != tt.want {
				t.Fatalf("isSubagentSession(%s) = %v, want %v", tt.id, got, tt.want)
			}
		})
	}
}

func TestAntigravityOccurrenceInfo(t *testing.T) {
	home := t.TempDir()
	sessionDir := filepath.Join(home, ".gemini", "antigravity-cli", "brain", "ad154d21-b4a1-4788-9843-d20840173ea5")
	transcript := filepath.Join(sessionDir, ".system_generated", "logs", "transcript.jsonl")
	writeTextFile(t, transcript, ""+
		`{"step_index":0,"type":"USER_INPUT","created_at":"2026-12-19T19:32:15Z","content":"Load and follow the gists-sites skill"}`+"\n"+
		`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"2026-12-19T19:33:15Z","content":"Reading skill"}`+"\n"+
		`{"step_index":2,"type":"PLANNER_RESPONSE","created_at":"2026-12-19T19:34:15Z","content":"Done"}`+"\n"+
		`{"step_index":3,"type":"PLANNER_RESPONSE","created_at":"2026-12-19T19:35:15Z","content":"Published"}`+"\n",
	)

	spark, dense := occurrenceInfo("gists-sites", sessionDir, 8)
	if dense != 25 {
		t.Fatalf("dense = %d%%, want 25%%", dense)
	}
	if spark != "█▁▁▁▁▁▁▁" {
		t.Fatalf("spark = %q, want %q", spark, "█▁▁▁▁▁▁▁")
	}
}

func TestSearchAntigravityAltProfile(t *testing.T) {
	if _, err := exec.LookPath("rg"); err != nil {
		t.Skip("rg not installed")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("ANTIGRAVITY_HOME", "")
	t.Setenv("GEMINI_HOME", "")
	t.Setenv("CLAUDE_HOME", filepath.Join(home, "claude-empty"))
	t.Setenv("CODEX_HOME", filepath.Join(home, "codex-empty"))
	t.Setenv("OPENCODE_HOME", filepath.Join(home, "opencode-empty"))
	t.Setenv("PI_CODING_AGENT_DIR", filepath.Join(home, "pi-empty"))
	t.Setenv("NAC_HOME", filepath.Join(home, "nac-empty"))

	const id = "a65e9a66-bded-4be1-b832-5fb1b7fd4bc7"
	extra := filepath.Join(home, "work")
	sessionDir := filepath.Join(extra, "brain", id)
	transcript := filepath.Join(sessionDir, ".system_generated", "logs", "transcript_full.jsonl")
	writeTextFile(t, transcript, `{"step_index":0,"source":"MODEL","type":"PLANNER_RESPONSE","created_at":"2026-12-23T06:05:39Z","content":"alternate profile search fixture"}`+"\n")

	spec := searchSpec{query: "alternate profile search fixture"}
	t.Setenv("ANTIGRAVITY_HOMES", "")
	if matches, err := spec.run(24 * time.Hour); err != nil || len(matches) != 0 {
		t.Fatalf("unconfigured search returned %d matches, err = %v", len(matches), err)
	}
	t.Setenv("ANTIGRAVITY_HOMES", extra)
	matches, err := spec.run(24 * time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 1 {
		t.Fatalf("got %d matches, want 1: %#v", len(matches), matches)
	}
	if got := rawSessionPath(matches[0].FullPath); got != transcript {
		t.Fatalf("rawSessionPath = %q, want %q", got, transcript)
	}
	bin, args := resumeInvocation(matches[0])
	if bin != "agy" || len(args) != 2 || args[0] != "--conversation" || args[1] != id {
		t.Fatalf("resumeInvocation = (%q, %v), want (agy, [--conversation %s])", bin, args, id)
	}
}
