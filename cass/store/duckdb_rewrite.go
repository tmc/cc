//go:build duckdb

package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// rewrite replaces the checkpointed database with its live catalog and rows.
// The caller owns the handle exclusively and holds the path's writer lock.
func (b *duckBackend) rewrite(ctx context.Context) (err error) {
	path := b.file.path
	info, err := b.file.stat()
	if err != nil {
		return err
	}

	// Reuse a reserved directory. A previous process may have died while
	// copying a session that is being retracted now.
	dir := path + ".cass-rewrite"
	if err := cleanDuckRewrite(dir); err != nil {
		return err
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		return err
	}
	defer func() { err = errors.Join(err, cleanDuckRewrite(dir)) }()
	if err := os.WriteFile(filepath.Join(dir, duckRewriteMarker), nil, 0600); err != nil {
		return err
	}
	fresh := filepath.Join(dir, "index.db")
	if err := b.copyDatabase(ctx, fresh); err != nil {
		return fmt.Errorf("copy live duckdb data: %w", err)
	}
	// A sibling created in a shared directory may inherit a different group.
	oldStat := info.Sys().(*syscall.Stat_t)
	fi, err := os.Stat(fresh)
	if err != nil {
		return err
	}
	newStat := fi.Sys().(*syscall.Stat_t)
	if oldStat.Uid != newStat.Uid || oldStat.Gid != newStat.Gid {
		if err := os.Chown(fresh, int(oldStat.Uid), int(oldStat.Gid)); err != nil {
			return err
		}
	}
	if err := os.Chmod(fresh, info.Mode().Perm()); err != nil {
		return err
	}
	// A WAL from either catalog must never be replayed on the other file.
	for _, name := range []string{path, fresh} {
		fi, err := os.Stat(name + ".wal")
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err == nil && fi.Size() != 0 {
			return fmt.Errorf("cannot replace duckdb with a nonempty WAL at %q", name)
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	current, err := b.file.stat()
	if err != nil {
		return err
	}
	if !os.SameFile(info, current) {
		return fmt.Errorf("duckdb file %q changed during rewrite", path)
	}
	if err := os.Rename(fresh, path); err != nil {
		return fmt.Errorf("replace duckdb: %w", err)
	}
	// Close the old inode, including its spill files, before accepting any
	// more queries. On reopen failure the handle stays closed.
	if err := b.db.Close(); err != nil {
		return fmt.Errorf("close replaced duckdb: %w", err)
	}
	spillErr := cleanDuckSpill(path)
	db, err := sql.Open("duckdb", b.file.dsn)
	if err != nil {
		return errors.Join(spillErr, fmt.Errorf("reopen replaced duckdb: %w", err))
	}
	if _, err := db.Exec("LOAD " + duckString(b.ftsPath)); err != nil {
		db.Close()
		return errors.Join(spillErr, fmt.Errorf("reload duckdb fts: %w", err))
	}
	b.db = db
	if spillErr != nil {
		return spillErr
	}

	parent, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer parent.Close()
	return parent.Sync()
}

const duckRewriteMarker = ".cass-duckdb-rewrite-v1"

// Recover our own staging files. An unmarked, populated directory may belong
// to the caller. An empty one can result from a crash on either side of mkdir.
func cleanDuckRewrite(dir string) error {
	info, err := os.Lstat(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("duckdb rewrite path %q is not a directory", dir)
	}
	marker := filepath.Join(dir, duckRewriteMarker)
	info, err = os.Lstat(marker)
	if errors.Is(err, os.ErrNotExist) {
		return os.Remove(dir) // succeeds only if empty
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("unexpected duckdb rewrite marker %q", marker)
	}
	for _, name := range []string{"index.db.wal", "index.db", duckRewriteMarker} {
		if err := os.Remove(filepath.Join(dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return os.Remove(dir)
}

func (b *duckBackend) copyDatabase(ctx context.Context, path string) (err error) {
	conn, err := b.db.Conn(ctx)
	if err != nil {
		return err
	}
	defer conn.Close()
	var catalog string
	if err := conn.QueryRowContext(ctx, "SELECT current_database()").Scan(&catalog); err != nil {
		return err
	}
	// ATTACH takes a string literal and COPY takes catalog identifiers.
	quoted := strings.ReplaceAll(catalog, `"`, `""`)
	source, dest := `"`+quoted+`"`, `"`+quoted+`_rewrite"`
	if _, err := conn.ExecContext(ctx, "ATTACH "+duckString(path)+" AS "+dest); err != nil {
		return err
	}
	defer func() {
		_, detachErr := conn.ExecContext(context.Background(), "DETACH "+dest)
		err = errors.Join(err, detachErr)
	}()
	if _, err := conn.ExecContext(ctx, "COPY FROM DATABASE "+source+" TO "+dest); err != nil {
		return err
	}
	_, err = conn.ExecContext(ctx, "CHECKPOINT "+dest)
	return err
}

func duckString(s string) string {
	return "'" + strings.ReplaceAll(s, "'", "''") + "'"
}
