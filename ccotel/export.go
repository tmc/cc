package ccotel

import (
	"cmp"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"time"

	"github.com/tmc/cc"
	"github.com/tmc/cc/ccusage"
	"github.com/tmc/cc/internal/otelitem"
	"github.com/tmc/cc/internal/otlpwire"
)

// ContentMode controls what message content Export writes.
type ContentMode string

const (
	None   ContentMode = "none"   // Metadata only (the default).
	Inline ContentMode = "inline" // Structured messages on chat spans.
	Linked ContentMode = "linked" // Ordered item hashes on chat spans.
)

// Options configures one session export.
type Options struct {
	Harness   string // Harness name, usually from cc.Harness.
	Content   ContentMode
	Subagents []cc.Subagent // Sidecars and their authoritative spawning-tool IDs.

	// RawRequests holds native Claude records keyed by index in entries.
	// Include api-request and api-request-blob records and assistants with a
	// requestRef. These records supply fields omitted from normalized cc.Entry.
	// RawSubagentRequests indexes the same records by sidecar AgentID.
	RawRequests         map[int]json.RawMessage
	RawSubagentRequests map[string]map[int]json.RawMessage
}

// Export writes the session's spans and, in [Linked] mode, its item dictionary.
// Pass a nil items writer for [None] or [Inline]. Call indices are zero-based
// within gen_ai.conversation.id, including sidechains that share that ID.
// On a write error, discard both streams.
func Export(entries []cc.Entry, opts Options, spans, items io.Writer) error {
	if opts.Content == "" {
		opts.Content = None
	}
	switch opts.Content {
	case None, Inline:
	case Linked:
		if items == nil {
			return errors.New("linked export requires an items writer")
		}
	default:
		return fmt.Errorf("unknown content mode %q", opts.Content)
	}
	if spans == nil {
		return errors.New("missing spans writer")
	}
	if opts.Harness == "" {
		opts.Harness = "unknown"
	}
	g := &graph{mode: opts.Content}
	agents, err := exportAgents(entries, opts)
	if err != nil {
		return err
	}
	for _, a := range agents {
		if err := g.build(a, opts.Harness); err != nil {
			return err
		}
	}
	joinAgents(agents)
	g.linkCalls()
	if g.mode == Linked {
		if err := g.recordEntries(entries, opts, agents); err != nil {
			return err
		}
		if err := g.items.Write(items); err != nil {
			return fmt.Errorf("write items: %w", err)
		}
	}
	return g.write(spans, opts.Harness, agents[0].version)
}

// recordEntries retains the normalized transcript separately from the request
// history. A request can omit inactive branches, include an edited message,
// or contain several streamed entries merged into one response.
func (g *graph) recordEntries(entries []cc.Entry, opts Options, agents []*agent) error {
	sessions := make(map[string]string)
	roots := make(map[string]*otlpwire.Span)
	for _, a := range agents {
		sessions[a.id] = a.session
		if roots[a.session] == nil {
			roots[a.session] = a.root
		}
	}
	refs := make(map[string][]string)
	positions := make(map[string][]int)
	next := 0
	record := func(rows []cc.Entry, session string) error {
		for i, e := range rows {
			id := e.SessionID
			if id == "" && e.IsSidechain {
				id = sessions[e.AgentID]
			}
			if id == "" {
				id = session
			}
			e.UsageHarness = cmp.Or(e.UsageHarness, opts.Harness)
			h, err := g.items.InternEntry(e)
			if err != nil {
				return fmt.Errorf("session %q entry %d: %w", id, i, err)
			}
			refs[id] = append(refs[id], h)
			if len(roots) > 1 {
				positions[id] = append(positions[id], next)
				next++
			}
		}
		return nil
	}
	if err := record(entries, agents[0].session); err != nil {
		return err
	}
	for _, c := range opts.Subagents {
		if err := record(c.Entries, sessions[c.AgentID]); err != nil {
			return err
		}
	}
	for id, root := range roots {
		root.Attributes = append(root.Attributes, otlpwire.Attr("cc.entry.items", refs[id]))
		if len(roots) > 1 {
			root.Attributes = append(root.Attributes,
				otlpwire.Attr("cc.entry.export", agents[0].session),
				otlpwire.Attr("cc.entry.order", positions[id]))
		}
	}
	return nil
}

type graph struct {
	mode                  ContentMode
	agent, session, trace string
	items                 otelitem.Store
	spans                 []*otlpwire.Span
	chats                 []chatSpan
	// Inline histories can repeat large tool results. Project one span at a
	// time during the ordered write instead of retaining every AnyValue tree.
	inline   map[*otlpwire.Span]modelCall
	idCounts map[string]int
}

type chatSpan struct {
	session string
	span    *otlpwire.Span
	order   uint64
}

func traceID(session string) string {
	sum := sha256.Sum256([]byte(session))
	return hex.EncodeToString(sum[:16])
}

func spanID(session, agent, entry, kind string, occurrence int) string {
	// Frame the components so a separator inside an ID cannot change its meaning.
	parts := []string{session, agent, entry, kind}
	if occurrence != 0 {
		parts = append(parts, strconv.Itoa(occurrence))
	}
	b, _ := json.Marshal(parts)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

func (g *graph) add(entryID, kind, name, parent string, start, end time.Time) *otlpwire.Span {
	id := spanID(g.session, g.agent, entryID, kind, 0)
	if g.idCounts == nil {
		g.idCounts = make(map[string]int)
	}
	n := g.idCounts[id]
	g.idCounts[id]++
	if n > 0 {
		id = spanID(g.session, g.agent, entryID, kind, n)
	}
	s := &otlpwire.Span{
		TraceID: g.trace, SpanID: id, ParentSpanID: parent,
		Name: name, Kind: 1, StartTimeUnixNano: nanos(start), EndTimeUnixNano: nanos(end),
		Attributes: []otlpwire.KeyValue{otlpwire.Attr("gen_ai.conversation.id", g.session)},
	}
	s.EndTimeUnixNano = max(s.StartTimeUnixNano, s.EndTimeUnixNano)
	g.spans = append(g.spans, s)
	return s
}

func nanos(t time.Time) uint64 {
	if t.IsZero() || t.UnixNano() < 0 {
		return 0
	}
	return uint64(t.UnixNano())
}

func entryID(entries []cc.Entry, i int) string {
	if i >= 0 && i < len(entries) {
		if id := entries[i].UUID; id != "" {
			return id
		}
	}
	return "entry#" + strconv.Itoa(i)
}

func (g *graph) build(a *agent, harness string) error {
	g.agent, g.session, g.trace = a.id, a.session, traceID(a.session)
	calls, err := extractCalls(a.entries, harness, a.raw)
	if err != nil {
		return err
	}
	// Concurrent requests can finish in the opposite order from their sends.
	slices.SortStableFunc(calls, func(a, b modelCall) int { return cmp.Compare(a.RequestEntry, b.RequestEntry) })
	active := activeEntries(a.entries)
	var start, end time.Time
	for i, e := range a.entries {
		if active[i] && !e.Timestamp.IsZero() {
			if start.IsZero() || e.Timestamp.Before(start) {
				start = e.Timestamp
			}
			if e.Timestamp.After(end) {
				end = e.Timestamp
			}
		}
	}
	root := g.add("", "agent", "invoke_agent "+a.name, "", start, end)
	a.root = root
	root.Attributes = append(root.Attributes, otlpwire.Attr("gen_ai.operation.name", "invoke_agent"), otlpwire.Attr("gen_ai.agent.name", a.name))
	if a.id != "" {
		root.Attributes = append(root.Attributes, otlpwire.Attr("cc.agent.id", a.id))
	}
	g.agentMetadata(root, a.entries, active)

	turns := make(map[int]*otlpwire.Span)
	owners := make(map[int]string)
	var order uint64
	for _, call := range calls {
		turn := turns[call.Turn]
		if turn == nil {
			turn = g.add(entryID(a.entries, call.Turn), "turn", "turn", root.SpanID, call.Start, call.End)
			turns[call.Turn] = turn
		}
		s, err := g.chat(a.entries, call, turn.SpanID)
		if err != nil {
			return err
		}
		order = max(order, s.StartTimeUnixNano)
		g.chats = append(g.chats, chatSpan{a.session, s, order})
		turn.StartTimeUnixNano = min(turn.StartTimeUnixNano, s.StartTimeUnixNano)
		turn.EndTimeUnixNano = max(turn.EndTimeUnixNano, s.EndTimeUnixNano)
		for _, i := range call.Entries {
			owners[i] = s.SpanID
		}
		owners[call.First] = s.SpanID
	}
	// The active transcript may end with an unanswered prompt or contain a
	// message an edit removed before the next request. Retain those items
	// without adding them to a model input. Grouped assistant replies were
	// already interned as a single output (one entry per streamed block).
	if g.mode == Linked {
		for i, e := range a.entries {
			if !active[i] || e.Message == nil || (e.Type != "user" && e.Type != "assistant") || owners[i] != "" {
				continue
			}
			msg, err := roleContent(e.Message.Role, e.Message.Content)
			if err != nil {
				return fmt.Errorf("transcript message %d: %w", i, err)
			}
			if _, err := g.items.Intern([]json.RawMessage{msg}); err != nil {
				return fmt.Errorf("transcript message %d: %w", i, err)
			}
		}
	}
	var last string
	for i := range a.entries {
		if !active[i] {
			continue
		}
		if id := owners[i]; id != "" {
			last = id
		}
		owners[i] = last
	}
	a.tools, err = g.addTools(a.entries, owners, root.SpanID, calls)
	return err
}

func (g *graph) agentMetadata(root *otlpwire.Span, entries []cc.Entry, active []bool) {
	var cwd, branch, team, member, fork string
	var duration int
	for i, e := range entries {
		if !active[i] {
			continue
		}
		if cwd == "" {
			cwd = e.CWD
		}
		if branch == "" {
			branch = e.GitBranch
		}
		if team == "" {
			team = e.TeamName
		}
		if member == "" {
			member = e.AgentName
		}
		if fork == "" {
			fork = e.ForkedFromID
		}
		if e.Subtype == "turn_duration" {
			duration += e.DurationMs
		}
	}
	for _, pair := range [][2]string{{"cc.cwd", cwd}, {"cc.git.branch", branch}, {"cc.team.name", team}, {"cc.team.agent", member}, {"cc.forked_from", fork}} {
		if pair[1] != "" {
			root.Attributes = append(root.Attributes, otlpwire.Attr(pair[0], pair[1]))
		}
	}
	if duration != 0 {
		root.Attributes = append(root.Attributes, otlpwire.Attr("cc.turn.duration_ms", duration))
	}
	if fork != "" {
		root.Links = append(root.Links, otlpwire.Link{TraceID: traceID(fork), SpanID: spanID(fork, "", "", "agent", 0)})
	}
}

func (g *graph) chat(entries []cc.Entry, c modelCall, parent string) (*otlpwire.Span, error) {
	name := "chat"
	if c.Model != "" {
		name += " " + c.Model
	}
	s := g.add(entryID(entries, c.First), "chat", name, parent, c.Start, c.End)
	s.Kind = 3 // SPAN_KIND_CLIENT.
	attr := func(k string, v any) { s.Attributes = append(s.Attributes, otlpwire.Attr(k, v)) }
	attr("gen_ai.operation.name", "chat")
	provider := ccusage.Vendor(c.Model)
	if provider == "" {
		provider = "unknown"
	}
	attr("gen_ai.provider.name", provider)
	if c.Model != "" {
		attr("gen_ai.request.model", c.Model)
		attr("gen_ai.response.model", c.Model)
	}
	if c.ResponseID != "" {
		attr("gen_ai.response.id", c.ResponseID)
	}
	if c.StopReason != "" {
		attr("cc.stop_reason", c.StopReason)
		attr("gen_ai.response.finish_reasons", []string{otelitem.FinishReason(c.StopReason)})
	}
	if u := c.Usage; u != nil {
		attr("cc.usage.input_inclusive", true)
		attr("gen_ai.usage.input_tokens", u.Context())
		attr("gen_ai.usage.cache_read.input_tokens", u.CacheRead)
		attr("gen_ai.usage.cache_write.input_tokens", u.CacheCreate)
		attr("gen_ai.usage.output_tokens", u.Output)
		if u.OutputEstimated {
			attr("cc.usage.output_estimated", true)
		}
	}
	e := entries[c.First]
	if e.PermissionMode != "" {
		attr("cc.permission_mode", e.PermissionMode)
	}
	if e.Message != nil && e.Message.Usage != nil {
		u := e.Message.Usage
		if u.ServiceTier != "" {
			attr("gen_ai.response.service_tier", u.ServiceTier)
		}
		if detail := u.CacheCreation; detail != nil {
			attr("cc.usage.cache_write_5m", detail.Ephemeral5mInputTokens)
			attr("cc.usage.cache_write_1h", detail.Ephemeral1hInputTokens)
		}
	}
	if c.Synthetic {
		attr("cc.synthetic", true)
	}
	if c.APIError {
		attr("error.type", "api_error")
		s.Status = &otlpwire.Status{Code: 2}
	}
	if c.Compacted {
		attr("gen_ai.conversation.compacted", true)
		if c.PreTokens != 0 {
			attr("cc.compaction.pre_tokens", c.PreTokens)
		}
	}
	source := "transcript"
	if c.Captured {
		source = "captured"
	}
	attr("cc.input.source", source)
	switch g.mode {
	case Inline:
		if g.inline == nil {
			g.inline = make(map[*otlpwire.Span]modelCall)
		}
		g.inline[s] = c
	case Linked:
		in, err := g.items.Intern(c.Input)
		if err != nil {
			return nil, fmt.Errorf("intern chat input: %w", err)
		}
		out, err := g.items.Intern(c.Output)
		if err != nil {
			return nil, fmt.Errorf("intern chat output: %w", err)
		}
		attr("cc.input.items", in)
		attr("cc.output.items", out)
	}
	return s, nil
}

func (g *graph) linkCalls() {
	// A sidecar's timestamps can interleave the parent's. Preserve transcript
	// order within an actor when reconstructed starts coincide or go backwards.
	slices.SortStableFunc(g.chats, func(a, b chatSpan) int {
		return cmp.Compare(a.order, b.order)
	})
	prev := make(map[string]*otlpwire.Span)
	next := make(map[string]int)
	for _, chat := range g.chats {
		s := chat.span
		s.Attributes = append(s.Attributes, otlpwire.Attr("cc.call.index", next[chat.session]))
		next[chat.session]++
		if p := prev[chat.session]; p != nil {
			s.Links = append(s.Links, otlpwire.Link{TraceID: p.TraceID, SpanID: p.SpanID})
		}
		prev[chat.session] = s
	}
}

// schemaURL is the schema_url in semconv-genai v0.1.0's model/manifest.yaml.
const schemaURL = "https://opentelemetry.io/schemas/semconv-genai-dev/0.1.0-dev"

func (g *graph) write(w io.Writer, harness, version string) error {
	slices.SortFunc(g.spans, func(a, b *otlpwire.Span) int {
		if order := cmp.Compare(a.StartTimeUnixNano, b.StartTimeUnixNano); order != 0 {
			return order
		}
		return cmp.Compare(a.SpanID, b.SpanID)
	})
	r := otlpwire.Resource{Attributes: []otlpwire.KeyValue{otlpwire.Attr("service.name", harness), otlpwire.Attr("cc.timing", "reconstructed"), otlpwire.Attr("cc.content.mode", string(g.mode))}}
	if g.mode == Linked {
		r.Attributes = append(r.Attributes, otlpwire.Attr("cc.entry.version", 1))
	}
	if version != "" {
		r.Attributes = append(r.Attributes, otlpwire.Attr("service.version", version))
	}
	scope := otlpwire.ScopeSpans{Scope: otlpwire.Scope{Name: "github.com/tmc/cc/ccotel"}, SchemaURL: schemaURL}
	row := otlpwire.ResourceSpans{Resource: r, ScopeSpans: []otlpwire.ScopeSpans{scope}, SchemaURL: schemaURL}
	enc := json.NewEncoder(w)
	for _, s := range g.spans {
		span := *s
		if c, ok := g.inline[s]; ok {
			in, err := otelitem.GenAIMessages(c.Input, "", c.Summary)
			if err != nil {
				return fmt.Errorf("project chat input: %w", err)
			}
			out, err := otelitem.GenAIMessages(c.Output, c.StopReason, "")
			if err != nil {
				return fmt.Errorf("project chat output: %w", err)
			}
			span.Attributes = append(s.Attributes[:len(s.Attributes):len(s.Attributes)],
				otlpwire.Attr("gen_ai.input.messages", in),
				otlpwire.Attr("gen_ai.output.messages", out))
		}
		row.ScopeSpans[0].Spans = []otlpwire.Span{span}
		if err := enc.Encode(row); err != nil {
			return fmt.Errorf("write spans: %w", err)
		}
	}
	return nil
}
