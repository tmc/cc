package ccotel

import (
	"bytes"
	"cmp"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/tmc/cc"
	"github.com/tmc/cc/ccusage"
)

// modelCall positions refer to the original per-agent entries.
type modelCall struct {
	First, Last, Turn, RequestEntry          int
	Entries                                  []int
	Start, End                               time.Time
	Input, Output                            []json.RawMessage
	Usage                                    *ccusage.Record
	Model, ResponseID, StopReason, Summary   string
	Captured, Compacted, Synthetic, APIError bool
	PreTokens                                int
}

// activeEntries follows the last conversational leaf in each connected tree.
// A compact boundary can start a new tree, and harnesses without parent IDs
// record a sequence of independent roots. Retain both in file order.
func activeEntries(entries []cc.Entry) []bool {
	byID := make(map[string]int)
	for i, e := range entries {
		if e.UUID != "" {
			byID[e.UUID] = i
		}
	}
	root := make([]int, len(entries))
	parent := make([]int, len(entries))
	for i, e := range entries {
		root[i], parent[i] = -1, -1
		if p, ok := byID[e.ParentUUID]; ok && p != i {
			parent[i] = p
		}
	}
	last := make(map[int]int)
	for i, e := range entries {
		var chain []int
		j := i
		for root[j] == -1 {
			root[j] = -2 // also bounds malformed cycles
			chain = append(chain, j)
			if parent[j] == -1 {
				break
			}
			j = parent[j]
		}
		r := root[j]
		if r < 0 {
			r = j
		}
		for _, j := range chain {
			root[j] = r
		}
		if (e.Type == "user" || e.Type == "assistant") && !e.IsVirtual {
			last[r] = i
		}
	}
	active := make([]bool, len(entries))
	onBranch := make(map[string]bool)
	for _, tip := range last {
		for i := tip; i >= 0 && !active[i]; i = parent[i] {
			active[i] = true
			if e := entries[i]; e.Type == "assistant" && e.Message != nil && e.Message.ID != "" {
				onBranch[e.Message.ID] = true
			}
		}
	}
	for i, e := range entries {
		if _, ok := last[root[i]]; !ok || (e.Type == "assistant" && e.Message != nil && onBranch[e.Message.ID]) {
			active[i] = true
		}
	}
	// Keep non-conversational rows attached to the selected branch, including
	// virtual REPL calls and tool results hanging off a completed turn.
	for i, e := range entries {
		if active[i] || (!e.IsVirtual && (e.Type == "user" || e.Type == "assistant")) {
			continue
		}
		j := parent[i]
		for steps := 0; j >= 0 && steps < len(entries); steps++ {
			if active[j] {
				active[i] = true
				break
			}
			a := entries[j]
			if !a.IsVirtual && (a.Type == "user" || a.Type == "assistant") {
				break
			}
			j = parent[j]
		}
	}
	return active
}

// responseEntries folds streamed parts by provider message ID and associates
// a request with its response by requestRef. For old transcripts with neither
// ID, the nearest unused request row is only an inferred association.
func (r *replays) responseEntries(entries []cc.Entry, active []bool, harness string) (map[int][]int, map[int]*replayRequest, map[int]bool) {
	groups := make(map[int][]int)
	byID := make(map[string]int)
	assigned := make(map[int]*replayRequest)
	used := make(map[int]bool)
	// Reserve explicit references before looking at unlabelled responses.
	for i, ref := range r.refs {
		if q := r.byID[ref]; q != nil && entries[i].Type == "assistant" {
			used[q.entry] = true
		}
	}
	var pending *replayRequest
	// A Codex response item is a tool invocation or one assistant message.
	// The reader attaches the token count for their shared API response to
	// the last item. A user/tool input or turn_context starts a new batch.
	batch := -1
	for i, e := range entries {
		codex := strings.HasPrefix(cmp.Or(e.UsageHarness, harness), "codex")
		if q := r.requests[i]; q != nil {
			pending = q
			continue
		}
		if codex && (e.Type == "user" || e.Type == "system" && (e.Message != nil || e.Subtype == "turn_context")) {
			batch = -1
		}
		if e.IsVirtual {
			continue
		}
		if e.Type == "system" && e.Subtype == "token_count" && e.Usage != nil && active[i] {
			groups[i] = []int{i}
			continue
		}
		if e.Type != "assistant" || e.IsVisibleInTranscriptOnly || e.Message == nil || e.Message.Model == "<synthetic>" && !e.IsAPIErrorMessage {
			continue
		}
		first := i
		if codex && active[i] {
			if batch < 0 {
				batch = i
			}
			first = batch
			if e.Message.Usage != nil || e.IsAPIErrorMessage {
				batch = -1
			}
		} else if id := e.Message.ID; id != "" {
			if j, ok := byID[id]; ok {
				first = j
			} else if active[i] {
				byID[id] = i
			}
		}
		if active[i] {
			groups[first] = append(groups[first], i)
		}
		if q := r.byID[r.refs[i]]; q != nil {
			assigned[first] = q
		} else if first == i && pending != nil && !used[pending.entry] && r.refs[i] == "" && !r.changed[i] {
			assigned[first] = pending
			used[pending.entry] = true
		}
		pending = nil
	}
	return groups, assigned, used
}

func extractCalls(entries []cc.Entry, harness string, raw map[int]json.RawMessage) ([]modelCall, error) {
	r, err := readReplays(entries, raw)
	if err != nil {
		return nil, err
	}
	active := activeEntries(entries)
	groups, assigned, used := r.responseEntries(entries, active, harness)
	var calls []modelCall
	var history []json.RawMessage
	var compacted, synthetic, promptSeen bool
	var prevEnd string
	var prevLength int
	var preTokens int
	var summary string
	var start time.Time
	turn := -1
	for i, e := range entries {
		if !active[i] || e.IsVirtual {
			continue
		}
		if e.Subtype == "compact_boundary" || e.IsCompactSummary {
			history = nil
			compacted = true
			if e.IsCompactSummary && e.Message != nil {
				summary = e.Message.TextContent()
			}
			if e.CompactMetadata != nil {
				preTokens = e.CompactMetadata.PreTokens
			}
		}
		if e.Message != nil && !e.IsVisibleInTranscriptOnly && (e.Type == "user" || e.Type == "system" && (e.Message.Role == "developer" || e.Message.Role == "system")) {
			role := e.Message.Role
			if role == "" {
				role = e.Type
			}
			msg, err := roleContent(role, e.Message.Content)
			if err != nil {
				return nil, fmt.Errorf("user entry %d: %w", i, err)
			}
			history = append(history, msg)
			isSynthetic := e.IsMeta || cc.IsHarnessPreamble(e.Message.TextContent())
			if e.Type == "user" && (turn < 0 || !e.Message.IsToolResultOnly() && !isSynthetic && !e.IsCompactSummary) {
				turn = i
				promptSeen = true
			}
			synthetic = synthetic || isSynthetic
			start = e.Timestamp
			continue
		}
		group := groups[i]
		q := assigned[i]
		if len(group) == 0 {
			if q = r.requests[i]; q == nil || used[i] {
				continue
			}
		}
		if turn < 0 {
			turn = i
		}
		c := modelCall{
			First: i, Last: i, RequestEntry: i, Turn: turn, Start: start, End: e.Timestamp,
			Entries: group, Input: history, Compacted: compacted, PreTokens: preTokens, Summary: summary,
			Synthetic: synthetic,
		}
		if q != nil {
			c.RequestEntry = q.entry
			c.Start = entries[q.entry].Timestamp
			c.Model = q.Params.Model
			linked, changed := len(group) == 0, false
			for _, j := range group {
				linked = linked || q.ID != "" && r.refs[j] == q.ID
				changed = changed || r.changed[j]
			}
			if msgs, exact := r.input(q); msgs != nil && !changed {
				c.Input = msgs
				c.Captured = exact && linked
				// Some Claude sessions keep the human prompt only in a
				// request blob. Replaying the same input is still one turn.
				n := len(q.hashes)
				if n > 0 {
					if !promptSeen && !compacted && (q.hashes[n-1] != prevEnd || n != prevLength) && requestPrompt(msgs[n-1]) {
						turn, c.Turn = q.entry, q.entry
					}
					prevLength, prevEnd = n, q.hashes[n-1]
				}
			}
		}
		if len(group) > 0 {
			c.Last = group[len(group)-1]
			c.End = entries[c.Last].Timestamp
			var parts []cc.Entry
			for _, j := range group {
				part := entries[j]
				parts = append(parts, part)
				if m := part.Message; m != nil {
					if m.Model != "" {
						c.Model = m.Model
					} else if part.TurnModel != "" {
						c.Model = part.TurnModel
					}
					if m.StopReason != "" {
						c.StopReason = m.StopReason
					}
					c.ResponseID = m.ID
					if c.ResponseID == "" || strings.HasPrefix(cmp.Or(part.UsageHarness, harness), "codex") && len(m.ToolUses()) > 0 {
						c.ResponseID = part.RequestID
					}
				}
				c.APIError = c.APIError || part.IsAPIErrorMessage
			}
			if usage := ccusage.FromEntries(harness, parts); len(usage) > 0 {
				c.Usage = &usage[0]
			}
			c.Output, err = responseMessages(parts)
			if err != nil {
				return nil, fmt.Errorf("assistant entry %d: %w", i, err)
			}
			if !c.APIError {
				// Continue inferred history from a captured edit or compaction
				// whenever there is a request record for this response.
				history = append(c.Input, c.Output...)
			}
		}
		if c.Start.IsZero() || !c.End.IsZero() && c.Start.After(c.End) {
			c.Start = c.End
		}
		if c.End.IsZero() {
			c.End = c.Start
		}
		calls = append(calls, c)
		start = c.End
		compacted, synthetic, promptSeen, preTokens, summary = false, false, false, 0, ""
	}
	return calls, nil
}

func requestPrompt(raw json.RawMessage) bool {
	var m cc.Message
	if json.Unmarshal(raw, &m) != nil || m.Role != "user" || m.IsToolResultOnly() {
		return false
	}
	return !cc.IsHarnessPreamble(m.TextContent())
}

func roleContent(role string, content json.RawMessage) (json.RawMessage, error) {
	return json.Marshal(struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	}{role, content})
}

func responseMessages(parts []cc.Entry) ([]json.RawMessage, error) {
	if parts[0].Message == nil {
		return nil, nil
	} // unattributed token counter
	content := parts[0].Message.Content
	if len(parts) > 1 {
		var blocks []json.RawMessage
		for _, e := range parts {
			raw := bytes.TrimSpace(e.Message.Content)
			if len(raw) == 0 {
				continue
			}
			if raw[0] == '"' {
				block, err := json.Marshal(map[string]any{"type": "text", "text": json.RawMessage(raw)})
				if err != nil {
					return nil, err
				}
				blocks = append(blocks, block)
				continue
			}
			var b []json.RawMessage
			if err := json.Unmarshal(raw, &b); err != nil {
				return nil, err
			}
			blocks = append(blocks, b...)
		}
		var err error
		content, err = json.Marshal(blocks)
		if err != nil {
			return nil, err
		}
	}
	msg, err := roleContent("assistant", content)
	if err != nil {
		return nil, err
	}
	return []json.RawMessage{msg}, nil
}
