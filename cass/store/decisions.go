package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/tmc/cc/cass"
	"github.com/tmc/cc/internal/indexredact"
)

// A single entry can answer several questions or update several gates.
// Position preserves their source order even when they share an entry UUID.
const decisionsSchema = `
	CREATE TABLE IF NOT EXISTS session_decisions (
		session_id TEXT NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
		position INTEGER NOT NULL,
		ts TEXT,
		sidechain TEXT NOT NULL,
		entry_uuid TEXT NOT NULL,
		kind TEXT NOT NULL,
		text TEXT NOT NULL,
		options_json TEXT NOT NULL,
		answer TEXT NOT NULL,
		notes TEXT NOT NULL,
		author TEXT NOT NULL,
		PRIMARY KEY (session_id, position)
	);
	CREATE INDEX IF NOT EXISTS idx_session_decisions_time
		ON session_decisions(ts DESC, session_id, position);
`

// Use fixed precision in UTC so that lexical comparisons preserve time order.
const decisionTimeLayout = "2006-01-02T15:04:05.000000000Z"

func writeSessionDecisions(ctx context.Context, tx *sql.Tx, id string, decisions []cass.Decision) error {
	if _, err := tx.ExecContext(ctx, "DELETE FROM session_decisions WHERE session_id = ?", id); err != nil {
		return fmt.Errorf("clear decisions for %s: %w", id, err)
	}
	for i, d := range decisions {
		var ts sql.NullString
		if !d.Time.IsZero() {
			ts = sql.NullString{String: d.Time.UTC().Format(decisionTimeLayout), Valid: true}
		}
		options, err := json.Marshal(d.Options)
		if err != nil {
			return fmt.Errorf("encode decision options: %w", err)
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO session_decisions
			(session_id, position, ts, sidechain, entry_uuid, kind, text, options_json, answer, notes, author)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			id, i, ts, d.Sidechain, d.EntryUUID, d.Kind, d.Text, string(options), d.Answer, d.Notes, d.Author)
		if err != nil {
			return fmt.Errorf("insert decision for %s: %w", id, err)
		}
	}
	return nil
}

// Decisions returns matching decisions newest first. Equal times are ordered
// by session ID, then by their position within the session.
func (s *DB) Decisions(ctx context.Context, q cass.DecisionQuery) ([]cass.Decision, error) {
	var where []string
	var args []any
	if q.Repo != "" {
		cond, values := pathFilter("s.git_common_dir", q.Repo, false)
		where = append(where, cond)
		args = append(args, values...)
	}
	if q.SessionID != "" {
		where = append(where, "d.session_id = ?")
		args = append(args, q.SessionID)
	}
	if !q.Since.IsZero() {
		where = append(where, "d.ts >= ?")
		args = append(args, q.Since.UTC().Format(decisionTimeLayout))
	}
	if !q.Until.IsZero() {
		where = append(where, "d.ts < ?")
		args = append(args, q.Until.UTC().Format(decisionTimeLayout))
	}
	query := `SELECT d.session_id, s.git_common_dir, d.ts, d.sidechain, d.entry_uuid, d.kind, d.text,
		d.options_json, d.answer, d.notes, d.author
		FROM session_decisions d JOIN sessions s ON d.session_id = s.id`
	if len(where) != 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	query += " ORDER BY d.ts DESC, d.session_id, d.position"
	if q.Limit > 0 || q.Offset > 0 {
		limit := q.Limit
		if limit <= 0 {
			limit = -1 // SQLite's unbounded LIMIT with OFFSET.
		}
		query += " LIMIT ? OFFSET ?"
		args = append(args, limit, max(0, q.Offset))
	}

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query decisions: %w", err)
	}
	defer rows.Close()
	var result []cass.Decision
	for rows.Next() {
		var d cass.Decision
		var ts sql.NullString
		var options string
		if err := rows.Scan(&d.SessionID, &d.Repo, &ts, &d.Sidechain, &d.EntryUUID, &d.Kind, &d.Text,
			&options, &d.Answer, &d.Notes, &d.Author); err != nil {
			return nil, err
		}
		if ts.Valid {
			d.Time, err = time.Parse(decisionTimeLayout, ts.String)
			if err != nil {
				return nil, fmt.Errorf("decode decision time: %w", err)
			}
		}
		if err := json.Unmarshal([]byte(options), &d.Options); err != nil {
			return nil, fmt.Errorf("decode decision options: %w", err)
		}
		d.Repo = expandIndexPath(d.Repo)
		result = append(result, d)
	}
	return result, rows.Err()
}

// HasDecisionSource reports whether a decision in sessionID refers to this
// exact sidechain and entry. An empty entry UUID matches only a row whose
// source supplied no UUID. A redacted locator cannot identify a file.
func (s *DB) HasDecisionSource(ctx context.Context, sessionID, sidechain, entryUUID string) (bool, error) {
	if sidechain == "" || strings.HasPrefix(sidechain, indexredact.SourceKeyPrefix) {
		return false, nil
	}
	var found bool
	err := s.db.QueryRowContext(ctx, `SELECT EXISTS(
		SELECT 1 FROM session_decisions WHERE session_id = ? AND sidechain = ? AND entry_uuid = ?)`,
		sessionID, sidechain, entryUUID).Scan(&found)
	if err != nil {
		return false, fmt.Errorf("look up decision source: %w", err)
	}
	return found, nil
}
