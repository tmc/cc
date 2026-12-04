package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/tmc/cc/cass"
	"github.com/tmc/cc/ccfriction"
	"github.com/tmc/cc/ccredact"
)

// A friction_sessions row distinguishes measured zero from an old index or a
// collector without an extractor. Keeping it off sessions lets refresh avoid
// firing the trigger that rebuilds the session's full-text index.
const frictionSchema = `
	CREATE TABLE IF NOT EXISTS friction_sessions (
		session_id TEXT PRIMARY KEY
	);
	CREATE TABLE IF NOT EXISTS friction_events (
		session_id TEXT NOT NULL,
		seq INTEGER NOT NULL,
		kind TEXT NOT NULL,
		tool TEXT NOT NULL,
		tool_use_id TEXT NOT NULL,
		entry_uuid TEXT NOT NULL,
		native_session_id TEXT NOT NULL,
		agent TEXT NOT NULL,
		agent_id TEXT NOT NULL,
		ts TEXT NOT NULL,
		sidechain BOOLEAN NOT NULL,
		source TEXT NOT NULL,
		trigger_name TEXT NOT NULL,
		pre_tokens BIGINT NOT NULL,
		exit_code INTEGER,
		PRIMARY KEY (session_id, seq)
	);
`

func deleteFriction(ctx context.Context, tx *sql.Tx, predicate string, args ...any) error {
	for _, table := range []string{"friction_events", "friction_sessions"} {
		if _, err := tx.ExecContext(ctx, "DELETE FROM "+table+" WHERE session_id "+predicate, args...); err != nil {
			return fmt.Errorf("clear %s: %w", table, err)
		}
	}
	return nil
}

func writeSessionFriction(ctx context.Context, tx *sql.Tx, id string, events []ccfriction.Event) error {
	if events == nil {
		return deleteFriction(ctx, tx, "= ?", id)
	}
	// DuckDB cannot delete and reinsert the same primary key in one
	// transaction. Replace the common prefix in place and trim its tail.
	if _, err := tx.ExecContext(ctx, "DELETE FROM friction_events WHERE session_id = ? AND seq >= ?", id, len(events)); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO friction_sessions (session_id) VALUES (?) ON CONFLICT DO NOTHING", id); err != nil {
		return fmt.Errorf("mark friction measured for %s: %w", id, err)
	}
	if len(events) == 0 {
		return nil
	}
	insert, err := tx.PrepareContext(ctx, `
		INSERT INTO friction_events
			(session_id, seq, kind, tool, tool_use_id, entry_uuid, native_session_id,
			 agent, agent_id, ts, sidechain, source, trigger_name, pre_tokens, exit_code)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (session_id, seq) DO UPDATE SET
			kind=excluded.kind, tool=excluded.tool, tool_use_id=excluded.tool_use_id,
			entry_uuid=excluded.entry_uuid, native_session_id=excluded.native_session_id,
			agent=excluded.agent, agent_id=excluded.agent_id, ts=excluded.ts,
			sidechain=excluded.sidechain, source=excluded.source,
			trigger_name=excluded.trigger_name, pre_tokens=excluded.pre_tokens, exit_code=excluded.exit_code`)
	if err != nil {
		return err
	}
	defer insert.Close()
	for i, e := range events {
		_, err := insert.ExecContext(ctx, id, i, e.Kind, e.Tool, e.ToolUseID, e.EntryUUID, e.SessionID,
			e.Agent, e.AgentID, e.Time.UTC().Format(time.RFC3339Nano), e.IsSidechain, e.Source, e.Trigger, e.PreTokens, e.ExitCode)
		if err != nil {
			return fmt.Errorf("index friction event %s/%d: %w", id, i, err)
		}
	}
	return nil
}

// Friction visits measured sessions in ID order, or one exact session ID.
// It holds a single read snapshot for the duration of the iteration.
func (s *DB) Friction(ctx context.Context, sessionID string, visit func(cass.FrictionSession) error) error {
	return readFriction(ctx, s.db, sessionID, visit)
}

func readFriction(ctx context.Context, db *sql.DB, sessionID string, visit func(cass.FrictionSession) error) error {
	q := `SELECT s.id, s.agent, s.workspace, s.git_common_dir, s.started_at,
		e.seq, COALESCE(e.kind, ''), COALESCE(e.tool, ''), COALESCE(e.tool_use_id, ''),
		COALESCE(e.entry_uuid, ''), COALESCE(e.native_session_id, ''), COALESCE(e.agent, ''),
		COALESCE(e.agent_id, ''), COALESCE(e.ts, ''), COALESCE(e.sidechain, false),
		COALESCE(e.source, ''), COALESCE(e.trigger_name, ''), COALESCE(e.pre_tokens, 0), e.exit_code
		FROM friction_sessions f JOIN sessions s ON s.id = f.session_id
		LEFT JOIN friction_events e ON e.session_id = f.session_id`
	var args []any
	if sessionID != "" {
		q += " WHERE f.session_id = ?"
		args = append(args, sessionID)
	}
	rows, err := db.QueryContext(ctx, q+" ORDER BY f.session_id, e.seq", args...)
	if err != nil {
		return fmt.Errorf("query friction: %w", err)
	}
	defer rows.Close()

	var sess *cass.FrictionSession
	for rows.Next() {
		var data cass.FrictionSession
		var started int64
		var e ccfriction.Event
		var ts string
		var seq, exit sql.NullInt64
		if err := rows.Scan(&data.SessionID, &data.Agent, &data.Workspace, &data.GitCommonDir, &started,
			&seq, &e.Kind, &e.Tool, &e.ToolUseID, &e.EntryUUID, &e.SessionID, &e.Agent,
			&e.AgentID, &ts, &e.IsSidechain, &e.Source, &e.Trigger, &e.PreTokens, &exit); err != nil {
			return err
		}
		if sess == nil || sess.SessionID != data.SessionID {
			if sess != nil {
				if err := visit(*sess); err != nil {
					return err
				}
			}
			data.StartedAt = time.Unix(started, 0).UTC()
			data.Workspace = expandIndexPath(data.Workspace)
			data.GitCommonDir = expandIndexPath(data.GitCommonDir)
			sess = &data
		}
		if !seq.Valid {
			continue // measured session with no events
		}
		e.Time, err = time.Parse(time.RFC3339Nano, ts)
		if err != nil {
			return err
		}
		if exit.Valid {
			code := int(exit.Int64)
			e.ExitCode = &code
		}
		sess.Events = append(sess.Events, e)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if sess != nil {
		return visit(*sess)
	}
	return nil
}

// RefreshFriction rereads indexed sources with load and replaces their
// friction events. Returning a nil slice skips a session. Each replacement
// is atomic. A failed load leaves the session's previous events intact.
// The count includes only committed replacements.
func (s *DB) RefreshFriction(ctx context.Context, load func(ctx context.Context, id, agent, path string) ([]ccfriction.Event, error)) (int, error) {
	return refreshFriction(ctx, s.db, s.redactor, load)
}

func refreshFriction(ctx context.Context, db *sql.DB, redactor *ccredact.Redactor, load func(ctx context.Context, id, agent, path string) ([]ccfriction.Event, error)) (int, error) {
	rows, err := db.QueryContext(ctx, "SELECT id FROM sessions WHERE source_path <> '' ORDER BY id")
	if err != nil {
		return 0, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	var n int
	var errs []error
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return n, errors.Join(append(errs, err)...)
		}
		updated, err := refreshSessionFriction(ctx, db, redactor, id, load)
		if err != nil {
			errs = append(errs, fmt.Errorf("refresh friction for %s: %w", id, err))
		} else if updated {
			n++
		}
	}
	return n, errors.Join(errs...)
}

func refreshSessionFriction(ctx context.Context, db *sql.DB, redactor *ccredact.Redactor, id string, load func(ctx context.Context, id, agent, path string) ([]ccfriction.Event, error)) (bool, error) {
	// Read the source identity in the same transaction as its replacement.
	// A concurrent reindex or deletion cannot resurrect stale events.
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var agent, path string
	err = tx.QueryRowContext(ctx, "SELECT agent, source_path FROM sessions WHERE id = ?", id).Scan(&agent, &path)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	path = sourceFilename(path)
	if path == "" {
		return false, errors.New("source filename was redacted")
	}
	events, err := load(ctx, id, agent, path)
	if err != nil || events == nil {
		return false, err
	}
	redacted := redactSession(redactor, cass.Session{Friction: events})
	if err := writeSessionFriction(ctx, tx, id, redacted.Friction); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}
