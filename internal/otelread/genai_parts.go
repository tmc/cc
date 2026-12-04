package otelread

import (
	"encoding/json"
	"fmt"
	"strings"
)

// messageParts translates structured GenAI parts into cc message blocks.
// Provider-defined parts keep their original fields.
func messageParts(value any) ([]json.RawMessage, error) {
	parts, ok := value.([]any)
	if !ok {
		return nil, fmt.Errorf("expected parts array, got %T", value)
	}
	blocks := make([]json.RawMessage, 0, len(parts))
	for i, v := range parts {
		p, ok := v.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("part %d: expected object, got %T", i, v)
		}
		block, err := messageBlock(p)
		if err != nil {
			return nil, fmt.Errorf("part %d: %w", i, err)
		}
		raw, err := json.Marshal(block)
		if err != nil {
			return nil, fmt.Errorf("part %d: %w", i, err)
		}
		blocks = append(blocks, raw)
	}
	return blocks, nil
}

func messageBlock(p map[string]any) (map[string]any, error) {
	kind, _ := p["type"].(string)
	if kind == "" {
		return nil, fmt.Errorf("missing part type")
	}
	b := make(map[string]any)
	copyField := func(dst, src string) {
		if v := p[src]; v != nil {
			b[dst] = v
		}
	}
	switch kind {
	case "text", "reasoning", "transcription":
		s, ok := p["content"].(string)
		if !ok {
			return nil, fmt.Errorf("%s content must be a string", kind)
		}
		if kind == "reasoning" {
			b["type"], b["thinking"] = "thinking", s
		} else {
			b["type"], b["text"] = "text", s
		}
	case "thinking":
		// Earlier ccotel exports preserve Gemini's thinking block, which
		// spells the reasoning text "text".
		if s, ok := p["text"].(string); ok && p["thinking"] == nil {
			return map[string]any{"type": "thinking", "thinking": s}, nil
		}
		return p, nil
	case "tool_call":
		b["type"] = "tool_use"
		copyField("id", "id")
		copyField("name", "name")
		copyField("input", "arguments")
	case "tool_call_response":
		b["type"] = "tool_result"
		copyField("tool_use_id", "id")
		copyField("content", "response")
		copyField("is_error", "is_error")
	case "blob", "file", "uri":
		b["type"] = p["modality"]
		copyField("media_type", "mime_type")
		copyField("data", "content")
		copyField("file_id", "file_id")
		copyField("url", "uri")
	case "server_tool_call", "server_tool_call_response":
		// Provider-specific blocks carry the server execution details.
		if detail, ok := p[kind].(map[string]any); ok {
			t, _ := detail["type"].(string)
			if t == "server_tool_use" || strings.HasSuffix(t, "_tool_result") {
				return detail, nil
			}
		}
		return p, nil
	default:
		return p, nil
	}
	return b, nil
}

// toolContent renders the result of an execute_tool span. ccotel wraps a
// scalar result in a single content field to satisfy the attribute schema.
func toolContent(v any) (string, error) {
	if obj, ok := v.(map[string]any); ok && len(obj) == 1 {
		if content, ok := obj["content"]; ok {
			v = content
		}
	}
	if v == nil {
		return "", nil
	}
	if s, ok := v.(string); ok {
		return s, nil
	}
	b, err := json.Marshal(v)
	return string(b), err
}
