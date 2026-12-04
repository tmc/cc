package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/tmc/cc/cass"
	"github.com/tmc/cc/ccredact"
	"github.com/tmc/cc/internal/indexredact"
)

// sqliteBackend implements Backend using SQLite FTS5.
// It is a thin wrapper around *sql.DB so the same migrate/query logic
// used by DB can be reused for both the default and porter variants.
type sqliteBackend struct {
	redactor    *ccredact.Redactor
	db          *sql.DB
	tokenizer   string // "unicode61" or "porter unicode61"
	maxFTSBytes int
}

func openSQLiteWith(cfg BackendConfig, tokenizer string, r *ccredact.Redactor) (*sqliteBackend, error) {
	path := cfg.Path
	if path == "" {
		path = ":memory:"
	}
	db, err := openSQLiteWriter(path, config{maxOpenConns: 2, journalMode: "WAL", busyTimeout: 5 * time.Second})
	if err != nil {
		return nil, err
	}
	b := &sqliteBackend{redactor: r, db: db, tokenizer: tokenizer, maxFTSBytes: cfg.MaxFTSBytes}
	// maxFTSBytes == 0 means no cap; buildContentCapped handles that correctly.
	if err := b.migrate(); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	return b, nil
}

func (b *sqliteBackend) migrate() error {
	// The FTS table definition varies by tokenizer, so we construct it
	// dynamically. The rest of the schema is identical across SQLite variants.
	ftsCreate := fmt.Sprintf(`
		CREATE VIRTUAL TABLE IF NOT EXISTS session_fts USING fts5(
			title,
			content,
			agent,
			content=sessions,
			content_rowid=rowid,
			tokenize="%s"
		);`, b.tokenizer)

	schema := sessionsSchema + jobsAgentsSchema + frictionSchema + ftsCreate + triggersSchema
	if err := createSQLiteSchema(b.db, schema); err != nil {
		return err
	}
	for _, col := range []string{
		"ALTER TABLE sessions ADD COLUMN source_key TEXT NOT NULL DEFAULT ''",
		"ALTER TABLE sessions ADD COLUMN git_common_dir TEXT NOT NULL DEFAULT ''",
		"ALTER TABLE sessions ADD COLUMN branch TEXT NOT NULL DEFAULT ''",
		"ALTER TABLE sessions ADD COLUMN subagent_run_count INTEGER NOT NULL DEFAULT 0",
		"ALTER TABLE sessions ADD COLUMN goal_count INTEGER NOT NULL DEFAULT 0",
		"ALTER TABLE sessions ADD COLUMN active_goal_count INTEGER NOT NULL DEFAULT 0",
		"ALTER TABLE sessions ADD COLUMN completed_goal_count INTEGER NOT NULL DEFAULT 0",
		"ALTER TABLE sessions ADD COLUMN goals_json TEXT NOT NULL DEFAULT '[]'",
		"ALTER TABLE sessions ADD COLUMN skill_count INTEGER NOT NULL DEFAULT 0",
		"ALTER TABLE sessions ADD COLUMN selected_skill_count INTEGER NOT NULL DEFAULT 0",
		"ALTER TABLE sessions ADD COLUMN loaded_skill_count INTEGER NOT NULL DEFAULT 0",
		"ALTER TABLE sessions ADD COLUMN skills_json TEXT NOT NULL DEFAULT '[]'",
	} {
		b.db.Exec(col)
	}
	return nil
}

func (b *sqliteBackend) BatchIndex(ctx context.Context, sessions []cass.Session) error {
	clean := prepareIndexBatch(b.redactor, sessions)
	tx, err := b.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()

	stmt, err := tx.PrepareContext(ctx, insertSessionSQL)
	if err != nil {
		return fmt.Errorf("prepare: %w", err)
	}
	defer stmt.Close()

	runStmt, err := tx.PrepareContext(ctx, insertSubagentRunSQL)
	if err != nil {
		return fmt.Errorf("prepare subagent_runs: %w", err)
	}
	defer runStmt.Close()

	now := time.Now().Unix()
	var replaced bool
	for i, sess := range clean {
		// Acquire the write lock before reading the old row. Otherwise two
		// writers can take snapshots that cannot both be upgraded to write.
		if _, err := tx.ExecContext(ctx, "DELETE FROM subagent_runs WHERE parent_session_id = ?", sess.ID); err != nil {
			return fmt.Errorf("clear subagent_runs %s: %w", sess.ID, err)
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
			sess.ID, sess.Agent, sess.Title, sess.Workspace, sess.SourcePath, indexredact.SourceKey(sessions[i].SourcePath),
			sess.StartedAt.Unix(), sess.EndedAt.Unix(), content, now,
			sess.Stats.ToolCalls, sess.Stats.InputTokens, sess.Stats.OutputTokensSnapshot,
			sess.Stats.FilesRead, sess.Stats.FilesWritten, sess.Stats.FilesEdited,
			sess.Stats.LinesWritten, sess.Stats.Turns, sess.Stats.DurationSecs,
			sess.Stats.SubagentSpawns, sess.Stats.IT2Splits, sess.Stats.IT2Sends,
			sess.Stats.IT2Screens, sess.Stats.IT2Buffers,
			sess.Stats.TeamInboxReads, sess.Stats.TeamInboxSends,
			sess.Stats.TeamTaskOps, sess.Stats.TeamSpawns,
			goalCount, activeGoalCount, completedGoalCount, string(goalsJSON),
			skillCount, selectedSkillCount, loadedSkillCount, string(skillsJSON),
			sess.Stats.Sparkline, string(statsJSON),
			sess.TeamName, sess.AgentName, sess.IsTeamLead,
			sess.GitCommonDir, sess.Branch,
			len(sess.Subagents),
		); err != nil {
			return fmt.Errorf("insert %s: %w", sess.ID, err)
		}

		if err := writeSessionFriction(ctx, tx, sess.ID, sess.Friction); err != nil {
			return err
		}

		for _, run := range sess.Subagents {
			isCompaction := 0
			if run.IsCompaction {
				isCompaction = 1
			}
			if _, err := runStmt.ExecContext(ctx,
				sess.ID, run.AgentID, run.ParentClaudeSID, run.Workspace, run.GitCommonDir,
				run.AgentType, run.Description, run.Model,
				run.EnqueuedAt.Unix(), run.DequeuedAt.Unix(), run.StartedAt.Unix(), run.EndedAt.Unix(),
				run.Status, run.ToolUseID, run.OutputFile, run.WorktreePath, run.WorktreeBranch,
				run.TotalTokens, run.ToolUses, run.DurationMs, run.EntryCount,
				run.SourcePath, run.MetaPath, isCompaction, now,
			); err != nil {
				return fmt.Errorf("insert subagent_run %s/%s: %w", sess.ID, run.AgentID, err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	if replaced {
		return truncateWAL(ctx, b.db)
	}
	return nil
}

func (b *sqliteBackend) Delete(ctx context.Context, filter cass.DeleteFilter) error {
	ids, args := deleteSessionIDs(filter)
	tx, err := b.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := deleteFriction(ctx, tx, ids, args...); err != nil {
		return err
	}
	if err := forgetSessionEntries(ctx, tx, "id"+ids, args...); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM subagent_runs WHERE parent_session_id"+ids, args...); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM sessions WHERE id"+ids, args...); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	return truncateWAL(ctx, b.db)
}

func (b *sqliteBackend) Search(ctx context.Context, req cass.SearchRequest) (*cass.SearchResult, error) {
	if req.Limit <= 0 {
		req.Limit = 20
	}

	var where []string
	var args []any

	if req.Query != "" {
		where = append(where, "session_fts MATCH ?")
		args = append(args, ftsQuery(req.Query))
	}
	if req.Filters.Agent != "" {
		where = append(where, agentFilter("s.agent"))
		args = append(args, agentFilterArgs(req.Filters.Agent)...)
	}
	if !req.Filters.After.IsZero() {
		where = append(where, "s.started_at >= ?")
		args = append(args, req.Filters.After.Unix())
	}
	if !req.Filters.Before.IsZero() {
		where = append(where, "s.started_at <= ?")
		args = append(args, req.Filters.Before.Unix())
	}
	if req.Filters.Workspace != "" {
		cond, params := pathFilter("s.workspace", req.Filters.Workspace, true)
		where = append(where, cond)
		args = append(args, params...)
	}
	if req.Filters.GitCommonDir != "" {
		cond, params := pathFilter("s.git_common_dir", req.Filters.GitCommonDir, false)
		where = append(where, cond)
		args = append(args, params...)
	}
	if req.Filters.Team != "" {
		where = append(where, "s.team_name = ?")
		args = append(args, req.Filters.Team)
	}
	if req.Filters.GoalStatus != "" {
		where = append(where, "s.goals_json LIKE ?")
		args = append(args, `%"effective_status":"`+req.Filters.GoalStatus+`"%`)
	}
	if req.Filters.Skill != "" {
		where = append(where, "s.skills_json LIKE ?")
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
			orderClause = "ORDER BY score"
		} else {
			orderClause = "ORDER BY s.ended_at DESC"
		}
	case cass.SortStarted:
		orderClause = "ORDER BY s.started_at DESC"
	case cass.SortOldest:
		orderClause = "ORDER BY s.started_at ASC"
	default:
		orderClause = "ORDER BY s.ended_at DESC"
	}

	statsCols := `, s.ended_at, s.tool_calls, s.turns, s.input_tokens, s.output_tokens, s.files_edited, s.lines_written, s.duration_secs, s.sparkline, s.it2_sends, s.it2_screens, s.it2_splits, s.stats_json, s.team_name, s.agent_name, s.is_team_lead, s.git_common_dir, s.branch, s.goals_json, s.goal_count, s.active_goal_count, s.completed_goal_count, s.skills_json, s.skill_count, s.selected_skill_count, s.loaded_skill_count`
	tokens := snippetTokens(req.SnippetTokens)
	var snipArg any = tokens
	if req.Query == "" {
		snipArg = tokens * snippetPreviewBytes
	}
	var query string
	if req.Query != "" {
		query = fmt.Sprintf(`
			SELECT s.id, s.agent, s.title, snippet(session_fts, 1, '>>>', '<<<', '...', ?) as snip,
				bm25(session_fts, 5.0, 1.0, 2.0) as score, s.workspace, s.source_path, s.started_at%s
			FROM session_fts
			JOIN sessions s ON s.rowid = session_fts.rowid
			%s %s LIMIT ? OFFSET ?`, statsCols, whereClause, orderClause)
	} else {
		query = fmt.Sprintf(`
			SELECT s.id, s.agent, s.title, substr(s.content, 1, ?) as snip,
				0.0 as score, s.workspace, s.source_path, s.started_at%s
			FROM sessions s
			%s %s LIMIT ? OFFSET ?`, statsCols, whereClause, orderClause)
	}
	rowArgs := append([]any{snipArg}, args...)
	rowArgs = append(rowArgs, req.Limit, req.Offset)

	rows, err := b.db.QueryContext(ctx, query, rowArgs...)
	if err != nil {
		return nil, fmt.Errorf("search: %w", err)
	}
	defer rows.Close()

	var hits []cass.Hit
	for rows.Next() {
		var h cass.Hit
		var startedUnix, endedUnix int64
		var statsJSON, goalsJSON, skillsJSON string
		var isTeamLead int
		if err := rows.Scan(
			&h.SessionID, &h.Agent, &h.Title, &h.Snippet, &h.Score,
			&h.Workspace, &h.SourcePath, &startedUnix,
			&endedUnix, &h.ToolCalls, &h.Turns, &h.InputTokens, &h.OutputTokens,
			&h.FilesEdited, &h.LinesWritten, &h.DurationSecs,
			&h.Sparkline, &h.IT2Sends, &h.IT2Screens, &h.IT2Splits,
			&statsJSON, &h.TeamName, &h.AgentName, &isTeamLead,
			&h.GitCommonDir, &h.Branch, &goalsJSON, &h.GoalCount, &h.ActiveGoalCount, &h.CompletedGoalCount,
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
		h.IsTeamLead = isTeamLead != 0
		if goalsJSON != "" {
			_ = json.Unmarshal([]byte(goalsJSON), &h.Goals)
			h.Goals = normalizeGoals(h.Goals)
		}
		applyHitSkills(&h, skillsJSON)
		if statsJSON != "" {
			applyHitStats(&h, statsJSON)
		}
		hits = append(hits, h)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("rows: %w", err)
	}

	countArgs := args
	var countQuery string
	if req.Query != "" {
		countQuery = fmt.Sprintf(`SELECT count(*) FROM session_fts JOIN sessions s ON s.rowid = session_fts.rowid %s`, whereClause)
	} else {
		countQuery = fmt.Sprintf(`SELECT count(*) FROM sessions s %s`, whereClause)
	}
	var total int
	if err := b.db.QueryRowContext(ctx, countQuery, countArgs...).Scan(&total); err != nil {
		total = len(hits)
	}

	return &cass.SearchResult{Hits: hits, TotalCount: total}, nil
}

func (b *sqliteBackend) SessionCount(ctx context.Context) (int, error) {
	var n int
	err := b.db.QueryRowContext(ctx, `SELECT count(*) FROM sessions`).Scan(&n)
	return n, err
}

func (b *sqliteBackend) Close() error { return b.db.Close() }

// BackendStats implements Statter.
func (b *sqliteBackend) BackendStats(ctx context.Context) (Stats, error) {
	var s Stats
	b.db.QueryRowContext(ctx, `SELECT count(*) FROM sessions`).Scan(&s.TotalRows)

	// Sum page usage of FTS shadow tables.
	rows, err := b.db.QueryContext(ctx, `
		SELECT name, pgsize*pageno AS bytes
		FROM dbstat
		WHERE name LIKE 'session_fts%'`)
	if err == nil {
		defer rows.Close()
		seen := map[string]bool{}
		for rows.Next() {
			var name string
			var bytes int64
			rows.Scan(&name, &bytes)
			if !seen[name] {
				seen[name] = true
				s.IndexSizeBytes += bytes
			}
		}
	}
	return s, nil
}

// buildContentCapped concatenates message content for FTS indexing.
// When maxBytes is 0 the full content is indexed (no cap). The identity block
// is reserved from the cap and appended last so it survives truncation.
func buildContentCapped(sess cass.Session, maxBytes int) string {
	id := buildIdentity(sess)
	if maxBytes > 0 && len(id) >= maxBytes {
		return id[:maxBytes]
	}
	limit := maxBytes
	if maxBytes > 0 {
		limit -= len(id)
	}
	var b strings.Builder
	write := func(s string) bool {
		if limit > 0 {
			remaining := limit - b.Len()
			if remaining <= 0 {
				return false
			}
			if len(s) > remaining {
				b.WriteString(s[:remaining])
				return false
			}
		}
		b.WriteString(s)
		return true
	}
	full := false
goals:
	for _, goal := range sess.Goals {
		if goal.Objective == "" {
			continue
		}
		line := "goal "
		if status := cass.GoalEffectiveStatus(goal); status != "" {
			line += status + " "
		}
		if !write(line + goal.Objective + "\n") {
			full = true
			break goals
		}
		for _, gate := range goal.CompletionGates {
			if gate.Name == "" {
				continue
			}
			line := "goal gate "
			if gate.Status != "" {
				line += gate.Status + " "
			}
			if !write(line + gate.Name + "\n") {
				full = true
				break goals
			}
		}
	}
	if !full {
		for _, msg := range sess.Messages {
			if msg.Content == "" {
				continue
			}
			if !write(msg.Content + "\n") {
				break
			}
		}
	}
	b.WriteString(id)
	return b.String()
}

// sessionsSchema is the DDL for the main sessions table (shared across SQLite variants).
const sessionsSchema = `
	CREATE TABLE IF NOT EXISTS sessions (
		id TEXT PRIMARY KEY,
		agent TEXT NOT NULL,
		title TEXT NOT NULL DEFAULT '',
		workspace TEXT NOT NULL DEFAULT '',
		source_path TEXT NOT NULL DEFAULT '',
		started_at INTEGER NOT NULL DEFAULT 0,
		ended_at INTEGER NOT NULL DEFAULT 0,
		content TEXT NOT NULL DEFAULT '',
		indexed_at INTEGER NOT NULL DEFAULT 0,
		tool_calls INTEGER NOT NULL DEFAULT 0,
		input_tokens INTEGER NOT NULL DEFAULT 0,
		output_tokens INTEGER NOT NULL DEFAULT 0,
		files_read INTEGER NOT NULL DEFAULT 0,
		files_written INTEGER NOT NULL DEFAULT 0,
		files_edited INTEGER NOT NULL DEFAULT 0,
		lines_written INTEGER NOT NULL DEFAULT 0,
		turns INTEGER NOT NULL DEFAULT 0,
		duration_secs INTEGER NOT NULL DEFAULT 0,
		subagent_spawns INTEGER NOT NULL DEFAULT 0,
		it2_splits INTEGER NOT NULL DEFAULT 0,
		it2_sends INTEGER NOT NULL DEFAULT 0,
		it2_screens INTEGER NOT NULL DEFAULT 0,
		it2_buffers INTEGER NOT NULL DEFAULT 0,
		team_inbox_reads INTEGER NOT NULL DEFAULT 0,
		team_inbox_sends INTEGER NOT NULL DEFAULT 0,
		team_task_ops INTEGER NOT NULL DEFAULT 0,
		team_spawns INTEGER NOT NULL DEFAULT 0,
		goal_count INTEGER NOT NULL DEFAULT 0,
		active_goal_count INTEGER NOT NULL DEFAULT 0,
		completed_goal_count INTEGER NOT NULL DEFAULT 0,
		goals_json TEXT NOT NULL DEFAULT '[]',
		sparkline TEXT NOT NULL DEFAULT '',
		stats_json TEXT NOT NULL DEFAULT '{}',
		team_name TEXT NOT NULL DEFAULT '',
		agent_name TEXT NOT NULL DEFAULT '',
		is_team_lead INTEGER NOT NULL DEFAULT 0,
		git_common_dir TEXT NOT NULL DEFAULT '',
		branch TEXT NOT NULL DEFAULT '',
		subagent_run_count INTEGER NOT NULL DEFAULT 0
	);

	CREATE TABLE IF NOT EXISTS subagent_runs (
		parent_session_id TEXT NOT NULL,
		agent_id TEXT NOT NULL,
		parent_claude_sid TEXT NOT NULL DEFAULT '',
		workspace TEXT NOT NULL DEFAULT '',
		git_common_dir TEXT NOT NULL DEFAULT '',
		agent_type TEXT NOT NULL DEFAULT '',
		description TEXT NOT NULL DEFAULT '',
		model TEXT NOT NULL DEFAULT '',
		enqueued_at INTEGER NOT NULL DEFAULT 0,
		dequeued_at INTEGER NOT NULL DEFAULT 0,
		started_at INTEGER NOT NULL DEFAULT 0,
		ended_at INTEGER NOT NULL DEFAULT 0,
		status TEXT NOT NULL DEFAULT '',
		tool_use_id TEXT NOT NULL DEFAULT '',
		output_file TEXT NOT NULL DEFAULT '',
		worktree_path TEXT NOT NULL DEFAULT '',
		worktree_branch TEXT NOT NULL DEFAULT '',
		total_tokens INTEGER NOT NULL DEFAULT 0,
		tool_uses INTEGER NOT NULL DEFAULT 0,
		duration_ms INTEGER NOT NULL DEFAULT 0,
		entry_count INTEGER NOT NULL DEFAULT 0,
		source_path TEXT NOT NULL DEFAULT '',
		meta_path TEXT NOT NULL DEFAULT '',
		is_compaction INTEGER NOT NULL DEFAULT 0,
		indexed_at INTEGER NOT NULL DEFAULT 0,
		PRIMARY KEY (parent_session_id, agent_id),
		FOREIGN KEY (parent_session_id) REFERENCES sessions(id) ON DELETE CASCADE
	);

	CREATE INDEX IF NOT EXISTS idx_subagent_runs_started ON subagent_runs(started_at);
	CREATE INDEX IF NOT EXISTS idx_subagent_runs_workspace ON subagent_runs(workspace);
	CREATE INDEX IF NOT EXISTS idx_subagent_runs_git ON subagent_runs(git_common_dir);
	CREATE INDEX IF NOT EXISTS idx_subagent_runs_model ON subagent_runs(model);
	CREATE INDEX IF NOT EXISTS idx_subagent_runs_agent_type ON subagent_runs(agent_type);
`

// triggersSchema keeps session_fts in sync with sessions.
const triggersSchema = `
	CREATE TRIGGER IF NOT EXISTS sessions_ai AFTER INSERT ON sessions BEGIN
		INSERT INTO session_fts(rowid, title, content, agent)
		VALUES (new.rowid, new.title, new.content, new.agent);
	END;
	CREATE TRIGGER IF NOT EXISTS sessions_ad AFTER DELETE ON sessions BEGIN
		INSERT INTO session_fts(session_fts, rowid, title, content, agent)
		VALUES ('delete', old.rowid, old.title, old.content, old.agent);
	END;
	CREATE TRIGGER IF NOT EXISTS sessions_au AFTER UPDATE ON sessions BEGIN
		INSERT INTO session_fts(session_fts, rowid, title, content, agent)
		VALUES ('delete', old.rowid, old.title, old.content, old.agent);
		INSERT INTO session_fts(rowid, title, content, agent)
		VALUES (new.rowid, new.title, new.content, new.agent);
	END;
`

// insertSessionSQL is the upsert used by BatchIndex.
const insertSessionSQL = `
	INSERT OR REPLACE INTO sessions (
		id, agent, title, workspace, source_path, source_key, started_at, ended_at, content, indexed_at,
		tool_calls, input_tokens, output_tokens, files_read, files_written, files_edited,
		lines_written, turns, duration_secs, subagent_spawns, it2_splits, it2_sends,
		it2_screens, it2_buffers, team_inbox_reads, team_inbox_sends, team_task_ops,
		team_spawns, goal_count, active_goal_count, completed_goal_count, goals_json,
		skill_count, selected_skill_count, loaded_skill_count, skills_json,
		sparkline, stats_json, team_name, agent_name, is_team_lead,
		git_common_dir, branch, subagent_run_count
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
`

// insertSubagentRunSQL inserts a single subagent run row.
const insertSubagentRunSQL = `
	INSERT INTO subagent_runs (
		parent_session_id, agent_id, parent_claude_sid, workspace, git_common_dir,
		agent_type, description, model,
		enqueued_at, dequeued_at, started_at, ended_at,
		status, tool_use_id, output_file, worktree_path, worktree_branch,
		total_tokens, tool_uses, duration_ms, entry_count,
		source_path, meta_path, is_compaction, indexed_at
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
`

func (b *sqliteBackend) sqlDB() *sql.DB { return b.db }
