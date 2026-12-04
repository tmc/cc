//go:build duckdb

package store

import (
	"context"
	"path/filepath"
	"slices"
	"testing"

	"github.com/tmc/cc/cass"
	"github.com/tmc/cc/ccfriction"
)

func TestDuckDBSearchAfterIndex(t *testing.T) {
	ctx := t.Context()
	db, err := NewWithConfig(BackendConfig{Kind: BackendDuckDB, Path: filepath.Join(t.TempDir(), "index.duckdb")})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	sessions := []cass.Session{{ID: "one", Agent: "example", Title: "needle"}, {ID: "two", Agent: "example", Title: "needle"}}
	if err := db.BatchIndex(ctx, sessions); err != nil {
		t.Fatal(err)
	}
	result, err := db.Search(ctx, cass.SearchRequest{Query: "needle", Limit: 1})
	if err != nil {
		t.Fatal(err)
	}
	if result.TotalCount != 2 || len(result.Hits) != 1 {
		t.Errorf("search found %d hits, total %d; want 1 hit, total 2", len(result.Hits), result.TotalCount)
	}
}

func TestDuckDBFriction(t *testing.T) {
	ctx := t.Context()
	cfg := BackendConfig{Kind: BackendDuckDB, Path: filepath.Join(t.TempDir(), "index.duckdb")}
	db, err := NewWithConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	s := cass.Session{
		ID: "example", Agent: "synthetic", Title: "needle",
		SourcePath: "/example/first.jsonl", GitCommonDir: "/example/.git",
		Friction: []ccfriction.Event{
			{Kind: "failed", Tool: "Read", ToolUseID: "one"},
			{Kind: "unanswered", Tool: "Read", ToolUseID: "two"},
		},
	}
	index := func() {
		t.Helper()
		if err := db.BatchIndex(ctx, []cass.Session{s}); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want ...string) {
		t.Helper()
		var got []string
		var n int
		err := db.Friction(ctx, s.ID, func(session cass.FrictionSession) error {
			n++
			if session.SessionID != s.ID || session.Agent != s.Agent || session.GitCommonDir != s.GitCommonDir {
				t.Errorf("session = %q, agent = %q, git common dir = %q", session.SessionID, session.Agent, session.GitCommonDir)
			}
			for _, e := range session.Events {
				got = append(got, e.Kind)
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		if n != 1 || !slices.Equal(got, want) {
			t.Errorf("got %d sessions with %v, want 1 with %v", n, got, want)
		}
	}

	index()
	check("failed", "unanswered")
	s.SourcePath = "/example/moved.jsonl"
	s.Friction[1].Kind = "ok"
	index()
	check("failed", "ok")
	s.Friction = []ccfriction.Event{}
	index()
	check()

	n, err := db.RefreshFriction(ctx, func(_ context.Context, id, agent, path string) ([]ccfriction.Event, error) {
		if id != s.ID || agent != s.Agent || path != s.SourcePath {
			t.Errorf("refresh read %q, %q, %q; want %q, %q, %q", id, agent, path, s.ID, s.Agent, s.SourcePath)
		}
		return []ccfriction.Event{{Kind: "denied", Tool: "Read", ToolUseID: "one"}}, nil
	})
	if err != nil || n != 1 {
		t.Fatalf("RefreshFriction = %d, %v; want 1, nil", n, err)
	}
	check("denied")

	result, err := db.Search(ctx, cass.SearchRequest{Query: "needle"})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Hits) != 1 || result.Hits[0].SessionID != s.ID || result.Hits[0].Title != s.Title {
		t.Errorf("search after friction refresh = %+v", result)
	}
}

func TestDuckDBFrictionDuplicateIDs(t *testing.T) {
	ctx := t.Context()
	db, err := NewWithConfig(BackendConfig{Kind: BackendDuckDB, Path: filepath.Join(t.TempDir(), "friction.duckdb")})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	s := cass.Session{ID: "repeat", Agent: "synthetic", Friction: []ccfriction.Event{{Kind: "failed"}}}
	if err := db.BatchIndex(ctx, []cass.Session{s}); err != nil {
		t.Fatal(err)
	}
	empty := s
	empty.Friction = []ccfriction.Event{}
	s.Friction = []ccfriction.Event{{Kind: "ok"}, {Kind: "denied"}}
	if err := db.BatchIndex(ctx, []cass.Session{empty, s}); err != nil {
		t.Fatal(err)
	}
	var got []string
	if err := db.Friction(ctx, s.ID, func(session cass.FrictionSession) error {
		for _, event := range session.Events {
			got = append(got, event.Kind)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if want := []string{"ok", "denied"}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}
