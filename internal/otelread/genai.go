package otelread

import (
	"cmp"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/tmc/cc/internal/ccmodel"
	"github.com/tmc/cc/internal/otlpwire"
)

type projectedSpan struct {
	record
	attrs   map[string]any
	op      string
	agent   string
	entries []ccmodel.Entry
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

// The operation details event can carry the opt-in attributes when the span
// itself omits them. When both are present the span is authoritative.
func spanAttrs(s otlpwire.Span) map[string]any {
	attrs := make(map[string]any)
	for _, ev := range s.Events {
		if ev.Name == "gen_ai.client.inference.operation.details" {
			for _, kv := range ev.Attributes {
				attrs[kv.Key] = kv.Value.Value()
			}
		}
	}
	for _, kv := range s.Attributes {
		attrs[kv.Key] = kv.Value.Value()
	}
	return attrs
}

func project(id string, spans []record, inputTokens string) ([]ccmodel.Entry, error) {
	rows := make([]projectedSpan, len(spans))
	for i, r := range spans {
		a := spanAttrs(r.span)
		rows[i] = projectedSpan{record: r, attrs: a, op: str(a["gen_ai.operation.name"])}
	}
	slices.SortStableFunc(rows, func(a, b projectedSpan) int {
		as, bs := a.span, b.span
		if c := cmp.Compare(cmp.Or(as.StartTimeUnixNano, as.EndTimeUnixNano), cmp.Or(bs.StartTimeUnixNano, bs.EndTimeUnixNano)); c != 0 {
			return c
		}
		// cc supplies a call index even when several reconstructed calls
		// share a timestamp. Other producers can omit it.
		ai, _ := a.attrs["cc.call.index"].(int64)
		bi, _ := b.attrs["cc.call.index"].(int64)
		return cmp.Or(cmp.Compare(ai, bi), cmp.Compare(as.EndTimeUnixNano, bs.EndTimeUnixNano), cmp.Compare(as.TraceID, bs.TraceID), cmp.Compare(as.SpanID, bs.SpanID))
	})

	owners, err := agentOwners(rows)
	if err != nil {
		return nil, err
	}
	histories := make(map[string]*history)
	for i := range rows {
		r := &rows[i]
		switch r.op {
		case "chat", "generate_content", "text_completion", "realtime_inference":
			h := histories[r.agent]
			if h == nil {
				h = new(history)
				histories[r.agent] = h
			}
			if err := h.chat(r, inputTokens); err != nil {
				return nil, fmt.Errorf("chat span %s: %w", r.span.SpanID, err)
			}
		}
	}
	if err := addToolEntries(rows); err != nil {
		return nil, err
	}
	// Keep an agent invocation even if its producer captured no model or
	// tool spans. Otherwise its descendants already represent the agent.
	populated := make(map[int]bool)
	for i, r := range rows {
		if len(r.entries) != 0 {
			populated[owners[i]] = true
		}
	}
	var entries []ccmodel.Entry
	last := make(map[string]string)
	for i, r := range rows {
		if r.op == "invoke_agent" && !populated[i] {
			r.entries = []ccmodel.Entry{{Type: "system", Subtype: "invoke_agent"}}
		}
		for n, e := range r.entries {
			e.SessionID = id
			e.UsageHarness = "otlp"
			e.AgentID, e.IsSidechain = r.agent, r.agent != ""
			e.UUID = r.span.TraceID + "/" + r.span.SpanID + "/" + strconv.Itoa(n)
			e.ParentUUID, last[r.agent] = last[r.agent], e.UUID
			e.Timestamp = spanTime(r.span.EndTimeUnixNano)
			if owner := owners[i]; owner >= 0 {
				a := rows[owner].attrs
				e.CWD, e.GitBranch = str(a["cc.cwd"]), str(a["cc.git.branch"])
				e.TeamName, e.AgentName = str(a["cc.team.name"]), str(a["cc.team.agent"])
				e.ForkedFromID = str(a["cc.forked_from"])
			}
			entries = append(entries, e)
		}
	}
	return entries, nil
}

// agentOwners finds the closest invoke_agent ancestor in the same trace.
// Parent spans can arrive later, especially in Collector file exports.
func agentOwners(rows []projectedSpan) ([]int, error) {
	byID := make(map[spanKey]int, len(rows))
	for i, r := range rows {
		byID[spanKey{r.span.TraceID, r.span.SpanID}] = i
	}
	const (
		unknown  = -2
		visiting = -3
	)
	owners := make([]int, len(rows))
	for i := range owners {
		owners[i] = unknown
	}
	for i := range rows {
		var path []int
		j := i
		for j >= 0 && owners[j] == unknown {
			path = append(path, j)
			owners[j] = visiting
			s := rows[j].span
			next, ok := byID[spanKey{s.TraceID, s.ParentSpanID}]
			if !ok {
				j = -1
				break
			}
			j = next
		}
		owner := -1
		if j >= 0 {
			owner = owners[j]
			if owner == visiting {
				return nil, fmt.Errorf("cyclic span parent at %s", rows[j].span.SpanID)
			}
		}
		for _, p := range slices.Backward(path) {
			r := &rows[p]
			if r.op == "invoke_agent" {
				r.agent = str(r.attrs["cc.agent.id"])
				// A top-level agent can itself have an HTTP or RPC
				// parent. Only an enclosing agent implies a sidechain.
				if r.agent == "" && owner >= 0 {
					r.agent = r.span.SpanID
				}
				owner = p
			} else if owner >= 0 {
				r.agent = rows[owner].agent
			}
			owners[p] = owner
		}
	}
	return owners, nil
}

func makeMessage(role string, blocks []json.RawMessage) ccmodel.Entry {
	kind := role
	switch role {
	case "tool":
		kind, role = "user", "user"
	case "developer":
		kind = "system"
	}
	// All blocks were encoded with json.Marshal.
	content, _ := json.Marshal(blocks)
	return ccmodel.Entry{Type: kind, Message: &ccmodel.Message{Role: role, Content: content}}
}

// spanData keeps model request details that have no cc.Entry field.
func spanData(r *projectedSpan) (json.RawMessage, error) {
	data := make(map[string]any)
	if t := r.span.StartTimeUnixNano; t != 0 {
		data["startTimeUnixNano"] = strconv.FormatUint(t, 10)
	}
	for k, v := range r.attrs {
		switch k {
		case "gen_ai.request.model":
			// The chosen model is already on the assistant message.
			if model := str(r.attrs["gen_ai.response.model"]); model == "" || str(v) == model {
				continue
			}
		case "gen_ai.tool.definitions", "gen_ai.provider.name", "server.address", "ttft_ms", "gen_ai.response.time_to_first_chunk":
		default:
			if !strings.HasPrefix(k, "gen_ai.request.") {
				continue
			}
		}
		data[k] = v
	}
	if len(data) == 0 {
		return nil, nil
	}
	return json.Marshal(map[string]any{"otel": data})
}
