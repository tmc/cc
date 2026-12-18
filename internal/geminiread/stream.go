package geminiread

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/tmc/cc/internal/ccmodel"
)

// With --output-format stream-json, Gemini CLI emits one init and
// result per invocation, even when resuming the same session.
type streamEvent struct {
	Type       string          `json:"type"`
	Timestamp  string          `json:"timestamp"`
	SessionID  string          `json:"session_id"`
	Model      string          `json:"model"`
	Role       string          `json:"role"`
	Content    string          `json:"content"`
	Delta      bool            `json:"delta"`
	Name       string          `json:"tool_name"`
	ToolID     string          `json:"tool_id"`
	Parameters json.RawMessage `json:"parameters"`
	Output     string          `json:"output"`
	Message    string          `json:"message"`
	Status     string          `json:"status"`
	Error      json.RawMessage `json:"error"`
	Stats      struct {
		Models map[string]json.RawMessage `json:"models"`
		Input  int                        `json:"input_tokens"`
		Cached int                        `json:"cached"`
		Output int                        `json:"output_tokens"`
		Total  int                        `json:"total_tokens"`
	} `json:"stats"`
}

func isStreamHeader(line []byte) bool {
	if !bytes.Contains(line, []byte(`"init"`)) || !bytes.Contains(line, []byte(`"session_id"`)) {
		return false
	}
	var h streamEvent
	return json.Unmarshal(line, &h) == nil && h.Type == "init" && h.SessionID != "" && h.Model != ""
}

// readStream keeps the original events in Data. A run of assistant
// deltas is one message, attached to the first delta.
func readStream(ctx context.Context, sc *bufio.Scanner) ([]ccmodel.Entry, error) {
	var entries []ccmodel.Entry
	var sid string
	var start int
	var text strings.Builder
	var pending *ccmodel.Message
	flush := func() {
		if pending != nil {
			pending.Content, _ = json.Marshal(text.String())
			pending = nil
			text.Reset()
		}
	}
	for row := 1; ; row++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) > 0 {
			var v streamEvent
			if err := json.Unmarshal(line, &v); err != nil {
				return nil, fmt.Errorf("gemini stream row %d: %w", row, err)
			}
			delta := v.Type == "message" && v.Role == "assistant" && v.Delta
			if !delta {
				flush()
			}
			e := ccmodel.Entry{Type: "system", Subtype: "gemini_" + v.Type, IsMeta: true, Source: "gemini", Timestamp: parseTime(v.Timestamp), SessionID: sid, Data: bytes.Clone(line)}
			switch v.Type {
			case "init":
				start = len(entries)
				sid = v.SessionID
				e.Type, e.Subtype, e.SessionID, e.TurnModel = "session_meta", "session_meta", sid, v.Model
			case "message":
				if delta && pending != nil {
					text.WriteString(v.Content)
					e.Subtype = "gemini_delta"
					break
				}
				e.Type, e.IsMeta = v.Role, false
				e.Message = &ccmodel.Message{Role: v.Role}
				if delta {
					pending = e.Message
					text.WriteString(v.Content)
				} else {
					e.Message.Content, _ = json.Marshal(v.Content)
				}
			case "tool_use", "tool_result":
				var block ccmodel.ContentBlock
				if v.Type == "tool_use" {
					e.Type = "assistant"
					block = ccmodel.ContentBlock{Type: "tool_use", ID: v.ToolID, Name: normalizeToolName(v.Name), Input: v.Parameters}
				} else {
					e.Type = "user"
					output := v.Output
					if output == "" && v.Status == "error" {
						output = streamError(v.Error)
					}
					block = ccmodel.ContentBlock{Type: "tool_result", ToolUseID: v.ToolID, Status: v.Status, Content: output, IsError: v.Status == "error"}
				}
				raw, _ := json.Marshal([]ccmodel.ContentBlock{block})
				e.IsMeta = false
				e.Message = &ccmodel.Message{Role: e.Type, Content: raw}
			case "error":
				e.Content, e.IsAPIErrorMessage = v.Message, true
			case "result":
				e.Operation = v.Status
				if v.Status == "error" {
					e.Content, e.IsAPIErrorMessage = streamError(v.Error), true
				}
				// init.model can be a routing alias. Only a single observed
				// model can be attributed to each message in the invocation.
				stats := v.Stats
				if len(stats.Models) == 1 {
					for model := range stats.Models {
						e.TurnModel = model
					}
					for _, a := range entries[start:] {
						if a.Message != nil && a.Message.Role == "assistant" {
							a.Message.Model = e.TurnModel
						}
					}
				}
				if stats.Input != 0 || stats.Output != 0 || stats.Cached != 0 {
					// The stream total includes thinking tokens omitted from
					// output_tokens. It is one aggregate across API requests.
					e.UsageTotal = &ccmodel.Usage{InputTokens: stats.Input, CacheReadInputTokens: stats.Cached, OutputTokens: max(stats.Output, stats.Total-stats.Input)}
				}
			}
			entries = append(entries, e)
		}
		if !sc.Scan() {
			break
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	flush()
	return entries, nil
}

func streamError(raw json.RawMessage) string {
	var detail struct{ Message string }
	if json.Unmarshal(raw, &detail) == nil && detail.Message != "" {
		return detail.Message
	}
	return ccmodel.ExtractAnyText(raw)
}
