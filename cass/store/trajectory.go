package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"github.com/tmc/cc/cass/trajectory"
)

// Each distinct item is stored once. trajectory_refs lists, per call and
// side (0 input, 1 output), the items in order. The full-text index is
// contentless: its rowids are item ids, and items are never deleted.
const trajectorySchema = `
	CREATE TABLE IF NOT EXISTS trajectory_items (
		id INTEGER PRIMARY KEY,
		hash TEXT NOT NULL UNIQUE,
		kind TEXT NOT NULL,
		body BLOB NOT NULL
	);
	CREATE VIRTUAL TABLE IF NOT EXISTS trajectory_items_fts USING fts5(
		text, content='', tokenize="porter unicode61"
	);
	CREATE TABLE IF NOT EXISTS trajectory_calls (
		num INTEGER PRIMARY KEY,
		id TEXT NOT NULL UNIQUE,
		api_request_id TEXT NOT NULL DEFAULT '',
		session_id TEXT NOT NULL DEFAULT '',
		request_id TEXT NOT NULL DEFAULT '',
		time_ms INTEGER NOT NULL DEFAULT 0,
		model TEXT NOT NULL DEFAULT '',
		purpose TEXT NOT NULL DEFAULT '',
		request_bytes INTEGER NOT NULL DEFAULT 0,
		response_bytes INTEGER NOT NULL DEFAULT 0
	);
	CREATE INDEX IF NOT EXISTS idx_trajectory_calls_session ON trajectory_calls(session_id, time_ms);
	CREATE INDEX IF NOT EXISTS idx_trajectory_calls_apireq ON trajectory_calls(api_request_id);
	CREATE TABLE IF NOT EXISTS trajectory_refs (
		call_num INTEGER NOT NULL,
		side INTEGER NOT NULL,
		seq INTEGER NOT NULL,
		item_id INTEGER NOT NULL,
		path TEXT NOT NULL,
 kind TEXT NOT NULL,
		role TEXT NOT NULL DEFAULT '',
		cache TEXT NOT NULL DEFAULT '',
		PRIMARY KEY (call_num, side, seq)
	) WITHOUT ROWID;
	CREATE INDEX IF NOT EXISTS idx_trajectory_refs_item ON trajectory_refs(item_id);
`

// Early indexes recorded only the first use of a body. In particular,
// the same text can occur in both system and message positions.
func migrateTrajectoryRefs(db *sql.DB) error {
	var exists bool
	const query = "SELECT EXISTS(SELECT 1 FROM pragma_table_info('trajectory_refs') WHERE name = 'kind')"
	if err := db.QueryRow(query).Scan(&exists); err != nil || exists {
		return err
	}
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.Exec(`ALTER TABLE trajectory_refs ADD COLUMN kind TEXT NOT NULL DEFAULT '';
 UPDATE trajectory_refs SET kind = CASE
 WHEN path = 'system' OR path GLOB 'system/*' THEN 'system'
 WHEN path GLOB 'tools/*' THEN 'tool_def'
 WHEN path GLOB 'messages/*/content' THEN 'message'
 WHEN path = '' OR path GLOB 'events/*' THEN 'other'
 ELSE (SELECT kind FROM trajectory_items WHERE id = trajectory_refs.item_id)
 END`)
	if err != nil {
		return err
	}
	return tx.Commit()
}

// SaveTrajectoryCalls stores calls and the items they refer to. A call
// whose ID is already stored is left unchanged, so importing the same
// capture twice changes nothing. With redaction on, items are redacted
// before they are hashed and stored, and the calls refer to the redacted
// items.
func (s *DB) SaveTrajectoryCalls(ctx context.Context, calls []trajectory.Call, items []trajectory.Item) error {
	byHash := make(map[string]trajectory.Item, len(items))
	for _, it := range items {
		byHash[it.Hash] = it
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()

	ids := make(map[string]int64) // original hash -> stored item id
	itemID := func(h string) (int64, error) {
		if id, ok := ids[h]; ok {
			return id, nil
		}
		it, ok := byHash[h]
		if !ok {
			return 0, fmt.Errorf("missing item %s", h)
		}
		it, err := s.redactItem(it)
		if err != nil {
			return 0, err
		}
		res, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO trajectory_items (hash, kind, body) VALUES (?, ?, ?)`,
			it.Hash, string(it.Kind), it.Body)
		if err != nil {
			return 0, fmt.Errorf("insert item: %w", err)
		}
		var id int64
		if n, _ := res.RowsAffected(); n == 1 {
			id, err = res.LastInsertId()
			if err != nil {
				return 0, err
			}
			if text := trajectory.Text(it.Body); text != "" {
				if _, err := tx.ExecContext(ctx, `INSERT INTO trajectory_items_fts (rowid, text) VALUES (?, ?)`, id, text); err != nil {
					return 0, fmt.Errorf("index item: %w", err)
				}
			}
		} else if err := tx.QueryRowContext(ctx, `SELECT id FROM trajectory_items WHERE hash = ?`, it.Hash).Scan(&id); err != nil {
			return 0, fmt.Errorf("find item: %w", err)
		}
		ids[h] = id
		return id, nil
	}

	for _, c := range calls {
		res, err := tx.ExecContext(ctx, `
			INSERT OR IGNORE INTO trajectory_calls (id, api_request_id, session_id, request_id, time_ms, model, purpose, request_bytes, response_bytes)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			c.ID, c.APIRequestID, c.SessionID, c.RequestID, c.Time.UnixMilli(), c.Model, c.Purpose, c.RequestBytes, c.ResponseBytes)
		if err != nil {
			return fmt.Errorf("insert call %s: %w", c.ID, err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			continue
		}
		num, err := res.LastInsertId()
		if err != nil {
			return err
		}
		for side, refs := range [][]trajectory.Ref{c.Input, c.Output} {
			for seq, r := range refs {
				id, err := itemID(r.Hash)
				if err != nil {
					return fmt.Errorf("call %s: %w", c.ID, err)
				}
				if _, err := tx.ExecContext(ctx, `
					INSERT INTO trajectory_refs (call_num, side, seq, item_id, path, kind, role, cache) VALUES (?, ?, ?, ?, ?, ?, ?, ?)`,
					num, side, seq, id, r.Path, r.Kind, r.Role, string(r.Cache)); err != nil {
					return fmt.Errorf("insert ref: %w", err)
				}
			}
		}
	}
	return tx.Commit()
}

// redactItem applies the index redactor to an item's string values and
// recomputes its canonical form and hash when anything changed.
func (s *DB) redactItem(it trajectory.Item) (trajectory.Item, error) {
	if s.redactor == nil {
		return it, nil
	}
	out, counts := s.redactor.JSON(it.Body)
	if len(counts) == 0 {
		return it, nil
	}
	r, err := trajectory.NewItem(it.Kind, out)
	if err != nil {
		return trajectory.Item{}, fmt.Errorf("redact item: %w", err)
	}
	return r, nil
}

const trajectoryCallCols = `c.num, c.id, c.api_request_id, c.session_id, c.request_id, c.time_ms, c.model, c.purpose, c.request_bytes, c.response_bytes`

// TrajectoryCalls returns the calls recorded for a session, oldest first,
// without their reference lists. The session may be a Claude session ID or
// a cass session ID mapped to one.
func (s *DB) TrajectoryCalls(ctx context.Context, sessionID string) ([]trajectory.Call, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT `+trajectoryCallCols+` FROM trajectory_calls c
		WHERE c.session_id = ?
			OR c.session_id IN (SELECT claude_session FROM session_mapping WHERE cass_session = ? AND claude_session <> '')
		ORDER BY c.time_ms, c.num`, sessionID, sessionID)
	if err != nil {
		return nil, fmt.Errorf("query trajectory calls: %w", err)
	}
	defer rows.Close()
	var calls []trajectory.Call
	for rows.Next() {
		c, _, err := scanTrajectoryCall(rows)
		if err != nil {
			return nil, err
		}
		calls = append(calls, c)
	}
	return calls, rows.Err()
}

func scanTrajectoryCall(row interface{ Scan(...any) error }) (trajectory.Call, int64, error) {
	var c trajectory.Call
	var num, ms int64
	if err := row.Scan(&num, &c.ID, &c.APIRequestID, &c.SessionID, &c.RequestID, &ms, &c.Model, &c.Purpose, &c.RequestBytes, &c.ResponseBytes); err != nil {
		return c, 0, fmt.Errorf("scan trajectory call: %w", err)
	}
	c.Time = time.UnixMilli(ms)
	return c, num, nil
}

// TrajectoryCall returns a call with its input and output references.
func (s *DB) TrajectoryCall(ctx context.Context, id string) (trajectory.Call, error) {
	c, num, err := scanTrajectoryCall(s.db.QueryRowContext(ctx,
		`SELECT `+trajectoryCallCols+` FROM trajectory_calls c WHERE c.id = ?`, id))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return c, fmt.Errorf("trajectory call %s: not found", id)
		}
		return c, err
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT r.side, i.hash, r.kind, r.path, r.role, r.cache
		FROM trajectory_refs r JOIN trajectory_items i ON i.id = r.item_id
		WHERE r.call_num = ? ORDER BY r.side, r.seq`, num)
	if err != nil {
		return c, fmt.Errorf("query trajectory refs: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var side int
		var r trajectory.Ref
		var kind, cache string
		if err := rows.Scan(&side, &r.Hash, &kind, &r.Path, &r.Role, &cache); err != nil {
			return c, fmt.Errorf("scan trajectory ref: %w", err)
		}
		r.Kind = trajectory.Kind(kind)
		if cache != "" {
			r.Cache = []byte(cache)
		}
		if side == 0 {
			c.Input = append(c.Input, r)
		} else {
			c.Output = append(c.Output, r)
		}
	}
	return c, rows.Err()
}

// TrajectoryItems returns the stored bodies of the named items, by hash.
func (s *DB) TrajectoryItems(ctx context.Context, hashes []string) (map[string][]byte, error) {
	out := make(map[string][]byte, len(hashes))
	stmt, err := s.db.PrepareContext(ctx, `SELECT body FROM trajectory_items WHERE hash = ?`)
	if err != nil {
		return nil, fmt.Errorf("prepare trajectory items: %w", err)
	}
	defer stmt.Close()
	for _, h := range hashes {
		if _, ok := out[h]; ok {
			continue
		}
		var body []byte
		if err := stmt.QueryRowContext(ctx, h).Scan(&body); err != nil {
			return nil, fmt.Errorf("trajectory item %s: %w", h, err)
		}
		out[h] = body
	}
	return out, nil
}

// SearchTrajectoryItems returns up to limit items whose text matches an
// FTS5 query, best match first.
func (s *DB) SearchTrajectoryItems(ctx context.Context, query string, limit int) ([]trajectory.Item, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT i.hash, i.kind, i.body FROM trajectory_items_fts f JOIN trajectory_items i ON i.id = f.rowid
		WHERE trajectory_items_fts MATCH ? ORDER BY f.rank LIMIT ?`, query, limit)
	if err != nil {
		return nil, fmt.Errorf("search trajectory items: %w", err)
	}
	defer rows.Close()
	var items []trajectory.Item
	for rows.Next() {
		var it trajectory.Item
		var kind string
		if err := rows.Scan(&it.Hash, &kind, &it.Body); err != nil {
			return nil, fmt.Errorf("scan trajectory item: %w", err)
		}
		it.Kind = trajectory.Kind(kind)
		items = append(items, it)
	}
	return items, rows.Err()
}

// TrajectoryStats reports the size of the trajectory store.
type TrajectoryStats struct {
	Calls        int
	Refs         int
	Items        int
	ItemBytes    int64 // stored item bodies
	RequestBytes int64 // captured request bodies of the stored calls
}

// TrajectoryStats returns counts and byte totals for the trajectory tables.
func (s *DB) TrajectoryStats(ctx context.Context) (TrajectoryStats, error) {
	var st TrajectoryStats
	err := s.db.QueryRowContext(ctx, `
		SELECT (SELECT count(*) FROM trajectory_calls),
			(SELECT count(*) FROM trajectory_refs),
			(SELECT count(*) FROM trajectory_items),
			(SELECT coalesce(sum(length(body)), 0) FROM trajectory_items),
			(SELECT coalesce(sum(request_bytes), 0) FROM trajectory_calls)`).
		Scan(&st.Calls, &st.Refs, &st.Items, &st.ItemBytes, &st.RequestBytes)
	if err != nil {
		return st, fmt.Errorf("trajectory stats: %w", err)
	}
	return st, nil
}
