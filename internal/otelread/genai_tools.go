package otelread

import (
	"encoding/json"
	"fmt"
	"strings"
)

type toolKey struct {
	agent, id string
}

func spanToolKey(r *projectedSpan) toolKey {
	id, _ := r.attrs["gen_ai.tool.call.id"].(string)
	if id == "" {
		// A producer can omit call IDs. Keep its tool spans distinct.
		id = r.span.TraceID + "/" + r.span.SpanID
	}
	return toolKey{r.agent, id}
}

// addToolEntries uses execute_tool spans to fill gaps in the captured
// messages. A later inference input may already contain a tool span's result.
func addToolEntries(rows []projectedSpan) error {
	var tools []*projectedSpan
	failed := make(map[toolKey]bool)
	for i := range rows {
		r := &rows[i]
		if r.op != "execute_tool" {
			continue
		}
		tools = append(tools, r)
		if r.span.Status != nil && r.span.Status.Code == 2 {
			failed[spanToolKey(r)] = true
		}
	}
	if len(tools) == 0 {
		return nil
	}

	calls := make(map[toolKey]bool)
	results := make(map[toolKey]bool)
	for _, r := range rows {
		for _, e := range r.entries {
			if e.Message == nil {
				continue
			}
			var blocks []json.RawMessage
			if len(e.Message.Content) == 0 || e.Message.Content[0] != '[' {
				continue
			}
			if err := json.Unmarshal(e.Message.Content, &blocks); err != nil {
				return err
			}
			changed := false
			for i, raw := range blocks {
				var b struct {
					Type      string
					ID        json.RawMessage
					ToolUseID json.RawMessage `json:"tool_use_id"`
				}
				if err := json.Unmarshal(raw, &b); err != nil {
					return err
				}
				switch b.Type {
				case "tool_use":
					var id string
					if json.Unmarshal(b.ID, &id) == nil {
						calls[toolKey{r.agent, id}] = true
					}
				case "tool_result":
					var id string
					if json.Unmarshal(b.ToolUseID, &id) != nil {
						continue
					}
					key := toolKey{r.agent, id}
					results[key] = true
					if failed[key] {
						// Keep nested result content and extension fields.
						var fields map[string]json.RawMessage
						if err := json.Unmarshal(raw, &fields); err != nil {
							return err
						}
						fields["is_error"] = json.RawMessage("true")
						blocks[i], _ = json.Marshal(fields)
						changed = true
					}
				}
			}
			if changed {
				e.Message.Content, _ = json.Marshal(blocks)
			}
		}
	}

	for _, r := range tools {
		k := spanToolKey(r)
		virtual, _ := r.attrs["cc.virtual"].(bool)
		if !calls[k] {
			name, _ := r.attrs["gen_ai.tool.name"].(string)
			if name == "" {
				if suffix, ok := strings.CutPrefix(r.span.Name, "execute_tool "); ok {
					name = suffix
				}
			}
			b := map[string]any{"type": "tool_use", "id": k.id, "name": name}
			if args, ok := r.attrs["gen_ai.tool.call.arguments"]; ok {
				b["input"] = args
			}
			raw, err := json.Marshal(b)
			if err != nil {
				return fmt.Errorf("tool %s arguments: %w", k.id, err)
			}
			e := makeMessage("assistant", []json.RawMessage{raw})
			e.IsVirtual = virtual
			r.entries = append(r.entries, e)
			calls[k] = true
		}
		if !results[k] {
			b := map[string]any{"type": "tool_result", "tool_use_id": k.id}
			if v, ok := r.attrs["gen_ai.tool.call.result"]; ok {
				s, err := toolContent(v)
				if err != nil {
					return fmt.Errorf("tool %s result: %w", k.id, err)
				}
				b["content"] = s
			}
			if failed[k] {
				b["is_error"] = true
			}
			raw, _ := json.Marshal(b)
			e := makeMessage("user", []json.RawMessage{raw})
			e.IsVirtual = virtual
			r.entries = append(r.entries, e)
			results[k] = true
		}
	}
	return nil
}
