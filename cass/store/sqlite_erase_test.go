package store

import (
	"bytes"
	"context"
	"database/sql"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tmc/cc/cass"
)

func TestDeleteRetriesBusyCheckpoint(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "index.db")
	db, err := New(path, WithBusyTimeout(time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	const marker = "oldtextawaitingcheckpoint"
	session := cass.Session{ID: "a", Agent: "example", Title: marker}
	if err := db.BatchIndex(ctx, []cass.Session{session}); err != nil {
		t.Fatal(err)
	}

	// Hold a read snapshot across the deletion. Its reader uses the first
	// connection; the second has to enable secure_delete independently.
	read, err := db.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer read.Rollback()
	var title string
	if err := read.QueryRow("SELECT title FROM sessions WHERE id='a'").Scan(&title); err != nil || title != marker {
		t.Fatalf("old read snapshot = %q, %v", title, err)
	}
	err = db.DeleteSource(ctx, session.Agent, session.ID, "")
	if err == nil || !strings.Contains(err.Error(), "truncate index WAL: busy") {
		t.Fatalf("delete with live reader = %v, want busy checkpoint", err)
	}
	if err := read.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteSource(ctx, session.Agent, session.ID, ""); err != nil {
		t.Fatalf("retry after committed delete: %v", err)
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		data, err := os.ReadFile(path + suffix)
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(data, []byte(marker)) {
			t.Errorf("old text in %s after retry", path+suffix)
		}
	}
}

func TestDeleteTruncatesPersistentJournal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "index.db")
	db, err := New(path, WithJournalMode("PERSIST"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	session := cass.Session{ID: "a", Title: "persistentjournalcontrol"}
	if err := db.BatchIndex(t.Context(), []cass.Session{session}); err != nil {
		t.Fatal(err)
	}
	if err := db.Delete(t.Context(), cass.DeleteFilter{IDs: []string{"a"}}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path + "-journal")
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	if bytes.Contains(data, []byte(session.Title)) {
		t.Fatal("persistent journal still contains retracted title")
	}
}

func TestMigrateLegacyText(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "legacy.db")
	db, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	// Reproduce a pre-redaction writer: REPLACE without recursive triggers
	// leaves orphan postings, and a deletion leaves freed overflow pages.
	old, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	old.SetMaxOpenConns(1)
	defer old.Close()
	_, err = old.Exec(`PRAGMA secure_delete=OFF;
		PRAGMA recursive_triggers=OFF;
		INSERT INTO session_fts(session_fts, rank) VALUES ('secure-delete', 0);
		INSERT INTO sessions(id, agent, title) VALUES ('a', 'example', 'orphanposting');
		INSERT OR REPLACE INTO sessions(id, agent, title) VALUES ('a', 'example', 'survivingtitle')`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := old.Exec("INSERT INTO sessions(id,agent,content) VALUES ('b','example',?)", strings.Repeat("legacyfreepage ", 16000)); err != nil {
		t.Fatal(err)
	}
	if _, err := old.Exec("DELETE FROM sessions WHERE id='b'"); err != nil {
		t.Fatal(err)
	}
	var hits int
	if err := old.QueryRow("SELECT count(*) FROM session_fts WHERE session_fts MATCH 'orphanposting'").Scan(&hits); err != nil || hits != 1 {
		t.Fatalf("legacy posting count = %d, %v", hits, err)
	}
	if err := old.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil || !bytes.Contains(data, []byte("legacyfreepage")) {
		t.Fatalf("missing legacy free-page fixture: %v", err)
	}

	db, err = New(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for term, want := range map[string]int{"survivingtitle": 1, "orphanposting": 0, "legacyfreepage": 0} {
		if err := db.db.QueryRowContext(ctx, "SELECT count(*) FROM session_fts WHERE session_fts MATCH ?", term).Scan(&hits); err != nil || hits != want {
			t.Errorf("migrated posting count for %s = %d, %v; want %d", term, hits, err, want)
		}
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		data, err := os.ReadFile(path + suffix)
		if err != nil {
			t.Fatal(err)
		}
		for _, word := range []string{"orphanposting", "legacyfreepage"} {
			if bytes.Contains(data, []byte(word)) {
				t.Errorf("legacy text %q in %s", word, path+suffix)
			}
		}
	}
}

func TestDeleteOrphanedTextByID(t *testing.T) {
	db := newTestStore(t)
	ctx := t.Context()
	// Old versions did not remove links and mappings when retracting their
	// parent. Retrying by ID must erase these remaining copies.
	if _, err := db.db.Exec(`INSERT INTO session_links(session_id, target_session, action, text) VALUES ('gone', 'peer', 'send', 'oldlink');
		INSERT INTO session_mapping(iterm_session, claude_session, cass_session, title) VALUES ('terminal', 'claude', 'gone', 'oldtitle')`); err != nil {
		t.Fatal(err)
	}
	if err := db.Delete(ctx, cass.DeleteFilter{IDs: []string{"gone"}, Agent: "codex"}); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"session_mapping", "session_links"} {
		var n int
		if err := db.db.QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil || n != 0 {
			t.Errorf("%s after retry = %d, %v; want 0", table, n, err)
		}
	}
}

func ExampleStandaloneBackend_Delete() {
	db, err := NewWithConfig(BackendConfig{Kind: BackendSQLite, Path: ":memory:"})
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	if err := db.BatchIndex(ctx, []cass.Session{{ID: "one", Agent: "example"}}); err != nil {
		log.Fatal(err)
	}
	if err := db.Delete(ctx, cass.DeleteFilter{IDs: []string{"one"}}); err != nil {
		log.Fatal(err)
	}
	n, err := db.SessionCount(ctx)
	fmt.Println(n, err)
	// Output: 0 <nil>
}

func ExampleDB_Compact() {
	db, err := New(":memory:")
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()
	fmt.Println(db.Compact(context.Background()))
	// Output: <nil>
}
