package store

import (
	"crypto/rand"
	"database/sql"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/tmc/cc/cass"
)

func TestStandaloneRedaction(t *testing.T) {
	kinds := []BackendKind{BackendSQLite, BackendSQLitePorter}
	if slices.Contains(sql.Drivers(), "duckdb") {
		kinds = append(kinds, BackendDuckDB)
	}
	for _, kind := range kinds {
		t.Run(string(kind), func(t *testing.T) {
			for _, tc := range []struct {
				name    string
				setting string
				raw     bool
			}{
				{name: "default"},
				{name: "disabled", setting: "false", raw: true},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Setenv("CC_INDEX_REDACT", tc.setting)
					testStandaloneWrite(t, kind, tc.raw)
				})
			}
		})
	}
}

func testStandaloneWrite(t *testing.T, kind BackendKind, raw bool) {
	t.Helper()
	ctx := t.Context()
	db, err := NewWithConfig(BackendConfig{Kind: kind, Path: filepath.Join(t.TempDir(), "index.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	home, err := os.UserHomeDir()
	if err != nil {
		t.Fatal(err)
	}
	// DuckDB's FTS tokenizer drops digits. Use letters in the whole token.
	canary := strings.Map(func(r rune) rune { return 'a' + r%26 }, rand.Text())
	const control = "marigold"
	body := control + "\nAuthorization: Bearer " + canary
	title := filepath.Join(home, "synthetic")
	batch := []cass.Session{{ID: "sample", Title: title, Messages: []cass.Message{{Content: body}}}}
	if err := db.BatchIndex(ctx, batch); err != nil {
		t.Fatal(err)
	}
	if batch[0].Title != title || batch[0].Messages[0].Content != body {
		t.Fatal("BatchIndex edited the caller's session")
	}

	for _, term := range []string{control, canary} {
		found, err := db.Search(ctx, cass.SearchRequest{Query: term})
		if err != nil {
			t.Fatal(err)
		}
		want := term == control || raw
		if (len(found.Hits) == 1) != want || found.TotalCount != len(found.Hits) {
			t.Fatalf("search %q: hits = %d, count = %d, want hit = %v", term, len(found.Hits), found.TotalCount, want)
		}
	}
	var storedTitle, content string
	err = db.b.sqlDB().QueryRowContext(ctx, "SELECT title, content FROM sessions WHERE id = ?", "sample").Scan(&storedTitle, &content)
	if err != nil {
		t.Fatal(err)
	}
	wantTitle := filepath.Join("~", "synthetic")
	if raw {
		wantTitle = title
	}
	if storedTitle != wantTitle || !strings.Contains(content, control) || strings.Contains(content, canary) != raw {
		t.Fatalf("stored title = %q, content contains control = %v, canary = %v",
			storedTitle, strings.Contains(content, control), strings.Contains(content, canary))
	}
}
