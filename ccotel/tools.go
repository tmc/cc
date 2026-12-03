package ccotel

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/tmc/cc"
	"github.com/tmc/cc/internal/otlpwire"
)

// toolBlock keeps the original bytes, including provider extension fields, for
// the item dictionary. The decoded fields are only used to build the spans.
type toolBlock struct {
	Type      string          `json:"type"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content"`
	IsError   bool            `json:"is_error"`
	raw       json.RawMessage
	slot      int
}

func toolBlocks(content json.RawMessage) []toolBlock {
	var blocks []json.RawMessage
	if json.Unmarshal(content, &blocks) != nil {
		return nil
	}
	var tools []toolBlock
	for i, raw := range blocks {
		var b toolBlock
		if json.Unmarshal(raw, &b) != nil {
			continue
		}
		switch b.Type {
		case "tool_use", "tool_result":
		case "tool_call", "server_tool_call", "tool_call_response":
			var part struct {
				Arguments json.RawMessage
				Response  json.RawMessage
			}
			if json.Unmarshal(raw, &part) != nil {
				continue
			}
			if b.Type == "tool_call_response" {
				b.Type, b.Content, b.ToolUseID = "tool_result", part.Response, b.ID
			} else {
				b.Type, b.Input = "tool_use", part.Arguments
			}
		default:
			switch {
			case strings.HasSuffix(b.Type, "_tool_use"):
				b.Type = "tool_use"
			case strings.HasSuffix(b.Type, "_tool_result"):
				b.Type = "tool_result"
			default:
				continue
			}
		}
		b.raw, b.slot = raw, i
		tools = append(tools, b)
	}
	return tools
}

type toolInvocation struct {
	entry int
	name  string
	span  *otlpwire.Span
}

// addTools joins results by provider tool ID within this agent. A streamed
// response can repeat a tool call. Separate calls can reuse an ID, in which
// case only an explicit source assistant UUID identifies the producer.
func (g *graph) addTools(entries []cc.Entry, owners map[int]string, agentSpanID string, calls []modelCall) (map[string]string, error) {
	byID := make(map[string][]*toolInvocation)
	byEntry := make(map[string]int)
	replParents := make(map[int][]string)
	var virtual []*toolInvocation
	blocks := make([][]toolBlock, len(entries))
	for i, e := range entries {
		parent, active := owners[i]
		if !active {
			continue
		}
		if e.UUID != "" {
			byEntry[e.UUID] = i
		}
		if e.Message == nil || e.Type == "api-request-blob" {
			continue
		}
		blocks[i] = toolBlocks(e.Message.Content)
		if parent == "" {
			parent = agentSpanID
		}
		for _, b := range blocks[i] {
			if b.Type == "tool_result" {
				continue
			}
			var repeat bool
			for _, call := range byID[b.ID] {
				if b.ID != "" && call.name == b.Name && e.Message.ID != "" && entries[call.entry].Message.ID == e.Message.ID {
					repeat = true
					if b.Name == "REPL" && !e.IsVirtual {
						replParents[i] = append(replParents[i], call.span.SpanID)
					}
					break
				}
			}
			if repeat {
				continue
			}
			entry := entryID(entries, i)
			s := g.add(entry, "tool/"+strconv.Itoa(b.slot), "execute_tool "+b.Name, parent, e.Timestamp, e.Timestamp)
			s.Attributes = append(s.Attributes, otlpwire.Attr("gen_ai.operation.name", "execute_tool"), otlpwire.Attr("gen_ai.tool.name", b.Name))
			if b.ID != "" {
				s.Attributes = append(s.Attributes, otlpwire.Attr("gen_ai.tool.call.id", b.ID))
			}
			if g.mode == Inline && len(b.Input) != 0 {
				s.Attributes = append(s.Attributes, otlpwire.Attr("gen_ai.tool.call.arguments", toolObject(b.Input, "input")))
			}
			if g.mode == Linked {
				hash, err := g.items.internBlock(e.Message.Role, b.raw)
				if err != nil {
					return nil, fmt.Errorf("tool call at entry %d: %w", i, err)
				}
				s.Attributes = append(s.Attributes, otlpwire.Attr("cc.item.hash", hash))
			}
			call := &toolInvocation{i, b.Name, s}
			if b.ID != "" {
				byID[b.ID] = append(byID[b.ID], call)
			}
			if e.IsVirtual {
				s.Attributes = append(s.Attributes, otlpwire.Attr("cc.virtual", true))
				virtual = append(virtual, call)
			} else if b.Name == "REPL" {
				replParents[i] = append(replParents[i], s.SpanID)
			}
		}
	}

	spawners := make(map[string]string)
	for id, group := range byID {
		if len(group) == 1 {
			switch group[0].name {
			case "Task", "Agent", "spawn_agent":
				spawners[id] = group[0].span.SpanID
			}
		}
	}
	seen := make(map[string]*otlpwire.Span)
	closed := make(map[*toolInvocation]bool)
	for i, group := range blocks {
		e := entries[i]
		for _, b := range group {
			if b.Type != "tool_result" {
				continue
			}
			call := resultCall(byID[b.ToolUseID], e.SourceToolAssistantUUID, i, entries, byEntry)
			if call != nil {
				if !closed[call] {
					g.finishTool(call.span, e, b)
					closed[call] = true
				}
				if call.name == "REPL" && !entries[call.entry].IsVirtual {
					replParents[i] = append(replParents[i], call.span.SpanID)
				}
			}
			if g.mode == Linked {
				err := g.addResult(cmp.Or(owners[i], agentSpanID), entryID(entries, i), e.Timestamp, e.Message.Role, b, call, seen)
				if err != nil {
					return nil, err
				}
			}
		}
	}
	// A script can finish after another REPL call has started. Follow its
	// parent chain rather than attaching it to the most recent REPL.
	for _, v := range virtual {
		e := entries[v.entry]
		for steps := 0; steps < len(entries); steps++ {
			parent, ok := byEntry[e.ParentUUID]
			if !ok {
				break
			}
			if refs := replParents[parent]; len(refs) != 0 {
				if len(refs) == 1 {
					v.span.ParentSpanID = refs[0]
				}
				break
			}
			e = entries[parent]
			if !e.IsVirtual {
				break
			}
		}
	}
	if g.mode != Linked {
		return spawners, nil
	}
	// A request can contain a revised result or one absent from the
	// transcript. Its item still needs a link to the original execution.
	visited := make(map[[sha256.Size]byte]bool)
	for _, c := range calls {
		for _, msg := range c.Input {
			key := sha256.Sum256(msg)
			if visited[key] {
				continue
			}
			visited[key] = true
			var m struct {
				Role    string
				Content json.RawMessage
			}
			if err := json.Unmarshal(msg, &m); err != nil {
				return nil, err
			}
			for _, b := range toolBlocks(m.Content) {
				if b.Type != "tool_result" {
					continue
				}
				call := resultCall(byID[b.ToolUseID], "", c.First, entries, byEntry)
				err := g.addResult(cmp.Or(owners[c.First], agentSpanID), entryID(entries, c.First), c.Start, m.Role, b, call, seen)
				if err != nil {
					return nil, err
				}
			}
		}
	}
	return spawners, nil
}

func resultCall(group []*toolInvocation, source string, at int, entries []cc.Entry, byEntry map[string]int) *toolInvocation {
	var found *toolInvocation
	for _, call := range group {
		if source != "" {
			producer := entries[call.entry]
			if producer.UUID != source {
				// Claude sometimes points at another block of the same response.
				i, ok := byEntry[source]
				if !ok || entries[i].Message == nil || producer.Message.ID == "" || entries[i].Message.ID != producer.Message.ID {
					continue
				}
			}
		} else if call.entry > at {
			continue
		}
		if found != nil {
			return nil
		}
		found = call
	}
	return found
}

// toolObject preserves structured values and gives scalar or list output a
// field name, as the GenAI tool-arguments and tool-result schemas require an object.
func toolObject(raw json.RawMessage, key string) any {
	raw = bytes.TrimSpace(raw)
	if len(raw) != 0 && raw[0] == '{' {
		return raw
	}
	var text string
	if json.Unmarshal(raw, &text) == nil {
		decoded := bytes.TrimSpace([]byte(text))
		if len(decoded) != 0 && decoded[0] == '{' && json.Valid(decoded) {
			return json.RawMessage(decoded)
		}
	}
	return map[string]json.RawMessage{key: raw}
}

func (g *graph) finishTool(s *otlpwire.Span, e cc.Entry, b toolBlock) {
	s.EndTimeUnixNano = max(s.StartTimeUnixNano, nanos(e.Timestamp))
	body := b.Content
	failed := b.IsError
	if t := e.ToolUseResult; t != nil {
		failed = failed || t.Error != ""
		if len(body) == 0 || string(body) == `""` {
			if text := t.Output(); text != "" {
				body, _ = json.Marshal(text)
			}
		}
		if t.PersistedOutputPath != "" {
			s.Attributes = append(s.Attributes, otlpwire.Attr("cc.tool.persisted_output_size", t.PersistedOutputSize))
			if g.mode != None {
				s.Attributes = append(s.Attributes, otlpwire.Attr("cc.tool.persisted_output_path", t.PersistedOutputPath))
			}
		}
	}
	if failed {
		s.Status = &otlpwire.Status{Code: 2}
		s.Attributes = append(s.Attributes, otlpwire.Attr("error.type", "tool_error"))
	} else if g.mode == Inline && len(body) != 0 {
		// GenAI defines the result attribute for successful executions.
		s.Attributes = append(s.Attributes, otlpwire.Attr("gen_ai.tool.call.result", toolObject(body, "content")))
	}
}

func (g *graph) addResult(parent, entry string, t time.Time, role string, b toolBlock, call *toolInvocation, seen map[string]*otlpwire.Span) error {
	hash, err := g.items.internBlock(role, b.raw)
	if err != nil {
		return fmt.Errorf("tool result at %s: %w", entry, err)
	}
	s := seen[hash]
	if s == nil {
		if call != nil {
			parent = call.span.SpanID
		}
		s = g.add(entry, "tool_result/"+hash, "tool_result", parent, t, t)
		seen[hash] = s
		s.Attributes = append(s.Attributes, otlpwire.Attr("cc.item.hash", hash))
		if b.ToolUseID != "" {
			s.Attributes = append(s.Attributes, otlpwire.Attr("gen_ai.tool.call.id", b.ToolUseID))
		}
	}
	if call != nil {
		for _, l := range s.Links {
			if l.SpanID == call.span.SpanID {
				return nil
			}
		}
		s.Links = append(s.Links, otlpwire.Link{TraceID: call.span.TraceID, SpanID: call.span.SpanID})
	}
	return nil
}
