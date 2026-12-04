package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

// These pragmas are connection-local. Set them in the driver DSN so
// replacement connections and simultaneous writers have the same settings.
func openSQLiteWriter(path string, cfg config) (*sql.DB, error) {
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	dsn := path + sep + fmt.Sprintf("_pragma=busy_timeout(%d)&_pragma=recursive_triggers(ON)&_pragma=secure_delete(ON)", cfg.busyTimeout.Milliseconds())
	// In PERSIST mode the rollback journal would otherwise retain the
	// before-image of deleted rows after commit.
	if strings.EqualFold(cfg.journalMode, "persist") {
		dsn += "&_pragma=journal_size_limit(0)"
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	if path == ":memory:" {
		cfg.maxOpenConns = 1
	}
	db.SetMaxOpenConns(cfg.maxOpenConns)
	db.SetMaxIdleConns(1)
	db.SetConnMaxIdleTime(30 * time.Second)
	if _, err := db.Exec("PRAGMA journal_mode=" + cfg.journalMode); err != nil {
		db.Close()
		return nil, fmt.Errorf("set journal mode: %w", err)
	}
	return db, nil
}

// createSQLiteSchema enables FTS5's own secure-delete option, in addition
// to SQLite's page-level pragma. Older FTS indexes need rebuilding once:
// REPLACE without recursive triggers left orphan postings, and old writers
// could leave text in free pages.
func createSQLiteSchema(db *sql.DB, schema string) error {
	var existing bool
	if err := db.QueryRow("SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE name='session_fts')").Scan(&existing); err != nil {
		return err
	}
	if _, err := db.Exec(schema); err != nil {
		return err
	}
	if existing {
		var secure bool
		if err := db.QueryRow("SELECT EXISTS(SELECT 1 FROM session_fts_config WHERE k='secure-delete' AND v=1)").Scan(&secure); err != nil {
			return err
		}
		if secure {
			return nil
		}
		if err := compactSQLite(context.Background(), db); err != nil {
			return err
		}
	}
	_, err := db.Exec("INSERT INTO session_fts(session_fts, rank) VALUES ('secure-delete', 1)")
	return err
}

// Compact rebuilds the full-text index, removes old data from database
// pages, and truncates the WAL. A full re-index uses it to clean indexes
// written before secure deletion was enabled.
func (s *DB) Compact(ctx context.Context) error {
	return compactSQLite(ctx, s.db)
}

func compactSQLite(ctx context.Context, db *sql.DB) error {
	if _, err := db.ExecContext(ctx, "VACUUM"); err != nil {
		return fmt.Errorf("vacuum index: %w", err)
	}
	// VACUUM may renumber implicit rowids. Build the postings using the
	// final rowids of the sessions table.
	if _, err := db.ExecContext(ctx, "INSERT INTO session_fts(session_fts) VALUES ('rebuild')"); err != nil {
		return fmt.Errorf("rebuild full-text index: %w", err)
	}
	return truncateWAL(ctx, db)
}

func checkReplacement(ctx context.Context, tx *sql.Tx, id string, replaced *bool) error {
	if *replaced {
		return nil
	}
	return tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sessions WHERE id = ?)", id).Scan(replaced)
}

// A busy checkpoint returns a result row, not an SQL error. Report it so a
// caller can release old read snapshots and retry the completed deletion.
func truncateWAL(ctx context.Context, db *sql.DB) error {
	var busy, pages, done int
	if err := db.QueryRowContext(ctx, "PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &pages, &done); err != nil {
		return fmt.Errorf("truncate index WAL: %w", err)
	}
	if busy != 0 {
		return fmt.Errorf("truncate index WAL: busy (%d of %d frames checkpointed)", done, pages)
	}
	return nil
}
