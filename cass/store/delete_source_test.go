package store

import (
	"context"
	"fmt"
	"log"
	"testing"

	"github.com/tmc/cc/cass"
)

func TestDeleteSourceAfterReindex(t *testing.T) {
	db := newTestStore(t)
	ctx := t.Context()
	put := func(id, word string) {
		t.Helper()
		sess := cass.Session{ID: id, Agent: "seshi", SourcePath: "/" + id, Title: word}
		if err := db.BatchIndex(ctx, []cass.Session{sess}); err != nil {
			t.Fatal(err)
		}
	}
	put("a", "vintage")
	put("a", "bright")
	if err := db.DeleteSource(ctx, "seshi", "a", "/a"); err != nil {
		t.Fatal(err)
	}
	put("b", "bright") // SQLite can reuse the rowid of the first version of a.
	result, err := db.Search(ctx, cass.SearchRequest{Query: "vintage"})
	if err != nil {
		t.Fatal(err)
	}
	if len(result.Hits) != 0 {
		t.Errorf("search for retracted text matched %q", result.Hits[0].SessionID)
	}
}

func ExampleDB_DeleteSource() {
	db, err := New(":memory:")
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	session := cass.Session{ID: "a1", Agent: "seshi", SourcePath: "/archive/a1/metadata.json"}
	if err := db.BatchIndex(ctx, []cass.Session{session}); err != nil {
		log.Fatal(err)
	}

	for _, source := range []struct{ agent, id, path string }{
		{"other", session.ID, session.SourcePath},
		{session.Agent, "a2", session.SourcePath},
		{session.Agent, session.ID, "/another/a1/metadata.json"},
		{session.Agent, session.ID, session.SourcePath},
		{session.Agent, session.ID, session.SourcePath},
	} {
		if err := db.DeleteSource(ctx, source.agent, source.id, source.path); err != nil {
			log.Fatal(err)
		}
		count, err := db.SessionCount(ctx)
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println(count)
	}
	// Output:
	// 1
	// 1
	// 1
	// 0
	// 0
}
