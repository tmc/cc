//go:build duckdb

package store

import (
	"database/sql"
	"errors"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/tmc/cc/cass"
	"github.com/tmc/cc/ccfriction"
)

func TestDuckDBOperationBusy(t *testing.T) {
	ctx := t.Context()
	db, err := NewWithConfig(BackendConfig{Kind: BackendDuckDB, Path: filepath.Join(t.TempDir(), "index.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	sessions := []cass.Session{{ID: "keep", Friction: []ccfriction.Event{}}}
	if err := db.BatchIndex(ctx, sessions); err != nil {
		t.Fatal(err)
	}

	calls := []struct {
		name string
		run  func() error
	}{
		{"BatchIndex", func() error { return db.BatchIndex(ctx, sessions) }},
		{"Delete", func() error { return db.Delete(ctx, cass.DeleteFilter{IDs: []string{"keep"}}) }},
		{"Close", db.Close},
	}
	var visited bool
	err = db.Friction(ctx, "keep", func(cass.FrictionSession) error {
		visited = true
		// The callback may read the same index. A conflicting operation
		// must report contention so it can be retried outside the callback.
		if n, err := db.SessionCount(ctx); err != nil || n != 1 {
			t.Errorf("nested SessionCount = %d, %v, want 1, nil", n, err)
		}
		for _, tc := range calls {
			if err := tc.run(); !errors.Is(err, syscall.EBUSY) {
				t.Errorf("nested %s = %v, want EBUSY", tc.name, err)
			}
		}
		return nil
	})
	if err != nil || !visited {
		t.Fatalf("Friction visited=%t, err=%v", visited, err)
	}
	for _, tc := range calls {
		if err := tc.run(); err != nil {
			t.Fatalf("retry %s: %v", tc.name, err)
		}
	}
	if _, err := db.SessionCount(ctx); !errors.Is(err, sql.ErrConnDone) {
		t.Errorf("SessionCount after Close = %v, want ErrConnDone", err)
	}
	if err := db.Close(); err != nil {
		t.Errorf("second Close: %v", err)
	}
}

func TestDuckDBMemoryDoesNotSpill(t *testing.T) {
	db, err := NewWithConfig(BackendConfig{Kind: BackendDuckDB, Path: ":memory:"})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var dir string
	err = db.b.sqlDB().QueryRow("SELECT current_setting('temp_directory')").Scan(&dir)
	if err != nil || dir != "" {
		t.Fatalf("temp_directory = %q, %v; want empty", dir, err)
	}
	sess := cass.Session{ID: "victim", Title: "spruce"}
	if err := db.BatchIndex(t.Context(), []cass.Session{sess}); err != nil {
		t.Fatal(err)
	}
	if err := db.Delete(t.Context(), cass.DeleteFilter{IDs: []string{sess.ID}}); err != nil {
		t.Fatal(err)
	}
	if n, err := db.SessionCount(t.Context()); err != nil || n != 0 {
		t.Fatalf("SessionCount = %d, %v; want 0, nil", n, err)
	}
}
