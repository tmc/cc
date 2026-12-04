//go:build duckdb

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// checkDuckSpill verifies which files this index can own before the rewrite.
// A caller-supplied directory can contain spill files from other databases.
func checkDuckSpill(ctx context.Context, db *sql.DB, path string) error {
	var dir string
	if err := db.QueryRowContext(ctx, "SELECT current_setting('temp_directory')").Scan(&dir); err != nil {
		return fmt.Errorf("locate duckdb spill directory: %w", err)
	}
	if dir != "" && dir != path+".tmp" {
		return fmt.Errorf("cannot erase duckdb with custom temp_directory %q: use the SQLite backend for retraction", dir)
	}
	return inspectDuckSpill(path+".tmp", false)
}

// cleanDuckSpill removes old spills after the database has closed. DuckDB
// leaves a crashed process's files behind if the new process never spills.
func cleanDuckSpill(path string) error {
	return inspectDuckSpill(path+".tmp", true)
}

func inspectDuckSpill(dir string, remove bool) error {
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("duckdb spill path %q is not a directory", dir)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	current, err := root.Stat(".")
	if err != nil {
		return err
	}
	if !os.SameFile(info, current) {
		return fmt.Errorf("duckdb spill directory %q changed", dir)
	}
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil {
		return err
	}
	// Validate all entries before removing any. A hard link could leave
	// another name for the same plaintext outside the index directory.
	for _, entry := range entries {
		info, err := root.Lstat(entry.Name())
		if err != nil {
			return err
		}
		if !duckSpillName(entry.Name()) || !info.Mode().IsRegular() || info.Sys().(*syscall.Stat_t).Nlink != 1 {
			return fmt.Errorf("cannot safely erase duckdb spill entry %q", filepath.Join(dir, entry.Name()))
		}
	}
	if !remove {
		return nil
	}
	for _, entry := range entries {
		if err := root.Remove(entry.Name()); err != nil {
			return err
		}
	}
	return os.Remove(dir)
}

// DuckDB v1.1.3 uses one format for grouped storage and one for individual blocks.
func duckSpillName(name string) bool {
	prefix, suffix := "duckdb_temp_storage-", ".tmp"
	if strings.HasPrefix(name, "duckdb_temp_block-") {
		prefix, suffix = "duckdb_temp_block-", ".block"
	}
	id, ok := strings.CutPrefix(name, prefix)
	if !ok {
		return false
	}
	id, ok = strings.CutSuffix(id, suffix)
	n, err := strconv.ParseUint(id, 10, 64)
	return ok && err == nil && strconv.FormatUint(n, 10) == id
}
