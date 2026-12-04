//go:build duckdb

package store

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/tmc/cc/cass"
	"github.com/tmc/cc/ccfriction"
	"github.com/tmc/cc/internal/indexredact"
)

func TestDuckDBRedactExistingSession(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "index.duckdb")
	canary := strings.ToLower(rand.Text())
	text := "Bearer " + canary
	s := cass.Session{ID: "existing", TeamName: text, AgentName: text, SourcePath: "/synthetic/" + text}
	s.Stats.Sparkline = text
	for _, tt := range []struct{ name, setting, want string }{
		{"opt-out", "false", text},
		{"reindex", "", "Bearer [REDACTED_TOKEN]"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("CC_INDEX_REDACT", tt.setting)
			db, err := NewWithConfig(BackendConfig{Kind: BackendDuckDB, Path: path})
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if err := db.BatchIndex(ctx, []cass.Session{s}); err != nil {
				t.Fatal(err)
			}
			var team, agent, sparkline, key string
			if err := db.b.sqlDB().QueryRowContext(ctx,
				"SELECT team_name, agent_name, sparkline, source_key FROM sessions WHERE id = ?", s.ID,
			).Scan(&team, &agent, &sparkline, &key); err != nil {
				t.Fatal(err)
			}
			if team != tt.want || agent != tt.want || sparkline != tt.want {
				t.Fatalf("stored team, agent, sparkline = %q, %q, %q; want %q", team, agent, sparkline, tt.want)
			}
			if key != indexredact.SourceKey(s.SourcePath) {
				t.Fatal("incorrect source fingerprint")
			}
		})
	}
}

func TestDuckDBRetract(t *testing.T) {
	ctx := t.Context()
	t.Setenv("CC_INDEX_REDACT", "")
	path := filepath.Join(t.TempDir(), "index.duckdb")
	db, err := NewWithConfig(BackendConfig{Kind: BackendDuckDB, Path: path})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	// Keep the byte-scan control visible regardless of compression choices.
	if _, err := db.b.sqlDB().ExecContext(ctx, "SET force_compression='uncompressed'"); err != nil {
		t.Fatal(err)
	}
	// Isolate the entry cache after DuckDB has loaded its FTS extension.
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	// Use letters only: DuckDB's default FTS tokenizer strips digits.
	secret := []byte(rand.Text())
	for i, c := range secret {
		secret[i] = 'a' + c%26
	}
	sessions := []cass.Session{
		{ID: "one", Title: "larch\nAuthorization: Bearer " + string(secret), Agent: "test-cli", SourcePath: "/synthetic/one", Friction: []ccfriction.Event{{Kind: "ok"}}},
		{ID: "two", Title: "cedar", Agent: "other", SourcePath: "/synthetic/two"},
		{ID: "three", Title: "pine", Agent: "other", SourcePath: "/synthetic/three"},
	}
	index := func(sessions []cass.Session) {
		t.Helper()
		if err := db.BatchIndex(ctx, sessions); err != nil {
			t.Fatal(err)
		}
	}
	check := func(term string, want int) {
		t.Helper()
		// Joining FTS results to surviving sessions would hide a stale
		// posting for a deleted ID. Inspect the FTS dictionary as well.
		var n int
		if err := db.b.sqlDB().QueryRowContext(ctx, "SELECT count(*) FROM fts_main_sessions.dict WHERE term = ?", term).Scan(&n); err != nil {
			t.Fatal(err)
		}
		hits, err := db.Search(ctx, cass.SearchRequest{Query: term})
		if err != nil {
			t.Fatal(err)
		}
		if n != want || hits.TotalCount != want {
			t.Errorf("%q: dictionary rows = %d, hits = %d, want %d", term, n, hits.TotalCount, want)
		}
	}
	checkWAL := func() {
		t.Helper()
		fi, err := os.Stat(path + ".wal")
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		if err == nil && fi.Size() != 0 {
			t.Errorf("WAL still contains %d bytes", fi.Size())
		}
	}
	index(sessions)
	check("larch", 1)
	check("cedar", 1)
	check("pine", 1)
	check(string(secret), 0)
	var control bool
	for _, file := range []string{path, path + ".wal"} {
		data, err := os.ReadFile(file)
		if errors.Is(err, os.ErrNotExist) && file != path {
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(bytes.ToLower(data), secret) {
			t.Errorf("canary in %s", filepath.Base(file))
		}
		control = control || bytes.Contains(data, []byte("cedar"))
	}
	if !control {
		t.Error("byte scan missed the control")
	}
	sessions[0].Title = "birch"
	index(sessions[:1])
	check("larch", 0)
	check("birch", 1)
	checkWAL()
	// A legacy index can contain a child whose parent is already gone.
	if _, err := db.b.sqlDB().ExecContext(ctx, "INSERT INTO friction_sessions VALUES ('orphan')"); err != nil {
		t.Fatal(err)
	}
	if err := db.Delete(ctx, cass.DeleteFilter{Agent: "test", IDs: []string{"three", "orphan"}}); err != nil {
		t.Fatal(err)
	}
	check("birch", 0)
	check("pine", 0)
	check("cedar", 1)
	checkWAL()
	for _, table := range []string{"friction_events", "friction_sessions"} {
		var n int
		if err := db.b.sqlDB().QueryRowContext(ctx, "SELECT count(*) FROM "+table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n != 0 {
			t.Errorf("%s has %d rows after delete", table, n)
		}
	}
	if err := db.Delete(ctx, cass.DeleteFilter{IDs: []string{"two"}}); err != nil {
		t.Fatal(err)
	}
	check("cedar", 0)
}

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
