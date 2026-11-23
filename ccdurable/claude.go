package ccdurable

import (
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/tmc/cc"
)

// A ClaudeLine is one line of Claude Code's stream-json output
// (claude -p --output-format stream-json).
type ClaudeLine struct {
	Type      string      `json:"type"`
	Subtype   string      `json:"subtype,omitempty"`
	SessionID string      `json:"session_id,omitempty"`
	Message   *cc.Message `json:"message,omitempty"`

	// Fields of a "result" line.
	Result       string  `json:"result,omitempty"`
	IsError      bool    `json:"is_error,omitempty"`
	TotalCostUSD float64 `json:"total_cost_usd,omitempty"`
	Usage        *struct {
		InputTokens  int64 `json:"input_tokens"`
		OutputTokens int64 `json:"output_tokens"`
	} `json:"usage,omitempty"`

	raw json.RawMessage
}

// ParseClaudeLine decodes one stream-json line.
func ParseClaudeLine(line []byte) (ClaudeLine, error) {
	var l ClaudeLine
	if err := json.Unmarshal(line, &l); err != nil {
		return ClaudeLine{}, fmt.Errorf("parse stream-json line: %w", err)
	}
	if l.Type == "" {
		return ClaudeLine{}, fmt.Errorf("parse stream-json line: no type")
	}
	l.raw = append(json.RawMessage(nil), line...)
	return l, nil
}

// IsToolResult reports whether the line returns tool results to the
// model, which ends a tool round.
func (l ClaudeLine) IsToolResult() bool {
	return l.Type == "user" && l.Message != nil && len(l.Message.ToolResults()) > 0
}

// IsPartial reports whether the line is a streaming partial
// (--include-partial-messages), which is shown live but not logged.
func (l ClaudeLine) IsPartial() bool {
	return l.Type == "stream_event"
}

// UsageOf returns the spend a result line reports.
func (l ClaudeLine) UsageOf() Usage {
	u := Usage{CostUSD: l.TotalCostUSD}
	if l.Usage != nil {
		u.InputTokens = l.Usage.InputTokens
		u.OutputTokens = l.Usage.OutputTokens
	}
	return u
}

// Entry returns the transcript entry for the line, of kind "claude."
// plus the line's type, carrying the raw line as Data.
func (l ClaudeLine) Entry() Entry {
	return Entry{Kind: "claude." + l.Type, Text: l.text(), Data: l.raw}
}

func (l ClaudeLine) text() string {
	switch l.Type {
	case "result":
		return l.Result
	case "system":
		return l.Subtype
	}
	if l.Message == nil {
		return ""
	}
	blocks := l.Message.ContentBlocks()
	if blocks == nil {
		return l.Message.TextContent() // plain string content
	}
	var parts []string
	for _, b := range blocks {
		switch b.Type {
		case "text":
			parts = append(parts, b.Text)
		case "tool_use":
			parts = append(parts, "["+b.Name+"]")
		case "tool_result":
			parts = append(parts, "[result] "+truncate(b.Content, 200))
		}
	}
	return strings.Join(parts, "\n")
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}

// ClaudeInput returns the stream-json input line
// (claude -p --input-format stream-json) that delivers text as a user
// message.
func ClaudeInput(text string) []byte {
	b, _ := json.Marshal(map[string]any{
		"type":    "user",
		"message": map[string]any{"role": "user", "content": text},
	})
	return append(b, '\n')
}
