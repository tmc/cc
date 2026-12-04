package store

import (
	"context"
	"database/sql"
	"strings"

	"github.com/tmc/cc"
	"github.com/tmc/cc/cass"
	"github.com/tmc/cc/internal/indexredact"
)

// deleteSessionIDs returns an IN clause usable with each table's own
// session-id column. Keep explicitly named IDs even if the parent is
// already absent: an older deletion could have left orphaned text behind.
func deleteSessionIDs(filter cass.DeleteFilter) (string, []any) {
	var queries []string
	var args []any
	if filter.Agent != "" {
		queries = append(queries, "SELECT id FROM sessions WHERE "+agentFilter("agent"))
		args = append(args, agentFilterArgs(filter.Agent)...)
	}
	if len(filter.IDs) > 0 {
		queries = append(queries, "VALUES "+strings.TrimSuffix(strings.Repeat("(?),", len(filter.IDs)), ","))
		for _, id := range filter.IDs {
			args = append(args, id)
		}
	}
	if len(queries) == 0 {
		return " IN (NULL)", nil
	}
	return " IN (" + strings.Join(queries, " UNION ALL ") + ")", args
}

// Evict only the source entries matched by the same transaction as the
// deletion. A cache error rolls back the database deletion so it can retry.
func forgetSessionEntries(ctx context.Context, tx *sql.Tx, where string, args ...any) error {
	rows, err := tx.QueryContext(ctx, "SELECT source_key, source_path FROM sessions WHERE "+where, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	var paths []string
	for rows.Next() {
		var key, path string
		if err := rows.Scan(&key, &path); err != nil {
			return err
		}
		if path != "" {
			if key == "" { // Before source_key, source_path held the original filename.
				key = indexredact.SourceKey(path)
			}
			paths = append(paths, key)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	return cc.ForgetCachedSessions(paths...)
}
