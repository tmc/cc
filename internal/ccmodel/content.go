package ccmodel

import (
	"encoding/json"
	"sort"
	"strings"
)

// ContentBlocks parses the message content as an array of ContentBlock.
// Returns nil if content is a plain string or unparseable.
func (m *Message) ContentBlocks() []ContentBlock {
	var blocks []ContentBlock
	if json.Unmarshal(m.Content, &blocks) == nil {
		return blocks
	}
	return nil
}

// TextContent returns the concatenated text from the message content.
func (m *Message) TextContent() string {
	return ExtractAnyText(m.Content)
}

// IsHarnessPreamble reports whether text is harness-supplied context rather
// than a prompt written by the user. It recognizes instruction envelopes and
// Markdown instruction-file headers used by coding-agent harnesses.
func IsHarnessPreamble(text string) bool {
	text = strings.TrimSpace(text)
	if text == "" {
		return false
	}
	firstLine, _, _ := strings.Cut(text, "\n")
	firstLine = strings.TrimSpace(firstLine)
	words := strings.Fields(firstLine)
	if len(words) >= 3 && words[0] == "#" && strings.HasSuffix(strings.ToLower(words[1]), ".md") && strings.EqualFold(words[2], "instructions") {
		return true
	}
	for _, prefix := range []string{
		"<permissions instructions>",
		"<instructions>",
		"<environment_context>",
		"<user_instructions>",
		"<skills_instructions>",
		"<apps_instructions>",
		"<plugins_instructions>",
	} {
		if strings.HasPrefix(strings.ToLower(firstLine), prefix) {
			return true
		}
	}
	return false
}

// ToolUses returns only the tool_use blocks from message content.
func (m *Message) ToolUses() []ContentBlock {
	var uses []ContentBlock
	for _, b := range m.ContentBlocks() {
		if b.Type == "tool_use" {
			uses = append(uses, b)
		}
	}
	return uses
}

// ToolResults returns only the tool_result blocks from message content.
func (m *Message) ToolResults() []ContentBlock {
	var results []ContentBlock
	for _, b := range m.ContentBlocks() {
		if b.Type == "tool_result" {
			results = append(results, b)
		}
	}
	return results
}

// IsToolResultOnly reports whether all parsed content blocks are tool results.
func (m *Message) IsToolResultOnly() bool {
	blocks := m.ContentBlocks()
	if len(blocks) == 0 {
		return false
	}
	for _, b := range blocks {
		if b.Type != "tool_result" {
			return false
		}
	}
	return true
}

// BashCommand returns the command field from a Bash tool_use block's Input.
// Returns "" if the block is not a Bash tool_use or the input is unparseable.
func (b ContentBlock) BashCommand() string {
	// Harnesses vary in case: Claude records "Bash", pi records "bash".
	if b.Type != "tool_use" || (!strings.EqualFold(b.Name, "Bash") && b.Name != "run_command") || len(b.Input) == 0 {
		return ""
	}
	var in struct {
		Command     string `json:"command"`
		CommandLine string `json:"CommandLine"`
		Cmd         string `json:"cmd"`
	}
	if json.Unmarshal(b.Input, &in) != nil {
		return ""
	}
	if in.Command != "" {
		return in.Command
	}
	if in.CommandLine != "" {
		return in.CommandLine
	}
	return in.Cmd
}

// ImageBlocks returns image-bearing blocks from the message content.
func (m *Message) ImageBlocks() []ContentBlock {
	var images []ContentBlock
	for _, b := range m.ContentBlocks() {
		switch b.Type {
		case "image", "input_image", "local_image":
			images = append(images, b)
		}
	}
	return images
}

// ExtractAnyText returns text from string, block-array, or nested JSON values.
func ExtractAnyText(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}

	var anyVal any
	if json.Unmarshal(raw, &anyVal) != nil {
		return ""
	}
	var parts []string
	collectText(&parts, anyVal)
	return strings.TrimSpace(strings.Join(parts, "\n"))
}

func collectText(parts *[]string, v any) {
	switch x := v.(type) {
	case string:
		if strings.TrimSpace(x) != "" {
			*parts = append(*parts, x)
		}
	case []any:
		for _, it := range x {
			collectText(parts, it)
		}
	case map[string]any:
		switch x["type"] {
		case "image", "input_image", "local_image":
			return
		case "file":
			// Do not expand a binary attachment or data URI as result text.
			if x["data"] != nil || x["uri"] != nil {
				return
			}
		case "thinking":
			collectText(parts, x["thinking"])
			return
		}
		if t, ok := x["text"].(string); ok && strings.TrimSpace(t) != "" {
			*parts = append(*parts, t)
			return
		}
		// Prefer common content/parts keys first, then fallback to all values.
		foundPreferred := false
		if c, ok := x["content"]; ok {
			collectText(parts, c)
			foundPreferred = true
		}
		if p, ok := x["parts"]; ok {
			collectText(parts, p)
			foundPreferred = true
		}
		if foundPreferred {
			return
		}
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			collectText(parts, x[k])
		}
	}
}

// BashWorkdir returns the explicit working directory of a Bash tool call.
// It returns "" when absent, malformed, or not a Bash tool_use block. A
// missing workdir must be resolved from session context by the caller.
func (b ContentBlock) BashWorkdir() string {
	if b.Type != "tool_use" || !strings.EqualFold(b.Name, "Bash") {
		return ""
	}
	var input struct {
		Workdir string `json:"workdir"`
		CWD     string `json:"cwd"`
	}
	if json.Unmarshal(b.Input, &input) != nil {
		return ""
	}
	if input.Workdir != "" {
		return input.Workdir
	}
	return input.CWD
}
