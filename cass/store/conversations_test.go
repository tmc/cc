package store

import (
	"context"
	"fmt"
	"log"
	"testing"

	"github.com/tmc/cc/cass"
	"github.com/tmc/cc/ccusage"
)

func ExampleDB_IndexSessions() {
	db, err := New(":memory:")
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()
	meta := map[string]any{"claude_session": "fixture"}
	sessions := []cass.Session{
		{ID: "native", Agent: "claude-code", Metadata: meta},
		{ID: "spool", Agent: "otlp", Metadata: meta},
	}
	n, err := db.IndexSessions(context.Background(), sessions)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(n)
	// Output: 1
}

func TestConversationKeyReplacement(t *testing.T) {
	db := newTestStore(t)
	for _, tt := range []struct {
		agent, id, key string
		wantWritten    int
	}{
		{"claude-code", "native", "first", 1},
		{"otlp", "spool-first", "first", 0},
		{"claude-code", "native", "second", 1},
		{"otlp", "spool-first", "first", 1},
		{"otlp", "spool-second", "second", 0},
		{"claude-code", "native", "", 1},
		{"otlp", "spool-second", "second", 1},
	} {
		sess := cass.Session{ID: tt.id, Agent: tt.agent, Metadata: map[string]any{"claude_session": tt.key}}
		n, err := db.IndexSessions(t.Context(), []cass.Session{sess})
		if err != nil || n != tt.wantWritten {
			t.Fatalf("index %s key %q = %d, %v; want %d", tt.id, tt.key, n, err, tt.wantWritten)
		}
	}
}

func TestMigrateConversationKeys(t *testing.T) {
	db := newTestStore(t)
	_, err := db.db.Exec(`
		DROP INDEX idx_sessions_conversation;
		ALTER TABLE sessions DROP COLUMN conversation_key;
		INSERT INTO metadata VALUES('last_indexed_at', '123');
		INSERT INTO sessions(id, agent) VALUES('native', 'claude-code');
	`)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"", "456"} {
		if err := db.migrate(); err != nil {
			t.Fatal(err)
		}
		if got, err := db.Meta(t.Context(), "last_indexed_at"); err != nil || got != want {
			t.Fatalf("last_indexed_at = %q, %v; want %q", got, err, want)
		}
		if err := db.SetMeta(t.Context(), "last_indexed_at", "456"); err != nil {
			t.Fatal(err)
		}
	}
}

func TestRetireOTLPTraceFallback(t *testing.T) {
	for _, tt := range []struct {
		name        string
		native      bool
		wantWritten int
	}{
		{"named span", false, 1},
		{"native already indexed", true, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			db := newTestStore(t)
			usage := func(tokens int) []cass.UsageEvent {
				return cass.UsageEvents([]ccusage.Record{{Input: tokens}})
			}
			base := []cass.Session{
				{ID: "trace", Agent: "otlp", Title: "oldtrace", Usage: usage(7)},
				{ID: "other-agent", Agent: "claude-code"},
				{ID: "other-conversation", Agent: "otlp", Metadata: map[string]any{"claude_session": "other"}},
			}
			if tt.native {
				base = append(base, cass.Session{ID: "native", Agent: "claude-code",
					Metadata: map[string]any{"claude_session": "named"}, Usage: usage(19)})
			}
			if err := db.BatchIndex(t.Context(), base); err != nil {
				t.Fatal(err)
			}
			replacement := cass.Session{
				ID: "identified", Agent: "otlp", Usage: usage(19),
				Metadata: map[string]any{"claude_session": "named",
					"otlp_supersedes": []string{"trace", "other-agent", "other-conversation"}},
			}
			n, err := db.IndexSessions(t.Context(), []cass.Session{replacement})
			if err != nil || n != tt.wantWritten {
				t.Fatalf("IndexSessions = %d, %v; want %d", n, err, tt.wantWritten)
			}
			for _, check := range []struct {
				query string
				want  int
			}{
				{"SELECT count(*) FROM sessions", 3},
				{"SELECT count(*) FROM session_fts WHERE session_fts MATCH 'oldtrace'", 0},
				{"SELECT sum(input_tokens) FROM usage_events", 19},
				{"SELECT sum(input_tokens) FROM usage_hourly", 19},
				{"SELECT sum(input_tokens) FROM usage_session_hourly", 19},
			} {
				var got int
				if err := db.db.QueryRow(check.query).Scan(&got); err != nil || got != check.want {
					t.Fatalf("%s = %d, %v; want %d", check.query, got, err, check.want)
				}
			}
		})
	}
}
