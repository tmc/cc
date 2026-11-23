package ccthread

import (
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
	"time"
)

// Sort orders rows from several authors into one thread: by time, then by
// author, then by key.
func Sort(rows []Row) {
	slices.SortStableFunc(rows, func(a, b Row) int {
		if c := a.Time.Compare(b.Time); c != 0 {
			return c
		}
		if c := strings.Compare(a.Author, b.Author); c != 0 {
			return c
		}
		return strings.Compare(a.Key(), b.Key())
	})
}

// A ClaudeTranscript describes the session WriteClaude writes.
type ClaudeTranscript struct {
	SessionID string // required
	CWD       string // the directory claude --resume will run in
	GitBranch string
	Version   string // Claude Code version to record; empty omits it

	// Self is the joiner's participant ID. Prompts from other participants
	// are prefixed with their name; the joiner's own are not.
	Self string

	// Note, if set, is written as the first user message, before the rows.
	Note string
}

// WriteClaude writes rows as a Claude Code JSONL transcript.
//
// Each row becomes one entry, chained by parentUuid. A tool call is written as
// a tool_use block only when its result follows it with nothing but other
// calls and results of the same round in between, which is what the model API
// requires; an unpaired call or result is written as text instead. Thinking
// rows are never written, because their signatures belong to the session that
// produced them.
func WriteClaude(w io.Writer, rows []Row, t ClaudeTranscript) error {
	if t.SessionID == "" {
		return fmt.Errorf("write claude transcript: missing session id")
	}
	paired := pairedTools(rows)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	var parent string
	emit := func(typ string, ts time.Time, msg map[string]any) error {
		id := newUUID()
		e := map[string]any{
			"parentUuid":  nullable(parent),
			"isSidechain": false,
			"userType":    "external",
			"cwd":         t.CWD,
			"sessionId":   t.SessionID,
			"type":        typ,
			"message":     msg,
			"uuid":        id,
			"timestamp":   ts.UTC().Format(time.RFC3339Nano),
		}
		if t.Version != "" {
			e["version"] = t.Version
		}
		if t.GitBranch != "" {
			e["gitBranch"] = t.GitBranch
		}
		parent = id
		return enc.Encode(e)
	}
	user := func(content any) map[string]any {
		return map[string]any{"role": "user", "content": content}
	}
	assistant := func(model string, blocks ...map[string]any) map[string]any {
		m := map[string]any{
			"id":      "msg_" + strings.ReplaceAll(newUUID(), "-", ""),
			"type":    "message",
			"role":    "assistant",
			"content": blocks,
		}
		if model != "" {
			m["model"] = model
		}
		return m
	}
	text := func(s string) map[string]any { return map[string]any{"type": "text", "text": s} }

	if t.Note != "" {
		ts := time.Now()
		if len(rows) > 0 {
			ts = rows[0].Time
		}
		if err := emit("user", ts, user(t.Note)); err != nil {
			return err
		}
	}
	for _, r := range rows {
		var err error
		switch r.Kind {
		case KindThinking:
			continue
		case KindPrompt, KindChat:
			s := r.ModelText()
			if r.Author != t.Self && r.Name != "" {
				s = r.Name + ": " + s
			}
			err = emit("user", r.Time, user(s))
		case KindText:
			err = emit("assistant", r.Time, assistant(r.Model, text(r.ModelText())))
		case KindToolUse:
			if paired[r.ToolID] {
				input := r.Input
				if len(input) == 0 {
					input = json.RawMessage("{}")
				}
				err = emit("assistant", r.Time, assistant(r.Model, map[string]any{
					"type": "tool_use", "id": r.ToolID, "name": r.Tool, "input": input,
				}))
			} else {
				err = emit("assistant", r.Time, assistant(r.Model, text(describeCall(r))))
			}
		case KindToolResult:
			body := r.ModelText()
			if r.Truncated {
				body += "\n[truncated]"
			}
			if paired[r.ToolID] {
				err = emit("user", r.Time, user([]map[string]any{{
					"type": "tool_result", "tool_use_id": r.ToolID, "content": body, "is_error": r.IsError,
				}}))
			} else {
				err = emit("user", r.Time, user("Tool result:\n"+body))
			}
		}
		if err != nil {
			return fmt.Errorf("write claude transcript: %w", err)
		}
	}
	return nil
}

// pairedTools reports the tool IDs whose call and result can be written as
// structured blocks. A round is a run of tool_use rows followed by a run of
// tool_result rows; a call is paired when its result appears in the run that
// immediately follows its own.
func pairedTools(rows []Row) map[string]bool {
	paired := make(map[string]bool)
	for i := 0; i < len(rows); {
		if rows[i].Kind != KindToolUse {
			i++
			continue
		}
		calls := map[string]bool{}
		for ; i < len(rows) && (rows[i].Kind == KindToolUse || rows[i].Kind == KindThinking); i++ {
			if rows[i].Kind == KindToolUse && rows[i].ToolID != "" {
				calls[rows[i].ToolID] = true
			}
		}
		results := map[string]bool{}
		for ; i < len(rows) && rows[i].Kind == KindToolResult; i++ {
			results[rows[i].ToolID] = true
		}
		// The API rejects a round with any unanswered call, so pair a round
		// only when every call in it has a result.
		complete := len(calls) > 0
		for id := range calls {
			if !results[id] {
				complete = false
			}
		}
		if complete {
			for id := range calls {
				paired[id] = true
			}
		}
	}
	return paired
}

func describeCall(r Row) string {
	if len(r.Input) == 0 {
		return fmt.Sprintf("[called %s]", r.Tool)
	}
	return fmt.Sprintf("[called %s with %s]", r.Tool, r.Input)
}

func nullable(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func newUUID() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}
