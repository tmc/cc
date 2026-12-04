package store

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tmc/cc/cass"
)

func TestMemoryReadRate(t *testing.T) {
	db := newTestStore(t)
	root := t.TempDir()
	// The 20 hand-labelled project-a sessions comprise eight own readers,
	// two cross-project-only readers, and ten sessions that did not Read.
	project := filepath.Join(root, "a")
	at := time.Date(2026, 10, 12, 11, 0, 0, 0, time.UTC)
	file := func(p, name string, modified time.Time) cass.MemoryFile {
		return cass.MemoryFile{Project: p, Path: filepath.Join(root, p, "memory", name),
			Name: name, ModifiedAt: modified}
	}
	files := []cass.MemoryFile{
		file("a", "check.md", at.Add(time.Nanosecond)),
		file("a", "equal.md", at),
		file("a", "untimed.md", at),
		file("a", "unused.md", at),
		file("b", "cross.md", at.Add(-time.Hour)),
	}
	var sessions []cass.Session
	for i := range 20 {
		sess := cass.Session{ID: fmt.Sprintf("s-%02d", i), Agent: "claude-code", MemoryProject: project}
		switch {
		case i < 8:
			sess.MemoryReads = []cass.MemoryRead{
				{Path: files[0].Path, Count: 2, LastRead: at.Add(-time.Minute)},
				{Path: files[0].Path, Count: 1, LastRead: at},
				{Path: files[0].Path, Count: 1},
				{Path: files[1].Path, Count: 1, LastRead: at},
				{Path: files[2].Path, Count: 1},
			}
		case i < 10:
			sess.MemoryReads = []cass.MemoryRead{{Path: files[4].Path, Count: 1, LastRead: at}}
		}
		sessions = append(sessions, sess)
	}
	for range 2 { // Re-indexing must preserve counts.
		if err := db.BatchIndex(t.Context(), sessions); err != nil {
			t.Fatal(err)
		}
		if err := db.ReplaceMemoryFiles(t.Context(), root, "", files); err != nil {
			t.Fatal(err)
		}
	}
	for _, tt := range []struct {
		name, status                                    string
		calls, readers, projectSessions, projectReaders int
		timed                                           bool
	}{
		{"check", "modified", 32, 8, 20, 8, true},
		{"equal", "current", 8, 8, 20, 8, true},
		{"untimed", "unknown", 8, 8, 20, 8, false},
		{"unused", "unread", 0, 0, 20, 8, false},
		{"cross", "current", 2, 2, 0, 0, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rows, err := db.Memory(t.Context(), MemoryQuery{Query: tt.name})
			if err != nil || len(rows) != 1 {
				t.Fatalf("Memory = %v, %v", rows, err)
			}
			r := rows[0]
			if r.Staleness != tt.status || r.ReadCount != tt.calls || r.SessionCount != tt.readers ||
				r.ProjectSessions != tt.projectSessions || r.ProjectReadSessions != tt.projectReaders ||
				(r.LastRead != nil) != tt.timed || tt.timed && !r.LastRead.Equal(at) {
				t.Errorf("got %+v, want %+v", r, tt)
			}
		})
	}
	sessions[0].MemoryReads = nil
	if err := db.BatchIndex(t.Context(), sessions[:1]); err != nil {
		t.Fatal(err)
	}
	if err := db.Delete(t.Context(), cass.DeleteFilter{IDs: []string{sessions[1].ID}}); err != nil {
		t.Fatal(err)
	}
	rows, err := db.Memory(t.Context(), MemoryQuery{Project: "a", Query: "check"})
	if err != nil || len(rows) != 1 {
		t.Fatalf("Memory after replacement = %v, %v", rows, err)
	}
	r := rows[0]
	if r.ProjectSessions != 19 || r.ProjectReadSessions != 6 || r.ReadCount != 24 || r.SessionCount != 6 {
		t.Errorf("after replacing and deleting sessions: %+v", r)
	}
}

func TestMemoryInventory(t *testing.T) {
	db := newTestStore(t)
	now := time.Now()
	root := t.TempDir()
	add := func(p, name, term string) cass.MemoryFile {
		return cass.MemoryFile{Project: p, Path: filepath.Join(root, p, "memory", name),
			Description: "inventory " + p, Body: term, ModifiedAt: now}
	}
	files := []cass.MemoryFile{add("a", "one.md", "bayberry"), add("b", "two.md", "chicory")}
	refresh := func(p string, files []cass.MemoryFile) {
		t.Helper()
		if err := db.ReplaceMemoryFiles(t.Context(), root, p, files); err != nil {
			t.Fatal(err)
		}
	}
	check := func(q MemoryQuery, want ...string) {
		t.Helper()
		rows, err := db.Memory(t.Context(), q)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, r := range rows {
			got = append(got, filepath.Base(r.Path))
			if r.Body != "" {
				t.Errorf("body returned from index: %q", r.Body)
			}
		}
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("Memory(%+v) = %v, want %v", q, got, want)
		}
	}
	refresh("", files)
	// A repeated discovery should leave both the file row and its postings alone.
	if _, err := db.db.Exec("CREATE TRIGGER no_rewrite BEFORE DELETE ON memory_files BEGIN SELECT RAISE(ABORT, 'unexpected file rewrite'); END;"); err != nil {
		t.Fatal(err)
	}
	refresh("", files)
	if _, err := db.db.Exec("DROP TRIGGER no_rewrite"); err != nil {
		t.Fatal(err)
	}
	if n, err := db.SessionCount(t.Context()); err != nil || n != 0 {
		t.Errorf("session count = %d, %v", n, err)
	}
	check(MemoryQuery{Query: "inventory bayberry"}, "one.md")
	check(MemoryQuery{Query: "inventory chicory"}, "two.md")
	check(MemoryQuery{Project: "b", Query: "bayberry"})
	check(MemoryQuery{Limit: 1, Offset: 1}, "two.md")
	// Compact may renumber implicit SQLite rowids.
	if err := db.Compact(t.Context()); err != nil {
		t.Fatal(err)
	}
	check(MemoryQuery{Query: "bayberry"}, "one.md")
	for _, bad := range [][]cass.MemoryFile{{files[1]}, {files[0], files[0]}} {
		if err := db.ReplaceMemoryFiles(t.Context(), root, "a", bad); err == nil {
			t.Fatalf("accepted invalid scoped inventory %+v", bad)
		}
		check(MemoryQuery{}, "one.md", "two.md")
	}
	refresh("a", []cass.MemoryFile{add("a", "one.md", "thyme")})
	check(MemoryQuery{Query: "bayberry"})
	check(MemoryQuery{Query: "thyme"}, "one.md")
	refresh("a", []cass.MemoryFile{add("a", "three.md", "gingko")})
	check(MemoryQuery{Query: "bayberry"})
	check(MemoryQuery{}, "three.md", "two.md")
	refresh("", nil)
	check(MemoryQuery{})
}

func TestMemoryRedactionAndErase(t *testing.T) {
	t.Setenv("CC_INDEX_REDACT", "true")
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "index.db")
	db, err := New(path, WithBusyTimeout(time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	root := t.TempDir()
	const secret = "opaqueauthorizationcanary"
	const withheld = "opaquewithheldcanary"
	const old = "discardedmemorycanary"
	files := []cass.MemoryFile{
		{Project: "p", Path: filepath.Join(root, "p", "memory", "ok.md"), Body: "Authorization: Bearer " + secret + "\n" + old, ModifiedAt: time.Now()},
		{Project: "p", Path: filepath.Join(root, "p", "memory", "id_example.md"), Name: withheld, Description: withheld, Type: withheld, Body: withheld, ModifiedAt: time.Now()},
	}
	if err := db.ReplaceMemoryFiles(ctx, root, "", files); err != nil {
		t.Fatal(err)
	}
	for _, term := range []string{secret, withheld, old} {
		rows, err := db.Memory(ctx, MemoryQuery{Query: term})
		want := 0
		if term == old {
			want = 1
		}
		if err != nil || len(rows) != want {
			t.Errorf("search %q: got %v, %v; want %d files", term, rows, err, want)
		}
	}
	read, err := db.db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer read.Rollback()
	var n int
	if err := read.QueryRow("SELECT COUNT(*) FROM memory_files").Scan(&n); err != nil || n != 2 {
		t.Fatalf("snapshot count = %d, %v", n, err)
	}
	if err := db.ReplaceMemoryFiles(ctx, root, "", nil); err == nil || !strings.Contains(err.Error(), "truncate index WAL: busy") {
		t.Fatalf("refresh against live reader = %v; want busy checkpoint", err)
	}
	if err := read.Rollback(); err != nil {
		t.Fatal(err)
	}
	if err := db.ReplaceMemoryFiles(ctx, root, "", nil); err != nil {
		t.Fatal(err)
	}
	for _, suffix := range []string{"", "-wal", "-shm"} {
		data, err := os.ReadFile(path + suffix)
		if err != nil {
			t.Fatal(err)
		}
		for _, term := range []string{old, secret, withheld} {
			if bytes.Contains(data, []byte(term)) {
				t.Errorf("%q remains in %s", term, path+suffix)
			}
		}
	}
}
