//go:build duckdb

package store

import (
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tmc/cc/cass"
)

func TestDuckDBEraseOldSpills(t *testing.T) {
	path := filepath.Join(t.TempDir(), "index.db")
	db, err := NewWithConfig(BackendConfig{Kind: BackendDuckDB, Path: path})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	t.Setenv("HOME", t.TempDir())
	// A crashed process can leave these files even when the session row
	// has already been deleted. A small retry need not spill any data.
	dir := path + ".tmp"
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"duckdb_temp_storage-0.tmp", "duckdb_temp_block-4611686018427387904.block"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("synthetic victim"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Delete(t.Context(), cass.DeleteFilter{IDs: []string{"victim"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("old spill directory still accessible: %v", err)
	}
}

func TestDuckSpillRefusesOtherFiles(t *testing.T) {
	write := func(_, name string) error { return os.WriteFile(name, []byte("synthetic control"), 0600) }
	for _, tt := range []struct {
		name  string
		entry string
		setup func(string, string) error
	}{
		{"unknown", "notes.txt", write},
		{"malformed", "duckdb_temp_block-00.block", write},
		{"symlink", "duckdb_temp_storage-1.tmp", os.Symlink},
		{"hardlink", "duckdb_temp_storage-1.tmp", os.Link},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "index.db")
			dir := path + ".tmp"
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			good := filepath.Join(dir, "duckdb_temp_storage-0.tmp")
			if err := os.WriteFile(good, []byte("synthetic control"), 0600); err != nil {
				t.Fatal(err)
			}
			other := filepath.Join(dir, tt.entry)
			if err := tt.setup(good, other); err != nil {
				t.Fatal(err)
			}
			if err := cleanDuckSpill(path); err == nil {
				t.Fatal("removed an unsafe spill entry")
			}
			for _, name := range []string{good, other} {
				if _, err := os.Lstat(name); err != nil {
					t.Errorf("lost %s: %v", name, err)
				}
			}
		})
	}
}

func TestDuckSpillRefusesSharedDirectory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "index.db")
	db, err := NewWithConfig(BackendConfig{Kind: BackendDuckDB, Path: path})
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	shared := t.TempDir()
	control := filepath.Join(shared, "duckdb_temp_storage-0.tmp")
	if err := os.WriteFile(control, []byte("synthetic control"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := db.b.sqlDB().Exec("SET temp_directory=" + duckString(shared)); err != nil {
		t.Fatal(err)
	}
	if err := db.Delete(t.Context(), cass.DeleteFilter{IDs: []string{"victim"}}); err == nil || !strings.Contains(err.Error(), "SQLite") {
		t.Errorf("delete with shared temp_directory: got %v, want SQLite guidance", err)
	}
	if err := os.Symlink(shared, path+".tmp"); err != nil {
		t.Fatal(err)
	}
	if err := cleanDuckSpill(path); err == nil {
		t.Error("accepted symlink to shared spill directory")
	}
	if data, err := os.ReadFile(control); err != nil || string(data) != "synthetic control" {
		t.Errorf("shared control = %q, %v", data, err)
	}
}

func TestDuckDBRejectSharedSpillDSN(t *testing.T) {
	path := filepath.Join(t.TempDir(), "index.db")
	shared := t.TempDir()
	db, err := NewWithConfig(BackendConfig{Kind: BackendDuckDB, Path: path + "?temp_directory=" + url.QueryEscape(shared)})
	if err == nil {
		db.Close()
		t.Fatal("opened index with a shared spill directory")
	}
	if !strings.Contains(err.Error(), "SQLite") {
		t.Errorf("open with shared temp_directory: got %v, want SQLite guidance", err)
	}
}
