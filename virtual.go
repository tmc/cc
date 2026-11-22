package cc

import "encoding/json"

// fillVirtualResults copies the output of a code-mode tool call into the
// entry's empty tool_result blocks. Claude Code writes the result of a tool
// called from a REPL script with empty block content and keeps the output only
// in toolUseResult, so readers that render block content would otherwise show
// every such call as producing nothing.
func fillVirtualResults(e *Entry) {
	if !e.IsVirtual || e.ToolUseResult == nil || e.Message == nil {
		return
	}
	out := e.ToolUseResult.Output()
	if out == "" {
		return
	}
	var blocks []map[string]json.RawMessage
	if json.Unmarshal(e.Message.Content, &blocks) != nil {
		return
	}
	text, err := json.Marshal(out)
	if err != nil {
		return
	}
	filled := false
	for _, b := range blocks {
		var typ, content string
		if json.Unmarshal(b["type"], &typ) != nil || typ != "tool_result" {
			continue
		}
		if raw, ok := b["content"]; ok && (json.Unmarshal(raw, &content) != nil || content != "") {
			continue
		}
		b["content"] = text
		filled = true
	}
	if !filled {
		return
	}
	if data, err := json.Marshal(blocks); err == nil {
		e.Message.Content = data
	}
}
