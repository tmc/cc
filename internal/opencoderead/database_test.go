package opencoderead_test

import (
	"bytes"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tmc/cc"
	"github.com/tmc/cc/ccusage"
	"github.com/tmc/cc/internal/opencoderead"
)

func database(t *testing.T, ddl string) (*sql.DB, string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "Example #1")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "opencode.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	db.SetMaxOpenConns(1)
	execute(t, db, "PRAGMA journal_mode=WAL; PRAGMA wal_autocheckpoint=0;"+ddl)
	return db, path
}

func execute(t *testing.T, db *sql.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), query, args...); err != nil {
		t.Fatal(err)
	}
}

func TestDatabase(t *testing.T) {
	ctx := t.Context()
	db, path := database(t, string(fixture(t, "opencode.sql")))
	parent := path + "#ses_parent"
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	wal, err := os.ReadFile(path + "-wal")
	if err != nil || len(wal) == 0 {
		t.Fatalf("no WAL: %v", err)
	}

	entries, err := cc.ReadFile(ctx, parent)
	if err != nil || len(entries) != 5 {
		t.Fatalf("got %d entries: %v", len(entries), err)
	}
	if entries[2].UUID != "msg_z" || entries[3].TurnModel != "local/beta" || entries[4].UUID != "msg_b" {
		t.Fatal("wrong message order")
	}
	if blocks := entries[4].Message.ContentBlocks(); len(blocks) != 3 || blocks[0].Name != "Read" || blocks[1].Content != "sample" || blocks[2].Text != "Found it" {
		t.Errorf("blocks = %+v", blocks)
	}
	var out bytes.Buffer
	if err := opencoderead.WriteExport(&out, entries); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "experimental_cwd") || !strings.Contains(out.String(), "visible") {
		t.Error("wrong public metadata")
	}
	if _, err := opencoderead.ReadExport(ctx, out.Bytes()); err != nil {
		t.Fatal(err)
	}
	e, offset, _, err := cc.ReadFileWithOffset(ctx, parent)
	if err != nil || offset != int64(len(before)) || len(e) != 5 {
		t.Errorf("read with offset: %d, %d, %v", offset, len(e), err)
	}
	if _, _, _, err := cc.ReadFileFrom(ctx, parent, offset); err != cc.ErrTailInvalid {
		t.Errorf("tail err=%v", err)
	}
	children, err := cc.Subagents(ctx, parent)
	if err != nil || len(children) != 1 || children[0].AgentID != "ses_child" {
		t.Fatalf("children: %+v, %v", children, err)
	}
	if c := children[0].Entries[0]; !c.IsSidechain || c.ParentThreadID != "ses_parent" {
		t.Errorf("child confused with fork: %+v", c)
	}
	branch, err := cc.ReadFile(ctx, path+"#ses_fork")
	if err != nil {
		t.Fatal(err)
	}
	if branch[0].ForkedFromID != "ses_parent" || branch[0].IsSidechain || !branch[2].Inherited || !branch[3].Inherited || branch[4].Inherited {
		t.Fatal("wrong branch boundary")
	}
	if sum := cc.Summarize("", branch); sum.FirstPrompt != "Try a different file." || !slices.Equal(sum.ModelHistory, []string{"local/alpha"}) {
		t.Errorf("fork summary = %+v", sum)
	}
	all, err := cc.ReadFile(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	r := ccusage.FromEntries("opencode", all)
	total := 0
	for _, req := range r {
		total += req.Total()
	}
	if len(r) != 3 || total != 33 {
		t.Errorf("usage = %+v", r)
	}
	for name, want := range map[string][]byte{path: before, path + "-wal": wal} {
		data, err := os.ReadFile(name)
		if err != nil || !bytes.Equal(want, data) {
			t.Errorf("database changed on read: %s, %v", name, err)
		}
	}
	execute(t, db, `INSERT INTO session_message VALUES ('msg_next','ses_parent','user',10,'{"time":{"created":1070},"text":"next"}')`)
	entries, err = cc.ReadFile(ctx, parent)
	if err != nil || len(entries) != 6 || entries[5].UUID != "msg_next" {
		t.Fatalf("missed concurrent WAL write: %d, %v", len(entries), err)
	}
	if _, err := cc.ReadFile(ctx, path+"#ses_missing"); err == nil {
		t.Error("accepted unknown session")
	}
}

func TestMedia(t *testing.T) {
	db, path := database(t, string(fixture(t, "opencode.sql")))
	hash := fmt.Sprintf("%x", sha256.Sum256([]byte("sample")))
	execute(t, db, `INSERT INTO blob VALUES (?,?)`, hash, []byte("sample"))
	execute(t, db, `UPDATE session_message SET data=? WHERE id='msg_z'`, fmt.Sprintf(`{"text":"attached","files":[{"uri":"media:%s","name":"a.txt","mime":"text/plain","source":{"type":"inline"}}]}`, hash))
	execute(t, db, `UPDATE session_part SET data=? WHERE ordinal=0`, fmt.Sprintf(`{"type":"tool","id":"c","name":"read","state":{"status":"completed","input":{"uri":"media:%s"},"content":[{"type":"file","mime":"text/plain","uri":"media:%s"}]}}`, hash, hash))
	es, err := cc.ReadFile(t.Context(), path+"#ses_parent")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(es[2].Data, []byte(`"data":"c2FtcGxl"`)) || !bytes.Contains(es[4].Data, []byte("data:text/plain;base64,c2FtcGxl")) || !bytes.Contains(es[4].Data, []byte("media:"+hash)) {
		t.Error("attachment or input changed incorrectly")
	}
	execute(t, db, "UPDATE blob SET data=x'FF'")
	if _, err := cc.ReadFile(t.Context(), path+"#ses_parent"); err == nil {
		t.Error("accepted corrupt blob")
	}
	execute(t, db, "DELETE FROM blob")
	if _, err := cc.ReadFile(t.Context(), path+"#ses_parent"); err == nil {
		t.Error("accepted missing blob")
	}
}

func TestDiscovery(t *testing.T) {
	db, path := database(t, string(fixture(t, "opencode.sql")))
	dir := filepath.Dir(path)
	t.Setenv("ANTIGRAVITY_HOMES", "")
	for _, key := range []string{"CLAUDE_HOME", "GEMINI_HOME", "ANTIGRAVITY_HOME", "CODEX_HOME", "PI_CODING_AGENT_DIR", "PI_CODING_AGENT_SESSION_DIR"} {
		t.Setenv(key, filepath.Join(dir, "empty"))
	}
	t.Setenv("OPENCODE_HOME", dir)
	execute(t, db, "UPDATE session_v2 SET time_updated=?", time.Now().UnixMilli())
	legacy := filepath.Join(dir, "storage", "session", "p")
	if err := os.MkdirAll(legacy, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(legacy, "ses_parent.json"), []byte(`{"id":"ses_parent","directory":"/work"}`), 0600); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	files, err := cc.FindSessionFiles(ctx, time.Hour, "")
	if err != nil || len(files) != 2 || !slices.Contains(files, path+"#ses_parent") || !slices.Contains(files, path+"#ses_fork") {
		t.Fatalf("found %v, %v", files, err)
	}
	index, err := cc.AllIndexEntries(time.Hour, "/work")
	if err != nil || len(index) != 2 {
		t.Fatalf("index: %v, %v", index, err)
	}
	for _, e := range index {
		if e.IsSidechain != (e.SessionID == "ses_child") || e.FullPath != path+"#"+e.SessionID {
			t.Errorf("index entry = %+v", e)
		}
	}
	for _, selector := range []string{"ses_par", path + "#ses_parent"} {
		got, err := cc.ResolveSessionFile(ctx, selector, time.Hour)
		if err != nil || got != path+"#ses_parent" {
			t.Errorf("resolve %s = %s, %v", selector, got, err)
		}
	}
}

func TestDatabaseV1(t *testing.T) {
	_, path := database(t, `CREATE TABLE session(id TEXT,project_id TEXT,slug TEXT,title TEXT,directory TEXT,version TEXT,time_created INTEGER,time_updated INTEGER);
	CREATE TABLE message(id TEXT, session_id TEXT, time_created INTEGER,data TEXT);
	CREATE TABLE part(id TEXT,message_id TEXT,data TEXT);
	INSERT INTO session VALUES('ses_v1','p','a','Title','/work','1.19.6',1,3);
	INSERT INTO message VALUES('msg_1','ses_v1',2,'{"role":"assistant","time":{"created":2},"modelID":"x","tokens":{"input":1,"output":3,"reasoning":2}}');
	INSERT INTO part VALUES ('prt_1','msg_1','{"type":"text","text":"Hello"}');`)
	entries, err := cc.ReadFile(t.Context(), path)
	if err != nil || len(entries) != 3 {
		t.Fatalf("got %d entries: %v", len(entries), err)
	}
	if m := entries[2].Message; m.TextContent() != "Hello" || m.Usage.OutputTokens != 5 {
		t.Errorf("message = %+v", m)
	}
	var out bytes.Buffer
	if err := opencoderead.WriteExport(&out, entries); err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Messages []struct{ Parts []opencoderead.Part }
	}
	if err := json.Unmarshal(out.Bytes(), &doc); err != nil {
		t.Fatal(err)
	}
	if p := doc.Messages[0].Parts[0]; p.SessionID != "ses_v1" || p.MessageID != "msg_1" || p.ID != "prt_1" {
		t.Errorf("lost identity: %+v", p)
	}
}
