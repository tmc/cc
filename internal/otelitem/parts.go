package otelitem

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
)

// GenAIMessages projects provider messages onto the structured GenAI v0.1.0
// input and output message schemas. Linked records retain the provider form.
func GenAIMessages(messages []json.RawMessage, finish, summary string) ([]any, error) {
	out := make([]any, 0, len(messages))
	for i, raw := range messages {
		var m struct {
			Role       string          `json:"role"`
			Name       string          `json:"name"`
			Content    json.RawMessage `json:"content"`
			ToolCallID string          `json:"tool_call_id"`
			ToolCalls  []struct {
				ID       string `json:"id"`
				Function struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				} `json:"function"`
			} `json:"tool_calls"`
		}
		if err := json.Unmarshal(raw, &m); err != nil {
			return nil, fmt.Errorf("message %d: %w", i, err)
		}
		if m.Role == "" {
			return nil, fmt.Errorf("message %d has no role", i)
		}
		var content any
		if len(m.Content) > 0 {
			dec := json.NewDecoder(bytes.NewReader(m.Content))
			dec.UseNumber()
			if err := dec.Decode(&content); err != nil {
				return nil, fmt.Errorf("message %d content: %w", i, err)
			}
		}
		parts := make([]any, 0)
		if m.Role == "tool" && m.ToolCallID != "" {
			parts = append(parts, map[string]any{"type": "tool_call_response", "id": m.ToolCallID, "response": content})
		} else {
			switch b := content.(type) {
			case nil:
			case []any:
				for _, v := range b {
					if p := genAIPart(v); p != nil {
						parts = append(parts, p)
					}
				}
			default:
				if p := genAIPart(b); p != nil {
					parts = append(parts, p)
				}
			}
		}
		// Only tag compacted input when its text matches the summary recorded
		// at the boundary. The linked item always retains the provider's type.
		if summary != "" && m.Role == "user" {
			for _, v := range parts {
				p := v.(map[string]any)
				if p["type"] == "text" && p["content"] == summary {
					p["type"] = "compaction"
					summary = ""
					break
				}
			}
		}
		for _, tool := range m.ToolCalls {
			p := map[string]any{"type": "tool_call", "name": tool.Function.Name, "id": tool.ID}
			// Chat Completions returns arguments as a JSON-encoded string,
			// which can be incomplete when a generation was interrupted.
			args := tool.Function.Arguments
			var v any
			if json.Valid([]byte(args)) {
				dec := json.NewDecoder(strings.NewReader(args))
				dec.UseNumber()
				if err := dec.Decode(&v); err != nil {
					return nil, fmt.Errorf("message %d tool arguments: %w", i, err)
				}
			} else {
				v = args
			}
			p["arguments"] = v
			parts = append(parts, p)
		}
		msg := map[string]any{"role": m.Role, "parts": parts}
		if m.Name != "" {
			msg["name"] = m.Name
		}
		if finish != "" {
			msg["finish_reason"] = FinishReason(finish)
		}
		out = append(out, msg)
	}
	return out, nil
}

func genAIPart(v any) map[string]any {
	if s, ok := v.(string); ok {
		return map[string]any{"type": "text", "content": s}
	}
	b, ok := v.(map[string]any)
	if !ok || b["type"] == nil {
		return map[string]any{"type": "cc.content", "content": v}
	}
	typ, _ := b["type"].(string)
	switch typ {
	case "text", "input_text", "output_text":
		if s, ok := b["text"].(string); ok {
			return map[string]any{"type": "text", "content": s}
		}
	case "thinking":
		if s, ok := b["thinking"].(string); ok {
			return map[string]any{"type": "reasoning", "content": s}
		}
	case "redacted_thinking":
		// An encrypted signature contains no reasoning text.
		return nil
	case "tool_use":
		p := map[string]any{"type": "tool_call", "name": b["name"]}
		copyField(p, "id", b, "id")
		copyField(p, "arguments", b, "input")
		return p
	case "tool_result":
		p := map[string]any{"type": "tool_call_response", "response": b["content"]}
		copyField(p, "id", b, "tool_use_id")
		return p
	case "server_tool_use":
		p := map[string]any{"type": "server_tool_call", "name": b["name"], "server_tool_call": b}
		copyField(p, "id", b, "id")
		return p
	case "image", "input_image", "image_url", "document":
		return mediaPart(b, typ)
	}
	if strings.HasSuffix(typ, "_tool_result") {
		p := map[string]any{"type": "server_tool_call_response", "server_tool_call_response": b}
		copyField(p, "id", b, "tool_use_id")
		return p
	}
	// The schemas permit provider-specific parts and future standard types.
	return b
}

func mediaPart(b map[string]any, typ string) map[string]any {
	src, ok := b["source"].(map[string]any)
	if !ok {
		src = b // normalized cc.ContentBlock
	}
	modality := "image"
	if typ == "document" {
		modality = "document"
	}
	p := map[string]any{"modality": modality}
	copyField(p, "mime_type", src, "mime_type")
	copyField(p, "mime_type", src, "media_type")
	switch {
	case src["data"] != nil:
		s, ok := src["data"].(string)
		if !ok {
			return b
		}
		data, err := base64.StdEncoding.DecodeString(s)
		if err != nil {
			// Preserve a provider block we cannot represent as a blob.
			return b
		}
		p["type"], p["content"] = "blob", data
	case src["file_id"] != nil:
		p["type"], p["file_id"] = "file", src["file_id"]
	case src["url"] != nil:
		p["type"], p["uri"] = "uri", src["url"]
	case src["image_url"] != nil:
		uri := src["image_url"]
		if obj, ok := uri.(map[string]any); ok {
			uri = obj["url"]
		}
		p["type"], p["uri"] = "uri", uri
	default:
		return b
	}
	return p
}

func copyField(dst map[string]any, key string, src map[string]any, name string) {
	if v, ok := src[name]; ok {
		dst[key] = v
	}
}

// FinishReason translates a provider stop reason into its GenAI equivalent.
func FinishReason(reason string) string {
	switch reason {
	case "end_turn", "stop_sequence", "STOP":
		return "stop"
	case "tool_use", "tool_calls", "function_call":
		return "tool_call"
	case "max_tokens", "model_context_window_exceeded", "MAX_TOKENS":
		return "length"
	case "refusal", "SAFETY":
		return "content_filter"
	}
	return reason
}
