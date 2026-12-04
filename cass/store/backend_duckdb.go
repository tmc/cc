//go:build duckdb

// DuckDB backend for cass session search.
//
// Build with: go build -tags duckdb ./...
// Requires CGO and the go-duckdb library:
//   go get github.com/marcboeker/go-duckdb
//
// DuckDB advantages over SQLite FTS5:
//   - Columnar storage compresses repeated text 5-10x better than row storage.
//   - The built-in FTS extension uses a separate inverted index with variable-
//     length integer encoding; no ~100x posting-list inflation.
//   - Appveyor benchmarks on 27 MB conversation text show DuckDB at ~80-120 MB
//     total vs SQLite at 8 GB (even with 32 KB FTS cap).
//
// Trade-offs:
//   - CGO required (no pure-Go path).
//   - DuckDB is OLAP-optimised; write latency is higher for small transactions.
//   - No snippet()/highlight() equivalent out of the box; we reconstruct from
//     the stored content column.

package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/tmc/cc/cass"
	"github.com/tmc/cc/ccredact"
	"github.com/tmc/cc/internal/indexredact"

	// go-duckdb registers as "duckdb" driver.
	_ "github.com/marcboeker/go-duckdb"
)

// duckBackend implements Backend using DuckDB + the FTS extension.
type duckBackend struct {
	db          *sql.DB
	file        *duckFile
	ftsPath     string
	redactor    *ccredact.Redactor
	maxFTSBytes int
}

func openDuckDB(cfg BackendConfig, r *ccredact.Redactor) (frictionBackend, error) {
	path := cfg.Path
	if path == "" {
		path = ":memory:"
	}
	file, err := openDuckFile(path)
	if err != nil {
		return nil, err
	}
	if file != nil {
		path = file.dsn
	}
	db, err := sql.Open("duckdb", path)
	if err != nil {
		file.Close()
		return nil, fmt.Errorf("open duckdb: %w", err)
	}

	b := &duckBackend{db: db, file: file, redactor: r, maxFTSBytes: cfg.MaxFTSBytes}
	stmts := []string{"INSTALL fts", "LOAD fts"}
	if file != nil {
		if err := checkDuckSpill(context.Background(), db, file.path); err != nil {
			b.Close()
			return nil, err
		}
	} else {
		// DuckDB can otherwise spill an in-memory index into the working directory.
		stmts = append([]string{"SET temp_directory = ''"}, stmts...)
	}
	for _, stmt := range stmts {
		if _, err := db.Exec(stmt); err != nil {
			b.Close()
			return nil, fmt.Errorf("exec %q: %w", stmt, err)
		}
	}

	if file != nil {
		// Reopen a replacement with the same extension, even if HOME changed.
		err := db.QueryRow("SELECT install_path FROM duckdb_extensions() WHERE extension_name = 'fts'").Scan(&b.ftsPath)
		if err != nil {
			b.Close()
			return nil, fmt.Errorf("locate duckdb fts extension: %w", err)
		}
	}
	if err := b.migrate(); err != nil {
		b.Close()
		return nil, fmt.Errorf("duckdb migrate: %w", err)
	}
	return b, nil
}

func (b *duckBackend) migrate() error {
	schema := `
		CREATE TABLE IF NOT EXISTS sessions (
			id VARCHAR PRIMARY KEY,
			agent VARCHAR NOT NULL DEFAULT '',
			title VARCHAR NOT NULL DEFAULT '',
			workspace VARCHAR NOT NULL DEFAULT '',
			source_path VARCHAR NOT NULL DEFAULT '',
			started_at BIGINT NOT NULL DEFAULT 0,
			ended_at BIGINT NOT NULL DEFAULT 0,
			content VARCHAR NOT NULL DEFAULT '',
			indexed_at BIGINT NOT NULL DEFAULT 0,
			tool_calls INTEGER NOT NULL DEFAULT 0,
			input_tokens INTEGER NOT NULL DEFAULT 0,
			output_tokens INTEGER NOT NULL DEFAULT 0,
			files_edited INTEGER NOT NULL DEFAULT 0,
			lines_written INTEGER NOT NULL DEFAULT 0,
			turns INTEGER NOT NULL DEFAULT 0,
			duration_secs INTEGER NOT NULL DEFAULT 0,
			sparkline VARCHAR NOT NULL DEFAULT '',
			stats_json VARCHAR NOT NULL DEFAULT '{}',
			team_name VARCHAR NOT NULL DEFAULT '',
			agent_name VARCHAR NOT NULL DEFAULT '',
			is_team_lead BOOLEAN NOT NULL DEFAULT false,
			goal_count INTEGER NOT NULL DEFAULT 0,
			active_goal_count INTEGER NOT NULL DEFAULT 0,
			completed_goal_count INTEGER NOT NULL DEFAULT 0,
			goals_json VARCHAR NOT NULL DEFAULT '[]',
			skill_count INTEGER NOT NULL DEFAULT 0,
			selected_skill_count INTEGER NOT NULL DEFAULT 0,
			loaded_skill_count INTEGER NOT NULL DEFAULT 0,
			skills_json VARCHAR NOT NULL DEFAULT '[]'
		);
		ALTER TABLE sessions ADD COLUMN IF NOT EXISTS git_common_dir VARCHAR DEFAULT '';
		ALTER TABLE sessions ADD COLUMN IF NOT EXISTS source_key VARCHAR DEFAULT '';
	` + frictionSchema
	if _, err := b.db.Exec(schema); err != nil {
		return fmt.Errorf("create table: %w", err)
	}

	_, err := b.db.Exec(`PRAGMA create_fts_index('sessions', 'id', 'title', 'content', 'agent')`)
	if err != nil && !strings.Contains(err.Error(), "already exists") {
		return fmt.Errorf("create fts index: %w", err)
	}
	return nil
}

func (b *duckBackend) BatchIndex(ctx context.Context, sessions []cass.Session) error {
	if len(sessions) == 0 {
		return nil
	}
	clean := prepareIndexBatch(b.redactor, sessions)
	tx, err := b.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()

	stmt, err := tx.PrepareContext(ctx, `
		INSERT OR REPLACE INTO sessions (
			id, agent, title, workspace, source_path, source_key, git_common_dir,
			started_at, ended_at, content, indexed_at,
			tool_calls, input_tokens, output_tokens,
			files_edited, lines_written, turns, duration_secs,
			sparkline, stats_json, team_name, agent_name, is_team_lead,
			goal_count, active_goal_count, completed_goal_count, goals_json,
			skill_count, selected_skill_count, loaded_skill_count, skills_json
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`)
	if err != nil {
		return fmt.Errorf("prepare: %w", err)
	}
	defer stmt.Close()

	// An upsert in this DuckDB version can silently lose a key that the
	// same transaction deleted. Write only the last copy of each session.
	last := make(map[string]int, len(sessions))
	for i, sess := range sessions {
		last[sess.ID] = i
	}
	now := time.Now().Unix()
	var replaced bool
	for i, sess := range clean {
		if last[sess.ID] != i {
			continue
		}
		if err := checkReplacement(ctx, tx, sess.ID, &replaced); err != nil {
			return err
		}
		sess.Goals = normalizeGoals(sess.Goals)
		content := buildContentCapped(sess, b.maxFTSBytes)
		statsJSON, _ := json.Marshal(sess.Stats)
		goalsJSON, _ := json.Marshal(sess.Goals)
		skillsJSON, _ := json.Marshal(sess.Skills)
		goalCount, activeGoalCount, completedGoalCount := goalCounts(sess.Goals)
		skillCount, selectedSkillCount, loadedSkillCount := skillCounts(sess.Skills)
		if _, err := stmt.ExecContext(ctx,
			sess.ID, sess.Agent, sess.Title, sess.Workspace, sess.SourcePath, indexredact.SourceKey(sessions[i].SourcePath), sess.GitCommonDir,
			sess.StartedAt.Unix(), sess.EndedAt.Unix(), content, now,
			sess.Stats.ToolCalls, sess.Stats.InputTokens, sess.Stats.OutputTokensSnapshot,
			sess.Stats.FilesEdited, sess.Stats.LinesWritten, sess.Stats.Turns, sess.Stats.DurationSecs,
			sess.Stats.Sparkline, string(statsJSON),
			sess.TeamName, sess.AgentName, sess.IsTeamLead,
			goalCount, activeGoalCount, completedGoalCount, string(goalsJSON),
			skillCount, selectedSkillCount, loadedSkillCount, string(skillsJSON),
		); err != nil {
			return fmt.Errorf("insert %s: %w", sess.ID, err)
		}
		if err := writeSessionFriction(ctx, tx, sess.ID, sess.Friction); err != nil {
			return err
		}
	}
	return b.commitSessions(ctx, tx, replaced)
}

func (b *duckBackend) Delete(ctx context.Context, filter cass.DeleteFilter) error {
	tx, err := b.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin delete: %w", err)
	}
	defer tx.Rollback()

	ids, args := deleteSessionIDs(filter)
	if err := forgetSessionEntries(ctx, tx, "id"+ids, args...); err != nil {
		return err
	}
	if err := deleteFriction(ctx, tx, ids, args...); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM sessions WHERE id"+ids, args...); err != nil {
		return fmt.Errorf("delete sessions: %w", err)
	}
	return b.commitSessions(ctx, tx, true)
}

func (b *duckBackend) commitSessions(ctx context.Context, tx *sql.Tx, erase bool) error {
	if erase && b.file != nil {
		if err := checkDuckSpill(ctx, b.db, b.file.path); err != nil {
			return err
		}
	}
	// The DuckDB FTS tables are snapshots. Replace them along with the
	// session rows so readers cannot see stale terms after commit.
	if _, err := tx.ExecContext(ctx, `PRAGMA create_fts_index('sessions', 'id', 'title', 'content', 'agent', overwrite=1)`); err != nil {
		return fmt.Errorf("refresh fts index: %w", err)
	}
	if err := tx.Commit(); err != nil || !erase || b.file == nil {
		return err
	}
	// Retire the old WAL before publishing a database with a new block layout.
	if _, err := b.db.ExecContext(ctx, "CHECKPOINT"); err != nil {
		return fmt.Errorf("checkpoint duckdb: %w", err)
	}
	return b.rewrite(ctx)
}

func (b *duckBackend) Search(ctx context.Context, req cass.SearchRequest) (*cass.SearchResult, error) {
	if req.Limit <= 0 {
		req.Limit = 20
	}

	var where []string
	var args []any

	if req.Query != "" {
		// DuckDB FTS uses match_bm25() which returns a relevance score.
		// We filter to non-NULL rows (no match → NULL).
		where = append(where, "fts_main_sessions.match_bm25(id, ?) IS NOT NULL")
		args = append(args, req.Query)
	}
	if req.Filters.Agent != "" {
		where = append(where, agentFilter("agent"))
		args = append(args, agentFilterArgs(req.Filters.Agent)...)
	}
	if !req.Filters.After.IsZero() {
		where = append(where, "started_at >= ?")
		args = append(args, req.Filters.After.Unix())
	}
	if !req.Filters.Before.IsZero() {
		where = append(where, "started_at <= ?")
		args = append(args, req.Filters.Before.Unix())
	}
	if req.Filters.Workspace != "" {
		cond, params := pathFilter("workspace", req.Filters.Workspace, true)
		where = append(where, cond)
		args = append(args, params...)
	}
	if req.Filters.Team != "" {
		where = append(where, "team_name = ?")
		args = append(args, req.Filters.Team)
	}
	if req.Filters.GoalStatus != "" {
		where = append(where, "goals_json LIKE ?")
		args = append(args, `%"effective_status":"`+req.Filters.GoalStatus+`"%`)
	}
	if req.Filters.Skill != "" {
		where = append(where, "skills_json LIKE ?")
		args = append(args, "%"+req.Filters.Skill+"%")
	}

	whereClause := ""
	if len(where) > 0 {
		whereClause = "WHERE " + strings.Join(where, " AND ")
	}

	sort := req.Sort
	if sort == "" {
		if req.Query != "" {
			sort = cass.SortRelevance
		} else {
			sort = cass.SortRecent
		}
	}
	var orderClause string
	switch sort {
	case cass.SortRelevance:
		if req.Query != "" {
			orderClause = "ORDER BY score DESC"
		} else {
			orderClause = "ORDER BY ended_at DESC"
		}
	case cass.SortStarted:
		orderClause = "ORDER BY started_at DESC"
	case cass.SortOldest:
		orderClause = "ORDER BY started_at ASC"
	default:
		orderClause = "ORDER BY ended_at DESC"
	}

	query := fmt.Sprintf(`
		SELECT id, agent, title,
			substr(content, 1, ?) as snip,
			COALESCE(fts_main_sessions.match_bm25(id, ?), 0.0) as score,
			workspace, source_path, started_at, ended_at,
			tool_calls, turns, input_tokens, output_tokens,
			files_edited, lines_written, duration_secs,
			sparkline, stats_json, team_name, agent_name, is_team_lead,
			goals_json, goal_count, active_goal_count, completed_goal_count,
			skills_json, skill_count, selected_skill_count, loaded_skill_count
		FROM sessions
		%s %s LIMIT ? OFFSET ?`,
		whereClause, orderClause)

	// Prepend the snippet width and the COALESCE query parameter.
	qargs := append([]any{snippetTokens(req.SnippetTokens) * snippetPreviewBytes, req.Query}, args...)
	qargs = append(qargs, req.Limit, req.Offset)

	rows, err := b.db.QueryContext(ctx, query, qargs...)
	if err != nil {
		return nil, fmt.Errorf("search: %w", err)
	}
	defer rows.Close()

	var hits []cass.Hit
	for rows.Next() {
		var h cass.Hit
		var startedUnix, endedUnix int64
		var statsJSON, goalsJSON, skillsJSON string
		var isTeamLead bool
		if err := rows.Scan(
			&h.SessionID, &h.Agent, &h.Title, &h.Snippet, &h.Score,
			&h.Workspace, &h.SourcePath, &startedUnix, &endedUnix,
			&h.ToolCalls, &h.Turns, &h.InputTokens, &h.OutputTokens,
			&h.FilesEdited, &h.LinesWritten, &h.DurationSecs,
			&h.Sparkline, &statsJSON, &h.TeamName, &h.AgentName, &isTeamLead,
			&goalsJSON, &h.GoalCount, &h.ActiveGoalCount, &h.CompletedGoalCount,
			&skillsJSON, &h.SkillCount, &h.SelectedSkillCount, &h.LoadedSkillCount,
		); err != nil {
			return nil, fmt.Errorf("scan: %w", err)
		}
		expandHitPaths(&h)
		if startedUnix > 0 {
			h.StartedAt = time.Unix(startedUnix, 0).Format(time.RFC3339)
		}
		if endedUnix > 0 {
			h.EndedAt = time.Unix(endedUnix, 0).Format(time.RFC3339)
		}
		h.IsTeamLead = isTeamLead
		if statsJSON != "" {
			applyHitStats(&h, statsJSON)
		}
		if goalsJSON != "" {
			_ = json.Unmarshal([]byte(goalsJSON), &h.Goals)
			h.Goals = normalizeGoals(h.Goals)
		}
		applyHitSkills(&h, skillsJSON)
		hits = append(hits, h)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("rows: %w", err)
	}

	// Count total.
	var total int
	countQuery := fmt.Sprintf(`SELECT count(*) FROM sessions %s`, whereClause)
	if err := b.db.QueryRowContext(ctx, countQuery, args...).Scan(&total); err != nil {
		total = len(hits)
	}

	return &cass.SearchResult{Hits: hits, TotalCount: total}, nil
}

func (b *duckBackend) sqlDB() *sql.DB { return b.db }

func (b *duckBackend) SessionCount(ctx context.Context) (int, error) {
	var n int
	err := b.db.QueryRowContext(ctx, `SELECT count(*) FROM sessions`).Scan(&n)
	return n, err
}

func (b *duckBackend) Close() error {
	return errors.Join(b.db.Close(), b.file.Close())
}
