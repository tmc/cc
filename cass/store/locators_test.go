package store

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/tmc/cc/cass"
	"github.com/tmc/cc/ccredact"
	"github.com/tmc/cc/internal/indexredact"
)

func TestRedactedSourceRetraction(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "cache"))
	t.Setenv("CC_INDEX_REDACT", "true")
	path := filepath.Join(t.TempDir(), "index.db")
	first := filepath.Join(home, "password=firstvalue", "archive")
	second := filepath.Join(home, "password=secondvalue", "archive")
	db, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	const id = "same-native-id"
	for _, file := range []string{first, second} {
		if err := db.BatchIndex(ctx, []cass.Session{{ID: id, Agent: "seshi", SourcePath: file}}); err != nil {
			db.Close()
			t.Fatal(err)
		}
	}
	var stored string
	if err := db.db.QueryRowContext(ctx, "SELECT source_path FROM sessions WHERE id = ?", id).Scan(&stored); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if want := indexredact.SourceKey(second); stored != want {
		t.Errorf("stored path = %q, want %q", stored, want)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	// Reopen with the opposite setting. A stale retraction from the first
	// archive must leave the session that superseded it intact.
	t.Setenv("CC_INDEX_REDACT", "false")
	db, err = New(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, stale := range []string{first, indexredact.SourceKey(second), filepath.Join("~", "password=secondvalue", "archive")} {
		if err := db.DeleteSource(ctx, "seshi", id, stale); err != nil {
			t.Fatal(err)
		}
		if n, err := db.SessionCount(ctx); err != nil || n != 1 {
			t.Fatalf("after stale retraction count = %d, %v; want 1", n, err)
		}
	}
	if path, err := db.SourcePath(ctx, id); err == nil || path != "" {
		t.Errorf("SourcePath = %q, %v; want unavailable", path, err)
	}
	if err := db.DeleteSource(ctx, "seshi", id, second); err != nil {
		t.Fatal(err)
	}
	if n, err := db.SessionCount(ctx); err != nil || n != 0 {
		t.Errorf("after current retraction count = %d, %v; want 0", n, err)
	}

	// A pre-redaction writer left only its original source path behind.
	if _, err := db.db.ExecContext(ctx, "INSERT INTO sessions(id, agent, source_path) VALUES (?, ?, ?)", id, "seshi", first); err != nil {
		t.Fatal(err)
	}
	if err := db.DeleteSource(ctx, "seshi", id, second); err != nil {
		t.Fatal(err)
	}
	if n, err := db.SessionCount(ctx); err != nil || n != 1 {
		t.Fatalf("after stale legacy retraction count = %d, %v; want 1", n, err)
	}
	if err := db.DeleteSource(ctx, "seshi", id, first); err != nil {
		t.Fatal(err)
	}
	if n, err := db.SessionCount(ctx); err != nil || n != 0 {
		t.Errorf("after matching legacy retraction count = %d, %v; want 0", n, err)
	}
}

func TestHomeSourcePath(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CC_INDEX_REDACT", "true")
	r := &ccredact.Redactor{Home: home}
	path := filepath.Join(home, "work", "session.jsonl")
	workspace := filepath.Dir(path)
	repo := filepath.Join(workspace, ".git")
	db := newTestStore(t)
	session := cass.Session{ID: "home-session", Agent: "claude-code", SourcePath: path, Workspace: workspace, GitCommonDir: repo}
	if err := db.BatchIndex(t.Context(), []cass.Session{session}); err != nil {
		t.Fatal(err)
	}
	var stored string
	if err := db.db.QueryRow("SELECT source_path FROM sessions WHERE id = ?", session.ID).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join("~", "work", "session.jsonl"); stored != want {
		t.Errorf("stored path = %q, want %q", stored, want)
	}
	if got, err := db.SourcePath(t.Context(), session.ID); err != nil || got != path {
		t.Errorf("SourcePath = %q, %v; want %q", got, err, path)
	}
	result, err := db.Search(t.Context(), cass.SearchRequest{Filters: cass.Filters{Workspace: workspace, GitCommonDir: repo}})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Hits) != 1 || result.Hits[0].SourcePath != path || result.Hits[0].Workspace != workspace {
		t.Errorf("search with absolute workspace/repo returned %+v", result.Hits)
	}
	// A match in the middle or in a sibling's name cannot be expanded back
	// to the source. Retain the fingerprint in these cases too.
	for _, ambiguous := range []string{"/prefix" + path, home + "-sibling/session.jsonl"} {
		if got := storedSourcePath(r, ambiguous); got != indexredact.SourceKey(ambiguous) || strings.Contains(got, home) {
			t.Errorf("stored ambiguous source path = %q", got)
		}
	}
}

func TestRelativeSourcePath(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	for _, redact := range []string{"true", "false"} {
		t.Run(redact, func(t *testing.T) {
			t.Setenv("CC_INDEX_REDACT", redact)
			db := newTestStore(t)
			for _, file := range []string{"relative/archive", "~/archive", indexredact.SourceKey("archive")} {
				session := cass.Session{ID: "relative", Agent: "fixture", SourcePath: file}
				if err := db.BatchIndex(t.Context(), []cass.Session{session}); err != nil {
					t.Fatal(err)
				}
				got, err := db.SourcePath(t.Context(), session.ID)
				if err != nil || filepath.Clean(got) != filepath.Clean(file) {
					t.Errorf("SourcePath after indexing %q = %q, %v", file, got, err)
				}
			}
		})
	}
}
