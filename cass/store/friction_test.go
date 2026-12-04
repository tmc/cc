package store

import (
	"context"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/tmc/cc/cass"
	"github.com/tmc/cc/ccfriction"
)

func TestFrictionBackends(t *testing.T) {
	for _, k := range []BackendKind{BackendSQLite, BackendSQLitePorter} {
		t.Run(string(k), func(t *testing.T) {
			db, err := NewWithConfig(BackendConfig{Kind: k, Path: filepath.Join(t.TempDir(), "index.db")})
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			testFrictionSessions(t, db)
		})
	}
	t.Run("default", func(t *testing.T) { testFrictionSessions(t, newTestStore(t)) })
}

func testFrictionSessions(t *testing.T, b interface {
	BatchIndex(context.Context, []cass.Session) error
	Friction(context.Context, string, func(cass.FrictionSession) error) error
}) {
	t.Helper()
	ctx := t.Context()
	now := time.Date(2025, 1, 1, 12, 0, 0, 123456789, time.UTC)
	exit := 7
	event := ccfriction.Event{Kind: "failed", Agent: "example", AgentID: "worker", SessionID: "native",
		Tool: "Bash", ToolUseID: "call", EntryUUID: "e1", Time: now, IsSidechain: true, ExitCode: &exit}
	sess := cass.Session{ID: "a", Agent: "example", Workspace: "/example", GitCommonDir: "/example/.git",
		StartedAt: now, Friction: []ccfriction.Event{event, {Kind: "compaction", Trigger: "auto", PreTokens: 1000}}}
	empty := cass.Session{ID: "b", Agent: "example", Friction: []ccfriction.Event{}}
	unsupported := cass.Session{ID: "c", Agent: "other"}
	for range 2 {
		if err := b.BatchIndex(ctx, []cass.Session{sess, empty, unsupported}); err != nil {
			t.Fatal(err)
		}
		var got []cass.FrictionSession
		if err := b.Friction(ctx, "", func(s cass.FrictionSession) error { got = append(got, s); return nil }); err != nil {
			t.Fatal(err)
		}
		if len(got) != 2 || got[0].SessionID != "a" || got[1].SessionID != "b" || len(got[1].Events) != 0 {
			t.Fatalf("measured sessions = %+v, want a and b", got)
		}
		if got[0].GitCommonDir != sess.GitCommonDir || got[0].Workspace != sess.Workspace || got[0].StartedAt != now.Truncate(time.Second) {
			t.Fatalf("session metadata = %+v", got[0])
		}
		if !reflect.DeepEqual(got[0].Events, sess.Friction) {
			t.Fatalf("events = %+v, want %+v", got[0].Events, sess.Friction)
		}
	}
	sess.Friction = []ccfriction.Event{{Kind: "denied", Source: "user"}}
	if err := b.BatchIndex(ctx, []cass.Session{sess}); err != nil {
		t.Fatal(err)
	}
	done := errors.New("stop")
	if err := b.Friction(ctx, "a", func(s cass.FrictionSession) error {
		if !reflect.DeepEqual(s.Events, sess.Friction) {
			t.Fatalf("reindexed events = %+v, want %+v", s.Events, sess.Friction)
		}
		return done
	}); !errors.Is(err, done) {
		t.Fatalf("visit error = %v, want %v", err, done)
	}
}

func TestFrictionRefresh(t *testing.T) {
	db := newTestStore(t)
	ctx := t.Context()
	for _, id := range []string{"a", "b"} {
		if err := db.BatchIndex(ctx, []cass.Session{{ID: id, Agent: "example", SourcePath: "/src/" + id, Title: "indexed"}}); err != nil {
			t.Fatal(err)
		}
	}
	missing := errors.New("missing source")
	for range 2 {
		n, err := db.RefreshFriction(ctx, func(ctx context.Context, id, agent, path string) ([]ccfriction.Event, error) {
			if path != "/src/"+id || agent != "example" {
				t.Fatalf("source = %q %q", agent, path)
			}
			if id == "b" {
				return nil, missing
			}
			return []ccfriction.Event{{Kind: "unanswered"}}, nil
		})
		if n != 1 || !errors.Is(err, missing) {
			t.Fatalf("refresh = %d %v, want 1 %v", n, err, missing)
		}
	}
	if n, err := db.RefreshFriction(ctx, func(context.Context, string, string, string) ([]ccfriction.Event, error) {
		return nil, missing
	}); n != 0 || !errors.Is(err, missing) {
		t.Fatalf("failed refresh = %d %v", n, err)
	}
	var count int
	if err := db.Friction(ctx, "", func(s cass.FrictionSession) error {
		count++
		if s.SessionID != "a" || len(s.Events) != 1 || s.Events[0].Kind != "unanswered" {
			t.Errorf("after failed refresh: %+v", s)
		}
		return nil
	}); err != nil || count != 1 {
		t.Fatalf("visited %d, error %v", count, err)
	}
	res, err := db.Search(ctx, cass.SearchRequest{Query: "indexed"})
	if err != nil || len(res.Hits) != 2 {
		t.Fatalf("search after refresh = %+v %v", res, err)
	}
}

func TestDeleteFriction(t *testing.T) {
	for _, filter := range []cass.DeleteFilter{{IDs: []string{"a"}}, {Agent: "codex"}} {
		db := newTestStore(t)
		ctx := t.Context()
		for id, agent := range map[string]string{"a": "codex-cli", "b": "pi"} {
			if err := db.BatchIndex(ctx, []cass.Session{{ID: id, Agent: agent, Friction: []ccfriction.Event{{Kind: "ok"}}}}); err != nil {
				t.Fatal(err)
			}
		}
		if err := db.Delete(ctx, filter); err != nil {
			t.Fatal(err)
		}
		for _, table := range []string{"friction_events", "friction_sessions"} {
			var id string
			if err := db.db.QueryRow("SELECT group_concat(session_id) FROM " + table).Scan(&id); err != nil || id != "b" {
				t.Errorf("%s after delete: %q %v", table, id, err)
			}
		}
	}
}

func ExampleDB_Friction() {
	db, err := New(":memory:")
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	session := cass.Session{ID: "example", Agent: "pi", Friction: []ccfriction.Event{{Kind: "ok", Tool: "Read"}}}
	if err := db.BatchIndex(ctx, []cass.Session{session}); err != nil {
		log.Fatal(err)
	}
	if err := db.Friction(ctx, "example", func(s cass.FrictionSession) error {
		fmt.Println(s.SessionID, s.Events[0].Tool, s.Events[0].Kind)
		return nil
	}); err != nil {
		log.Fatal(err)
	}
	// Output: example Read ok
}

func ExampleDB_RefreshFriction() {
	ctx := context.Background()
	db, err := New(":memory:")
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()
	s := cass.Session{ID: "example", Agent: "pi", SourcePath: "example.jsonl"}
	if err := db.BatchIndex(ctx, []cass.Session{s}); err != nil {
		log.Fatal(err)
	}
	// A source without signals returns an empty slice to record its coverage.
	n, err := db.RefreshFriction(ctx, func(context.Context, string, string, string) ([]ccfriction.Event, error) {
		return []ccfriction.Event{}, nil
	})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(n)
	// Output: 1
}

func ExampleStandaloneBackend_Friction() {
	db, err := NewWithConfig(BackendConfig{Kind: BackendSQLite, Path: ":memory:"})
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	s := cass.Session{ID: "demo", Agent: "pi", Friction: []ccfriction.Event{}}
	if err := db.BatchIndex(ctx, []cass.Session{s}); err != nil {
		log.Fatal(err)
	}
	if err := db.Friction(ctx, s.ID, func(s cass.FrictionSession) error {
		fmt.Println(s.SessionID, len(s.Events))
		return nil
	}); err != nil {
		log.Fatal(err)
	}
	// Output: demo 0
}

func ExampleStandaloneBackend_RefreshFriction() {
	db, err := NewWithConfig(BackendConfig{Kind: BackendSQLite, Path: ":memory:"})
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	s := cass.Session{ID: "demo", Agent: "pi", SourcePath: "example.jsonl"}
	if err := db.BatchIndex(ctx, []cass.Session{s}); err != nil {
		log.Fatal(err)
	}
	n, err := db.RefreshFriction(ctx, func(ctx context.Context, id, agent, path string) ([]ccfriction.Event, error) {
		fmt.Println(id, path)
		return []ccfriction.Event{}, nil
	})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(n)
	// Output:
	// demo example.jsonl
	// 1
}
