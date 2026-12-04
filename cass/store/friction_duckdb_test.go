//go:build duckdb

package store

import (
	"path/filepath"
	"testing"

	"github.com/tmc/cc/cass"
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
