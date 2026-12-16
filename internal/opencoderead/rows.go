package opencoderead

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
)

// The database stores identity and ordering in columns outside the JSON.
// V1 stores each part by ID. V2 uses ordinals and can also store content
// inline, for example when importing a session.
func databaseMessages(ctx context.Context, tx *sql.Tx, sid string, v2 bool) ([]json.RawMessage, error) {
	query := `SELECT id, '', data FROM message WHERE session_id=? ORDER BY time_created,id`
	if v2 {
		query = `SELECT id,type,data FROM session_message WHERE session_id=? ORDER BY seq`
	}
	rows, err := tx.QueryContext(ctx, query, sid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	var messages []map[string]json.RawMessage
	for rows.Next() {
		var id, kind string
		var data []byte
		if err := rows.Scan(&id, &kind, &data); err != nil {
			return nil, err
		}
		var m map[string]json.RawMessage
		if err := json.Unmarshal(data, &m); err != nil {
			return nil, err
		}
		if m == nil {
			return nil, fmt.Errorf("empty message %s", id)
		}
		m["id"], _ = json.Marshal(id)
		if v2 {
			m["type"], _ = json.Marshal(kind)
		} else {
			m["sessionID"], _ = json.Marshal(sid)
		}
		ids = append(ids, id)
		messages = append(messages, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	parts, err := databaseParts(ctx, tx, sid, v2)
	if err != nil {
		return nil, err
	}
	result := make([]json.RawMessage, len(messages))
	for i, m := range messages {
		id := ids[i]
		if v2 && len(parts[id]) > 0 {
			m["content"], err = json.Marshal(parts[id])
			if err != nil {
				return nil, err
			}
		}
		raw, err := json.Marshal(m)
		if err != nil {
			return nil, err
		}
		if !v2 {
			list := parts[id]
			if list == nil {
				list = []json.RawMessage{}
			}
			raw, err = json.Marshal(record{Info: raw, Parts: list})
		} else if bytes.Contains(raw, []byte("media:")) {
			raw, err = inlineMedia(ctx, tx, raw)
		}
		if err != nil {
			return nil, fmt.Errorf("message %s: %w", id, err)
		}
		result[i] = raw
		delete(parts, id)
	}
	if len(parts) > 0 {
		return nil, fmt.Errorf("parts for %d missing messages", len(parts))
	}
	return result, nil
}

func databaseParts(ctx context.Context, tx *sql.Tx, sid string, v2 bool) (map[string][]json.RawMessage, error) {
	query := `SELECT p.message_id,p.id,p.data FROM part p
		JOIN message m ON m.id=p.message_id WHERE m.session_id=? ORDER BY p.message_id,p.id`
	if v2 {
		query = `SELECT message_id,'',data FROM session_part WHERE session_id=? ORDER BY message_id,ordinal`
	}
	rows, err := tx.QueryContext(ctx, query, sid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	parts := make(map[string][]json.RawMessage)
	for rows.Next() {
		var mid, id string
		var raw []byte
		if err := rows.Scan(&mid, &id, &raw); err != nil {
			return nil, err
		}
		if !v2 {
			var p map[string]json.RawMessage
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, err
			}
			if p == nil {
				return nil, fmt.Errorf("empty part %s", id)
			}
			p["id"], _ = json.Marshal(id)
			p["messageID"], _ = json.Marshal(mid)
			p["sessionID"], _ = json.Marshal(sid)
			raw, err = json.Marshal(p)
			if err != nil {
				return nil, err
			}
		}
		parts[mid] = append(parts[mid], raw)
	}
	return parts, rows.Err()
}

// OpenCode stores some user and tool attachments by hash. Never resolve
// arbitrary URIs or look inside tool input and provider replay data.
func inlineMedia(ctx context.Context, tx *sql.Tx, raw []byte) ([]byte, error) {
	var m map[string]any
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	if err := d.Decode(&m); err != nil {
		return nil, err
	}
	load := func(value any, tool bool) error {
		items, _ := value.([]any)
		for _, item := range items {
			file, _ := item.(map[string]any)
			uri, _ := file["uri"].(string)
			hash, ok := strings.CutPrefix(uri, "media:")
			if !ok || len(hash) != 64 || tool && file["type"] != "file" {
				continue
			}
			var data []byte
			if err := tx.QueryRowContext(ctx, "SELECT data FROM blob WHERE hash=?", hash).Scan(&data); err != nil {
				return fmt.Errorf("load %s: %w", uri, err)
			}
			if fmt.Sprintf("%x", sha256.Sum256(data)) != hash {
				return fmt.Errorf("incorrect blob hash for %s", uri)
			}
			b64 := base64.StdEncoding.EncodeToString(data)
			if tool {
				file["uri"] = fmt.Sprintf("data:%s;base64,%s", file["mime"], b64)
			} else {
				delete(file, "uri")
				file["data"] = b64
			}
		}
		return nil
	}
	if m["type"] == "user" {
		if err := load(m["files"], false); err != nil {
			return nil, err
		}
	}
	if m["type"] == "assistant" {
		content, _ := m["content"].([]any)
		for _, item := range content {
			p, _ := item.(map[string]any)
			if p["type"] != "tool" {
				continue
			}
			state, _ := p["state"].(map[string]any)
			if err := load(state["content"], true); err != nil {
				return nil, err
			}
		}
	}
	return json.Marshal(m)
}
