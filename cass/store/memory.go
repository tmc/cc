package store

import (
	"context"
	"database/sql"
	"fmt"
	"path/filepath"
	"time"

	"github.com/tmc/cc/cass"
	"github.com/tmc/cc/internal/indexredact"
)

// The external-content full-text index refers to the redacted file rows.
// Explicit integer row IDs keep its postings stable across VACUUM.
const memorySchema = `
	CREATE TABLE IF NOT EXISTS memory_files (
		id INTEGER PRIMARY KEY,
		root_key TEXT NOT NULL,
		project_key TEXT NOT NULL,
		path_key TEXT NOT NULL UNIQUE,
		project TEXT NOT NULL,
		path TEXT NOT NULL,
		name TEXT NOT NULL,
		description TEXT NOT NULL,
		type TEXT NOT NULL,
		modified_at INTEGER NOT NULL,
		body TEXT NOT NULL
	);
	CREATE INDEX IF NOT EXISTS idx_memory_root ON memory_files(root_key, project_key);
	CREATE VIRTUAL TABLE IF NOT EXISTS memory_fts USING fts5(
		project, path, name, description, type, body, content=memory_files, content_rowid=id
	);
	INSERT INTO memory_fts(memory_fts, rank) SELECT 'secure-delete', 1
		WHERE NOT EXISTS (SELECT 1 FROM memory_fts_config WHERE k='secure-delete' AND v=1);
	CREATE TRIGGER IF NOT EXISTS memory_files_insert AFTER INSERT ON memory_files BEGIN
		INSERT INTO memory_fts(rowid, project, path, name, description, type, body)
		VALUES (new.id, new.project, new.path, new.name, new.description, new.type, new.body);
	END;
	CREATE TRIGGER IF NOT EXISTS memory_files_delete AFTER DELETE ON memory_files BEGIN
		INSERT INTO memory_fts(memory_fts, rowid, project, path, name, description, type, body)
		VALUES ('delete', old.id, old.project, old.path, old.name, old.description, old.type, old.body);
	END;
	CREATE TABLE IF NOT EXISTS session_memory_reads (
		session_id TEXT NOT NULL,
		path_key TEXT NOT NULL,
		read_count INTEGER NOT NULL CHECK(read_count > 0),
		last_read INTEGER,
		PRIMARY KEY (session_id, path_key)
	);
	CREATE INDEX IF NOT EXISTS idx_memory_reads_path ON session_memory_reads(path_key);
	CREATE TABLE IF NOT EXISTS session_memory_projects (
		session_id TEXT PRIMARY KEY,
		project_key TEXT NOT NULL,
		read_own INTEGER NOT NULL
	);
	CREATE INDEX IF NOT EXISTS idx_memory_read_rate ON session_memory_projects(project_key, read_own);
`

// ReplaceMemoryFiles atomically replaces the inventory under a Claude projects
// root, or just the named project directory when project is nonempty. File paths
// and session reads are joined by their fingerprints before display redaction.
func (s *DB) ReplaceMemoryFiles(ctx context.Context, projectsRoot, project string, files []cass.MemoryFile) error {
	root, err := filepath.Abs(projectsRoot)
	if err != nil || projectsRoot == "" {
		return fmt.Errorf("invalid memory projects root %q", projectsRoot)
	}
	if project != "" && !validProjectName(project) {
		return fmt.Errorf("invalid memory project %q", project)
	}
	rootKey := indexredact.SourceKey(root)
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// Acquire the writer lock before reading the old inventory so competing
	// full-root and project refreshes cannot upgrade conflicting snapshots.
	if _, err := tx.ExecContext(ctx, "DELETE FROM memory_files WHERE 0"); err != nil {
		return err
	}
	q := "SELECT path_key FROM memory_files WHERE root_key = ?"
	args := []any{rootKey}
	if project != "" {
		q += " AND project_key = ?"
		args = append(args, indexredact.SourceKey(filepath.Join(root, project)))
	}
	rows, err := tx.QueryContext(ctx, q, args...)
	if err != nil {
		return err
	}
	seen := make(map[string]bool)
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			rows.Close()
			return err
		}
		seen[key] = false
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, f := range files {
		projectDir := filepath.Join(root, f.Project)
		if !validProjectName(f.Project) || project != "" && project != f.Project || !projectMemoryPath(projectDir, f.Path) {
			return fmt.Errorf("memory file outside inventory scope: %q", f.Path)
		}
		pathKey := indexredact.SourceKey(filepath.Clean(f.Path))
		if seen[pathKey] {
			return fmt.Errorf("duplicate memory file: %q", f.Path)
		}
		seen[pathKey] = true
		if s.redactor != nil && s.redactor.WithholdFile(f.Path) {
			f.Name, f.Description, f.Type, f.Body = "", "", "", ""
		}
		redactStrings(s.redactor, &f.Project, &f.Path, &f.Name, &f.Description, &f.Type, &f.Body)
		// REPLACE runs the secure FTS delete and insert triggers. Skip it when
		// the redacted document and all its metadata are unchanged.
		_, err := tx.ExecContext(ctx, `INSERT OR REPLACE INTO memory_files
			(root_key, project_key, path_key, project, path, name, description, type, modified_at, body)
			SELECT ?1, ?2, ?3, ?4, ?5, ?6, ?7, ?8, ?9, ?10
			WHERE NOT EXISTS (
				SELECT 1 FROM memory_files WHERE path_key=?3 AND
				(root_key, project_key, project, path, name, description, type, modified_at, body)
				= (?1, ?2, ?4, ?5, ?6, ?7, ?8, ?9, ?10)
			)`, rootKey, indexredact.SourceKey(projectDir), pathKey,
			f.Project, f.Path, f.Name, f.Description, f.Type, f.ModifiedAt.UnixNano(), f.Body)
		if err != nil {
			return fmt.Errorf("index memory file: %w", err)
		}
	}
	for key, present := range seen {
		if !present {
			if _, err := tx.ExecContext(ctx, "DELETE FROM memory_files WHERE path_key = ?", key); err != nil {
				return fmt.Errorf("remove old memory file: %w", err)
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	// Also checkpoint after a no-op scan: a previous erase may have committed
	// while a reader prevented WAL truncation.
	return truncateWAL(ctx, s.db)
}

func validProjectName(name string) bool {
	return filepath.IsLocal(name) && name == filepath.Base(name) && name != "."
}

func projectMemoryPath(projectDir, path string) bool {
	rel, err := filepath.Rel(filepath.Join(projectDir, "memory"), path)
	return err == nil && filepath.IsLocal(rel) && rel != "."
}

func replaceMemoryReads(ctx context.Context, tx *sql.Tx, sessionID, projectDir string, reads []cass.MemoryRead) error {
	for _, table := range []string{"session_memory_projects", "session_memory_reads"} {
		if _, err := tx.ExecContext(ctx, "DELETE FROM "+table+" WHERE session_id = ?", sessionID); err != nil {
			return err
		}
	}
	readOwn := false
	for _, r := range reads {
		var at any
		if !r.LastRead.IsZero() {
			at = r.LastRead.UnixNano()
		}
		key := indexredact.SourceKey(filepath.Clean(r.Path))
		if _, err := tx.ExecContext(ctx, `INSERT INTO session_memory_reads(session_id, path_key, read_count, last_read)
			VALUES (?, ?, ?, ?)
			ON CONFLICT(session_id, path_key) DO UPDATE SET
				read_count = session_memory_reads.read_count + excluded.read_count,
				last_read = CASE WHEN session_memory_reads.last_read IS NULL OR excluded.last_read > session_memory_reads.last_read
					THEN excluded.last_read ELSE session_memory_reads.last_read END`, sessionID, key, r.Count, at); err != nil {
			return fmt.Errorf("index memory reads: %w", err)
		}
		if projectDir != "" && projectMemoryPath(projectDir, r.Path) {
			readOwn = true
		}
	}
	if projectDir != "" {
		_, err := tx.ExecContext(ctx, `INSERT INTO session_memory_projects(session_id, project_key, read_own)
			VALUES (?, ?, ?)`, sessionID, indexredact.SourceKey(filepath.Clean(projectDir)), readOwn)
		return err
	}
	return nil
}

// MemoryQuery filters the inventory by project directory name and full-text
// terms. A zero limit returns all matching files.
type MemoryQuery struct {
	Project string
	Query   string
	Limit   int
	Offset  int
}

// MemoryRow describes an indexed file and the sessions that used it. Project
// read rate is ProjectReadSessions / ProjectSessions, counting reads of files
// in a session's own project. LastRead is nil when no read has a timestamp.
type MemoryRow struct {
	cass.MemoryFile
	ReadCount           int        `json:"read_count"`
	SessionCount        int        `json:"session_count"`
	LastRead            *time.Time `json:"last_read,omitempty"`
	Staleness           string     `json:"staleness"`
	ProjectSessions     int        `json:"project_sessions"`
	ProjectReadSessions int        `json:"project_read_sessions"`
}

// Memory returns indexed files ordered by project and path. Staleness is
// unread for a file with no Read calls, unknown for reads without a timestamp,
// modified for a file changed since its last known read, and current otherwise.
func (s *DB) Memory(ctx context.Context, q MemoryQuery) ([]MemoryRow, error) {
	if q.Limit < 0 || q.Offset < 0 {
		return nil, fmt.Errorf("negative memory query limit or offset")
	}
	query := `WITH reads AS (
		SELECT path_key, SUM(read_count) AS n, COUNT(*) AS sessions, MAX(last_read) AS last_read
		FROM session_memory_reads GROUP BY path_key
	), projects AS (
		SELECT project_key, COUNT(*) AS sessions, SUM(read_own) AS readers
		FROM session_memory_projects GROUP BY project_key
	)
	SELECT f.project, f.path, f.name, f.description, f.type, f.modified_at,
		COALESCE(r.n, 0), COALESCE(r.sessions, 0), r.last_read,
		COALESCE(p.sessions, 0), COALESCE(p.readers, 0)
	FROM memory_files f
	LEFT JOIN reads r ON r.path_key = f.path_key
	LEFT JOIN projects p ON p.project_key = f.project_key
	WHERE 1 = 1`
	var args []any
	if q.Project != "" {
		query += " AND f.project = ?"
		args = append(args, q.Project)
	}
	if terms := ftsQuery(q.Query); terms != "" {
		query += " AND f.id IN (SELECT rowid FROM memory_fts WHERE memory_fts MATCH ?)"
		args = append(args, terms)
	}
	limit := q.Limit
	if limit == 0 {
		limit = -1
	}
	args = append(args, limit, q.Offset)
	rows, err := s.db.QueryContext(ctx, query+" ORDER BY f.project, f.path, f.path_key LIMIT ? OFFSET ?", args...)
	if err != nil {
		return nil, fmt.Errorf("query memory: %w", err)
	}
	defer rows.Close()
	out := []MemoryRow{}
	for rows.Next() {
		var m MemoryRow
		var modified int64
		var read sql.NullInt64
		if err := rows.Scan(&m.Project, &m.Path, &m.Name, &m.Description, &m.Type, &modified,
			&m.ReadCount, &m.SessionCount, &read, &m.ProjectSessions, &m.ProjectReadSessions); err != nil {
			return nil, err
		}
		m.ModifiedAt = time.Unix(0, modified).UTC()
		switch {
		case m.ReadCount == 0:
			m.Staleness = "unread"
		case !read.Valid:
			m.Staleness = "unknown"
		default:
			at := time.Unix(0, read.Int64).UTC()
			m.LastRead = &at
			m.Staleness = "current"
			if m.ModifiedAt.After(at) {
				m.Staleness = "modified"
			}
		}
		out = append(out, m)
	}
	return out, rows.Err()
}
