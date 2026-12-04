package store

import (
	"context"
	"fmt"
	"log"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tmc/cc/cass"
)

func TestDecisions(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CC_INDEX_REDACT", "true")
	db := newTestStore(t)
	ctx := t.Context()
	then := time.Date(2025, 7, 1, 12, 0, 0, 0, time.UTC)
	now := then.Add(time.Nanosecond)
	repo := filepath.Join(home, "project", ".git")
	sessions := []cass.Session{
		{ID: "a", Agent: "example", GitCommonDir: repo, Decisions: []cass.Decision{
			{EntryUUID: "e1", Kind: "question", Time: then, Text: "colour", Answer: "cyan", Notes: "for contrast", Author: "user",
				Options: []cass.DecisionOption{{Label: "cyan", Description: "a bright colour"}}},
			{EntryUUID: "e1", Kind: "question", Time: then, Text: "size"},
			{EntryUUID: "e2", Kind: "plan", Time: now, Text: "implement"},
			{EntryUUID: "e3", Kind: "gate", Text: "verify"},
		}},
		{ID: "b", Agent: "other", GitCommonDir: "/other/.git", Decisions: []cass.Decision{
			{EntryUUID: "e4", Kind: "plan", Time: then, Text: "ship"},
		}},
	}
	for range 2 {
		if err := db.BatchIndex(ctx, sessions); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name string
		q    cass.DecisionQuery
		want []string
	}{
		{"all", cass.DecisionQuery{}, []string{"implement", "colour", "size", "ship", "verify"}},
		{"session", cass.DecisionQuery{SessionID: "a"}, []string{"implement", "colour", "size", "verify"}},
		{"repo absolute", cass.DecisionQuery{Repo: repo}, []string{"implement", "colour", "size", "verify"}},
		{"repo abbreviated", cass.DecisionQuery{Repo: "~/project/.git"}, []string{"implement", "colour", "size", "verify"}},
		{"repo exact", cass.DecisionQuery{Repo: "project"}, nil},
		{"combined", cass.DecisionQuery{Repo: repo, SessionID: "b"}, nil},
		{"window", cass.DecisionQuery{Since: then, Until: now}, []string{"colour", "size", "ship"}},
		{"since", cass.DecisionQuery{Since: now}, []string{"implement"}},
		{"until", cass.DecisionQuery{Until: now}, []string{"colour", "size", "ship"}},
		{"page", cass.DecisionQuery{Limit: 2, Offset: 2}, []string{"size", "ship"}},
		{"offset", cass.DecisionQuery{Offset: 4}, []string{"verify"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ds, err := db.Decisions(ctx, tc.q)
			if err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, d := range ds {
				got = append(got, d.Text)
				if d.Text == "colour" {
					want := sessions[0].Decisions[0]
					want.SessionID, want.Repo = "a", repo
					if !reflect.DeepEqual(d, want) {
						t.Errorf("decision = %#v, want %#v", d, want)
					}
				}
			}
			if !slices.Equal(got, tc.want) {
				t.Errorf("texts = %q, want %q", got, tc.want)
			}
		})
	}

	sessions[0].Decisions = nil
	if err := db.BatchIndex(ctx, sessions[:1]); err != nil {
		t.Fatal(err)
	}
	ds, err := db.Decisions(ctx, cass.DecisionQuery{})
	if err != nil || len(ds) != 1 || ds[0].SessionID != "b" {
		t.Fatalf("decisions after reindex = %+v, %v; want only b", ds, err)
	}
	if err := db.Delete(ctx, cass.DeleteFilter{IDs: []string{"b"}}); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.db.QueryRowContext(ctx, "SELECT count(*) FROM session_decisions").Scan(&n); err != nil || n != 0 {
		t.Fatalf("decision rows after delete = %d, %v; want 0", n, err)
	}
}

func TestDecisionReindexRollback(t *testing.T) {
	db := newTestStore(t)
	ctx := t.Context()
	s := cass.Session{ID: "a", Agent: "example", Decisions: []cass.Decision{{Text: "old"}}}
	if err := db.BatchIndex(ctx, []cass.Session{s}); err != nil {
		t.Fatal(err)
	}
	_, err := db.db.ExecContext(ctx, `CREATE TRIGGER fail_decision
		BEFORE INSERT ON session_decisions WHEN new.position = 1
		BEGIN SELECT RAISE(ABORT, 'synthetic failure'); END`)
	if err != nil {
		t.Fatal(err)
	}
	s.Decisions = []cass.Decision{{Text: "new"}, {Text: "another"}}
	if err := db.BatchIndex(ctx, []cass.Session{s}); err == nil {
		t.Fatal("failed replacement succeeded")
	}
	ds, err := db.Decisions(ctx, cass.DecisionQuery{})
	if err != nil || len(ds) != 1 || ds[0].Text != "old" {
		t.Fatalf("decisions after failed replacement = %+v, %v; want old", ds, err)
	}
}

func TestRedactDecisions(t *testing.T) {
	t.Setenv("CC_INDEX_REDACT", "true")
	db := newTestStore(t)
	ctx := t.Context()
	const secret = "password=syntheticdecisioncanary"
	const clean = "password=[redacted:credential-assignment]"
	d := cass.Decision{EntryUUID: secret, Kind: secret, Text: secret, Answer: secret, Notes: secret, Author: secret,
		Options: []cass.DecisionOption{{Label: secret, Description: secret}}}
	if err := db.BatchIndex(ctx, []cass.Session{{ID: "a", Agent: "example", Decisions: []cass.Decision{d}}}); err != nil {
		t.Fatal(err)
	}
	rows, err := db.Decisions(ctx, cass.DecisionQuery{})
	if err != nil || len(rows) != 1 {
		t.Fatalf("decisions = %+v, %v", rows, err)
	}
	want := cass.Decision{SessionID: "a", EntryUUID: clean, Kind: clean, Text: clean, Answer: clean, Notes: clean, Author: clean,
		Options: []cass.DecisionOption{{Label: clean, Description: clean}}}
	if !reflect.DeepEqual(rows[0], want) {
		t.Errorf("redacted decision = %#v, want %#v", rows[0], want)
	}
	if d.Options[0].Label != secret {
		t.Error("redacting options changed the caller's slice")
	}
}

func TestDecisionSources(t *testing.T) {
	t.Setenv("CC_INDEX_REDACT", "true")
	db := newTestStore(t)
	ctx := t.Context()
	const side = "subagents/workflows/review/agent-blue.jsonl"
	const legacy = "subagents/worker.jsonl"
	const secret = "subagents/password=syntheticpath.jsonl"
	session := cass.Session{ID: "one", Agent: "example", Decisions: []cass.Decision{
		{Sidechain: side, EntryUUID: "blue"},
		{Sidechain: legacy},
		{Sidechain: secret, EntryUUID: "withheld"},
		{EntryUUID: "parent"},
	}}
	if err := db.BatchIndex(ctx, []cass.Session{session}); err != nil {
		t.Fatal(err)
	}
	rows, err := db.Decisions(ctx, cass.DecisionQuery{SessionID: session.ID})
	if err != nil || len(rows) != 4 || rows[0].Sidechain != side || rows[1].Sidechain != legacy {
		t.Fatalf("sidechain round trip: %+v, %v", rows, err)
	}
	fingerprint := rows[2].Sidechain
	if !strings.HasPrefix(fingerprint, "cass-redacted:") || strings.Contains(fingerprint, "syntheticpath") {
		t.Fatalf("secret sidechain locator = %q, want fingerprint", fingerprint)
	}
	for _, tt := range []struct {
		id, path, uuid string
		want           bool
	}{
		{"one", side, "blue", true}, {"two", side, "blue", false},
		{"one", side, "parent", false}, {"one", side, "", false},
		{"one", legacy, "", true}, {"one", legacy, "blue", false},
		{"one", "", "parent", false}, {"one", secret, "withheld", false},
		{"one", fingerprint, "withheld", false},
	} {
		got, err := db.HasDecisionSource(ctx, tt.id, tt.path, tt.uuid)
		if err != nil || got != tt.want {
			t.Errorf("HasDecisionSource(%q, %q, %q) = %t, %v; want %t", tt.id, tt.path, tt.uuid, got, err, tt.want)
		}
	}
}

func TestDecisionAnswerFieldRedaction(t *testing.T) {
	t.Setenv("CC_INDEX_REDACT", "true")
	db := newTestStore(t)
	ctx := t.Context()
	const opaque = "syntheticopaqueanswer"
	for _, tt := range []struct{ question, want string }{
		{"password", "[redacted:credential-assignment]"},
		{"API_TOKEN", "[redacted:credential-assignment]"},
		{"Authorization", "[REDACTED_TOKEN]"},
		{"Which colour?", opaque},
	} {
		s := cass.Session{ID: "one", Agent: "example", Decisions: []cass.Decision{{Kind: "question", Text: tt.question, Answer: opaque}}}
		if err := db.BatchIndex(ctx, []cass.Session{s}); err != nil {
			t.Fatal(err)
		}
		ds, err := db.Decisions(ctx, cass.DecisionQuery{})
		if err != nil || len(ds) != 1 || ds[0].Answer != tt.want {
			t.Errorf("question %q: decisions = %+v, %v; want answer %q", tt.question, ds, err, tt.want)
		}
	}
}

func ExampleDB_HasDecisionSource() {
	db, err := New(":memory:")
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	s := cass.Session{ID: "sample", Agent: "example", Decisions: []cass.Decision{
		{Sidechain: "subagents/agent-blue.jsonl", EntryUUID: "answer", Kind: "question"},
	}}
	if err := db.BatchIndex(ctx, []cass.Session{s}); err != nil {
		log.Fatal(err)
	}
	fmt.Println(db.HasDecisionSource(ctx, "sample", "subagents/agent-blue.jsonl", "answer"))
	// Output: true <nil>
}

func ExampleDB_Decisions() {
	db, err := New(":memory:")
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	s := cass.Session{ID: "sample", Agent: "example", Decisions: []cass.Decision{
		{Kind: "question", Text: "Which colour?", Answer: "green"},
	}}
	if err := db.BatchIndex(ctx, []cass.Session{s}); err != nil {
		log.Fatal(err)
	}
	ds, err := db.Decisions(ctx, cass.DecisionQuery{SessionID: "sample"})
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(ds[0].Text, ds[0].Answer)
	// Output: Which colour? green
}
