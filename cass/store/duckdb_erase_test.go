//go:build duckdb

package store

import (
	"bytes"
	"crypto/rand"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/tmc/cc/cass"
	"github.com/tmc/cc/ccfriction"
)

func TestDuckDBErase(t *testing.T) {
	for _, tt := range []struct {
		name    string
		filter  cass.DeleteFilter
		replace bool
	}{
		{name: "id", filter: cass.DeleteFilter{IDs: []string{"victim"}}},
		{name: "agent", filter: cass.DeleteFilter{Agent: "retired"}},
		{name: "replace", replace: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := t.Context()
			dir := t.TempDir()
			cfg := BackendConfig{Kind: BackendDuckDB, Path: filepath.Join(dir, "index.duckdb")}
			open := func() *StandaloneBackend {
				t.Helper()
				db, err := NewWithConfig(cfg)
				if err != nil {
					t.Fatal(err)
				}
				return db
			}
			db := open()
			defer func() {
				if db != nil {
					if err := db.Close(); err != nil {
						t.Error(err)
					}
				}
			}()
			// Force a readable on-disk fixture even if the default codec changes.
			if _, err := db.b.sqlDB().ExecContext(ctx, "SET force_compression='uncompressed'"); err != nil {
				t.Fatal(err)
			}
			// DuckDB's default FTS tokenizer drops digits.
			word := func() string {
				return strings.Map(func(r rune) rune { return 'a' + r%26 }, rand.Text())
			}
			body, event, survivor := word(), word(), word()
			batch := []cass.Session{
				{ID: "victim", Agent: "retired-cli", Messages: []cass.Message{{Content: body}}, Friction: []ccfriction.Event{{Kind: event}}},
				{ID: "keep", Agent: "active", Title: survivor, Friction: []ccfriction.Event{{Kind: survivor}}},
			}
			if err := db.BatchIndex(ctx, batch); err != nil {
				t.Fatal(err)
			}
			// Put the canaries in allocated data blocks, beyond reach of WAL truncation.
			if _, err := db.b.sqlDB().ExecContext(ctx, "CHECKPOINT"); err != nil {
				t.Fatal(err)
			}
			search := func(term string, want ...string) {
				t.Helper()
				result, err := db.Search(ctx, cass.SearchRequest{Query: term})
				if err != nil {
					t.Fatal(err)
				}
				var ids []string
				for _, hit := range result.Hits {
					ids = append(ids, hit.SessionID)
				}
				slices.Sort(ids)
				if !slices.Equal(ids, want) || result.TotalCount != len(want) {
					t.Errorf("search %q: got %v (total %d), want %v", term, ids, result.TotalCount, want)
				}
			}
			search(body, "victim")
			search(survivor, "keep")
			scanDuckDBErase(t, cfg.Path, "before", body, event, survivor, true)

			if tt.replace {
				err := db.BatchIndex(ctx, []cass.Session{{ID: "victim", Title: "replacement"}})
				if err != nil {
					t.Fatal(err)
				}
			} else if err := db.Delete(ctx, tt.filter); err != nil {
				t.Fatal(err)
			}
			check := func() {
				t.Helper()
				search(body)
				search(survivor, "keep")
				if tt.replace {
					search("replacement", "victim")
					search("", "keep", "victim")
				} else {
					search("", "keep")
				}
				n := 0
				err := db.Friction(ctx, "", func(s cass.FrictionSession) error {
					n++
					if s.SessionID != "keep" || len(s.Events) != 1 || s.Events[0].Kind != survivor {
						t.Errorf("unexpected friction session %+v", s)
					}
					return nil
				})
				if err != nil || n != 1 {
					t.Fatalf("Friction visited %d sessions, error %v; want 1, nil", n, err)
				}
			}
			check()
			scanDuckDBErase(t, cfg.Path, "after", body, event, survivor, false)
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			db = nil
			scanDuckDBErase(t, cfg.Path, "closed", body, event, survivor, false)
			db = open()
			check()
			scanDuckDBErase(t, cfg.Path, "reopened", body, event, survivor, false)
		})
	}
}

// Walk the database's whole directory to include WALs, spill files and any
// rewrite artifacts, even ones whose filenames do not start with the database name.
func scanDuckDBErase(t *testing.T, path, phase, body, event, survivor string, wantVictim bool) {
	t.Helper()
	files := os.DirFS(filepath.Dir(path))
	main := filepath.Base(path)
	var kept bool
	err := fs.WalkDir(files, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := fs.ReadFile(files, name)
		if err != nil {
			return err
		}
		size := len(data)
		data = bytes.ToLower(data)
		bodyN := bytes.Count(data, []byte(body))
		eventN := bytes.Count(data, []byte(event))
		keepN := bytes.Count(data, []byte(survivor))
		t.Logf("%s %s (%d bytes): body=%d friction=%d survivor=%d", phase, name, size, bodyN, eventN, keepN)
		if wantVictim && name == main && (bodyN == 0 || eventN == 0 || keepN == 0) {
			t.Errorf("%s: missing a planted token in %s", phase, name)
		}
		if !wantVictim && (bodyN != 0 || eventN != 0) {
			t.Errorf("%s: retracted plaintext in %s: body=%d friction=%d", phase, name, bodyN, eventN)
		}
		if keepN > 0 && (!wantVictim || name == main) {
			kept = true
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if !kept {
		t.Errorf("%s: survivor missing from database files", phase)
	}
}

func TestDuckDBEraseRetry(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), `a'b"c.duckdb`)
	db, err := NewWithConfig(BackendConfig{Kind: BackendDuckDB, Path: path})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := os.Chmod(path, 0600); err != nil {
		t.Fatal(err)
	}
	const body, event, survivor = "winterberry", "candlewick", "elderflower"
	sessions := []cass.Session{
		{ID: "remove", Title: body, Friction: []ccfriction.Event{{Kind: event}}},
		{ID: "keep", Title: survivor},
	}
	if err := db.BatchIndex(ctx, sessions); err != nil {
		t.Fatal(err)
	}
	if _, err := db.b.sqlDB().ExecContext(ctx, "CHECKPOINT"); err != nil {
		t.Fatal(err)
	}
	scanDuckDBErase(t, path, "before", body, event, survivor, true)
	snapshot, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	stage := path + ".cass-rewrite"
	const blocker = "unrelated file"
	if err := os.WriteFile(stage, []byte(blocker), 0600); err != nil {
		t.Fatal(err)
	}
	filter := cass.DeleteFilter{IDs: []string{"remove"}}
	if err := db.Delete(ctx, filter); err == nil || !strings.Contains(err.Error(), ".cass-rewrite") {
		t.Fatalf("blocked delete: got %v, want a rewrite path error", err)
	}
	if got, err := os.ReadFile(stage); err != nil || string(got) != blocker {
		t.Fatalf("blocking file = %q, %v; want %q, nil", got, err, blocker)
	}
	if n, err := db.SessionCount(ctx); err != nil || n != 1 {
		t.Fatalf("after blocked rewrite: got %d sessions, %v; want 1, nil", n, err)
	}
	if err := os.Remove(stage); err != nil {
		t.Fatal(err)
	}
	// Leave an old snapshot where a previous copy could have been interrupted.
	if err := os.Mkdir(stage, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stage, duckRewriteMarker), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stage, "index.db"), snapshot, 0600); err != nil {
		t.Fatal(err)
	}
	// The previous deletion committed. Retrying still has to erase its bytes.
	if err := db.Delete(ctx, filter); err != nil {
		t.Fatal(err)
	}
	scanDuckDBErase(t, path, "retried", body, event, survivor, false)
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0600 {
		t.Errorf("replacement mode = %o, want 600", got)
	}
	hits, err := db.Search(ctx, cass.SearchRequest{Query: survivor})
	if err != nil || len(hits.Hits) != 1 || hits.Hits[0].SessionID != "keep" {
		t.Fatalf("survivor search = %+v, %v; want keep", hits, err)
	}
}
