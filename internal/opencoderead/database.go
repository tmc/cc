package opencoderead

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"path/filepath"
	"strings"

	_ "modernc.org/sqlite"
)

// DatabasePath splits an OpenCode database path with an optional #ses_ID
// selector. For a non-database path it returns path, "", false.
func DatabasePath(path string) (file, id string, ok bool) {
	file = path
	if i := strings.LastIndex(path, "#ses_"); i >= 0 && validID(path[i+1:]) {
		file, id = path[:i], path[i+1:]
	}
	base := filepath.Base(file)
	if base == "opencode.db" || strings.HasPrefix(base, "opencode-") && strings.HasSuffix(base, ".db") {
		return file, id, true
	}
	return path, "", false
}

// DatabaseSessions lists session headers in an OpenCode database in
// descending order of update time. It does not read any messages.
func DatabaseSessions(ctx context.Context, path string) ([]Session, error) {
	var sessions []Session
	err := scanDatabase(ctx, path, "", false, func(s Session) { sessions = append(sessions, s) })
	return sessions, err
}

// Read the session metadata, messages and parts from one snapshot. In
// particular, keep the WAL visible while OpenCode is appending events.
func readDatabase(ctx context.Context, path, id string, visit func(Session)) error {
	return scanDatabase(ctx, path, id, true, visit)
}

func scanDatabase(ctx context.Context, path, id string, messages bool, visit func(Session)) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	u := url.URL{Scheme: "file", Path: abs, RawQuery: "mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(3000)"}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return fmt.Errorf("open opencode database %s: %w", path, err)
	}
	defer tx.Rollback()
	var table string
	err = tx.QueryRowContext(ctx, `SELECT name FROM sqlite_schema WHERE type='table'
		AND name IN ('session_v2','session') ORDER BY name DESC LIMIT 1`).Scan(&table)
	if err == sql.ErrNoRows {
		return fmt.Errorf("no opencode session table in %s", path)
	}
	if err != nil {
		return fmt.Errorf("read opencode schema: %w", err)
	}
	v2 := table == "session_v2"
	headers, err := sessionHeaders(ctx, tx, table, id)
	if err != nil {
		return fmt.Errorf("read opencode session headers: %w", err)
	}
	if id != "" && len(headers) == 0 {
		return fmt.Errorf("opencode session %s not found in %s", id, path)
	}
	for _, s := range headers {
		if err := ctx.Err(); err != nil {
			return err
		}
		if messages {
			doc := export{Info: s.raw}
			doc.Messages, err = databaseMessages(ctx, tx, s.ID, v2)
			if err != nil {
				return fmt.Errorf("read opencode messages for %s: %w", s.ID, err)
			}
			s, err = doc.session(ctx)
			if err != nil {
				return err
			}
		}
		visit(s)
	}
	return nil
}

// Column names let us handle optional fields added between releases
// without assuming column order or relying on a migration version.
func sessionHeaders(ctx context.Context, tx *sql.Tx, table, id string) ([]Session, error) {
	query := "SELECT * FROM " + table
	var args []any
	if id != "" {
		query += " WHERE id=?"
		args = append(args, id)
	}
	rows, err := tx.QueryContext(ctx, query+" ORDER BY time_updated DESC,id", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	names, err := rows.Columns()
	if err != nil {
		return nil, err
	}
	values := make([]any, len(names))
	dst := make([]any, len(names))
	for i := range dst {
		dst[i] = &values[i]
	}
	var all []Session
	for rows.Next() {
		if err := rows.Scan(dst...); err != nil {
			return nil, err
		}
		row := make(map[string]any, len(names))
		for i, k := range names {
			if values[i] != nil {
				row[k] = values[i]
			}
		}
		raw, err := sessionInfo(row, table == "session_v2")
		if err != nil {
			return nil, err
		}
		var s Session
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, err
		}
		if !strings.HasPrefix(s.ID, "ses_") || !validID(s.ID) {
			return nil, fmt.Errorf("invalid opencode session id %q", s.ID)
		}
		if s.Location.Directory != "" {
			s.Directory = s.Location.Directory
		}
		s.raw = raw
		all = append(all, s)
	}
	return all, rows.Err()
}

func sessionInfo(r map[string]any, v2 bool) ([]byte, error) {
	info := map[string]any{"id": r["id"], "projectID": r["project_id"]}
	for from, to := range map[string]string{"parent_id": "parentID", "title": "title", "agent": "agent"} {
		if v := r[from]; v != nil {
			info[to] = v
		}
	}
	times := make(map[string]any)
	keys := []string{"created", "updated", "archived"}
	if v2 {
		keys = append(keys, "busy", "idle", "viewed")
	} else {
		keys = append(keys, "compacting")
	}
	for _, k := range keys {
		if v := r["time_"+k]; v != nil {
			times[k] = v
		}
	}
	info["time"] = times
	if r["cost"] != nil {
		info["cost"] = r["cost"]
	}
	if r["tokens_input"] != nil {
		info["tokens"] = map[string]any{
			"input": r["tokens_input"], "output": r["tokens_output"], "reasoning": r["tokens_reasoning"],
			"cache": map[string]any{"read": r["tokens_cache_read"], "write": r["tokens_cache_write"]},
		}
	}
	if !v2 {
		for from, to := range map[string]string{"directory": "directory", "version": "version", "slug": "slug", "workspace_id": "workspaceID", "path": "path"} {
			if v := r[from]; v != nil {
				info[to] = v
			}
		}
		if model, ok := r["model"].(string); ok {
			info["model"] = json.RawMessage(model)
		}
		if r["summary_files"] != nil || r["summary_additions"] != nil || r["summary_deletions"] != nil {
			summary := map[string]any{"files": 0, "additions": 0, "deletions": 0}
			for key := range summary {
				if v := r["summary_"+key]; v != nil {
					summary[key] = v
				}
			}
			if v, ok := r["summary_diffs"].(string); ok {
				summary["diffs"] = json.RawMessage(v)
			}
			info["summary"] = summary
		}
		if v := r["share_url"]; v != nil && v != "" {
			info["share"] = map[string]any{"url": v}
		}
	} else {
		loc := map[string]any{"directory": r["directory"]}
		if v := r["workspace_id"]; v != nil {
			loc["workspaceID"] = v
		}
		info["location"] = loc
		if v := r["path"]; v != nil && v != "" {
			info["subpath"] = v
		}
		if v := r["idle_outcome"]; v != nil {
			info["outcome"] = v
		}
		if v := r["fork_session_id"]; v != nil && r["fork_boundary"] != nil {
			info["fork"] = map[string]any{"sessionID": v, "boundary": json.RawMessage(fmt.Sprint(r["fork_boundary"]))}
		}
		if model, ok := r["model"].(string); ok {
			var ref openCodeModel
			if err := json.Unmarshal([]byte(model), &ref); err != nil {
				return nil, err
			}
			if ref.Variant == "" {
				ref.Variant = "default"
			}
			info["model"] = map[string]string{"id": ref.ID, "providerID": ref.ProviderID, "variant": ref.Variant}
		}
	}
	for _, key := range []string{"metadata", "permission", "revert"} {
		if v, ok := r[key].(string); ok {
			if key == "metadata" && v2 {
				var metadata map[string]json.RawMessage
				if err := json.Unmarshal([]byte(v), &metadata); err != nil {
					return nil, err
				}
				delete(metadata, "$opencode_experimental_cwd")
				if len(metadata) > 0 {
					info[key] = metadata
				}
				continue
			}
			if key == "permission" && v2 {
				key = "permissions"
			}
			info[key] = json.RawMessage(v)
		}
	}
	return json.Marshal(info)
}
