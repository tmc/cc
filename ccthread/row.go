package ccthread

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/tmc/cc"
)

// Row kinds.
const (
	KindPrompt     = "prompt"      // a person's message to their agent
	KindText       = "text"        // agent prose
	KindThinking   = "thinking"    // agent reasoning
	KindToolUse    = "tool_use"    // an agent tool call
	KindToolResult = "tool_result" // the result of a tool call
	KindChat       = "chat"        // a person's message to the thread, not to any agent
)

// A Row is one immutable record in a thread.
type Row struct {
	Author  string    `json:"author"`            // participant ID, stable across sessions
	Name    string    `json:"name,omitempty"`    // participant display name
	Harness string    `json:"harness,omitempty"` // e.g. "claude-code", "codex"
	Session string    `json:"session,omitempty"` // harness session ID
	Src     string    `json:"src"`               // source entry UUID and block index
	Time    time.Time `json:"ts"`
	Role    string    `json:"role"` // "user" or "assistant"
	Kind    string    `json:"kind"`
	Model   string    `json:"model,omitempty"` // model that produced an assistant row

	Text    string          `json:"text,omitempty"`
	Tool    string          `json:"tool,omitempty"`
	ToolID  string          `json:"tool_id,omitempty"`
	Input   json.RawMessage `json:"input,omitempty"`
	IsError bool            `json:"is_error,omitempty"`

	// Context, when set, is what a peer's model is given in place of Text.
	// A chat row can show "check the build" to people while the model reads
	// an attributed, fenced form of it.
	Context string `json:"context,omitempty"`

	Truncated bool `json:"truncated,omitempty"`

	// Delivery says when a running peer session's model sees the row.
	Delivery string `json:"delivery,omitempty"`
}

// Delivery modes. The zero value delivers a row with the peer's next turn.
const (
	DeliverNext  = ""      // with the next prompt the peer submits
	DeliverSteer = "steer" // after the peer's current tool call, mid-run
	DeliverNone  = "none"  // shown to people only; never given to a model
)

// Key returns the row's key within its author's rows: a fixed-width time
// prefix, so keys sort chronologically and none is a prefix of another, and
// the source ID, so recording the same entry twice yields the same key.
func (r Row) Key() string {
	return fmt.Sprintf("%016x-%s", r.Time.UnixMicro(), r.Src)
}

// ModelText returns what a peer's model should read for the row.
func (r Row) ModelText() string {
	if r.Context != "" {
		return r.Context
	}
	return r.Text
}

// A Policy controls which parts of a session become rows.
type Policy struct {
	Author  string
	Name    string
	Harness string

	// Thinking keeps thinking blocks. They are dropped by default.
	Thinking bool

	// MaxResult caps tool result text, in bytes. Zero means 8 KiB; negative
	// means no limit.
	MaxResult int

	// Redact, if non-nil, rewrites every text field and tool input string.
	Redact func(string) string
}

const defaultMaxResult = 8 << 10

// Rows converts session entries to rows. Sidechain (subagent) entries, meta
// entries, compaction summaries, and the virtual entries recording tool calls
// made from code-mode scripts are skipped; every remaining user and assistant
// content block becomes one row.
func Rows(entries []cc.Entry, p Policy) []Row {
	var rows []Row
	for _, e := range entries {
		if e.Message == nil || e.IsSidechain || e.IsMeta || e.IsCompactSummary || e.IsAPIErrorMessage || e.IsVirtual {
			continue
		}
		if e.Type != "user" && e.Type != "assistant" {
			continue
		}
		base := Row{
			Author:  p.Author,
			Name:    p.Name,
			Harness: p.Harness,
			Session: e.SessionID,
			Time:    e.Timestamp.UTC(),
			Role:    e.Message.Role,
		}
		if e.Type == "assistant" {
			base.Model = e.Message.Model
		}
		blocks := e.Message.ContentBlocks()
		if blocks == nil {
			// Plain string content.
			if text := strings.TrimSpace(e.Message.TextContent()); text != "" {
				r := base
				r.Src = e.UUID
				r.Kind = kindForText(e.Type)
				r.Text = text
				rows = append(rows, p.apply(r))
			}
			continue
		}
		for i, b := range blocks {
			r := base
			r.Src = fmt.Sprintf("%s.%d", e.UUID, i)
			switch b.Type {
			case "text":
				if strings.TrimSpace(b.Text) == "" {
					continue
				}
				r.Kind = kindForText(e.Type)
				r.Text = b.Text
			case "thinking":
				if !p.Thinking || b.Thinking == "" {
					continue
				}
				r.Kind = KindThinking
				r.Text = b.Thinking
			case "tool_use":
				r.Kind = KindToolUse
				r.Tool = b.Name
				r.ToolID = b.ID
				r.Input = b.Input
			case "tool_result":
				r.Kind = KindToolResult
				r.ToolID = b.ToolUseID
				r.Text = b.Content
				r.IsError = b.IsError
			default:
				continue
			}
			rows = append(rows, p.apply(r))
		}
	}
	return rows
}

func kindForText(entryType string) string {
	if entryType == "user" {
		return KindPrompt
	}
	return KindText
}

func (p Policy) apply(r Row) Row {
	if r.Kind == KindToolResult {
		max := p.MaxResult
		if max == 0 {
			max = defaultMaxResult
		}
		if max > 0 && len(r.Text) > max {
			r.Text = truncate(r.Text, max)
			r.Truncated = true
		}
	}
	if p.Redact != nil {
		r.Text = p.Redact(r.Text)
		r.Input = redactInput(r.Input, p.Redact)
	}
	return r
}

// truncate cuts s to at most n bytes without splitting a UTF-8 sequence.
func truncate(s string, n int) string {
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func redactInput(raw json.RawMessage, redact func(string) string) json.RawMessage {
	if len(raw) == 0 {
		return raw
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return json.RawMessage(redact(string(raw)))
	}
	out, err := json.Marshal(walkStrings(v, redact))
	if err != nil {
		return raw
	}
	return out
}

func walkStrings(v any, f func(string) string) any {
	switch x := v.(type) {
	case string:
		return f(x)
	case []any:
		for i := range x {
			x[i] = walkStrings(x[i], f)
		}
	case map[string]any:
		for k := range x {
			x[k] = walkStrings(x[k], f)
		}
	}
	return v
}
