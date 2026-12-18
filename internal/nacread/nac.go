// Package nacread reads NAC session snapshots from SQLite stores.
package nacread

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/tmc/cc/internal/ccmodel"
	_ "modernc.org/sqlite"
)

const separator = "#nac:"

// Path identifies one session in a store. The suffix is URL escaped.
func Path(store, id string) string { return store + separator + url.QueryEscape(id) }

// Split separates a session locator into its store and session ID.
func Split(path string) (store, id string, ok bool) {
	index := strings.LastIndex(path, separator)
	if index < 1 || index+len(separator) == len(path) {
		return "", "", false
	}
	store, encoded := path[:index], path[index+len(separator):]
	id, err := url.QueryUnescape(encoded)
	return store, id, err == nil && id != ""
}

// IsSessionPath reports whether path is a NAC session locator.
func IsSessionPath(path string) bool { _, _, ok := Split(path); return ok }

func open(store string) (*sql.DB, error) {
	abs, err := filepath.Abs(store)
	if err != nil {
		return nil, err
	}
	u := url.URL{Scheme: "file", Path: filepath.ToSlash(abs)}
	q := u.Query()
	q.Set("mode", "ro")
	q.Add("_pragma", "query_only(1)")
	q.Add("_pragma", "busy_timeout(5000)")
	u.RawQuery = q.Encode()
	return sql.Open("sqlite", u.String())
}

// Session holds discovery metadata from one persisted session row.
type Session struct {
	ID, CWD, Model, Created, Updated string
}

// Time parses NAC UTC timestamps, returning zero for invalid values.
func Time(s string) time.Time {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02 15:04:05.999999999"} {
		if t, err := time.Parse(layout, s); err == nil {
			return t
		}
	}
	return time.Time{}
}

// List reads session metadata from a store in descending update order.
func List(ctx context.Context, store string) ([]Session, error) {
	db, err := open(store)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, "SELECT session_id, cwd, model, created_at, updated_at FROM sessions ORDER BY updated_at DESC, session_id")
	if err != nil {
		return nil, fmt.Errorf("list nac sessions: %w", err)
	}
	defer rows.Close()
	var sessions []Session
	for rows.Next() {
		var s Session
		if err := rows.Scan(&s.ID, &s.CWD, &s.Model, &s.Created, &s.Updated); err != nil {
			return nil, err
		}
		sessions = append(sessions, s)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	for i := range sessions {
		updated, err := activityTime(ctx, tx, sessions[i].ID, sessions[i].Updated)
		if err != nil {
			return nil, err
		}
		sessions[i].Updated = updated
	}
	sort.SliceStable(sessions, func(i, j int) bool { return Time(sessions[i].Updated).After(Time(sessions[j].Updated)) })
	return sessions, nil
}

type message struct {
	Role            string          `json:"role"`
	Content         *string         `json:"content"`
	Reasoning       string          `json:"reasoning_text"`
	LegacyReasoning string          `json:"reasoning_content"`
	Details         json.RawMessage `json:"reasoning_details"`
	ToolCallID      string          `json:"tool_call_id"`
	Calls           []struct {
		ID       string `json:"id"`
		Function struct {
			Name      string `json:"name"`
			Arguments string `json:"arguments"`
		} `json:"function"`
	} `json:"tool_calls"`
}

type usage struct {
	Input  int `json:"input_tokens"`
	Output int `json:"output_tokens"`
	Read   int `json:"cache_read_tokens"`
	Write  int `json:"cache_write_tokens"`
}

// ReadFile normalizes one persisted conversation and its worksets.
func ReadFile(ctx context.Context, path string) ([]ccmodel.Entry, error) {
	store, id, ok := Split(path)
	if !ok {
		return nil, fmt.Errorf("invalid nac session locator %q", path)
	}
	db, err := open(store)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	// Optional columns are discovered without migrating or modifying the store.
	columns, err := tx.QueryContext(ctx, "PRAGMA table_info(sessions)")
	if err != nil {
		return nil, err
	}
	optional := map[string]bool{}
	for columns.Next() {
		var index, notnull, pk int
		var name, typ string
		var def any
		if err := columns.Scan(&index, &name, &typ, &notnull, &def, &pk); err != nil {
			columns.Close()
			return nil, err
		}
		optional[name] = true
	}
	err = columns.Err()
	columns.Close()
	if err != nil {
		return nil, err
	}
	usageColumn := "NULL"
	if optional["token_usages_json"] {
		usageColumn = "token_usages_json"
	}
	var s Session
	var raw string
	var tokens sql.NullString
	err = tx.QueryRowContext(ctx, "SELECT session_id, cwd, model, created_at, updated_at, messages_json, "+usageColumn+" FROM sessions WHERE session_id = ?", id).Scan(&s.ID, &s.CWD, &s.Model, &s.Created, &s.Updated, &raw, &tokens)
	if err != nil {
		return nil, fmt.Errorf("read nac session %q: %w", id, err)
	}
	var messages []message
	if err := json.Unmarshal([]byte(raw), &messages); err != nil {
		return nil, fmt.Errorf("decode nac messages: %w", err)
	}
	var usages []*usage
	if tokens.Valid {
		if err := json.Unmarshal([]byte(tokens.String), &usages); err != nil {
			return nil, fmt.Errorf("decode nac usage: %w", err)
		}
	}
	entries := []ccmodel.Entry{{Type: "session_meta", Subtype: "session_meta", SessionID: id, CWD: s.CWD, Timestamp: Time(s.Created), Source: "nac"}}
	// Keep runtime metadata without copying API key sources or HTTP headers.
	names := []string{"model", "backend", "reasoning_effort", "host_id", "sandbox_json", "last_response_duration_ms", "previous_response_duration_ms", "response_durations_ms_json"}
	var expressions []string
	for _, name := range names {
		column := "NULL"
		if optional[name] {
			column = name
		}
		expressions = append(expressions, "'"+name+"', "+column)
	}
	var metadata string
	if err := tx.QueryRowContext(ctx, "SELECT json_object("+strings.Join(expressions, ",")+") FROM sessions WHERE session_id = ?", id).Scan(&metadata); err != nil {
		return nil, err
	}
	entries[0].Data = json.RawMessage(metadata)
	assistant := 0
	for i, m := range messages {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var blocks []ccmodel.ContentBlock
		reasoning := m.Reasoning
		if reasoning == "" {
			reasoning = m.LegacyReasoning
		}
		if reasoning != "" {
			blocks = append(blocks, ccmodel.ContentBlock{Type: "thinking", Thinking: reasoning})
		}
		if m.Content != nil && m.Role != "tool" {
			blocks = append(blocks, ccmodel.ContentBlock{Type: "text", Text: *m.Content})
		}
		for _, call := range m.Calls {
			input := json.RawMessage(call.Function.Arguments)
			if !json.Valid(input) {
				input, _ = json.Marshal(call.Function.Arguments)
			}
			blocks = append(blocks, ccmodel.ContentBlock{Type: "tool_use", ID: call.ID, Name: call.Function.Name, Input: input})
		}
		role := m.Role
		if role == "tool" {
			role = "user"
			content := ""
			if m.Content != nil {
				content = *m.Content
			}
			blocks = append(blocks, ccmodel.ContentBlock{Type: "tool_result", ToolUseID: m.ToolCallID, Content: content})
		}
		switch m.Role {
		case "system", "user", "assistant", "tool":
		default:
			return nil, fmt.Errorf("unknown nac message role %q", m.Role)
		}
		content, err := json.Marshal(blocks)
		if err != nil {
			return nil, err
		}
		entry := ccmodel.Entry{Type: role, SessionID: id, UUID: fmt.Sprintf("%s:%d", id, i), CWD: s.CWD, Source: "nac", ThinkingMetadata: m.Details, Message: &ccmodel.Message{Role: role, Content: content}}
		if m.Role == "system" {
			entry.IsMeta = true
		}
		if m.Role == "assistant" {
			entry.Message.Model = s.Model
			if len(m.Calls) == 0 && assistant < len(usages) && usages[assistant] != nil {
				u := usages[assistant]
				entry.Message.Usage = &ccmodel.Usage{InputTokens: u.Input, OutputTokens: u.Output, CacheReadInputTokens: u.Read, CacheCreationInputTokens: u.Write}
			}
			if len(m.Calls) == 0 {
				assistant++
			}
		}
		entries = append(entries, entry)
	}
	plans, err := readWorksets(ctx, tx, id, s.CWD)
	if err != nil {
		return nil, err
	}
	entries = append(entries, plans...)
	// NAC has session timestamps, but no persisted per-message timestamps.
	entries = append(entries, ccmodel.Entry{Type: "system", Subtype: "session_updated", SessionID: id, CWD: s.CWD, Source: "nac", Timestamp: Time(s.Updated)})
	updated, err := activityTime(ctx, tx, id, s.Updated)
	if err != nil {
		return nil, err
	}
	if updated != s.Updated {
		entries = append(entries, ccmodel.Entry{Type: "system", Subtype: "store_updated", SessionID: id, CWD: s.CWD, Source: "nac", Timestamp: Time(updated)})
	}
	return entries, nil
}

type queryer interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// Worker history and plans may be committed without changing the session row.
func activityTime(ctx context.Context, db queryer, id, updated string) (string, error) {
	for _, table := range []struct{ name, column string }{{"episodes", "created_at"}, {"worksets", "updated_at"}, {"workset_items", "updated_at"}} {
		var exists int
		if err := db.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE type='table' AND name=?", table.name).Scan(&exists); err != nil {
			return "", err
		}
		if exists == 0 {
			continue
		}
		var stamp sql.NullString
		if err := db.QueryRowContext(ctx, "SELECT max("+table.column+") FROM "+table.name+" WHERE session_id=?", id).Scan(&stamp); err != nil {
			return "", err
		}
		if stamp.Valid && Time(stamp.String).After(Time(updated)) {
			updated = stamp.String
		}
	}
	return updated, nil
}

func readWorksets(ctx context.Context, db queryer, id, cwd string) ([]ccmodel.Entry, error) {
	var exists int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'worksets'").Scan(&exists); err != nil {
		return nil, err
	}
	if exists == 0 {
		return nil, nil
	}
	rows, err := db.QueryContext(ctx, "SELECT id, kind, instruction, status, summary, verification_recipe, created_at, updated_at FROM worksets WHERE session_id = ? ORDER BY created_at, id", id)
	if err != nil {
		return nil, fmt.Errorf("read nac worksets: %w", err)
	}
	defer rows.Close()
	var entries []ccmodel.Entry
	for rows.Next() {
		var plan, kind, instruction, status, summary, created, updated string
		var verification sql.NullString
		if err := rows.Scan(&plan, &kind, &instruction, &status, &summary, &verification, &created, &updated); err != nil {
			return nil, err
		}
		data, err := json.Marshal(map[string]any{"id": plan, "kind": kind, "instruction": instruction, "status": status, "summary": summary, "verification_recipe": verification.String, "created_at": created, "updated_at": updated})
		if err != nil {
			return nil, err
		}
		entries = append(entries, ccmodel.Entry{Type: "system", Subtype: "nac_workset", SessionID: id, UUID: id + ":workset:" + plan, CWD: cwd, Source: "nac", IsMeta: true, Timestamp: Time(updated), Summary: "Workset " + plan + " (" + status + "): " + instruction, Data: data})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rows.Close()
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'workset_items'").Scan(&exists); err != nil {
		return nil, err
	}
	if exists == 0 {
		return entries, nil
	}
	items, err := db.QueryContext(ctx, "SELECT * FROM workset_items WHERE session_id = ? ORDER BY workset_id, position", id)
	if err != nil {
		return nil, fmt.Errorf("read nac workset items: %w", err)
	}
	defer items.Close()
	columns, err := items.Columns()
	if err != nil {
		return nil, err
	}
	for items.Next() {
		values := make([]any, len(columns))
		dest := make([]any, len(columns))
		for i := range values {
			dest[i] = &values[i]
		}
		if err := items.Scan(dest...); err != nil {
			return nil, err
		}
		fields := make(map[string]any, len(columns))
		for i, name := range columns {
			if raw, ok := values[i].([]byte); ok {
				values[i] = string(raw)
			}
			fields[name] = values[i]
		}
		data, err := json.Marshal(fields)
		if err != nil {
			return nil, err
		}
		updated, _ := fields["updated_at"].(string)
		entries = append(entries, ccmodel.Entry{Type: "system", Subtype: "nac_workset_item", SessionID: id, UUID: fmt.Sprintf("%s:workset:%v:item:%v", id, fields["workset_id"], fields["position"]), CWD: cwd, Source: "nac", IsMeta: true, Timestamp: Time(updated), Summary: fmt.Sprintf("Workset %v item %v (%v): %v", fields["workset_id"], fields["position"], fields["status"], fields["title"]), Data: data})
	}
	return entries, items.Err()
}

// ReadEpisodes reads retained worker summaries. NAC does not persist the
// worker's full conversation or tool events in its session store.
func ReadEpisodes(ctx context.Context, path string) ([]ccmodel.Entry, error) {
	store, id, ok := Split(path)
	if !ok {
		return nil, fmt.Errorf("invalid nac session locator %q", path)
	}
	db, err := open(store)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	var exists int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE type = 'table' AND name = 'episodes'").Scan(&exists); err != nil {
		return nil, err
	}
	if exists == 0 {
		return nil, nil
	}
	rows, err := db.QueryContext(ctx, "SELECT id, thread_name, action, content, created_at FROM episodes WHERE session_id = ? ORDER BY id", id)
	if err != nil {
		return nil, fmt.Errorf("read nac episodes: %w", err)
	}
	defer rows.Close()
	var entries []ccmodel.Entry
	for rows.Next() {
		var index int64
		var thread, action, content, created string
		if err := rows.Scan(&index, &thread, &action, &content, &created); err != nil {
			return nil, err
		}
		raw, err := json.Marshal(content)
		if err != nil {
			return nil, err
		}
		entries = append(entries, ccmodel.Entry{Type: "progress", Subtype: "nac_episode", SessionID: id, UUID: fmt.Sprintf("%s:episode:%d", id, index), AgentID: thread, AgentName: thread, IsSidechain: true, Source: "nac", Timestamp: Time(created), Summary: action, Message: &ccmodel.Message{Role: "assistant", Content: raw}})
	}
	return entries, rows.Err()
}
