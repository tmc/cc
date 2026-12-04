package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"

	"github.com/tmc/cc/cass"
)

// Older indexes kept claude_session only when there was an iTerm mapping.
// A new scan must read those keys from the transcripts.
func migrateConversationKeys(db *sql.DB) error {
	const hasKey = "SELECT EXISTS(SELECT 1 FROM pragma_table_info('sessions') WHERE name = 'conversation_key')"
	var exists bool
	if err := db.QueryRow(hasKey).Scan(&exists); err != nil || exists {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Another process may have migrated between the check and the first
	// write. Check again while holding the SQLite write lock.
	if _, err := tx.Exec("UPDATE metadata SET value = value WHERE 0"); err != nil {
		return err
	}
	if err := tx.QueryRow(hasKey).Scan(&exists); err != nil || exists {
		return err
	}
	if _, err := tx.Exec(`
		ALTER TABLE sessions ADD COLUMN conversation_key BLOB;
		CREATE INDEX idx_sessions_conversation ON sessions(conversation_key, agent)
			WHERE conversation_key IS NOT NULL;
		DELETE FROM metadata WHERE key = 'last_indexed_at'
			AND EXISTS (SELECT 1 FROM sessions WHERE agent = 'claude-code');
	`); err != nil {
		return err
	}
	return tx.Commit()
}

// The collector supplies a shared session ID only when the source carries
// one explicitly. Store a digest: equality is the only operation on this key.
func conversationKey(s cass.Session) []byte {
	if s.Agent != "claude-code" && s.Agent != "otlp" {
		return nil
	}
	id, _ := s.Metadata["claude_session"].(string)
	if id == "" {
		return nil
	}
	sum := sha256.Sum256([]byte(id))
	return sum[:]
}

// reconcileConversation keeps the native transcript in preference to
// telemetry. A late span can also replace a trace-level fallback with a named
// conversation. Retire that fallback even if a native transcript wins.
func reconcileConversation(ctx context.Context, tx *sql.Tx, s cass.Session, key []byte, hours map[int64]bool) (skip, removed bool, err error) {
	const matches = "SELECT id FROM sessions WHERE conversation_key = ? AND agent = ?"
	if s.Agent == "claude-code" {
		removed, err = deleteMatchingSessions(ctx, tx, matches, hours, key, "otlp")
		return false, removed, err
	}
	if ids, _ := s.Metadata["otlp_supersedes"].([]string); len(ids) != 0 {
		// Limit the collector's claims to unnamed OTLP sessions.
		const fallbacks = `SELECT id FROM sessions WHERE agent = 'otlp' AND conversation_key IS NULL
			AND id IN (SELECT value FROM json_each(?))`
		data, err := json.Marshal(ids)
		if err != nil {
			return false, false, err
		}
		removed, err = deleteMatchingSessions(ctx, tx, fallbacks, hours, string(data))
		if err != nil {
			return false, false, err
		}
	}
	err = tx.QueryRowContext(ctx, "SELECT EXISTS("+matches+")", key, "claude-code").Scan(&skip)
	return skip, removed, err
}

func deleteMatchingSessions(ctx context.Context, tx *sql.Tx, query string, hours map[int64]bool, args ...any) (bool, error) {
	var exists bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS("+query+")", args...).Scan(&exists); err != nil || !exists {
		return false, err
	}
	return true, deleteSessions(ctx, tx, " IN ("+query+")", hours, args...)
}
