package collector

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"github.com/tmc/cc/cass"
	_ "modernc.org/sqlite"
)

func ExampleNAC() {
	c := new(NAC)
	fmt.Println(c.Name())
	// Output: nac
}

func TestNACScan(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "store.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	_, err = db.Exec(`CREATE TABLE sessions (session_id TEXT, cwd TEXT, model TEXT, created_at TEXT, updated_at TEXT, messages_json TEXT, token_usages_json TEXT);
CREATE TABLE episodes (id INTEGER, thread_name TEXT, session_id TEXT, action TEXT, content TEXT, created_at TEXT);
INSERT INTO sessions VALUES ('one','/workspace','fixture','2026-10-05 22:00:00','2026-10-05 22:01:00','[{"role":"system","content":"preamble"},{"role":"user","content":"needle"},{"role":"assistant","content":"answer"}]','[{"input_tokens":10,"output_tokens":5,"cache_read_tokens":2}]');
INSERT INTO episodes VALUES (1,'worker','one','inspect','worker summary','2026-10-05 22:00:30');`)
	if err != nil {
		t.Fatal(err)
	}
	c := &NAC{Store: path}
	result, err := c.Detect(ctx)
	if err != nil || !result.Found {
		t.Fatalf("detect=%+v,%v", result, err)
	}
	out := make(chan cass.Session, 2)
	if err := c.Scan(ctx, cass.ScanConfig{}, out); err != nil {
		t.Fatal(err)
	}
	sessions := []cass.Session{}
	for s := range out {
		sessions = append(sessions, s)
	}
	if len(sessions) != 1 {
		t.Fatalf("sessions=%d", len(sessions))
	}
	s := sessions[0]
	if s.Agent != "nac" || s.ID != "one" || s.Workspace != "/workspace" || len(s.Messages) != 3 || s.Messages[2].Content != "Retained worker episode (worker): worker summary" {
		t.Fatalf("session=%+v", s)
	}
	if len(s.Usage) != 1 || s.Usage[0].Input != 10 {
		t.Fatalf("usage=%+v", s.Usage)
	}
	out = make(chan cass.Session, 2)
	if err := c.Scan(ctx, cass.ScanConfig{Paths: []string{path + "#nac:one", path + "#nac:one"}}, out); err != nil {
		t.Fatal(err)
	}
	count := 0
	for range out {
		count++
	}
	if count != 1 {
		t.Fatalf("duplicates=%d", count)
	}
	out = make(chan cass.Session, 1)
	if err := c.Scan(ctx, cass.ScanConfig{Since: time.Date(2026, 10, 6, 0, 0, 0, 0, time.UTC)}, out); err != nil {
		t.Fatal(err)
	}
	if len(out) != 0 {
		t.Fatal("since ignored")
	}
	missing := &NAC{Store: filepath.Join(t.TempDir(), "missing.db")}
	if result, err := missing.Detect(ctx); err != nil || result.Found {
		t.Fatalf("missing detect=%+v,%v", result, err)
	}
}
