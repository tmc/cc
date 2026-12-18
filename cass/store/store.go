package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/tmc/cc/cass"
	"github.com/tmc/cc/ccredact"
	"github.com/tmc/cc/internal/indexredact"

	_ "modernc.org/sqlite"
)

// DB implements cass.Index using SQLite with FTS5.
type DB struct {
	db       *sql.DB
	snapshot *indexSnapshot
	redactor *ccredact.Redactor

	dedupMu sync.Mutex
	dedup   map[string]UsageDedup // duplicated requests removed, by harness
}

// SessionSource identifies an indexed session transcript.
type SessionSource struct {
	SessionID  string
	SourcePath string
}

const hitStatsCols = `ended_at, tool_calls, turns, input_tokens, output_tokens, files_edited, lines_written, duration_secs, sparkline, subagent_spawns, it2_sends, it2_screens, it2_splits, stats_json, team_name, agent_name, is_team_lead, git_common_dir, branch, goals_json, goal_count, active_goal_count, completed_goal_count, skills_json, skill_count, selected_skill_count, loaded_skill_count`

const hitSummaryCols = `ended_at, tool_calls, turns, input_tokens, output_tokens, files_edited, lines_written, duration_secs, sparkline, subagent_spawns, it2_sends, it2_screens, it2_splits, stats_json, team_name, agent_name, is_team_lead, git_common_dir, branch, goal_count, active_goal_count, completed_goal_count, skills_json, skill_count, selected_skill_count, loaded_skill_count, workflow_runs, workflow_agent_runs, workflow_task_ops`

const hitAPIRequestCountCol = `(SELECT count(*) FROM api_requests ar WHERE ar.session_id = s.id OR ar.session_id IN (SELECT m.claude_session FROM session_mapping m WHERE m.cass_session = s.id AND m.claude_session <> '') OR (ar.session_id = '' AND ar.it2_session_id = s.id))`

const skillsJSONPresentExpr = `skills_json <> '' AND skills_json <> '[]'`

type hitScanner interface {
	Scan(dest ...any) error
}

// config holds tunables applied by Option values in New.
type config struct {
	maxOpenConns int
	busyTimeout  time.Duration
	journalMode  string
	readOnly     bool
}

// Option configures a Store opened by New.
type Option func(*config)

// WithMaxOpenConns sets the maximum number of open connections to the database.
func WithMaxOpenConns(n int) Option {
	return func(c *config) { c.maxOpenConns = n }
}

// WithBusyTimeout sets the SQLite busy_timeout pragma.
func WithBusyTimeout(d time.Duration) Option {
	return func(c *config) { c.busyTimeout = d }
}

// WithJournalMode sets the SQLite journal_mode pragma (e.g. "WAL", "DELETE").
func WithJournalMode(mode string) Option {
	return func(c *config) { c.journalMode = mode }
}

// WithReadOnly opens a private snapshot of an existing index, including commits
// in its WAL. It leaves the source and its journals untouched. Reopen the
// index to see later commits. WithJournalMode has no effect on a snapshot.
func WithReadOnly() Option {
	return func(c *config) { c.readOnly = true }
}

// New opens or creates a SQLite store at the given path.
func New(dbPath string, opts ...Option) (*DB, error) {
	cfg := config{
		maxOpenConns: 2,
		busyTimeout:  5000 * time.Millisecond,
		journalMode:  "WAL",
	}
	for _, opt := range opts {
		opt(&cfg)
	}
	if cfg.readOnly {
		return openReadOnly(dbPath, cfg)
	}
	redactor, err := indexredact.New()
	if err != nil {
		return nil, err
	}
	db, err := openSQLiteWriter(dbPath, cfg)
	if err != nil {
		return nil, err
	}
	s := &DB{db: db, redactor: redactor}
	if err := s.migrate(); err != nil {
		db.Close()
		return nil, fmt.Errorf("migrate: %w", err)
	}
	// One-time cleanup of subagent/workflow-agent transcripts that older
	// indexing emitted as standalone sessions. They are now folded into their
	// parent; the collector no longer creates them, so this is a no-op once run.
	if err := s.purgeSubagentSessions(context.Background()); err != nil {
		db.Close()
		return nil, fmt.Errorf("purge subagent sessions: %w", err)
	}
	return s, nil
}

// purgeSubagentSessions deletes old Claude Code JSONL sessions indexed under a
// subagents directory. Delete also removes their child rows and FTS postings.
func (s *DB) purgeSubagentSessions(ctx context.Context) error {
	rows, err := s.db.QueryContext(ctx,
		`SELECT id FROM sessions WHERE agent = 'claude-code' AND source_path LIKE '%/subagents/%.jsonl'`)
	if err != nil {
		return err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	const batch = 500
	for start := 0; start < len(ids); start += batch {
		end := min(start+batch, len(ids))
		if err := s.Delete(ctx, cass.DeleteFilter{IDs: ids[start:end]}); err != nil {
			return err
		}
	}
	return nil
}

func (s *DB) migrate() error {
	schema := `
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
			skill_count INTEGER NOT NULL DEFAULT 0,
			selected_skill_count INTEGER NOT NULL DEFAULT 0,
			loaded_skill_count INTEGER NOT NULL DEFAULT 0,
			skills_json TEXT NOT NULL DEFAULT '[]',
			sparkline TEXT NOT NULL DEFAULT '',
			stats_json TEXT NOT NULL DEFAULT '{}'
		);

		CREATE TABLE IF NOT EXISTS session_links (
			session_id TEXT NOT NULL,
			source_session TEXT NOT NULL DEFAULT '',
			target_session TEXT NOT NULL,
			kind TEXT NOT NULL DEFAULT '',
			action TEXT NOT NULL,
			text TEXT NOT NULL DEFAULT '',
			timestamp TEXT NOT NULL DEFAULT '',
			team_name TEXT NOT NULL DEFAULT '',
			FOREIGN KEY (session_id) REFERENCES sessions(id) ON DELETE CASCADE
		);

		CREATE INDEX IF NOT EXISTS idx_links_session ON session_links(session_id);
		CREATE INDEX IF NOT EXISTS idx_links_target ON session_links(target_session);

		CREATE TABLE IF NOT EXISTS artifact_events (
			session_id TEXT NOT NULL,
			event_id TEXT NOT NULL,
			kind TEXT NOT NULL,
			artifact_id TEXT NOT NULL,
			url TEXT NOT NULL,
			path TEXT NOT NULL DEFAULT '',
			title TEXT NOT NULL DEFAULT '',
			source TEXT NOT NULL,
			timestamp TEXT NOT NULL DEFAULT '',
			PRIMARY KEY (session_id, event_id),
			FOREIGN KEY (session_id) REFERENCES sessions(id) ON DELETE CASCADE
		);

		CREATE INDEX IF NOT EXISTS idx_artifact_events_session ON artifact_events(session_id);
		CREATE INDEX IF NOT EXISTS idx_artifact_events_artifact ON artifact_events(kind, artifact_id, timestamp);

		CREATE TABLE IF NOT EXISTS session_mapping (
			iterm_session TEXT NOT NULL,
			claude_session TEXT NOT NULL,
			cass_session TEXT NOT NULL,
			workspace TEXT NOT NULL DEFAULT '',
			title TEXT NOT NULL DEFAULT '',
			started_at INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY (iterm_session, claude_session)
		);

		CREATE INDEX IF NOT EXISTS idx_mapping_cass_session ON session_mapping(cass_session);

		CREATE TABLE IF NOT EXISTS metadata (
			key TEXT PRIMARY KEY,
			value TEXT NOT NULL
		);

		CREATE TABLE IF NOT EXISTS team_configs (
			name TEXT PRIMARY KEY,
			lead_session_id TEXT NOT NULL DEFAULT '',
			lead_agent_id TEXT NOT NULL DEFAULT '',
			description TEXT NOT NULL DEFAULT '',
			created_at INTEGER NOT NULL DEFAULT 0,
			members_json TEXT NOT NULL DEFAULT '[]',
			indexed_at INTEGER NOT NULL DEFAULT 0
		);

		CREATE INDEX IF NOT EXISTS idx_team_lead_session ON team_configs(lead_session_id);

		CREATE TABLE IF NOT EXISTS team_members (
			team_name TEXT NOT NULL,
			ordinal INTEGER NOT NULL DEFAULT 0,
			agent_id TEXT NOT NULL DEFAULT '',
			name TEXT NOT NULL DEFAULT '',
			agent_type TEXT NOT NULL DEFAULT '',
			model TEXT NOT NULL DEFAULT '',
			color TEXT NOT NULL DEFAULT '',
			prompt TEXT NOT NULL DEFAULT '',
			backend_type TEXT NOT NULL DEFAULT '',
			is_active INTEGER NOT NULL DEFAULT 0,
			joined_at INTEGER NOT NULL DEFAULT 0,
			tmux_pane_id TEXT NOT NULL DEFAULT '',
			cwd TEXT NOT NULL DEFAULT '',
			subscriptions_json TEXT NOT NULL DEFAULT '[]',
			indexed_at INTEGER NOT NULL DEFAULT 0,
			PRIMARY KEY (team_name, ordinal)
		);
		CREATE INDEX IF NOT EXISTS idx_team_members_team ON team_members(team_name);
		CREATE INDEX IF NOT EXISTS idx_team_members_agent ON team_members(agent_id);
		CREATE INDEX IF NOT EXISTS idx_team_members_type ON team_members(agent_type);

		CREATE TABLE IF NOT EXISTS api_requests (
			id TEXT PRIMARY KEY,
			session_id TEXT NOT NULL DEFAULT '',
			request_id TEXT NOT NULL DEFAULT '',
			timestamp INTEGER NOT NULL DEFAULT 0,
			method TEXT NOT NULL DEFAULT '',

			model TEXT NOT NULL DEFAULT '',
			model_family TEXT NOT NULL DEFAULT '',
			purpose TEXT NOT NULL DEFAULT '',

			input_tokens INTEGER NOT NULL DEFAULT 0,
			output_tokens INTEGER NOT NULL DEFAULT 0,
			cache_read_tokens INTEGER NOT NULL DEFAULT 0,
			cache_creation_tokens INTEGER NOT NULL DEFAULT 0,

			system_prompt_bytes INTEGER NOT NULL DEFAULT 0,
			tool_definition_bytes INTEGER NOT NULL DEFAULT 0,
			conversation_bytes INTEGER NOT NULL DEFAULT 0,
			total_request_bytes INTEGER NOT NULL DEFAULT 0,

			rl_5h_utilization REAL NOT NULL DEFAULT 0,
			rl_5h_reset INTEGER NOT NULL DEFAULT 0,
			rl_7d_utilization REAL NOT NULL DEFAULT 0,
			rl_7d_reset INTEGER NOT NULL DEFAULT 0,
			rl_model_bucket TEXT NOT NULL DEFAULT '',
			rl_model_utilization REAL NOT NULL DEFAULT 0,
			rl_model_reset INTEGER NOT NULL DEFAULT 0,
			rl_representative_claim TEXT NOT NULL DEFAULT '',

			status_code INTEGER NOT NULL DEFAULT 0,
			stop_reason TEXT NOT NULL DEFAULT '',
			duration_ms INTEGER NOT NULL DEFAULT 0,

			source_file TEXT NOT NULL DEFAULT '',
			source_hash TEXT NOT NULL DEFAULT '',
			indexed_at INTEGER NOT NULL DEFAULT 0,

			it2_session_id TEXT NOT NULL DEFAULT '',
			client_pid INTEGER NOT NULL DEFAULT 0,

			user_hash TEXT NOT NULL DEFAULT '',
			account_uuid TEXT NOT NULL DEFAULT '',
			org_id TEXT NOT NULL DEFAULT '',

			context_breakdown_json TEXT NOT NULL DEFAULT '{}'
		);

		CREATE INDEX IF NOT EXISTS idx_apireq_session ON api_requests(session_id);
		CREATE INDEX IF NOT EXISTS idx_apireq_timestamp ON api_requests(timestamp);
		CREATE INDEX IF NOT EXISTS idx_apireq_model ON api_requests(model_family);
		CREATE INDEX IF NOT EXISTS idx_apireq_source ON api_requests(source_hash);

		CREATE TABLE IF NOT EXISTS rate_limit_snapshots (
			timestamp INTEGER NOT NULL,
			bucket TEXT NOT NULL,
			utilization REAL NOT NULL,
			reset_at INTEGER NOT NULL,
			PRIMARY KEY (timestamp, bucket)
		);

		CREATE INDEX IF NOT EXISTS idx_rl_bucket ON rate_limit_snapshots(bucket, timestamp);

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

	` + workflowsSchema + `

	` + sessionSkillsSchema + decisionsSchema + memorySchema + trajectorySchema + `

	` + jobsAgentsSchema + `

	` + usageSchema + frictionSchema + `

		CREATE VIRTUAL TABLE IF NOT EXISTS session_fts USING fts5(
			title,
			content,
			agent,
			content=sessions,
			content_rowid=rowid,
			tokenize="porter unicode61"
		);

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
	if err := createSQLiteSchema(s.db, schema); err != nil {
		return err
	}
	if err := migrateTrajectoryRefs(s.db); err != nil {
		return fmt.Errorf("migrate trajectory references: %w", err)
	}
	// Best-effort migrations for columns added after initial schema.
	for _, col := range []string{
		"ALTER TABLE sessions ADD COLUMN source_key TEXT NOT NULL DEFAULT ''",
		"ALTER TABLE sessions ADD COLUMN sparkline TEXT NOT NULL DEFAULT ''",
		"ALTER TABLE sessions ADD COLUMN team_name TEXT NOT NULL DEFAULT ''",
		"ALTER TABLE sessions ADD COLUMN agent_name TEXT NOT NULL DEFAULT ''",
		"ALTER TABLE sessions ADD COLUMN is_team_lead INTEGER NOT NULL DEFAULT 0",
		"ALTER TABLE session_links ADD COLUMN team_name TEXT NOT NULL DEFAULT ''",
		"ALTER TABLE api_requests ADD COLUMN it2_session_id TEXT NOT NULL DEFAULT ''",
		"ALTER TABLE api_requests ADD COLUMN client_pid INTEGER NOT NULL DEFAULT 0",
		"CREATE INDEX IF NOT EXISTS idx_apireq_it2 ON api_requests(it2_session_id)",
		"ALTER TABLE api_requests ADD COLUMN method TEXT NOT NULL DEFAULT ''",
		"ALTER TABLE api_requests ADD COLUMN user_hash TEXT NOT NULL DEFAULT ''",
		"ALTER TABLE api_requests ADD COLUMN account_uuid TEXT NOT NULL DEFAULT ''",
		"ALTER TABLE api_requests ADD COLUMN org_id TEXT NOT NULL DEFAULT ''",
		"CREATE INDEX IF NOT EXISTS idx_apireq_account ON api_requests(account_uuid)",
		"ALTER TABLE api_requests ADD COLUMN context_breakdown_json TEXT NOT NULL DEFAULT '{}'",
		"ALTER TABLE sessions ADD COLUMN git_common_dir TEXT NOT NULL DEFAULT ''",
		"ALTER TABLE sessions ADD COLUMN branch TEXT NOT NULL DEFAULT ''",
		"CREATE INDEX IF NOT EXISTS idx_sessions_git_common_dir ON sessions(git_common_dir)",
		// WorktreePaths reads only these two columns, and git_common_dir was
		// added by ALTER TABLE, so it sits past the inline content blob:
		// without a covering index the scan walks every session payload.
		"CREATE INDEX IF NOT EXISTS idx_sessions_workspace_git ON sessions(workspace, git_common_dir)",
		// Cross-file request identity: a forked or resumed session copies its
		// ancestor's requests verbatim, and only an id tells the copy from the
		// original. See claimRequest.
		"ALTER TABLE usage_events ADD COLUMN request_id TEXT NOT NULL DEFAULT ''",
		// Older rows have the total written, but no record of its lifetime.
		"ALTER TABLE usage_events ADD COLUMN cache_creation_5m_tokens INTEGER NOT NULL DEFAULT 0",
		"ALTER TABLE usage_events ADD COLUMN cache_creation_1h_tokens INTEGER NOT NULL DEFAULT 0",
		"CREATE INDEX IF NOT EXISTS idx_usage_request ON usage_events(agent, request_id)",
		// The repository-by-time queries read usage_hourly now, and this index
		// cost 138 MB of the table's 600 MB budget — the room request_id needs.
		"DROP INDEX IF EXISTS idx_usage_repo_ts",
		"ALTER TABLE sessions ADD COLUMN subagent_run_count INTEGER NOT NULL DEFAULT 0",
		"ALTER TABLE sessions ADD COLUMN goal_count INTEGER NOT NULL DEFAULT 0",
		"ALTER TABLE sessions ADD COLUMN active_goal_count INTEGER NOT NULL DEFAULT 0",
		"ALTER TABLE sessions ADD COLUMN completed_goal_count INTEGER NOT NULL DEFAULT 0",
		"ALTER TABLE sessions ADD COLUMN goals_json TEXT NOT NULL DEFAULT '[]'",
		"ALTER TABLE sessions ADD COLUMN skill_count INTEGER NOT NULL DEFAULT 0",
		"ALTER TABLE sessions ADD COLUMN selected_skill_count INTEGER NOT NULL DEFAULT 0",
		"ALTER TABLE sessions ADD COLUMN loaded_skill_count INTEGER NOT NULL DEFAULT 0",
		"ALTER TABLE sessions ADD COLUMN skills_json TEXT NOT NULL DEFAULT '[]'",
		// Denormalized workflow counters so AggregateStats need not scan and
		// JSON-parse stats_json for every session.
		"ALTER TABLE sessions ADD COLUMN workflow_runs INTEGER NOT NULL DEFAULT 0",
		"ALTER TABLE sessions ADD COLUMN workflow_agent_runs INTEGER NOT NULL DEFAULT 0",
		"ALTER TABLE sessions ADD COLUMN workflow_task_ops INTEGER NOT NULL DEFAULT 0",
		// Per-agent metadata for a workflow run (JSON []cass.WorkflowAgent), for
		// tree rendering and per-agent search attribution.
		"ALTER TABLE workflows ADD COLUMN agents_json TEXT NOT NULL DEFAULT '[]'",
		// Script-declared workflow phase metadata (JSON []cass.WorkflowPhase), for
		// TUI-like phase rendering in the web detail panel.
		"ALTER TABLE workflows ADD COLUMN phases_json TEXT NOT NULL DEFAULT '[]'",
		// Run-level totals and payloads from the workflow state file, which
		// cover agents whose transcripts are no longer on disk.
		"ALTER TABLE workflows ADD COLUMN model TEXT NOT NULL DEFAULT ''",
		"ALTER TABLE workflows ADD COLUMN duration_ms INTEGER NOT NULL DEFAULT 0",
		"ALTER TABLE workflows ADD COLUMN total_tokens INTEGER NOT NULL DEFAULT 0",
		"ALTER TABLE workflows ADD COLUMN total_tool_calls INTEGER NOT NULL DEFAULT 0",
		"ALTER TABLE workflows ADD COLUMN logs_json TEXT NOT NULL DEFAULT '[]'",
		"ALTER TABLE workflows ADD COLUMN args TEXT NOT NULL DEFAULT ''",
		"ALTER TABLE workflows ADD COLUMN result TEXT NOT NULL DEFAULT ''",
	} {
		s.db.Exec(col) // ignore "duplicate column" errors
	}
	if err := migrateConversationKeys(s.db); err != nil {
		return fmt.Errorf("migrate conversation keys: %w", err)
	}
	return s.fillUsageRollup()
}

// BatchIndex adds or updates sessions atomically.
func (s *DB) BatchIndex(ctx context.Context, sessions []cass.Session) error {
	_, err := s.IndexSessions(ctx, sessions)
	return err
}

// IndexSessions adds or updates a batch atomically and returns the number
// written. It skips telemetry sessions already covered by native transcripts.
func (s *DB) IndexSessions(ctx context.Context, sessions []cass.Session) (int, error) {
	written := len(sessions)
	clean := prepareIndexBatch(s.redactor, sessions)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()

	sessStmt, err := tx.PrepareContext(ctx, `
		INSERT OR REPLACE INTO sessions (id, agent, title, workspace, source_path, source_key, started_at, ended_at, content, indexed_at,
			tool_calls, input_tokens, output_tokens, files_read, files_written, files_edited, lines_written,
			turns, duration_secs, subagent_spawns, it2_splits, it2_sends, it2_screens, it2_buffers,
			team_inbox_reads, team_inbox_sends, team_task_ops, team_spawns,
			goal_count, active_goal_count, completed_goal_count, goals_json,
			skill_count, selected_skill_count, loaded_skill_count, skills_json, sparkline, stats_json,
			team_name, agent_name, is_team_lead, git_common_dir, branch, subagent_run_count,
			workflow_runs, workflow_agent_runs, workflow_task_ops, conversation_key)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`)
	if err != nil {
		return 0, fmt.Errorf("prepare sessions: %w", err)
	}
	defer sessStmt.Close()

	linkStmt, err := tx.PrepareContext(ctx, `
		INSERT INTO session_links (session_id, source_session, target_session, kind, action, text, timestamp, team_name)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
	`)
	if err != nil {
		return 0, fmt.Errorf("prepare links: %w", err)
	}
	defer linkStmt.Close()

	artifactStmt, err := tx.PrepareContext(ctx, `
		INSERT INTO artifact_events (
			session_id, event_id, kind, artifact_id, url, path, title, source, timestamp
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
	`)
	if err != nil {
		return 0, fmt.Errorf("prepare artifact events: %w", err)
	}
	defer artifactStmt.Close()

	runStmt, err := tx.PrepareContext(ctx, `
		INSERT INTO subagent_runs (
			parent_session_id, agent_id, parent_claude_sid, workspace, git_common_dir,
			agent_type, description, model,
			enqueued_at, dequeued_at, started_at, ended_at,
			status, tool_use_id, output_file, worktree_path, worktree_branch,
			total_tokens, tool_uses, duration_ms, entry_count,
			source_path, meta_path, is_compaction, indexed_at
		)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`)
	if err != nil {
		return 0, fmt.Errorf("prepare subagent_runs: %w", err)
	}
	defer runStmt.Close()

	wfStmt, err := tx.PrepareContext(ctx, `
		INSERT OR REPLACE INTO workflows (
			parent_session_id, run_id, task_id, name, description, status, summary,
			script_path, transcript_dir, source_path,
			agent_count, journal_event_count, started_at, completed_at, indexed_at,
			phases_json, agents_json,
			model, duration_ms, total_tokens, total_tool_calls, logs_json, args, result
		)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`)
	if err != nil {
		return 0, fmt.Errorf("prepare workflows: %w", err)
	}
	defer wfStmt.Close()

	skillStmt, err := tx.PrepareContext(ctx, insertSessionSkillSQL)
	if err != nil {
		return 0, fmt.Errorf("prepare session_skills: %w", err)
	}
	defer skillStmt.Close()

	usageStmt, err := tx.PrepareContext(ctx, `
		INSERT INTO usage_events (
			session_id, agent, ts, model, vendor, git_common_dir, attribution,
			is_sidechain, input_tokens, cache_read_tokens, cache_creation_tokens,
			cache_creation_5m_tokens, cache_creation_1h_tokens, output_tokens, output_estimated, request_id
		)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`)
	if err != nil {
		return 0, fmt.Errorf("prepare usage_events: %w", err)
	}
	defer usageStmt.Close()

	// Hours whose rollup rows this batch invalidates.
	usageHours := make(map[int64]bool)

	now := time.Now().Unix()
	var replaced bool
	for i, sess := range clean {
		// Acquire the write lock before reading the old row. Otherwise two
		// writers can take snapshots that cannot both be upgraded to write.
		if _, err := tx.ExecContext(ctx, "DELETE FROM subagent_runs WHERE parent_session_id = ?", sess.ID); err != nil {
			return 0, fmt.Errorf("clear subagent_runs %s: %w", sess.ID, err)
		}
		key := conversationKey(sess)
		if key != nil {
			skip, removed, err := reconcileConversation(ctx, tx, sess, key, usageHours)
			if err != nil {
				return 0, fmt.Errorf("index conversation for %s: %w", sess.ID, err)
			}
			replaced = replaced || removed
			if skip {
				written--
				continue
			}
		}
		if err := checkReplacement(ctx, tx, sess.ID, &replaced); err != nil {
			return 0, err
		}
		sess.Goals = normalizeGoals(sess.Goals)
		content := buildContent(sess)
		statsJSON, _ := json.Marshal(sess.Stats)
		goalsJSON, _ := json.Marshal(sess.Goals)
		skillsJSON, _ := json.Marshal(sess.Skills)
		goalCount, activeGoalCount, completedGoalCount := goalCounts(sess.Goals)
		skillCount, selectedSkillCount, loadedSkillCount := skillCounts(sess.Skills)
		_, err := sessStmt.ExecContext(ctx,
			sess.ID,
			sess.Agent,
			sess.Title,
			sess.Workspace,
			sess.SourcePath, indexredact.SourceKey(sessions[i].SourcePath),
			sess.StartedAt.Unix(),
			sess.EndedAt.Unix(),
			content,
			now,
			sess.Stats.ToolCalls,
			sess.Stats.InputTokens,
			sess.Stats.OutputTokensSnapshot,
			sess.Stats.FilesRead,
			sess.Stats.FilesWritten,
			sess.Stats.FilesEdited,
			sess.Stats.LinesWritten,
			sess.Stats.Turns,
			sess.Stats.DurationSecs,
			sess.Stats.SubagentSpawns,
			sess.Stats.IT2Splits,
			sess.Stats.IT2Sends,
			sess.Stats.IT2Screens,
			sess.Stats.IT2Buffers,
			sess.Stats.TeamInboxReads,
			sess.Stats.TeamInboxSends,
			sess.Stats.TeamTaskOps,
			sess.Stats.TeamSpawns,
			goalCount,
			activeGoalCount,
			completedGoalCount,
			string(goalsJSON),
			skillCount,
			selectedSkillCount,
			loadedSkillCount,
			string(skillsJSON),
			sess.Stats.Sparkline,
			string(statsJSON),
			sess.TeamName,
			sess.AgentName,
			sess.IsTeamLead,
			sess.GitCommonDir,
			sess.Branch,
			len(sess.Subagents),
			sess.Stats.WorkflowRuns,
			sess.Stats.WorkflowAgentRuns,
			sess.Stats.WorkflowTaskOps,
			key,
		)
		if err != nil {
			return 0, fmt.Errorf("insert %s: %w", sess.ID, err)
		}

		// Artifact publication events: clear and reinsert for this session.
		if _, err := tx.ExecContext(ctx, "DELETE FROM artifact_events WHERE session_id = ?", sess.ID); err != nil {
			return 0, fmt.Errorf("clear artifact events %s: %w", sess.ID, err)
		}
		for _, art := range sess.Artifacts {
			if art.Source != "tool_result" || art.EventID == "" {
				continue
			}
			if _, err := artifactStmt.ExecContext(ctx,
				sess.ID, art.EventID, art.Kind, art.ID, art.URL, art.Path, art.Title, art.Source, art.Timestamp,
			); err != nil {
				return 0, fmt.Errorf("insert artifact event %s/%s: %w", sess.ID, art.EventID, err)
			}
		}

		// Store the replacement subagent runs.
		for _, run := range sess.Subagents {
			isCompaction := 0
			if run.IsCompaction {
				isCompaction = 1
			}
			if _, err := runStmt.ExecContext(ctx,
				sess.ID,
				run.AgentID,
				run.ParentClaudeSID,
				run.Workspace,
				run.GitCommonDir,
				run.AgentType,
				run.Description,
				run.Model,
				run.EnqueuedAt.Unix(),
				run.DequeuedAt.Unix(),
				run.StartedAt.Unix(),
				run.EndedAt.Unix(),
				run.Status,
				run.ToolUseID,
				run.OutputFile,
				run.WorktreePath,
				run.WorktreeBranch,
				run.TotalTokens,
				run.ToolUses,
				run.DurationMs,
				run.EntryCount,
				run.SourcePath,
				run.MetaPath,
				isCompaction,
				now,
			); err != nil {
				return 0, fmt.Errorf("insert subagent_run %s/%s: %w", sess.ID, run.AgentID, err)
			}
		}

		// Workflow runs: clear and reinsert for this session.
		if _, err := tx.ExecContext(ctx, "DELETE FROM workflows WHERE parent_session_id = ?", sess.ID); err != nil {
			return 0, fmt.Errorf("clear workflows %s: %w", sess.ID, err)
		}
		for _, wf := range sess.Workflows {
			phasesJSON := "[]"
			if len(wf.Phases) > 0 {
				if b, err := json.Marshal(wf.Phases); err == nil {
					phasesJSON = string(b)
				}
			}
			agentsJSON := "[]"
			if len(wf.Agents) > 0 {
				if b, err := json.Marshal(wf.Agents); err == nil {
					agentsJSON = string(b)
				}
			}
			logsJSON := "[]"
			if len(wf.Logs) > 0 {
				if b, err := json.Marshal(wf.Logs); err == nil {
					logsJSON = string(b)
				}
			}
			if _, err := wfStmt.ExecContext(ctx,
				sess.ID,
				wf.RunID,
				wf.TaskID,
				wf.Name,
				wf.Description,
				wf.Status,
				wf.Summary,
				wf.ScriptPath,
				wf.TranscriptDir,
				wf.SourcePath,
				wf.AgentCount,
				wf.JournalEventCount,
				wf.StartedAt.Unix(),
				wf.CompletedAt.Unix(),
				now,
				phasesJSON,
				agentsJSON,
				wf.Model,
				wf.DurationMs,
				wf.TotalTokens,
				wf.TotalToolCalls,
				logsJSON,
				wf.Args,
				wf.Result,
			); err != nil {
				return 0, fmt.Errorf("insert workflow %s/%s: %w", sess.ID, wf.RunID, err)
			}
		}

		if err := writeSessionFriction(ctx, tx, sess.ID, sess.Friction); err != nil {
			return 0, err
		}
		if err := writeSessionDecisions(ctx, tx, sess.ID, sess.Decisions); err != nil {
			return 0, err
		}
		if err := replaceMemoryReads(ctx, tx, sess.ID, sess.MemoryProject, sess.MemoryReads); err != nil {
			return 0, err
		}
		if err := writeSessionSkills(ctx, tx, skillStmt, sess.ID, sess.Agent, sess.Skills); err != nil {
			return 0, err
		}

		// Usage events: clear and reinsert for this session. The hours the old
		// and new rows touch are collected as they go and the rollup for those
		// hours is recomputed once, before the transaction commits.
		if err := sessionUsageHours(ctx, tx, sess.ID, usageHours); err != nil {
			return 0, err
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM usage_events WHERE session_id = ?", sess.ID); err != nil {
			return 0, fmt.Errorf("clear usage_events %s: %w", sess.ID, err)
		}
		for _, u := range sess.Usage {
			// A harness that records no per-request timestamp falls back to the
			// session's start, which keeps the row in the right day rather than
			// at the far edge of the unix epoch. When the session has no start
			// either the time is unknown, and the row is stored at zero rather
			// than at year 1, which no window would ever reach.
			ts := u.Time
			if ts.IsZero() {
				ts = sess.StartedAt
			}
			unix := int64(0)
			if !ts.IsZero() {
				unix = ts.Unix()
			}
			own, removed, err := claimRequest(ctx, tx, sess.Agent, u.RequestID, sess.StartedAt.Unix(), sess.ID, usageHours)
			if err != nil {
				return 0, err
			}
			s.addDedup(sess.Agent, removed.Requests, removed.Tokens)
			if !own {
				// The row belongs to a session that started earlier: this one
				// is a copy the fork or resume carried over.
				s.addDedup(sess.Agent, 1, int64(u.Input+u.CacheRead+u.CacheCreate+u.Output))
				continue
			}
			usageHours[usageHour(unix)] = true
			if _, err := usageStmt.ExecContext(ctx,
				sess.ID,
				sess.Agent,
				unix,
				u.Model,
				u.Vendor,
				u.GitCommonDir,
				u.Attribution,
				boolInt(u.IsSidechain),
				u.Input,
				u.CacheRead,
				u.CacheCreate,
				u.CacheCreate5m,
				u.CacheCreate1h,
				u.Output,
				boolInt(u.OutputEstimated),
				u.RequestID,
			); err != nil {
				return 0, fmt.Errorf("insert usage_event %s: %w", sess.ID, err)
			}
		}

		// A mapping can also have been recorded by an earlier request or
		// SaveMapping. Refresh its copy even if this scan has no iTerm ID.
		if _, err := tx.ExecContext(ctx, "UPDATE session_mapping SET title = ?, workspace = ? WHERE cass_session = ?", sess.Title, sess.Workspace, sess.ID); err != nil {
			return 0, fmt.Errorf("refresh session mappings: %w", err)
		}

		// Store iTerm2 <-> Claude session mapping.
		claudeSID := claudeSessionIDForSession(sess)
		if itermSID, ok := sess.Metadata["iterm_session"].(string); ok && itermSID != "" {
			if err := upsertSessionMapping(ctx, tx, itermSID, claudeSID, sess.ID, sess.Workspace, sess.Title, sess.StartedAt.Unix()); err != nil {
				return 0, fmt.Errorf("map session %s: %w", sess.ID, err)
			}
		}
		if err := upsertRequestMappingsForSession(ctx, tx, sess, claudeSID); err != nil {
			return 0, fmt.Errorf("map request sessions %s: %w", sess.ID, err)
		}

		// Store session links.
		if _, err := tx.ExecContext(ctx, "DELETE FROM session_links WHERE session_id = ?", sess.ID); err != nil {
			return 0, fmt.Errorf("clear session links: %w", err)
		}
		if links, ok := sess.Metadata["session_links"].([]cass.SessionLink); ok {
			for _, link := range links {
				if _, err := linkStmt.ExecContext(ctx,
					sess.ID,
					link.SourceSession,
					link.TargetSession,
					link.Kind,
					link.Action,
					link.Text,
					link.Timestamp,
					link.TeamName,
				); err != nil {
					return 0, fmt.Errorf("insert session link: %w", err)
				}
			}
		}
	}

	if err := recomputeUsageHours(ctx, tx, usageHours); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	if replaced {
		return written, truncateWAL(ctx, s.db)
	}
	// Checkpoint WAL after each batch to prevent unbounded WAL growth.
	s.db.ExecContext(ctx, "PRAGMA wal_checkpoint(PASSIVE)")
	return written, nil
}

const (
	defaultSnippetTokens = 40
	maxSnippetTokens     = 64 // FTS5 documents nToken as 1..64
	snippetPreviewBytes  = 5  // browse-mode preview characters per token
)

// snippetTokens clamps a requested snippet width to the range FTS5 documents.
// Zero and negative values yield the store default.
func snippetTokens(n int) int {
	switch {
	case n <= 0:
		return defaultSnippetTokens
	case n > maxSnippetTokens:
		return maxSnippetTokens
	}
	return n
}

// Search executes a full-text query and returns matching results.
func (s *DB) Search(ctx context.Context, req cass.SearchRequest) (*cass.SearchResult, error) {
	if req.Limit <= 0 {
		req.Limit = 20
	}

	var where []string
	var args []any

	// FTS5 match clause.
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
		cond, a := skillNameMatch(req.Filters.Skill)
		where = append(where, `EXISTS (
			SELECT 1 FROM session_skills k
			WHERE k.session_id = s.id AND k.kind IN ('selected', 'loaded') AND `+cond+`
		)`)
		args = append(args, a...)
	}
	if req.Filters.ProducedArtifacts {
		where = append(where, `EXISTS (
			SELECT 1 FROM artifact_events ae
			WHERE ae.session_id = s.id AND ae.kind = 'artifact' AND ae.source = 'tool_result'
		)`)
	}

	whereClause := ""
	if len(where) > 0 {
		whereClause = "WHERE " + strings.Join(where, " AND ")
	}

	// Resolve effective sort mode.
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
	default: // SortRecent
		orderClause = "ORDER BY s.ended_at DESC"
	}

	// Build query with BM25 ranking when doing FTS.
	statsCols := ", s." + strings.ReplaceAll(hitStatsCols, ", ", ", s.")
	apiRequestCountCol := hitAPIRequestCountCol
	if req.SummaryOnly {
		statsCols = ", s." + strings.ReplaceAll(hitSummaryCols, ", ", ", s.")
		apiRequestCountCol = "0"
	}
	tokens := snippetTokens(req.SnippetTokens)
	var snipArg any = tokens
	if req.Query == "" {
		snipArg = tokens * snippetPreviewBytes
	}
	var query string
	if req.Query != "" {
		query = fmt.Sprintf(`
			SELECT s.id, s.agent, s.title, snippet(session_fts, 1, '>>>', '<<<', '...', ?) as snip,
				bm25(session_fts, 5.0, 1.0, 2.0) as score, s.workspace, s.source_path, s.started_at,
				%s AS api_request_count%s
			FROM session_fts
			JOIN sessions s ON s.rowid = session_fts.rowid
			%s
			%s
			LIMIT ? OFFSET ?
		`, apiRequestCountCol, statsCols, whereClause, orderClause)
	} else {
		query = fmt.Sprintf(`
			SELECT s.id, s.agent, s.title, substr(s.content, 1, ?) as snip,
				0.0 as score, s.workspace, s.source_path, s.started_at,
				%s AS api_request_count%s
			FROM sessions s
			%s
			%s
			LIMIT ? OFFSET ?
		`, apiRequestCountCol, statsCols, whereClause, orderClause)
	}
	queryLimit := req.Limit
	if req.SkipCount {
		queryLimit++
	}
	rowArgs := append([]any{snipArg}, args...)
	rowArgs = append(rowArgs, queryLimit, req.Offset)

	rows, err := s.db.QueryContext(ctx, query, rowArgs...)
	if err != nil {
		return nil, fmt.Errorf("search: %w", err)
	}
	defer rows.Close()

	var hits []cass.Hit
	for rows.Next() {
		var h cass.Hit
		var err error
		if req.SummaryOnly {
			h, err = scanSummaryHit(rows)
		} else {
			h, err = scanHit(rows)
		}
		if err != nil {
			return nil, fmt.Errorf("scan: %w", err)
		}
		hits = append(hits, h)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("rows: %w", err)
	}

	hasMore := false
	if req.SkipCount && len(hits) > req.Limit {
		hits = hits[:req.Limit]
		hasMore = true
	}

	total := req.Offset + len(hits)
	totalExact := !hasMore
	if !req.SkipCount {
		// Count total matches.
		var countQuery string
		countArgs := args
		if req.Query != "" {
			countQuery = fmt.Sprintf(`
				SELECT count(*) FROM session_fts
				JOIN sessions s ON s.rowid = session_fts.rowid
				%s
			`, whereClause)
		} else {
			countQuery = fmt.Sprintf(`SELECT count(*) FROM sessions s %s`, whereClause)
		}
		if err := s.db.QueryRowContext(ctx, countQuery, countArgs...).Scan(&total); err != nil {
			total = req.Offset + len(hits)
			totalExact = false
		} else {
			totalExact = true
		}
	}

	if req.SummaryOnly {
		if err := s.foldWorkflowMatches(ctx, hits, req.Query); err != nil {
			return nil, err
		}
	} else {
		if err := s.foldWorkflows(ctx, hits, req.Query); err != nil {
			return nil, err
		}
	}
	if err := s.attachArtifactEvents(ctx, hits); err != nil {
		return nil, err
	}
	if err := s.attachSessionSkills(ctx, hits, req.SummaryOnly); err != nil {
		return nil, err
	}

	return &cass.SearchResult{
		Hits:            hits,
		TotalCount:      total,
		TotalCountExact: totalExact,
	}, nil
}

// ArtifactEvents returns publication events for one indexed session.
func (s *DB) ArtifactEvents(ctx context.Context, sessionID string) ([]cass.Artifact, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT event_id, kind, artifact_id, url, path, title, source, timestamp
		FROM artifact_events WHERE session_id = ? ORDER BY timestamp, event_id`, sessionID)
	if err != nil {
		return nil, fmt.Errorf("query artifact events: %w", err)
	}
	defer rows.Close()
	var events []cass.Artifact
	for rows.Next() {
		var event cass.Artifact
		if err := rows.Scan(&event.EventID, &event.Kind, &event.ID, &event.URL, &event.Path, &event.Title, &event.Source, &event.Timestamp); err != nil {
			return nil, fmt.Errorf("scan artifact event: %w", err)
		}
		events = append(events, event)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate artifact events: %w", err)
	}
	return events, nil
}

func (s *DB) attachArtifactEvents(ctx context.Context, hits []cass.Hit) error {
	for i := range hits {
		events, err := s.ArtifactEvents(ctx, hits[i].SessionID)
		if err != nil {
			return err
		}
		hits[i].Artifacts = events
		hits[i].ArtifactCount = len(events)
	}
	return nil
}

// foldWorkflowMatches records workflow match badges for summary hits without
// attaching full workflow detail payloads.
func (s *DB) foldWorkflowMatches(ctx context.Context, hits []cass.Hit, query string) error {
	if len(hits) == 0 || strings.TrimSpace(query) == "" {
		return nil
	}
	terms := queryTerms(query)
	if len(terms) == 0 {
		return nil
	}
	byID := map[string]*cass.Hit{}
	for i := range hits {
		byID[hits[i].SessionID] = &hits[i]
	}
	ids := make([]string, 0, len(hits))
	for id := range byID {
		ids = append(ids, id)
	}

	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT parent_session_id, run_id, name, description, agent_count, agents_json
		FROM workflows WHERE parent_session_id IN (`+placeholders+`)
		ORDER BY started_at, run_id`, args...)
	if err != nil {
		return fmt.Errorf("fold workflow matches: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var parentID, runID, name, desc, agentsJSON string
		var agentCount int
		if err := rows.Scan(&parentID, &runID, &name, &desc, &agentCount, &agentsJSON); err != nil {
			return fmt.Errorf("scan folded workflow match: %w", err)
		}
		h := byID[parentID]
		if h == nil {
			continue
		}
		var agents []cass.WorkflowAgent
		if agentsJSON != "" && agentsJSON != "[]" {
			_ = json.Unmarshal([]byte(agentsJSON), &agents)
		}
		var matchedAgents int
		for i, a := range agents {
			if termsMatch(strings.ToLower(strings.Join([]string{a.Title, a.Label, a.Phase, a.AgentType, a.Model, a.LastToolName, a.LastToolSummary, a.PromptPreview, a.ResultPreview}, " ")), terms) {
				h.MatchedWorkflowAgentIDs = append(h.MatchedWorkflowAgentIDs, a.ID)
				h.MatchedWorkflowAgentNames = append(h.MatchedWorkflowAgentNames, workflowAgentGraphTitle(a, i))
				matchedAgents++
			}
		}
		runMatched := termsMatch(strings.ToLower(runID+" "+name+" "+desc), terms)
		if runMatched || matchedAgents > 0 {
			h.MatchedWorkflowIDs = append(h.MatchedWorkflowIDs, runID)
			h.MatchedWorkflowNames = append(h.MatchedWorkflowNames, firstNonEmptyStr(name, runID))
			h.CollapsedChildren = true
			if matchedAgents > 0 {
				h.WorkflowMatchCount += matchedAgents
			} else {
				h.WorkflowMatchCount += agentCount
			}
		}
	}
	return rows.Err()
}

// foldWorkflows attaches each hit's workflow runs and, when a query is present,
// bubbles workflow matches up to the parent row. A workflow is considered a
// match when the query terms appear in its name, description, or run id. The
// matched ids and count are recorded on the hit and CollapsedChildren is set,
// so the UI can show "matched N agents" without listing child rows.
func (s *DB) foldWorkflows(ctx context.Context, hits []cass.Hit, query string) error {
	if len(hits) == 0 {
		return nil
	}
	byID := map[string]*cass.Hit{}
	for i := range hits {
		byID[hits[i].SessionID] = &hits[i]
	}
	ids := make([]string, 0, len(hits))
	for id := range byID {
		ids = append(ids, id)
	}

	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT parent_session_id, run_id, task_id, name, description, status, summary,
			script_path, transcript_dir, source_path, agent_count, journal_event_count,
			started_at, completed_at, phases_json, agents_json,
			model, duration_ms, total_tokens, total_tool_calls, logs_json, args, result
		FROM workflows WHERE parent_session_id IN (`+placeholders+`)
		ORDER BY started_at, run_id`, args...)
	if err != nil {
		return fmt.Errorf("fold workflows: %w", err)
	}
	defer rows.Close()

	terms := queryTerms(query)
	for rows.Next() {
		var w WorkflowRow
		if err := rows.Scan(
			&w.ParentSessionID, &w.RunID, &w.TaskID, &w.Name, &w.Description, &w.Status, &w.Summary,
			&w.ScriptPath, &w.TranscriptDir, &w.SourcePath, &w.AgentCount, &w.JournalEventCount,
			&w.StartedAt, &w.CompletedAt, &w.PhasesJSON, &w.AgentsJSON,
			&w.Model, &w.DurationMs, &w.TotalTokens, &w.TotalToolCalls, &w.LogsJSON, &w.Args, &w.Result,
		); err != nil {
			return fmt.Errorf("scan folded workflow: %w", err)
		}
		w.expandPaths()
		h := byID[w.ParentSessionID]
		if h == nil {
			continue
		}
		var agents []cass.WorkflowAgent
		if w.AgentsJSON != "" && w.AgentsJSON != "[]" {
			_ = json.Unmarshal([]byte(w.AgentsJSON), &agents)
			for i := range agents {
				agents[i].SourcePath = sourceFilename(agents[i].SourcePath)
				agents[i].WorktreePath = expandIndexPath(agents[i].WorktreePath)
			}
		}
		var phases []cass.WorkflowPhase
		if w.PhasesJSON != "" && w.PhasesJSON != "[]" {
			_ = json.Unmarshal([]byte(w.PhasesJSON), &phases)
		}
		var logs []string
		if w.LogsJSON != "" && w.LogsJSON != "[]" {
			_ = json.Unmarshal([]byte(w.LogsJSON), &logs)
		}
		h.Workflows = append(h.Workflows, cass.WorkflowRun{
			RunID:             w.RunID,
			TaskID:            w.TaskID,
			Name:              w.Name,
			Description:       w.Description,
			Phases:            phases,
			Status:            w.Status,
			Summary:           w.Summary,
			ScriptPath:        w.ScriptPath,
			TranscriptDir:     w.TranscriptDir,
			SourcePath:        w.SourcePath,
			AgentCount:        w.AgentCount,
			JournalEventCount: w.JournalEventCount,
			StartedAt:         unixOrZero(w.StartedAt),
			CompletedAt:       unixOrZero(w.CompletedAt),
			Agents:            agents,
			Model:             w.Model,
			DurationMs:        w.DurationMs,
			TotalTokens:       w.TotalTokens,
			TotalToolCalls:    w.TotalToolCalls,
			Logs:              logs,
			Args:              w.Args,
			Result:            w.Result,
		})
		if len(terms) == 0 {
			continue
		}
		// Per-agent match: any agent whose title matches the query bubbles up to
		// the parent (the parent already matched via FTS on folded agent text);
		// this drives the "matched in N workflow agents" badge.
		var matchedAgents int
		for i, a := range agents {
			if termsMatch(strings.ToLower(strings.Join([]string{a.Title, a.Label, a.Phase, a.AgentType, a.Model, a.LastToolName, a.LastToolSummary, a.PromptPreview, a.ResultPreview}, " ")), terms) {
				h.MatchedWorkflowAgentIDs = append(h.MatchedWorkflowAgentIDs, a.ID)
				h.MatchedWorkflowAgentNames = append(h.MatchedWorkflowAgentNames, workflowAgentGraphTitle(a, i))
				matchedAgents++
			}
		}
		runMatched := workflowMatches(w, terms)
		if runMatched || matchedAgents > 0 {
			h.MatchedWorkflowIDs = append(h.MatchedWorkflowIDs, w.RunID)
			h.MatchedWorkflowNames = append(h.MatchedWorkflowNames, firstNonEmptyStr(w.Name, w.RunID))
			h.CollapsedChildren = true
			if matchedAgents > 0 {
				h.WorkflowMatchCount += matchedAgents
			} else {
				h.WorkflowMatchCount += w.AgentCount
			}
		}
	}
	return rows.Err()
}

// queryTerms lowercases and splits a query into bare alphanumeric terms,
// dropping FTS operators so matching is forgiving.
func queryTerms(query string) []string {
	if strings.TrimSpace(query) == "" {
		return nil
	}
	fields := strings.FieldsFunc(strings.ToLower(query), func(r rune) bool {
		return !(r == '-' || r == '_' || r == '.' || r == '/' || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'))
	})
	var out []string
	for _, f := range fields {
		switch f {
		case "and", "or", "not", "near":
			continue
		}
		if f != "" {
			out = append(out, f)
		}
	}
	return out
}

// workflowMatches reports whether every query term appears in the workflow's
// searchable text (name, description, phases, run id, status).
func workflowMatches(w WorkflowRow, terms []string) bool {
	hay := strings.ToLower(strings.Join([]string{
		w.Name, w.Description, w.PhasesJSON, w.RunID, w.Status, w.Summary,
		w.Model, w.LogsJSON, w.Args, w.Result,
	}, " "))
	return termsMatch(hay, terms)
}

// termsMatch reports whether every term appears in the already-lowercased hay.
func termsMatch(hay string, terms []string) bool {
	for _, t := range terms {
		if !strings.Contains(hay, t) {
			return false
		}
	}
	return len(terms) > 0
}

// Delete removes sessions matching the filter.
func (s *DB) Delete(ctx context.Context, filter cass.DeleteFilter) error {
	ids, args := deleteSessionIDs(filter)
	return s.delete(ctx, ids, args...)
}

// DeleteSource removes a session only if the indexed row matches the
// retracting source. A session from another collector or store is left alone.
func (s *DB) DeleteSource(ctx context.Context, agent, id, sourcePath string) error {
	// Older rows have their original filename and no fingerprint. Never compare
	// a retraction against a shortened filename from a newer row.
	return s.delete(ctx, " IN (SELECT id FROM sessions WHERE agent = ? AND id = ? AND (source_key = ? OR (source_key = '' AND source_path = ?)))",
		agent, id, indexredact.SourceKey(sourcePath), sourcePath)
}

func (s *DB) delete(ctx context.Context, ids string, args ...any) error {
	if s.snapshot != nil {
		return errors.New("delete from read-only index")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin delete: %w", err)
	}
	defer tx.Rollback()
	hours := make(map[int64]bool)
	if err := deleteSessions(ctx, tx, ids, hours, args...); err != nil {
		return err
	}
	if err := recomputeUsageHours(ctx, tx, hours); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	// Also checkpoint when the row is already gone: a previous delete may
	// have committed while a reader prevented its WAL from being truncated.
	return truncateWAL(ctx, s.db)
}

// deleteSessions removes the matching sessions and all of their derived rows.
func deleteSessions(ctx context.Context, tx *sql.Tx, ids string, hours map[int64]bool, args ...any) error {
	if err := deleteFriction(ctx, tx, ids, args...); err != nil {
		return err
	}
	if err := forgetSessionEntries(ctx, tx, "id"+ids, args...); err != nil {
		return err
	}

	if err := collectUsageHours(ctx, tx, "session_id"+ids, hours, args...); err != nil {
		return err
	}
	// Foreign keys are optional. Remove all copies of the session's text,
	// including links and the title and workspace kept in iTerm mappings.
	for _, tableKey := range []string{
		"subagent_runs WHERE parent_session_id", "workflows WHERE parent_session_id",
		"session_skills WHERE session_id", "artifact_events WHERE session_id",
		"session_decisions WHERE session_id", "session_memory_projects WHERE session_id", "session_memory_reads WHERE session_id",
		"usage_events WHERE session_id", "session_links WHERE session_id", "session_mapping WHERE cass_session",
	} {
		if _, err := tx.ExecContext(ctx, "DELETE FROM "+tableKey+ids, args...); err != nil {
			return fmt.Errorf("delete %s: %w", tableKey, err)
		}
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM sessions WHERE id"+ids, args...); err != nil {
		return err
	}
	return nil
}

// agentFilter returns a SQL WHERE clause for matching agent names.
// Matches exactly or as a prefix so that e.g. "codex" finds both
// "codex-cli" and "codex-app".
func agentFilter(col string) string {
	return "(" + col + " = ? OR " + col + " LIKE ?)"
}

func agentFilterArgs(agent string) []any {
	return []any{agent, agent + "-%"}
}

// Close releases the database connection and removes any private snapshot.
// For a writable index it also checkpoints the WAL.
// Without checkpointing, the WAL file grows unboundedly and can reach
// several GB even when the main DB is small.
func (s *DB) Close() error {
	if s.snapshot != nil {
		return errors.Join(s.db.Close(), os.RemoveAll(s.snapshot.dir))
	}
	s.db.Exec("PRAGMA wal_checkpoint(TRUNCATE)")
	return s.db.Close()
}

// SetMeta stores a key-value pair in the metadata table.
func (s *DB) SetMeta(ctx context.Context, key, value string) error {
	_, err := s.db.ExecContext(ctx, `INSERT OR REPLACE INTO metadata (key, value) VALUES (?, ?)`, key, value)
	return err
}

// Meta retrieves a metadata value by key.
func (s *DB) Meta(ctx context.Context, key string) (string, error) {
	var value string
	err := s.db.QueryRowContext(ctx, `SELECT value FROM metadata WHERE key = ?`, key).Scan(&value)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return value, err
}

// SourcePath returns the source file path for a session by its ID.
func (s *DB) SourcePath(ctx context.Context, id string) (string, error) {
	var path string
	err := s.db.QueryRowContext(ctx, `SELECT source_path FROM sessions WHERE id = ?`, id).Scan(&path)
	if err != nil {
		return "", err
	}
	file := sourceFilename(path)
	if path != "" && file == "" {
		return "", fmt.Errorf("source filename was redacted")
	}
	return file, nil
}

// ClaudeSessionSources returns indexed Claude Code session transcripts. When
// ids is non-empty, it restricts the result to those session IDs.
func (s *DB) ClaudeSessionSources(ctx context.Context, ids []string) ([]SessionSource, error) {
	where := "WHERE agent = 'claude-code'"
	args := make([]any, 0, len(ids))
	if len(ids) > 0 {
		where += " AND id IN (" + strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",") + ")"
		for _, id := range ids {
			args = append(args, id)
		}
	}
	rows, err := s.db.QueryContext(ctx, `SELECT id, source_path FROM sessions `+where+` ORDER BY id`, args...)
	if err != nil {
		return nil, fmt.Errorf("query Claude session sources: %w", err)
	}
	defer rows.Close()

	var sources []SessionSource
	for rows.Next() {
		var source SessionSource
		if err := rows.Scan(&source.SessionID, &source.SourcePath); err != nil {
			return nil, fmt.Errorf("scan Claude session source: %w", err)
		}
		file := sourceFilename(source.SourcePath)
		if source.SourcePath != "" && file == "" {
			return nil, fmt.Errorf("source filename for session %s was redacted", source.SessionID)
		}
		source.SourcePath = file
		sources = append(sources, source)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate Claude session sources: %w", err)
	}
	return sources, nil
}

// BackfillArtifactEvents replaces one session's publication events without
// changing the session row or its full-text index.
func (s *DB) BackfillArtifactEvents(ctx context.Context, sessionID string, artifacts []cass.Artifact) error {
	artifacts = redactSession(s.redactor, cass.Session{Artifacts: artifacts}).Artifacts
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin artifact event backfill: %w", err)
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, "DELETE FROM artifact_events WHERE session_id = ?", sessionID); err != nil {
		return fmt.Errorf("clear artifact events %s: %w", sessionID, err)
	}
	stmt, err := tx.PrepareContext(ctx, `
		INSERT INTO artifact_events (
			session_id, event_id, kind, artifact_id, url, path, title, source, timestamp
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
	`)
	if err != nil {
		return fmt.Errorf("prepare artifact event backfill: %w", err)
	}
	defer stmt.Close()
	for _, art := range artifacts {
		if art.Source != "tool_result" || art.EventID == "" {
			continue
		}
		if _, err := stmt.ExecContext(ctx, sessionID, art.EventID, art.Kind, art.ID, art.URL, art.Path, art.Title, art.Source, art.Timestamp); err != nil {
			return fmt.Errorf("insert artifact event %s/%s: %w", sessionID, art.EventID, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit artifact event backfill: %w", err)
	}
	return nil
}

// Session returns indexed metadata for a single session.
func (s *DB) Session(ctx context.Context, id string) (cass.Hit, error) {
	query := `SELECT s.id, s.agent, s.title, substr(s.content, 1, ?) as snip, 0.0 as score, s.workspace, s.source_path, s.started_at, ` +
		hitAPIRequestCountCol + ` AS api_request_count, s.` + strings.ReplaceAll(hitStatsCols, ", ", ", s.") + ` FROM sessions s WHERE s.id = ?`
	hit, err := scanHit(s.db.QueryRowContext(ctx, query, defaultSnippetTokens*snippetPreviewBytes, id))
	if err != nil {
		return cass.Hit{}, err
	}
	// Attach workflow runs (with per-agent metadata) so the detail panel can
	// render the workflow tree. Empty query: attach only, no match badge.
	hits := []cass.Hit{hit}
	if err := s.foldWorkflows(ctx, hits, ""); err != nil {
		return hit, nil // best-effort: the base hit is still useful.
	}
	if err := s.attachArtifactEvents(ctx, hits); err != nil {
		return hit, nil // best-effort: the base hit is still useful.
	}
	return hits[0], nil
}

func scanHit(row hitScanner) (cass.Hit, error) {
	var h cass.Hit
	var startedUnix, endedUnix int64
	var statsJSON, goalsJSON, skillsJSON string
	var isTeamLead int
	if err := row.Scan(
		&h.SessionID, &h.Agent, &h.Title, &h.Snippet, &h.Score, &h.Workspace, &h.SourcePath, &startedUnix,
		&h.APIRequestCount, &endedUnix, &h.ToolCalls, &h.Turns, &h.InputTokens, &h.OutputTokens, &h.FilesEdited, &h.LinesWritten, &h.DurationSecs,
		&h.Sparkline, &h.SubagentSpawns, &h.IT2Sends, &h.IT2Screens, &h.IT2Splits, &statsJSON, &h.TeamName, &h.AgentName, &isTeamLead,
		&h.GitCommonDir, &h.Branch, &goalsJSON, &h.GoalCount, &h.ActiveGoalCount, &h.CompletedGoalCount,
		&skillsJSON, &h.SkillCount, &h.SelectedSkillCount, &h.LoadedSkillCount,
	); err != nil {
		return cass.Hit{}, err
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
	return h, nil
}

func scanSummaryHit(row hitScanner) (cass.Hit, error) {
	var h cass.Hit
	var startedUnix, endedUnix int64
	var statsJSON, skillsJSON string
	var isTeamLead int
	var workflowRuns, workflowAgents, workflowTaskOps int
	if err := row.Scan(
		&h.SessionID, &h.Agent, &h.Title, &h.Snippet, &h.Score, &h.Workspace, &h.SourcePath, &startedUnix,
		&h.APIRequestCount, &endedUnix, &h.ToolCalls, &h.Turns, &h.InputTokens, &h.OutputTokens, &h.FilesEdited, &h.LinesWritten, &h.DurationSecs,
		&h.Sparkline, &h.SubagentSpawns, &h.IT2Sends, &h.IT2Screens, &h.IT2Splits, &statsJSON, &h.TeamName, &h.AgentName, &isTeamLead,
		&h.GitCommonDir, &h.Branch, &h.GoalCount, &h.ActiveGoalCount, &h.CompletedGoalCount,
		&skillsJSON, &h.SkillCount, &h.SelectedSkillCount, &h.LoadedSkillCount, &workflowRuns, &workflowAgents, &workflowTaskOps,
	); err != nil {
		return cass.Hit{}, err
	}
	expandHitPaths(&h)
	if startedUnix > 0 {
		h.StartedAt = time.Unix(startedUnix, 0).Format(time.RFC3339)
	}
	if endedUnix > 0 {
		h.EndedAt = time.Unix(endedUnix, 0).Format(time.RFC3339)
	}
	h.IsTeamLead = isTeamLead != 0
	if statsJSON != "" {
		applyHitStats(&h, statsJSON)
	}
	if h.SelectedSkillCount+h.LoadedSkillCount > 0 {
		applyHitSummarySkills(&h, skillsJSON)
	}
	h.WorkflowCount = workflowRuns
	h.WorkflowAgentCount = workflowAgents
	h.WorkflowTaskOpCount = workflowTaskOps
	h.SummaryOnly = true
	return h, nil
}

func applyHitSkills(h *cass.Hit, skillsJSON string) {
	if h == nil || skillsJSON == "" {
		return
	}
	if json.Unmarshal([]byte(skillsJSON), &h.Skills) != nil {
		return
	}
	h.SkillCount, h.SelectedSkillCount, h.LoadedSkillCount = skillCounts(h.Skills)
}

func applyHitSummarySkills(h *cass.Hit, skillsJSON string) {
	if h == nil || skillsJSON == "" {
		return
	}
	var skills []cass.SkillUse
	if json.Unmarshal([]byte(skillsJSON), &skills) != nil {
		return
	}
	h.Skills = summarySkillUses(skills)
}

func summarySkillUses(skills []cass.SkillUse) []cass.SkillUse {
	var out []cass.SkillUse
	seen := map[string]bool{}
	for _, skill := range skills {
		if skill.Name == "" || !skillCountsAsUse(skill.Kind) {
			continue
		}
		key := skill.Kind + "\x00" + skill.Name
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, cass.SkillUse{
			Name:  skill.Name,
			Kind:  skill.Kind,
			Count: skill.Count,
		})
	}
	return out
}

func applyHitStats(h *cass.Hit, statsJSON string) {
	var stats cass.SessionStats
	if json.Unmarshal([]byte(statsJSON), &stats) != nil {
		return
	}
	h.ToolBreakdown = stats.ToolBreakdown
	h.Compactions = stats.Compactions
	h.CacheReads = stats.CacheReads
	h.CacheCreationInputTokens = stats.CacheCreationInputTokens
	h.SubagentEntries = stats.SubagentEntries
	h.SubagentMirroredEntries = stats.SubagentMirroredEntries
	h.AgentProgressEvents = stats.AgentProgressEvents
	h.AgentProgressMirrors = stats.AgentProgressMirrors
	h.AgentProgressUnmatched = stats.AgentProgressUnmatched
	h.WorkflowCount = stats.WorkflowRuns
	h.WorkflowAgentCount = stats.WorkflowAgentRuns
	h.WorkflowTaskOpCount = stats.WorkflowTaskOps
}

// SessionCount returns the number of indexed sessions.
func (s *DB) SessionCount(ctx context.Context) (int, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM sessions`).Scan(&count)
	return count, err
}

// AggregateStats returns detailed aggregate statistics across all sessions,
// optionally filtered by time range.
func (s *DB) AggregateStats(ctx context.Context, after, before time.Time) (map[string]any, error) {
	where := "WHERE 1=1"
	var args []any
	if !after.IsZero() {
		where += " AND started_at >= ?"
		args = append(args, after.Unix())
	}
	if !before.IsZero() {
		where += " AND started_at <= ?"
		args = append(args, before.Unix())
	}

	row := s.db.QueryRowContext(ctx, `
		SELECT
			count(*) as session_count,
			coalesce(sum(tool_calls), 0),
			coalesce(sum(input_tokens), 0),
			coalesce(sum(output_tokens), 0),
			coalesce(sum(files_read), 0),
			coalesce(sum(files_written), 0),
			coalesce(sum(files_edited), 0),
			coalesce(sum(lines_written), 0),
			coalesce(sum(turns), 0),
			coalesce(sum(duration_secs), 0),
			coalesce(sum(subagent_spawns), 0),
			coalesce(sum(it2_splits), 0),
			coalesce(sum(it2_sends), 0),
			coalesce(sum(it2_screens), 0),
			coalesce(sum(it2_buffers), 0),
			coalesce(sum(team_inbox_reads), 0),
			coalesce(sum(team_inbox_sends), 0),
			coalesce(sum(team_task_ops), 0),
			coalesce(sum(team_spawns), 0),
			count(DISTINCT agent),
			count(DISTINCT workspace),
			coalesce(sum(goal_count), 0),
			coalesce(sum(active_goal_count), 0),
			coalesce(sum(completed_goal_count), 0),
			coalesce(sum(skill_count), 0),
			coalesce(sum(selected_skill_count), 0),
			coalesce(sum(loaded_skill_count), 0),
			coalesce(sum(workflow_runs), 0),
			coalesce(sum(workflow_agent_runs), 0),
			coalesce(sum(workflow_task_ops), 0)
		FROM sessions `+where, args...)

	var (
		sessions, tools, inTok, outTok                   int
		fRead, fWritten, fEdited, lWritten               int
		turns, dur, subSpawns                            int
		it2Splits, it2Sends, it2Screens, it2Buffers      int
		teamInbox, teamSends, teamTasks, teamSpawns      int
		agents, workspaces                               int
		goalCount, activeGoalCount, completedGoalCount   int
		skillCount, selectedSkillCount, loadedSkillCount int
		workflowRuns, workflowAgents, workflowTaskOps    int
	)
	if err := row.Scan(
		&sessions, &tools, &inTok, &outTok,
		&fRead, &fWritten, &fEdited, &lWritten,
		&turns, &dur, &subSpawns,
		&it2Splits, &it2Sends, &it2Screens, &it2Buffers,
		&teamInbox, &teamSends, &teamTasks, &teamSpawns,
		&agents, &workspaces,
		&goalCount, &activeGoalCount, &completedGoalCount,
		&skillCount, &selectedSkillCount, &loadedSkillCount,
		&workflowRuns, &workflowAgents, &workflowTaskOps,
	); err != nil {
		return nil, fmt.Errorf("aggregate stats: %w", err)
	}

	// Top agents by session count.
	agentRows, err := s.db.QueryContext(ctx, `
		SELECT agent, count(*) as cnt FROM sessions `+where+`
		GROUP BY agent ORDER BY cnt DESC LIMIT 10`, args...)
	if err != nil {
		return nil, err
	}
	defer agentRows.Close()
	agentCounts := map[string]int{}
	for agentRows.Next() {
		var a string
		var c int
		agentRows.Scan(&a, &c)
		agentCounts[a] = c
	}

	// Top workspaces by session count.
	wsRows, err := s.db.QueryContext(ctx, `
		SELECT workspace, count(*) as cnt FROM sessions `+where+`
		GROUP BY workspace ORDER BY cnt DESC LIMIT 10`, args...)
	if err != nil {
		return nil, err
	}
	defer wsRows.Close()
	wsCounts := map[string]int{}
	for wsRows.Next() {
		var w string
		var c int
		wsRows.Scan(&w, &c)
		wsCounts[w] = c
	}

	// Top skills by session signal count.
	skillRows, err := s.db.QueryContext(ctx, `
		SELECT skills_json FROM sessions `+where+` AND `+skillsJSONPresentExpr, args...)
	if err != nil {
		return nil, err
	}
	defer skillRows.Close()
	topSkills := map[string]int{}
	contextSkillCount := 0
	skillCount = 0
	selectedSkillCount = 0
	loadedSkillCount = 0
	for skillRows.Next() {
		var skillsJSON string
		if err := skillRows.Scan(&skillsJSON); err != nil {
			return nil, err
		}
		var skills []cass.SkillUse
		if json.Unmarshal([]byte(skillsJSON), &skills) != nil {
			continue
		}
		for _, sk := range skills {
			if sk.Name == "" {
				continue
			}
			skillCount++
			switch sk.Kind {
			case "selected":
				selectedSkillCount++
			case "loaded":
				loadedSkillCount++
			case "expanded":
				contextSkillCount++
			}
			if !skillCountsAsUse(sk.Kind) {
				continue
			}
			n := sk.Count
			if n == 0 {
				n = 1
			}
			topSkills[sk.Name] += n
		}
	}

	// Workflow counters now come from the main aggregate (denormalized columns),
	// avoiding a full-table stats_json scan and per-row JSON unmarshal.

	// Sessions per day (last 30 days).
	dailyRows, err := s.db.QueryContext(ctx, `
		SELECT date(started_at, 'unixepoch') as day, count(*) as cnt
		FROM sessions
		WHERE started_at > ?
		GROUP BY day ORDER BY day`,
		time.Now().AddDate(0, 0, -30).Unix())
	if err != nil {
		return nil, err
	}
	defer dailyRows.Close()
	daily := map[string]int{}
	for dailyRows.Next() {
		var d string
		var c int
		dailyRows.Scan(&d, &c)
		daily[d] = c
	}

	return map[string]any{
		"sessions":          sessions,
		"agents":            agents,
		"workspaces":        workspaces,
		"tool_calls":        tools,
		"input_tokens":      inTok,
		"output_tokens":     outTok,
		"total_tokens":      inTok + outTok,
		"files_read":        fRead,
		"files_written":     fWritten,
		"files_edited":      fEdited,
		"lines_written":     lWritten,
		"turns":             turns,
		"duration_secs":     dur,
		"subagent_spawns":   subSpawns,
		"it2_splits":        it2Splits,
		"it2_sends":         it2Sends,
		"it2_screens":       it2Screens,
		"it2_buffers":       it2Buffers,
		"team_inbox_reads":  teamInbox,
		"team_inbox_sends":  teamSends,
		"team_task_ops":     teamTasks,
		"team_spawns":       teamSpawns,
		"agents_breakdown":  agentCounts,
		"workspace_top":     wsCounts,
		"top_skills":        topSkills,
		"sessions_per_day":  daily,
		"goals":             goalCount,
		"active_goals":      activeGoalCount,
		"completed_goals":   completedGoalCount,
		"skills":            skillCount,
		"selected_skills":   selectedSkillCount,
		"loaded_skills":     loadedSkillCount,
		"context_skills":    contextSkillCount,
		"workflows":         workflowRuns,
		"workflow_agents":   workflowAgents,
		"workflow_task_ops": workflowTaskOps,
	}, nil
}

type mappingExec interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

type mappingQueryer interface {
	mappingExec
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

func claudeSessionIDForSession(sess cass.Session) string {
	if sess.Metadata != nil {
		if sid, ok := sess.Metadata["claude_session"].(string); ok && sid != "" {
			return sid
		}
	}
	return claudeSessionIDFromPath(sess.SourcePath)
}

func claudeSessionIDFromPath(path string) string {
	base := filepath.Base(path)
	if !strings.HasSuffix(base, ".jsonl") {
		return ""
	}
	sid := strings.TrimSuffix(base, ".jsonl")
	if !looksLikeUUID(sid) {
		return ""
	}
	return sid
}

func looksLikeUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i, r := range s {
		switch i {
		case 8, 13, 18, 23:
			if r != '-' {
				return false
			}
		default:
			if !('0' <= r && r <= '9' || 'a' <= r && r <= 'f' || 'A' <= r && r <= 'F') {
				return false
			}
		}
	}
	return true
}

func upsertSessionMapping(ctx context.Context, q mappingExec, itermSID, claudeSID, cassSID, workspace, title string, startedAt int64) error {
	if itermSID == "" {
		return nil
	}
	_, err := q.ExecContext(ctx, `
		INSERT OR REPLACE INTO session_mapping (iterm_session, claude_session, cass_session, workspace, title, started_at)
		VALUES (?, ?, ?, ?, ?, ?)
	`, itermSID, claudeSID, cassSID, workspace, title, startedAt)
	return err
}

func upsertRequestMappingsForSession(ctx context.Context, q mappingQueryer, sess cass.Session, claudeSID string) error {
	if claudeSID == "" && sess.ID == "" {
		return nil
	}
	rows, err := q.QueryContext(ctx, `
		SELECT it2_session_id, min(timestamp)
		FROM api_requests
		WHERE (session_id = ? OR session_id = ?) AND it2_session_id <> ''
		GROUP BY it2_session_id
	`, claudeSID, sess.ID)
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		var itermSID string
		var firstSeen int64
		if err := rows.Scan(&itermSID, &firstSeen); err != nil {
			return err
		}
		startedAt := sess.StartedAt.Unix()
		if startedAt <= 0 {
			startedAt = firstSeen
		}
		if err := upsertSessionMapping(ctx, q, itermSID, claudeSID, sess.ID, sess.Workspace, sess.Title, startedAt); err != nil {
			return err
		}
	}
	return rows.Err()
}

func (s *DB) upsertRequestMappings(ctx context.Context, q mappingQueryer, requests []cass.APIRequest) error {
	type key struct {
		itermSID  string
		claudeSID string
	}
	firstSeen := make(map[key]int64)
	for _, r := range requests {
		if r.IT2SessionID == "" || r.SessionID == "" {
			continue
		}
		k := key{itermSID: r.IT2SessionID, claudeSID: r.SessionID}
		if firstSeen[k] == 0 || r.Timestamp < firstSeen[k] {
			firstSeen[k] = r.Timestamp
		}
	}
	for k, ts := range firstSeen {
		cassSID, workspace, title, startedAt, err := lookupSessionForRequestID(ctx, q, k.claudeSID)
		if err != nil {
			return err
		}
		if startedAt == 0 {
			startedAt = ts
		}
		redactStrings(s.redactor, &workspace, &title)
		if err := upsertSessionMapping(ctx, q, k.itermSID, k.claudeSID, cassSID, workspace, title, startedAt); err != nil {
			return err
		}
	}
	return nil
}

func lookupSessionForRequestID(ctx context.Context, q mappingQueryer, sessionID string) (cassSID, workspace, title string, startedAt int64, err error) {
	if sessionID == "" {
		return "", "", "", 0, nil
	}
	like := "%" + sessionID + ".jsonl"
	err = q.QueryRowContext(ctx, `
		SELECT id, workspace, title, started_at
		FROM sessions
		WHERE id = ? OR source_path LIKE ?
		ORDER BY CASE WHEN id = ? THEN 0 ELSE 1 END, started_at DESC
		LIMIT 1
	`, sessionID, like, sessionID).Scan(&cassSID, &workspace, &title, &startedAt)
	if err == sql.ErrNoRows {
		return "", "", "", 0, nil
	}
	return cassSID, workspace, title, startedAt, err
}

// SaveMapping stores a mapping between iTerm2 session, Claude session, and CASS session IDs.
func (s *DB) SaveMapping(ctx context.Context, itermSID, claudeSID, cassSID, workspace, title string, startedAt int64) error {
	redactStrings(s.redactor, &workspace, &title)
	return upsertSessionMapping(ctx, s.db, itermSID, claudeSID, cassSID, workspace, title, startedAt)
}

// Mappings returns all session mappings, optionally filtered by iTerm2 or Claude session ID.
func (s *DB) Mappings(ctx context.Context, filter string) ([]SessionMapping, error) {
	query := `SELECT iterm_session, claude_session, cass_session, workspace, title, started_at FROM session_mapping`
	var args []any
	if filter != "" {
		query += " WHERE iterm_session LIKE ? OR claude_session LIKE ?"
		args = append(args, "%"+filter+"%", "%"+filter+"%")
	}
	query += " ORDER BY started_at DESC"

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var mappings []SessionMapping
	for rows.Next() {
		var m SessionMapping
		if err := rows.Scan(&m.ItermSession, &m.ClaudeSession, &m.CASSSession, &m.Workspace, &m.Title, &m.StartedAt); err != nil {
			return nil, err
		}
		m.Workspace = expandIndexPath(m.Workspace)
		mappings = append(mappings, m)
	}
	return mappings, rows.Err()
}

// SessionMapping maps between iTerm2, Claude, and CASS session identifiers.
type SessionMapping struct {
	ItermSession  string `json:"iterm_session"`
	ClaudeSession string `json:"claude_session"`
	CASSSession   string `json:"cass_session"`
	Workspace     string `json:"workspace"`
	Title         string `json:"title"`
	StartedAt     int64  `json:"started_at"`
}

// Links returns all session links, optionally filtered by session ID.
func (s *DB) Links(ctx context.Context, sessionID string) ([]cass.SessionLink, error) {
	query := `SELECT source_session, target_session, kind, action, text, timestamp, team_name FROM session_links`
	var args []any
	if sessionID != "" {
		query += " WHERE session_id = ?"
		args = append(args, sessionID)
	}
	query += " ORDER BY timestamp"

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query links: %w", err)
	}
	defer rows.Close()

	var links []cass.SessionLink
	for rows.Next() {
		var l cass.SessionLink
		if err := rows.Scan(&l.SourceSession, &l.TargetSession, &l.Kind, &l.Action, &l.Text, &l.Timestamp, &l.TeamName); err != nil {
			return nil, fmt.Errorf("scan link: %w", err)
		}
		links = append(links, l)
	}
	return links, rows.Err()
}

// Goals returns goal-mode objectives joined with parent session metadata.
func (s *DB) Goals(ctx context.Context, status string, limit int) ([]cass.GoalHit, error) {
	if limit <= 0 {
		limit = 100
	}
	query := `SELECT id, agent, title, workspace, source_path, started_at, ended_at, goals_json FROM sessions WHERE goal_count > 0`
	var args []any
	if status != "" {
		query += ` AND goals_json LIKE ?`
		args = append(args, `%"effective_status":"`+status+`"%`)
	}
	query += ` ORDER BY ended_at DESC LIMIT ?`
	args = append(args, limit)

	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query goals: %w", err)
	}
	defer rows.Close()

	var hits []cass.GoalHit
	for rows.Next() {
		var sessionID, agent, title, workspace, sourcePath, goalsJSON string
		var startedUnix, endedUnix int64
		if err := rows.Scan(&sessionID, &agent, &title, &workspace, &sourcePath, &startedUnix, &endedUnix, &goalsJSON); err != nil {
			return nil, fmt.Errorf("scan goal session: %w", err)
		}
		var goals []cass.Goal
		if err := json.Unmarshal([]byte(goalsJSON), &goals); err != nil {
			continue
		}
		started, ended := "", ""
		if startedUnix > 0 {
			started = time.Unix(startedUnix, 0).Format(time.RFC3339)
		}
		if endedUnix > 0 {
			ended = time.Unix(endedUnix, 0).Format(time.RFC3339)
		}
		for _, g := range goals {
			g = cass.NormalizeGoal(g)
			if status != "" && g.EffectiveStatus != status {
				continue
			}
			hits = append(hits, cass.GoalHit{
				Goal:       g,
				SessionID:  sessionID,
				Agent:      agent,
				Title:      title,
				Workspace:  expandIndexPath(workspace),
				SourcePath: sourceFilename(sourcePath),
				StartedAt:  started,
				EndedAt:    ended,
			})
		}
	}
	return hits, rows.Err()
}

// SessionLabel returns a short label for a session identified by iTerm2 session ID prefix.
type SessionLabel struct {
	ItermSession string `json:"iterm_session"`
	Workspace    string `json:"workspace"`
	Title        string `json:"title"`
}

// ResolveLabels looks up human-readable labels for a set of iTerm2 session ID prefixes.
func (s *DB) ResolveLabels(ctx context.Context, prefixes []string) (map[string]SessionLabel, error) {
	if len(prefixes) == 0 {
		return nil, nil
	}
	result := make(map[string]SessionLabel, len(prefixes))

	// Match prefixes in chunks. A single chained "LIKE ? OR LIKE ? OR ..." over
	// thousands of prefixes overflows SQLite's expression-depth limit
	// (SQLITE_MAX_EXPR_DEPTH, default 1000), so split into batches well under it.
	const batch = 500
	for start := 0; start < len(prefixes); start += batch {
		end := min(start+batch, len(prefixes))
		chunk := prefixes[start:end]

		where := make([]string, len(chunk))
		args := make([]any, len(chunk))
		for i, p := range chunk {
			where[i] = "iterm_session LIKE ?"
			args[i] = p + "%"
		}
		query := fmt.Sprintf(`SELECT iterm_session, workspace, title FROM session_mapping WHERE %s`, strings.Join(where, " OR "))

		rows, err := s.db.QueryContext(ctx, query, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var l SessionLabel
			if err := rows.Scan(&l.ItermSession, &l.Workspace, &l.Title); err != nil {
				rows.Close()
				return nil, err
			}
			// Store by the prefix that matched (only consider this chunk).
			for _, p := range chunk {
				if strings.HasPrefix(l.ItermSession, p) {
					result[p] = l
					break
				}
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		rows.Close()
	}
	return result, nil
}

// GraphData returns combined links and node metadata for the session graph.
// If since is non-zero, only links after that time are included.
func (s *DB) GraphData(ctx context.Context, since time.Time) (*cass.GraphData, error) {
	// Get all links, optionally filtered by time.
	links, err := s.Links(ctx, "")
	if err != nil {
		return nil, fmt.Errorf("graph links: %w", err)
	}

	// Filter by time.
	cutoff := ""
	if !since.IsZero() {
		cutoff = since.Format(time.RFC3339)
	}
	var filtered []cass.SessionLink
	var minTS, maxTS string
	for _, l := range links {
		if cutoff != "" && l.Timestamp != "" && l.Timestamp < cutoff {
			continue
		}
		l.EdgeType = edgeTypeForLink(l)
		filtered = append(filtered, l)
		if l.Timestamp != "" {
			if minTS == "" || l.Timestamp < minTS {
				minTS = l.Timestamp
			}
			if maxTS == "" || l.Timestamp > maxTS {
				maxTS = l.Timestamp
			}
		}
	}

	// Collect unique session IDs (iTerm2 short prefixes) from links.
	seen := map[string]bool{}
	for _, l := range filtered {
		if l.SourceSession != "" {
			seen[l.SourceSession] = true
		}
		if l.TargetSession != "" {
			seen[l.TargetSession] = true
		}
	}

	var prefixes []string
	for id := range seen {
		prefixes = append(prefixes, id)
	}

	// Resolve labels from session_mapping.
	labels, err := s.ResolveLabels(ctx, prefixes)
	if err != nil {
		return nil, fmt.Errorf("graph labels: %w", err)
	}

	// Look up session stats for nodes that have a cass_session mapping.
	type nodeMeta struct {
		ToolCalls int
		Turns     int
		Tokens    int
		IsActive  bool
		TeamName  string
		AgentName string
	}
	nodeStats := map[string]nodeMeta{}
	for id, label := range labels {
		// Query from sessions table via the mapping's cass_session.
		var toolCalls, turns, inputTokens, outputTokens, endedAt int
		var teamName, agentName string
		row := s.db.QueryRowContext(ctx,
			`SELECT s.tool_calls, s.turns, s.input_tokens, s.output_tokens, s.ended_at, s.team_name, s.agent_name
			 FROM session_mapping m
			 JOIN sessions s ON s.id = m.cass_session
			 WHERE m.iterm_session LIKE ?
			 LIMIT 1`,
			label.ItermSession+"%")
		if err := row.Scan(&toolCalls, &turns, &inputTokens, &outputTokens, &endedAt, &teamName, &agentName); err == nil {
			isActive := time.Since(time.Unix(int64(endedAt), 0)) < time.Hour
			nodeStats[id] = nodeMeta{toolCalls, turns, inputTokens + outputTokens, isActive, teamName, agentName}
		}
	}

	// Build a map from agent-name node IDs to session workspace/title via team_configs.
	// Team link nodes have IDs like "researcher@work-team" or "team-lead".
	// team_configs.lead_session_id is the authoritative Claude session UUID for team leads.
	type teamNodeInfo struct {
		Workspace string
		Title     string
		TeamName  string
	}
	teamNodeMeta := map[string]teamNodeInfo{}
	for _, id := range prefixes {
		// Team agent nodes contain '@' (e.g. "researcher@work-team") or are plain agent names.
		// Look them up by joining team_configs with sessions on lead_session_id.
		var workspace, title, teamName string
		row := s.db.QueryRowContext(ctx, `
			SELECT s.workspace, s.title, tc.name
			FROM team_configs tc
			JOIN sessions s ON s.id = tc.lead_session_id
			WHERE tc.lead_agent_id = ? OR (tc.lead_agent_id LIKE ? AND tc.lead_agent_id != '')
			LIMIT 1`, id, id+"@%")
		if err := row.Scan(&workspace, &title, &teamName); err == nil {
			teamNodeMeta[id] = teamNodeInfo{workspace, title, teamName}
		}
	}

	// Build nodes.
	var nodes []cass.GraphNode
	for _, id := range prefixes {
		node := cass.GraphNode{ID: id}
		if label, ok := labels[id]; ok {
			node.Workspace = label.Workspace
			node.Title = label.Title
		}
		if m, ok := nodeStats[id]; ok {
			node.ToolCalls = m.ToolCalls
			node.Turns = m.Turns
			node.Tokens = m.Tokens
			node.IsActive = m.IsActive
			node.TeamName = m.TeamName
			node.AgentName = m.AgentName
		}
		// Enrich team agent nodes with workspace/title from team_configs if not already set.
		if node.Workspace == "" {
			if tm, ok := teamNodeMeta[id]; ok {
				node.Workspace = tm.Workspace
				node.Title = tm.Title
				if node.TeamName == "" {
					node.TeamName = tm.TeamName
				}
			}
		}
		// Team agent node IDs are agent names (often "name@team"); everything
		// else is an iTerm2/session node.
		if node.TeamName != "" || strings.Contains(id, "@") {
			node.NodeType = cass.NodeTypeTeamAgent
		} else {
			node.NodeType = cass.NodeTypeSession
		}
		nodes = append(nodes, node)
	}

	return &cass.GraphData{
		Nodes: nodes,
		Links: filtered,
		TimeRange: cass.TimeRange{
			Min: minTS,
			Max: maxTS,
		},
	}, nil
}

// GraphDataOpts builds graph data honoring the workflow mode and node-type
// filter in opts. WorkflowNone (the zero value) yields the legacy link-centric
// graph. WorkflowCollapsed adds session and workflow nodes with workflow_contains
// edges; WorkflowExpanded additionally adds per-child workflow_agent nodes with
// workflow_spawn edges. The since cutoff filters by the parent session's start
// time so async workflows with no own timestamp still appear.
func (s *DB) GraphDataOpts(ctx context.Context, since time.Time, opts cass.GraphOptions) (*cass.GraphData, error) {
	if opts.Workflow == "" || opts.Workflow == cass.WorkflowNone {
		g, err := s.GraphData(ctx, since)
		if err != nil {
			return nil, err
		}
		if len(opts.NodeTypes) > 0 {
			filterGraphNodes(g, opts)
		}
		return g, nil
	}

	workflows, err := s.Workflows(ctx, "")
	if err != nil {
		return nil, fmt.Errorf("graph workflows: %w", err)
	}
	subagents, err := s.GraphSubagents(ctx)
	if err != nil {
		return nil, fmt.Errorf("graph subagents: %w", err)
	}

	// Set of all indexed session ids, so a codex subagent whose AgentID is its
	// own peer session can collapse onto that session node instead of a stub.
	indexedSessions := map[string]bool{}
	if idRows, err := s.db.QueryContext(ctx, `SELECT id FROM sessions`); err == nil {
		for idRows.Next() {
			var id string
			if idRows.Scan(&id) == nil {
				indexedSessions[id] = true
			}
		}
		idRows.Close()
	}

	// Group fan-out by parent session, filtering by the parent session's start
	// time against the since cutoff.
	parentIDs := map[string]bool{}
	for _, w := range workflows {
		parentIDs[w.ParentSessionID] = true
	}
	for _, r := range subagents {
		parentIDs[r.ParentSessionID] = true
	}
	type sessMeta struct {
		title, workspace, gitCommonDir string
		startedAt, endedAt             int64
	}
	sessions := map[string]sessMeta{}
	for id := range parentIDs {
		var m sessMeta
		row := s.db.QueryRowContext(ctx,
			`SELECT title, workspace, git_common_dir, started_at, ended_at FROM sessions WHERE id = ?`, id)
		if err := row.Scan(&m.title, &m.workspace, &m.gitCommonDir, &m.startedAt, &m.endedAt); err == nil {
			sessions[id] = m
		}
	}

	cutoff := int64(0)
	if !since.IsZero() {
		cutoff = since.Unix()
	}

	var nodes []cass.GraphNode
	var links []cass.SessionLink

	inWindow := func(id string) bool {
		sm, ok := sessions[id]
		if !ok {
			return false
		}
		return !(cutoff > 0 && sm.startedAt > 0 && sm.startedAt < cutoff)
	}

	// Bucket workflows and subagent runs under in-window parent sessions.
	bySession := map[string][]WorkflowRow{}
	for _, w := range workflows {
		if inWindow(w.ParentSessionID) {
			bySession[w.ParentSessionID] = append(bySession[w.ParentSessionID], w)
		}
	}
	subBySession := map[string][]GraphSubagentRow{}
	for _, r := range subagents {
		if inWindow(r.ParentSessionID) {
			subBySession[r.ParentSessionID] = append(subBySession[r.ParentSessionID], r)
		}
	}

	var minTS, maxTS int64
	track := func(ts int64) {
		if ts <= 0 {
			return
		}
		if minTS == 0 || ts < minTS {
			minTS = ts
		}
		if ts > maxTS {
			maxTS = ts
		}
	}

	// Stable ordering: sessions (union of workflow and subagent parents) by
	// start time then id.
	sessSet := map[string]bool{}
	for id := range bySession {
		sessSet[id] = true
	}
	for id := range subBySession {
		sessSet[id] = true
	}
	sessIDs := make([]string, 0, len(sessSet))
	for id := range sessSet {
		sessIDs = append(sessIDs, id)
	}
	sort.Slice(sessIDs, func(i, j int) bool {
		a, b := sessions[sessIDs[i]], sessions[sessIDs[j]]
		if a.startedAt != b.startedAt {
			return a.startedAt < b.startedAt
		}
		return sessIDs[i] < sessIDs[j]
	})

	for _, sid := range sessIDs {
		sm := sessions[sid]
		runs := bySession[sid]
		workflowNames := make([]string, 0, len(runs))
		for _, w := range runs {
			workflowNames = append(workflowNames, firstNonEmptyStr(w.Name, w.RunID))
		}
		if opts.IncludeNode(cass.NodeTypeSession) {
			nodes = append(nodes, cass.GraphNode{
				ID:            sid,
				NodeType:      cass.NodeTypeSession,
				Workspace:     sm.workspace,
				GitCommonDir:  sm.gitCommonDir,
				Title:         sm.title,
				StartedAt:     sm.startedAt,
				WorkflowCount: len(runs),
				WorkflowNames: workflowNames,
			})
		}
		track(sm.startedAt)
		track(sm.endedAt)

		for _, w := range runs {
			if opts.IncludeNode(cass.NodeTypeWorkflow) {
				nodes = append(nodes, cass.GraphNode{
					ID:                w.RunID,
					NodeType:          cass.NodeTypeWorkflow,
					ParentSessionID:   sid,
					Workspace:         sm.workspace,
					Title:             firstNonEmptyStr(w.Name, w.RunID),
					Name:              w.Name,
					TaskID:            w.TaskID,
					Description:       w.Description,
					Summary:           w.Summary,
					ScriptPath:        w.ScriptPath,
					TranscriptDir:     w.TranscriptDir,
					SourcePath:        w.SourcePath,
					Status:            w.Status,
					AgentCount:        w.AgentCount,
					JournalEventCount: w.JournalEventCount,
					StartedAt:         posOrZero(w.StartedAt),
					CompletedAt:       posOrZero(w.CompletedAt),
				})
				// session -> workflow containment edge.
				links = append(links, cass.SessionLink{
					SourceSession: sid,
					TargetSession: w.RunID,
					EdgeType:      cass.EdgeWorkflowContains,
					Action:        "workflow_contains",
					Timestamp:     rfc3339OrEmpty(w.StartedAt),
				})
			}
			track(posOrZero(w.StartedAt))
			track(posOrZero(w.CompletedAt))

			if opts.Workflow == cass.WorkflowExpanded && opts.IncludeNode(cass.NodeTypeWorkflowAgent) {
				var agents []cass.WorkflowAgent
				if w.AgentsJSON != "" && w.AgentsJSON != "[]" {
					_ = json.Unmarshal([]byte(w.AgentsJSON), &agents)
				}
				for i := 0; i < max(w.AgentCount, len(agents)); i++ {
					var a cass.WorkflowAgent
					if i < len(agents) {
						a = agents[i]
					}
					childID := fmt.Sprintf("%s#%d", w.RunID, i)
					if a.ID != "" {
						childID = w.RunID + "#" + a.ID
					}
					title := workflowAgentGraphTitle(a, i)
					status := firstNonEmptyStr(a.Status, w.Status)
					nodes = append(nodes, cass.GraphNode{
						ID:                 childID,
						NodeType:           cass.NodeTypeWorkflowAgent,
						ParentSessionID:    sid,
						WorkflowRunID:      w.RunID,
						Workspace:          sm.workspace,
						Title:              title,
						WorkflowAgentIndex: i,
						Label:              firstNonEmptyStr(a.Label, a.Phase),
						Phase:              a.Phase,
						AgentType:          a.AgentType,
						Status:             status,
						ToolCalls:          a.ToolCalls,
						Tokens:             a.Tokens,
					})
					links = append(links, cass.SessionLink{
						SourceSession: w.RunID,
						TargetSession: childID,
						EdgeType:      cass.EdgeWorkflowSpawn,
						Action:        "workflow_spawn",
					})
				}
			}
		}

		// Subagent runs spawned directly by the session (Task or codex
		// spawn_agent), as session -> subagent nodes and edges. When the
		// AgentID is itself an indexed session (codex spawned agents are peer
		// rollout sessions), emit only the edge and let the real session node
		// stand in, rather than a duplicate stub.
		if opts.IncludeNode(cass.NodeTypeSubagent) {
			for _, r := range subBySession[sid] {
				if !indexedSessions[r.AgentID] {
					nodes = append(nodes, cass.GraphNode{
						ID:              r.AgentID,
						NodeType:        cass.NodeTypeSubagent,
						ParentSessionID: sid,
						Workspace:       sm.workspace,
						Title:           firstNonEmptyStr(r.Description, r.AgentDefDescription, r.AgentType, r.AgentID),
						Name:            r.AgentType,
						Description:     firstNonEmptyStr(r.Description, r.AgentDefDescription),
						Status:          r.Status,
						StartedAt:       posOrZero(r.StartedAt),
						Tokens:          r.TotalTokens,
					})
				}
				links = append(links, cass.SessionLink{
					SourceSession: sid,
					TargetSession: r.AgentID,
					EdgeType:      cass.EdgeSubagentSpawn,
					Action:        "subagent_spawn",
					Timestamp:     rfc3339OrEmpty(r.StartedAt),
				})
				track(posOrZero(r.StartedAt))
			}
		}
	}

	tr := cass.TimeRange{}
	if minTS > 0 {
		tr.Min = time.Unix(minTS, 0).UTC().Format(time.RFC3339)
	}
	if maxTS > 0 {
		tr.Max = time.Unix(maxTS, 0).UTC().Format(time.RFC3339)
	}
	return &cass.GraphData{Nodes: nodes, Links: links, TimeRange: tr}, nil
}

func workflowAgentGraphTitle(a cass.WorkflowAgent, index int) string {
	if a.Label != "" {
		return a.Label
	}
	if a.Title != "" && !workflowAgentTitleLooksLikePrompt(a.Title) {
		return a.Title
	}
	if a.AgentType != "" {
		return fmt.Sprintf("%s %d", a.AgentType, index+1)
	}
	return fmt.Sprintf("agent %d", index+1)
}

func workflowAgentTitleLooksLikePrompt(title string) bool {
	t := strings.TrimSpace(title)
	if t == "" {
		return false
	}
	lower := strings.ToLower(t)
	return len(t) > 72 || strings.HasPrefix(lower, "you are ") || strings.Contains(t, "READ THESE FILES FIRST")
}

// filterGraphNodes drops nodes (and links touching them) whose node_type is not
// in opts.NodeTypes. Used to apply the node_type filter to the legacy graph.
func filterGraphNodes(g *cass.GraphData, opts cass.GraphOptions) {
	keep := map[string]bool{}
	var nodes []cass.GraphNode
	for _, n := range g.Nodes {
		if opts.IncludeNode(n.NodeType) {
			keep[n.ID] = true
			nodes = append(nodes, n)
		}
	}
	var links []cass.SessionLink
	for _, l := range g.Links {
		if keep[l.SourceSession] && keep[l.TargetSession] {
			links = append(links, l)
		}
	}
	g.Nodes = nodes
	g.Links = links
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func posOrZero(u int64) int64 {
	if u <= 0 {
		return 0
	}
	return u
}

func rfc3339OrEmpty(u int64) string {
	if u <= 0 {
		return ""
	}
	return time.Unix(u, 0).UTC().Format(time.RFC3339)
}

// edgeTypeForLink maps a legacy SessionLink (kind/action) to a normalized
// EdgeType constant. iTerm2 splits are detected by action; team and
// observation links map by kind.
func edgeTypeForLink(l cass.SessionLink) string {
	switch l.Kind {
	case "team":
		if strings.Contains(l.Action, "spawn") {
			return cass.EdgeTeamSpawn
		}
		return cass.EdgeTeamMessage
	case "observation":
		return cass.EdgeItermObserve
	case "message":
		if strings.Contains(l.Action, "split") {
			return cass.EdgeItermSplit
		}
		return cass.EdgeItermMessage
	}
	// Fall back on action when kind is unset.
	switch {
	case strings.Contains(l.Action, "split"):
		return cass.EdgeItermSplit
	case strings.Contains(l.Action, "spawn"):
		return cass.EdgeTeamSpawn
	case strings.HasPrefix(l.Action, "get-"):
		return cass.EdgeItermObserve
	default:
		return cass.EdgeItermMessage
	}
}

// BatchIndexRequests adds or updates API request records atomically.
func (s *DB) BatchIndexRequests(ctx context.Context, requests []cass.APIRequest) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()

	stmt, err := tx.PrepareContext(ctx, `
		INSERT OR REPLACE INTO api_requests (
			id, session_id, request_id, timestamp,
			method,
			model, model_family, purpose,
			input_tokens, output_tokens, cache_read_tokens, cache_creation_tokens,
			system_prompt_bytes, tool_definition_bytes, conversation_bytes, total_request_bytes,
			rl_5h_utilization, rl_5h_reset, rl_7d_utilization, rl_7d_reset,
			rl_model_bucket, rl_model_utilization, rl_model_reset, rl_representative_claim,
			status_code, stop_reason, duration_ms,
			source_file, source_hash, indexed_at,
			it2_session_id, client_pid,
			user_hash, account_uuid, org_id,
			context_breakdown_json
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`)
	if err != nil {
		return fmt.Errorf("prepare api_requests: %w", err)
	}
	defer stmt.Close()

	now := time.Now().Unix()
	for _, r := range requests {
		r.SourceFile = storedSourcePath(s.redactor, r.SourceFile)
		redactStrings(s.redactor, &r.Model, &r.ModelFamily, &r.Purpose, &r.StopReason)
		breakdownJSON := "{}"
		if r.Breakdown != nil {
			breakdown := *r.Breakdown
			breakdown.ToolBytes = redactCounts(s.redactor, breakdown.ToolBytes)
			breakdown.MCPServerBytes = redactCounts(s.redactor, breakdown.MCPServerBytes)
			breakdown.SystemBlockBytes = redactCounts(s.redactor, breakdown.SystemBlockBytes)
			breakdown.SkillNames = copyEdit(breakdown.SkillNames, func(name *string) { redactStrings(s.redactor, name) })
			if b, err := json.Marshal(breakdown); err == nil {
				breakdownJSON = string(b)
			}
		}

		_, err := stmt.ExecContext(ctx,
			r.ID, r.SessionID, r.RequestID, r.Timestamp,
			r.Method,
			r.Model, r.ModelFamily, r.Purpose,
			r.InputTokens, r.OutputTokens, r.CacheReadTokens, r.CacheCreationTokens,
			r.SystemPromptBytes, r.ToolDefinitionBytes, r.ConversationBytes, r.TotalRequestBytes,
			r.RateLimits.Utilization5h, r.RateLimits.Reset5h,
			r.RateLimits.Utilization7d, r.RateLimits.Reset7d,
			r.RateLimits.ModelBucket, r.RateLimits.ModelUtilization, r.RateLimits.ModelReset,
			r.RateLimits.RepresentativeClaim,
			r.StatusCode, r.StopReason, r.DurationMs,
			r.SourceFile, r.SourceHash, now,
			r.IT2SessionID, r.ClientPID,
			r.UserHash, r.AccountUUID, r.OrgID,
			breakdownJSON,
		)
		if err != nil {
			return fmt.Errorf("insert request %s: %w", r.ID, err)
		}
	}
	if err := s.upsertRequestMappings(ctx, tx, requests); err != nil {
		return fmt.Errorf("map artifact requests: %w", err)
	}

	return tx.Commit()
}

// SaveRateLimitSnapshots stores rate-limit utilization data points.
func (s *DB) SaveRateLimitSnapshots(ctx context.Context, snapshots []cass.RateLimitSnapshot) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin tx: %w", err)
	}
	defer tx.Rollback()

	stmt, err := tx.PrepareContext(ctx, `
		INSERT OR IGNORE INTO rate_limit_snapshots (timestamp, bucket, utilization, reset_at)
		VALUES (?, ?, ?, ?)
	`)
	if err != nil {
		return fmt.Errorf("prepare rl snapshots: %w", err)
	}
	defer stmt.Close()

	for _, s := range snapshots {
		// Store global 5h bucket.
		if s.Utilization5h > 0 || s.Reset5h > 0 {
			stmt.ExecContext(ctx, s.Timestamp, "5h", s.Utilization5h, s.Reset5h)
		}
		// Store global 7d bucket.
		if s.Utilization7d > 0 || s.Reset7d > 0 {
			stmt.ExecContext(ctx, s.Timestamp, "7d", s.Utilization7d, s.Reset7d)
		}
		// Store per-model sub-bucket.
		if s.ModelBucket != "" {
			stmt.ExecContext(ctx, s.Timestamp, s.ModelBucket, s.ModelUtilization, s.ModelReset)
		}
	}

	return tx.Commit()
}

// QueryRequests returns API requests ordered newest first. When sessionID is
// non-empty, it returns requests linked to that session.
func (s *DB) QueryRequests(ctx context.Context, sessionID string) ([]cass.APIRequest, error) {
	return s.QueryRequestsFiltered(ctx, cass.APIRequestFilter{SessionID: sessionID})
}

// QueryRequestsFiltered returns API requests matching f, ordered newest first.
func (s *DB) QueryRequestsFiltered(ctx context.Context, f cass.APIRequestFilter) ([]cass.APIRequest, error) {
	query := `
		SELECT id, session_id, request_id, timestamp,
			method,
			model, model_family, purpose,
			input_tokens, output_tokens, cache_read_tokens, cache_creation_tokens,
			system_prompt_bytes, tool_definition_bytes, conversation_bytes, total_request_bytes,
			rl_5h_utilization, rl_5h_reset, rl_7d_utilization, rl_7d_reset,
			rl_model_bucket, rl_model_utilization, rl_model_reset, rl_representative_claim,
			status_code, stop_reason, duration_ms,
			source_file, source_hash,
			it2_session_id, client_pid,
			user_hash, account_uuid, org_id,
			context_breakdown_json
		FROM api_requests
	`
	var where []string
	var args []any
	if f.SessionID != "" {
		where = append(where, `(session_id = ?
			OR session_id IN (SELECT claude_session FROM session_mapping WHERE cass_session = ? AND claude_session <> '')
			OR (session_id = '' AND it2_session_id = ?))`)
		args = append(args, f.SessionID, f.SessionID, f.SessionID)
	}
	if f.Since > 0 {
		where = append(where, "timestamp >= ?")
		args = append(args, f.Since)
	}
	if f.ModelFamily != "" {
		where = append(where, "model_family = ?")
		args = append(args, f.ModelFamily)
	}
	if f.Purpose != "" {
		where = append(where, "purpose = ?")
		args = append(args, f.Purpose)
	}
	if len(where) > 0 {
		query += " WHERE " + strings.Join(where, " AND ")
	}
	query += ` ORDER BY timestamp DESC, id DESC`
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("query requests: %w", err)
	}
	defer rows.Close()

	var results []cass.APIRequest
	for rows.Next() {
		var r cass.APIRequest
		var breakdownJSON string
		if err := rows.Scan(
			&r.ID, &r.SessionID, &r.RequestID, &r.Timestamp, &r.Method,
			&r.Model, &r.ModelFamily, &r.Purpose,
			&r.InputTokens, &r.OutputTokens, &r.CacheReadTokens, &r.CacheCreationTokens,
			&r.SystemPromptBytes, &r.ToolDefinitionBytes, &r.ConversationBytes, &r.TotalRequestBytes,
			&r.RateLimits.Utilization5h, &r.RateLimits.Reset5h,
			&r.RateLimits.Utilization7d, &r.RateLimits.Reset7d,
			&r.RateLimits.ModelBucket, &r.RateLimits.ModelUtilization, &r.RateLimits.ModelReset,
			&r.RateLimits.RepresentativeClaim,
			&r.StatusCode, &r.StopReason, &r.DurationMs,
			&r.SourceFile, &r.SourceHash,
			&r.IT2SessionID, &r.ClientPID,
			&r.UserHash, &r.AccountUUID, &r.OrgID,
			&breakdownJSON,
		); err != nil {
			return nil, fmt.Errorf("scan request: %w", err)
		}
		r.SourceFile = sourceFilename(r.SourceFile)
		if breakdownJSON != "" && breakdownJSON != "{}" {
			var bd cass.ContextBreakdown
			if err := json.Unmarshal([]byte(breakdownJSON), &bd); err == nil {
				r.Breakdown = &bd
			}
		}
		results = append(results, r)
	}
	return results, rows.Err()
}

// RateLimitTrend returns rate-limit utilization over time for a given bucket.
func (s *DB) RateLimitTrend(ctx context.Context, bucket string, since time.Time) ([]cass.RateLimitSnapshot, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT timestamp, utilization, reset_at
		FROM rate_limit_snapshots
		WHERE bucket = ? AND timestamp >= ?
		ORDER BY timestamp
	`, bucket, since.Unix())
	if err != nil {
		return nil, fmt.Errorf("rl trend: %w", err)
	}
	defer rows.Close()

	var results []cass.RateLimitSnapshot
	for rows.Next() {
		var ts, resetAt int64
		var util float64
		if err := rows.Scan(&ts, &util, &resetAt); err != nil {
			return nil, fmt.Errorf("scan rl: %w", err)
		}
		snap := cass.RateLimitSnapshot{Timestamp: ts}
		switch bucket {
		case "5h":
			snap.Utilization5h = util
			snap.Reset5h = resetAt
		case "7d":
			snap.Utilization7d = util
			snap.Reset7d = resetAt
		default:
			snap.ModelBucket = bucket
			snap.ModelUtilization = util
			snap.ModelReset = resetAt
		}
		results = append(results, snap)
	}
	return results, rows.Err()
}

// APIRequestCount returns the number of indexed API requests.
func (s *DB) APIRequestCount(ctx context.Context) (int, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `SELECT count(*) FROM api_requests`).Scan(&count)
	return count, err
}

// DailyTokenRow holds per-day aggregate token counts from api_requests.
type DailyTokenRow struct {
	Day                 string `json:"day"`
	InputTokens         int    `json:"input_tokens"`
	OutputTokens        int    `json:"output_tokens"`
	CacheReadTokens     int    `json:"cache_read_tokens"`
	CacheCreationTokens int    `json:"cache_creation_tokens"`
	SystemPromptBytes   int    `json:"system_prompt_bytes"`
	ToolDefinitionBytes int    `json:"tool_definition_bytes"`
	ConversationBytes   int    `json:"conversation_bytes"`
	Requests            int    `json:"requests"`
}

// DailyTokenUsage returns per-day token totals from api_requests for the given window.
// after zero means no lower bound.
func (s *DB) DailyTokenUsage(ctx context.Context, after time.Time) ([]DailyTokenRow, error) {
	where := "WHERE timestamp > 0"
	var args []any
	if !after.IsZero() {
		where += " AND timestamp >= ?"
		args = append(args, after.Unix())
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT
			date(timestamp, 'unixepoch') as day,
			coalesce(sum(input_tokens), 0),
			coalesce(sum(output_tokens), 0),
			coalesce(sum(cache_read_tokens), 0),
			coalesce(sum(cache_creation_tokens), 0),
			coalesce(sum(system_prompt_bytes), 0),
			coalesce(sum(tool_definition_bytes), 0),
			coalesce(sum(conversation_bytes), 0),
			count(*) as requests
		FROM api_requests `+where+`
		GROUP BY day ORDER BY day`, args...)
	if err != nil {
		return nil, fmt.Errorf("daily token usage: %w", err)
	}
	defer rows.Close()

	var result []DailyTokenRow
	for rows.Next() {
		var r DailyTokenRow
		if err := rows.Scan(
			&r.Day, &r.InputTokens, &r.OutputTokens, &r.CacheReadTokens, &r.CacheCreationTokens,
			&r.SystemPromptBytes, &r.ToolDefinitionBytes, &r.ConversationBytes, &r.Requests,
		); err != nil {
			return nil, fmt.Errorf("scan daily tokens: %w", err)
		}
		result = append(result, r)
	}
	return result, rows.Err()
}

// TeamConfig holds the parsed config.json for a Claude Code agent team.
type TeamConfig struct {
	Name          string       `json:"name"`
	LeadSessionID string       `json:"lead_session_id"` // authoritative FK to Claude session UUID.
	LeadAgentID   string       `json:"lead_agent_id"`
	Description   string       `json:"description"`
	CreatedAt     int64        `json:"created_at"`
	MembersJSON   string       `json:"members_json"` // raw JSON array of member objects.
	Members       []TeamMember `json:"members,omitempty"`
}

// TeamMember is one normalized member row from a team config.
type TeamMember struct {
	TeamName          string `json:"team_name"`
	Ordinal           int    `json:"ordinal"`
	AgentID           string `json:"agent_id"`
	Name              string `json:"name"`
	AgentType         string `json:"agent_type"`
	Model             string `json:"model,omitempty"`
	Color             string `json:"color,omitempty"`
	Prompt            string `json:"prompt,omitempty"`
	BackendType       string `json:"backend_type,omitempty"`
	IsActive          bool   `json:"is_active,omitempty"`
	JoinedAt          int64  `json:"joined_at,omitempty"`
	TmuxPaneID        string `json:"tmux_pane_id,omitempty"`
	CWD               string `json:"cwd,omitempty"`
	SubscriptionsJSON string `json:"subscriptions_json,omitempty"`
}

// SaveTeamConfig upserts a team config record.
func (s *DB) SaveTeamConfig(ctx context.Context, tc TeamConfig) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin team config: %w", err)
	}
	defer tx.Rollback()

	oldName := tc.Name
	redactStrings(s.redactor, &tc.Name, &tc.Description)
	if tc.Name != oldName {
		if _, err := tx.ExecContext(ctx, "DELETE FROM team_configs WHERE name = ?", oldName); err != nil {
			return fmt.Errorf("remove old team name: %w", err)
		}
	}
	members := tc.Members
	if tc.MembersJSON == "" {
		tc.MembersJSON = "[]"
		if len(members) > 0 {
			if b, err := json.Marshal(members); err == nil {
				tc.MembersJSON = string(b)
			}
		}
	}
	tc.MembersJSON = redactJSONText(s.redactor, tc.MembersJSON)
	if len(members) == 0 && tc.MembersJSON != "" && tc.MembersJSON != "[]" {
		_ = json.Unmarshal([]byte(tc.MembersJSON), &members)
	}

	_, err = tx.ExecContext(ctx, `
		INSERT OR REPLACE INTO team_configs
			(name, lead_session_id, lead_agent_id, description, created_at, members_json, indexed_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`,
		tc.Name, tc.LeadSessionID, tc.LeadAgentID, tc.Description, tc.CreatedAt,
		tc.MembersJSON, time.Now().Unix(),
	)
	if err != nil {
		return fmt.Errorf("save team config %s: %w", tc.Name, err)
	}

	if _, err := tx.ExecContext(ctx, `DELETE FROM team_members WHERE team_name IN (?, ?)`, tc.Name, oldName); err != nil {
		return fmt.Errorf("clear team members %s: %w", tc.Name, err)
	}
	stmt, err := tx.PrepareContext(ctx, `
		INSERT INTO team_members (
			team_name, ordinal, agent_id, name, agent_type, model, color,
			prompt, backend_type, is_active, joined_at, tmux_pane_id,
			cwd, subscriptions_json, indexed_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
	`)
	if err != nil {
		return fmt.Errorf("prepare team members: %w", err)
	}
	defer stmt.Close()

	now := time.Now().Unix()
	for i, m := range members {
		redactStrings(s.redactor, &m.TeamName, &m.Name, &m.AgentType, &m.Model, &m.Color,
			&m.Prompt, &m.BackendType, &m.CWD)
		m.SubscriptionsJSON = redactJSONText(s.redactor, m.SubscriptionsJSON)
		if m.TeamName == "" {
			m.TeamName = tc.Name
		}
		if m.Ordinal == 0 {
			m.Ordinal = i
		}
		active := 0
		if m.IsActive {
			active = 1
		}
		if _, err := stmt.ExecContext(ctx,
			m.TeamName, m.Ordinal, m.AgentID, m.Name, m.AgentType, m.Model, m.Color,
			m.Prompt, m.BackendType, active, m.JoinedAt, m.TmuxPaneID,
			m.CWD, firstNonEmptyStr(m.SubscriptionsJSON, "[]"), now,
		); err != nil {
			return fmt.Errorf("insert team member %s/%s: %w", tc.Name, m.AgentID, err)
		}
	}
	return tx.Commit()
}

// TeamConfigs returns all indexed team configurations.
func (s *DB) TeamConfigs(ctx context.Context) ([]TeamConfig, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT name, lead_session_id, lead_agent_id, description, created_at, members_json
		FROM team_configs ORDER BY name`)
	if err != nil {
		return nil, fmt.Errorf("team configs: %w", err)
	}
	defer rows.Close()
	var result []TeamConfig
	for rows.Next() {
		var tc TeamConfig
		if err := rows.Scan(&tc.Name, &tc.LeadSessionID, &tc.LeadAgentID, &tc.Description, &tc.CreatedAt, &tc.MembersJSON); err != nil {
			return nil, fmt.Errorf("scan team config: %w", err)
		}
		result = append(result, tc)
	}
	return result, rows.Err()
}

// TeamMembers returns normalized team member rows. If teamName is empty, it
// returns members for every indexed team.
func (s *DB) TeamMembers(ctx context.Context, teamName string) ([]TeamMember, error) {
	where := ""
	var args []any
	if teamName != "" {
		where = "WHERE team_name = ?"
		args = append(args, teamName)
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT team_name, ordinal, agent_id, name, agent_type, model, color,
			prompt, backend_type, is_active, joined_at, tmux_pane_id,
			cwd, subscriptions_json
		FROM team_members `+where+`
		ORDER BY team_name, ordinal`, args...)
	if err != nil {
		return nil, fmt.Errorf("team members: %w", err)
	}
	defer rows.Close()

	var out []TeamMember
	for rows.Next() {
		var m TeamMember
		var active int
		if err := rows.Scan(
			&m.TeamName, &m.Ordinal, &m.AgentID, &m.Name, &m.AgentType,
			&m.Model, &m.Color, &m.Prompt, &m.BackendType, &active,
			&m.JoinedAt, &m.TmuxPaneID, &m.CWD, &m.SubscriptionsJSON,
		); err != nil {
			return nil, fmt.Errorf("scan team member: %w", err)
		}
		m.IsActive = active != 0
		m.CWD = expandIndexPath(m.CWD)
		out = append(out, m)
	}
	return out, rows.Err()
}

// buildIdentity returns the project-identity lines of the FTS blob:
// workspace, source path, git common dir and branch. These trail the blob so
// that browse-mode previews, which read the first bytes of the content column,
// show conversation text instead of path boilerplate. FTS matching is
// position-independent.
//
// The FTS5 unicode61 tokenizer splits on '/' and '-', so a raw path also
// yields its basename as a token; no basename is emitted separately.
func buildIdentity(sess cass.Session) string {
	var b strings.Builder
	for _, f := range []struct{ label, value string }{
		{"workspace", sess.Workspace},
		{"source", sess.SourcePath},
		{"git", sess.GitCommonDir},
		{"branch", sess.Branch},
	} {
		if f.value == "" {
			continue
		}
		b.WriteString(f.label)
		b.WriteByte(' ')
		b.WriteString(f.value)
		b.WriteByte('\n')
	}
	return b.String()
}

// buildContent concatenates all message content for full-text indexing.
func buildContent(sess cass.Session) string {
	var b strings.Builder
	for _, goal := range sess.Goals {
		if goal.Objective == "" {
			continue
		}
		b.WriteString("goal ")
		if status := cass.GoalEffectiveStatus(goal); status != "" {
			b.WriteString(status)
			b.WriteByte(' ')
		}
		b.WriteString(goal.Objective)
		b.WriteByte('\n')
		for _, gate := range goal.CompletionGates {
			if gate.Name == "" {
				continue
			}
			b.WriteString("goal gate ")
			if gate.Status != "" {
				b.WriteString(gate.Status)
				b.WriteByte(' ')
			}
			b.WriteString(gate.Name)
			b.WriteByte('\n')
		}
	}
	for _, skill := range sess.Skills {
		if skill.Name == "" {
			continue
		}
		b.WriteString("skill ")
		if skill.Kind != "" {
			b.WriteString(skill.Kind)
			b.WriteByte(' ')
		}
		b.WriteString(skill.Name)
		if skill.Path != "" {
			b.WriteByte(' ')
			b.WriteString(skill.Path)
		}
		b.WriteByte('\n')
	}
	for _, wf := range sess.Workflows {
		if wf.Name == "" && wf.Description == "" && wf.RunID == "" {
			continue
		}
		b.WriteString("workflow ")
		if wf.Status != "" {
			b.WriteString(wf.Status)
			b.WriteByte(' ')
		}
		b.WriteString(wf.RunID)
		if wf.Name != "" {
			b.WriteByte(' ')
			b.WriteString(wf.Name)
		}
		if wf.Description != "" {
			b.WriteByte(' ')
			b.WriteString(wf.Description)
		}
		b.WriteByte('\n')
		for _, p := range wf.Phases {
			if p.Title == "" {
				continue
			}
			b.WriteString("workflow phase ")
			b.WriteString(p.Title)
			if p.Detail != "" {
				b.WriteByte(' ')
				b.WriteString(p.Detail)
			}
			b.WriteByte('\n')
		}
		for _, a := range wf.Agents {
			b.WriteString("workflow agent ")
			b.WriteString(a.ID)
			for _, s := range []string{a.Label, a.Phase, a.AgentType, a.Model, a.LastToolName, a.LastToolSummary} {
				if s != "" {
					b.WriteByte(' ')
					b.WriteString(s)
				}
			}
			b.WriteByte('\n')
		}
		for _, line := range wf.Logs {
			b.WriteString("workflow log ")
			b.WriteString(line)
			b.WriteByte('\n')
		}
		// The run's input and return value are where a workflow's conclusions
		// live; without them a run is only searchable by its label.
		if wf.Args != "" {
			b.WriteString("workflow args ")
			b.WriteString(wf.Args)
			b.WriteByte('\n')
		}
		if wf.Result != "" {
			b.WriteString("workflow result ")
			b.WriteString(wf.Result)
			b.WriteByte('\n')
		}
	}
	for _, art := range sess.Artifacts {
		if art.URL == "" {
			continue
		}
		b.WriteString("artifact ")
		b.WriteString(art.Kind)
		b.WriteByte(' ')
		b.WriteString(art.URL)
		if art.Title != "" {
			b.WriteByte(' ')
			b.WriteString(art.Title)
		}
		b.WriteByte('\n')
	}
	for _, msg := range sess.Messages {
		if msg.Content == "" {
			continue
		}
		b.WriteString(msg.Content)
		b.WriteByte('\n')
	}
	b.WriteString(buildIdentity(sess))
	return b.String()
}

func goalCounts(goals []cass.Goal) (total, active, completed int) {
	total = len(goals)
	for _, g := range goals {
		switch cass.GoalEffectiveStatus(g) {
		case "complete", "completed":
			completed++
		case "active", "blocked":
			active++
		}
	}
	return total, active, completed
}

func normalizeGoals(goals []cass.Goal) []cass.Goal {
	if len(goals) == 0 {
		return goals
	}
	out := make([]cass.Goal, len(goals))
	for i, goal := range goals {
		out[i] = cass.NormalizeGoal(goal)
	}
	return out
}

func skillCounts(skills []cass.SkillUse) (total, selected, loaded int) {
	total = len(skills)
	for _, s := range skills {
		switch s.Kind {
		case "selected":
			selected++
		case "loaded":
			loaded++
		}
	}
	return total, selected, loaded
}

func skillCountsAsUse(kind string) bool {
	switch kind {
	case "selected", "loaded":
		return true
	default:
		return false
	}
}
