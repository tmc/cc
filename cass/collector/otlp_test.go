package collector_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tmc/cc/cass"
	"github.com/tmc/cc/cass/collector"
	"github.com/tmc/cc/internal/otlpwire"
)

// The base fixture has no prompts, completions, or tool arguments.
func otlpTestSpan(id int, start time.Time, op string) otlpwire.Span {
	attr := otlpwire.Attr
	span := otlpwire.Span{
		TraceID: "11111111111111111111111111111111", SpanID: fmt.Sprintf("%016x", id),
		StartTimeUnixNano: uint64(start.UnixNano()), EndTimeUnixNano: uint64(start.Add(time.Second).UnixNano()),
		Attributes: []otlpwire.KeyValue{
			attr("gen_ai.conversation.id", "synthetic-spool"),
			attr("gen_ai.operation.name", op),
			attr("gen_ai.provider.name", "synthetic"),
		},
	}
	switch op {
	case "chat":
		span.Name, span.Kind = "chat example-model", 3
		span.Attributes = append(span.Attributes,
			attr("gen_ai.request.model", "example-model"), attr("gen_ai.response.id", fmt.Sprintf("response-%d", id)),
			attr("gen_ai.usage.input_tokens", 21), attr("gen_ai.usage.output_tokens", 6),
			attr("gen_ai.usage.cache_read.input_tokens", 5))
	case "execute_tool":
		span.Name, span.Kind = "execute_tool lookup", 1
		span.Attributes = append(span.Attributes, attr("gen_ai.tool.name", "lookup"), attr("gen_ai.tool.call.id", "synthetic-call"))
	}
	return span
}

// The Collector file exporter writes one request per line and permits arbitrary
// filenames. Each span here stands in for a separately flushed batch.
func writeOTLPBatches(path string, spans ...otlpwire.Span) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(f)
	for _, span := range spans {
		rs := otlpwire.ResourceSpans{ScopeSpans: []otlpwire.ScopeSpans{{Spans: []otlpwire.Span{span}}}}
		if err := enc.Encode(otlpwire.Request{ResourceSpans: []otlpwire.ResourceSpans{rs}}); err != nil {
			f.Close()
			return err
		}
	}
	return f.Close()
}

func scanOTLPTest(t *testing.T, root string, cfg cass.ScanConfig) []cass.Session {
	t.Helper()
	out := make(chan cass.Session)
	done := make(chan error, 1)
	c := &collector.OTLP{Root: root}
	go func() { done <- c.Scan(t.Context(), cfg, out) }()
	var got []cass.Session
	for s := range out {
		got = append(got, s)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	return got
}

func TestOTLPDetect(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CASS_OTLP_DIR", root)
	for _, tt := range []struct {
		name, root string
		found      bool
	}{
		{"environment", "", true},
		{"explicit missing directory", filepath.Join(root, "missing"), false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			c := &collector.OTLP{Root: tt.root}
			got, err := c.Detect(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if c.Name() != "otlp" || got.Agent != c.Name() || got.Found != tt.found {
				t.Errorf("Detect = %+v, Name = %q, want otlp and found=%t", got, c.Name(), tt.found)
			}
			if !tt.found && len(scanOTLPTest(t, tt.root, cass.ScanConfig{})) != 0 {
				t.Error("missing spool produced a session")
			}
		})
	}
}

func TestOTLPRotation(t *testing.T) {
	dir := t.TempDir()
	start := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	chat := otlpTestSpan(1, start, "chat")
	tool := otlpTestSpan(2, start.Add(time.Second), "execute_tool")
	if err := writeOTLPBatches(filepath.Join(dir, "spool-01.log"), chat); err != nil {
		t.Fatal(err)
	}
	// A retried request appears in both files, followed by another batch.
	if err := writeOTLPBatches(filepath.Join(dir, "spool-02.log"), chat, tool); err != nil {
		t.Fatal(err)
	}
	got := scanOTLPTest(t, dir, cass.ScanConfig{})
	if len(got) != 1 {
		t.Fatalf("got %d sessions, want 1", len(got))
	}
	s := got[0]
	if s.Agent != "otlp" || s.ID == "" || s.NativeID != "synthetic-spool" ||
		!strings.HasSuffix(s.SourcePath, "#synthetic-spool") || s.Metadata["claude_session"] != s.NativeID {
		t.Errorf("invalid session identity: %+v", s)
	}
	if !s.StartedAt.Equal(start) || !s.EndedAt.Equal(start.Add(2*time.Second)) {
		t.Errorf("interval = %s to %s, want two seconds from %s", s.StartedAt, s.EndedAt, start)
	}
	if len(s.Messages) != 0 || s.Metadata["content"] != "none" || s.Stats.ToolCalls != 1 || s.Stats.ToolBreakdown["lookup"] != 1 {
		t.Errorf("metadata-only session: got messages=%+v metadata=%v stats=%+v", s.Messages, s.Metadata, s.Stats)
	}
	if len(s.Usage) != 1 || s.Usage[0].Total() != 27 || s.Usage[0].RequestID != "response-1" ||
		s.Stats.InputTokens != 16 || s.Stats.CacheReads != 5 || s.Stats.OutputTokensSnapshot != 6 {
		t.Errorf("retried chat: got usage=%+v stats=%+v", s.Usage, s.Stats)
	}

	// A late span in another rotation must update the existing session,
	// including the original batches even if their mtime is before Since.
	since := time.Now().Add(-time.Hour)
	for _, file := range []string{"spool-01.log", "spool-02.log"} {
		if err := os.Chtimes(filepath.Join(dir, file), start, start); err != nil {
			t.Fatal(err)
		}
	}
	if err := writeOTLPBatches(filepath.Join(dir, "spool-03.log"), otlpTestSpan(3, start.Add(4*time.Second), "chat")); err != nil {
		t.Fatal(err)
	}
	next := scanOTLPTest(t, dir, cass.ScanConfig{Since: since})
	if len(next) != 1 || next[0].ID != s.ID || len(next[0].Usage) != 2 ||
		next[0].Stats.ToolCalls != 1 || next[0].Stats.InputTokens != 32 {
		t.Fatalf("late span scan = %+v, want same session including both requests and one tool", next)
	}
}

func TestOTLPLateChildInheritsConversation(t *testing.T) {
	dir := t.TempDir()
	start := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
	parent := otlpTestSpan(1, start, "invoke_agent")
	parent.Name, parent.Kind = "invoke_agent scout", 1
	parent.EndTimeUnixNano = uint64(start.Add(3 * time.Second).UnixNano())
	parent.Attributes = append(parent.Attributes, otlpwire.Attr("gen_ai.agent.name", "scout"))
	path := filepath.Join(dir, "parent.log")
	if err := writeOTLPBatches(path, parent); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(path, start, start); err != nil {
		t.Fatal(err)
	}

	child := otlpTestSpan(2, start.Add(time.Second), "chat")
	child.ParentSpanID = parent.SpanID
	child.Attributes = slices.DeleteFunc(child.Attributes, func(a otlpwire.KeyValue) bool {
		return a.Key == "gen_ai.conversation.id"
	})
	if err := writeOTLPBatches(filepath.Join(dir, "child.log"), child); err != nil {
		t.Fatal(err)
	}

	// Only the child's file was modified after Since, and it sorts before
	// the parent. Its session key is available only in the parent's batch.
	got := scanOTLPTest(t, dir, cass.ScanConfig{Since: time.Now().Add(-time.Hour)})
	if len(got) != 1 {
		t.Fatalf("got %d sessions, want 1", len(got))
	}
	s := got[0]
	if s.NativeID != "synthetic-spool" || s.Metadata["claude_session"] != s.NativeID ||
		filepath.Base(s.SourcePath) != "child.log#synthetic-spool" {
		t.Errorf("inherited session: got native ID %q, metadata %v, source %q", s.NativeID, s.Metadata, s.SourcePath)
	}
	if len(s.Usage) != 1 || s.Usage[0].RequestID != "response-2" || s.Usage[0].Total() != 27 {
		t.Errorf("late child usage = %+v; want one response-2 request with 27 tokens", s.Usage)
	}
}

func TestOTLPLateParentSupersedesFallback(t *testing.T) {
	for _, tt := range []struct {
		name      string
		otherChat bool
	}{
		{"child moves to parent", false},
		{"unparented chat keeps trace row", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			start := time.Date(2020, 1, 1, 0, 0, 0, 0, time.UTC)
			parent := otlpTestSpan(1, start, "invoke_agent")
			parent.Name, parent.Kind = "invoke_agent scout", 1
			parent.EndTimeUnixNano = uint64(start.Add(5 * time.Second).UnixNano())
			parent.Attributes = append(parent.Attributes, otlpwire.Attr("gen_ai.agent.name", "scout"))

			sparse := func(id int) otlpwire.Span {
				s := otlpTestSpan(id, start.Add(time.Duration(id)*time.Second), "chat")
				s.Attributes = slices.DeleteFunc(s.Attributes, func(a otlpwire.KeyValue) bool {
					return a.Key == "gen_ai.conversation.id"
				})
				return s
			}
			child := sparse(2)
			child.ParentSpanID = parent.SpanID
			children := []otlpwire.Span{child}
			if tt.otherChat {
				children = append(children, sparse(3))
			}
			file := filepath.Join(dir, "child.log")
			if err := writeOTLPBatches(file, children...); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(file, start, start); err != nil {
				t.Fatal(err)
			}
			first := scanOTLPTest(t, dir, cass.ScanConfig{})
			if len(first) != 1 || first[0].NativeID != "" || first[0].ID == "" ||
				!strings.HasSuffix(first[0].SourcePath, "#"+child.TraceID) {
				t.Fatalf("first scan = %+v, want one trace fallback row", first)
			}
			fallbackID := first[0].ID
			// Only the parent file changed. Both partitions of the original
			// trace must refresh if the unparented chat remains.

			if err := writeOTLPBatches(filepath.Join(dir, "parent.log"), parent); err != nil {
				t.Fatal(err)
			}
			next := scanOTLPTest(t, dir, cass.ScanConfig{Since: time.Now().Add(-time.Hour)})
			want := 1
			if tt.otherChat {
				want = 2
			}
			if len(next) != want {
				t.Fatalf("got %d sessions with late parent, want %d", len(next), want)
			}
			seenParent, seenFallback := false, false
			for _, s := range next {
				if len(s.Usage) != 1 {
					t.Errorf("session %s has %d requests after partition, want 1", s.ID, len(s.Usage))
				}
				supersedes, _ := s.Metadata["otlp_supersedes"].([]string)
				if s.NativeID == "synthetic-spool" && s.ID != fallbackID {
					seenParent = true
					if !tt.otherChat && !slices.Equal(supersedes, []string{fallbackID}) {
						t.Errorf("parent supersedes = %v, want [%s]", supersedes, fallbackID)
					}
				}
				if s.NativeID == "" && s.ID == fallbackID {
					seenFallback = true
				}
				if tt.otherChat && slices.Contains(supersedes, fallbackID) {
					t.Errorf("session %s supersedes still-active trace row %s", s.ID, fallbackID)
				}
			}
			if !seenParent || seenFallback != tt.otherChat {
				t.Errorf("saw parent=%t, fallback=%t, want true, %t", seenParent, seenFallback, tt.otherChat)
			}
		})
	}
}

func TestOTLPWideInterval(t *testing.T) {
	dir := t.TempDir()
	first := otlpTestSpan(1, time.Date(1980, 1, 1, 0, 0, 0, 0, time.UTC), "chat")
	last := otlpTestSpan(2, time.Date(2000, 1, 1, 0, 0, 0, 0, time.UTC), "chat")
	if err := writeOTLPBatches(filepath.Join(dir, "collector.log"), first, last); err != nil {
		t.Fatal(err)
	}
	got := scanOTLPTest(t, dir, cass.ScanConfig{})
	if len(got) != 1 || got[0].Stats.Sparkline != "█              █" {
		t.Fatalf("unexpected sparkline for long session: %+v", got)
	}
}

func TestOTLPContent(t *testing.T) {
	dir := t.TempDir()
	span := otlpTestSpan(1, time.Unix(123, 0), "chat")
	span.Attributes = append(span.Attributes, otlpwire.Attr("gen_ai.output.messages", []any{
		map[string]any{"role": "assistant", "parts": []any{map[string]any{"type": "text", "content": "synthetic answer"}}},
	}))
	if err := writeOTLPBatches(filepath.Join(dir, "collector.log"), span); err != nil {
		t.Fatal(err)
	}
	got := scanOTLPTest(t, dir, cass.ScanConfig{})
	if len(got) != 1 || len(got[0].Messages) != 1 || got[0].Metadata["content"] == "none" {
		t.Fatalf("got %+v, want one session with one searchable message", got)
	}
	m := got[0].Messages[0]
	if m.Role != "assistant" || m.Content != "synthetic answer" {
		t.Errorf("got %+v, want synthetic assistant message", m)
	}
}

func TestOTLPQuiet(t *testing.T) {
	now := time.Now().UTC()
	for _, tt := range []struct {
		name       string
		age, since time.Duration
		want       int
	}{
		{"active", 9 * time.Minute, time.Hour, 0},
		{"became quiet since last scan", 11 * time.Minute, 3 * time.Minute, 1},
		{"already quiet at last scan", 15 * time.Minute, 3 * time.Minute, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "collector.log")
			end := now.Add(-tt.age)
			if err := writeOTLPBatches(path, otlpTestSpan(1, end.Add(-time.Second), "chat")); err != nil {
				t.Fatal(err)
			}
			if err := os.Chtimes(path, end, end); err != nil {
				t.Fatal(err)
			}
			got := scanOTLPTest(t, dir, cass.ScanConfig{Since: now.Add(-tt.since)})
			if len(got) != tt.want {
				t.Errorf("got %d sessions, want %d", len(got), tt.want)
			}
		})
	}
}

func TestOTLPScanError(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "collector.log")
	if err := os.WriteFile(path, []byte("{broken\n"), 0600); err != nil {
		t.Fatal(err)
	}
	c := &collector.OTLP{Root: root}
	if err := c.Scan(t.Context(), cass.ScanConfig{}, make(chan cass.Session, 1)); err == nil || !strings.Contains(err.Error(), filepath.Base(path)) {
		t.Errorf("invalid batch: got %v, want error naming the source file", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := c.Scan(ctx, cass.ScanConfig{}, make(chan cass.Session, 1)); !errors.Is(err, context.Canceled) {
		t.Errorf("canceled scan = %v, want context.Canceled", err)
	}
}

func ExampleOTLP_Name() {
	var c collector.OTLP
	fmt.Println(c.Name())
	// Output: otlp
}

func ExampleOTLP_SpoolDir() {
	c := &collector.OTLP{Root: filepath.Join("telemetry", "spool")}
	dir, err := c.SpoolDir()
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(filepath.IsAbs(dir), filepath.Base(dir))
	// Output: true spool
}

func ExampleOTLP_Detect() {
	root, err := os.MkdirTemp("", "otlp-spool-")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(root)
	c := &collector.OTLP{Root: root}
	result, err := c.Detect(context.Background())
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(result.Agent, result.Found)
	// Output: otlp true
}

func ExampleOTLP_Scan() {
	root, err := os.MkdirTemp("", "otlp-spool-")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(root)
	// Write one synthetic request to the spool.
	span := otlpTestSpan(1, time.Unix(123, 0), "chat")
	if err := writeOTLPBatches(filepath.Join(root, "collector.log"), span); err != nil {
		log.Fatal(err)
	}
	c := &collector.OTLP{Root: root}
	sessions := make(chan cass.Session)
	done := make(chan error, 1)
	go func() { done <- c.Scan(context.Background(), cass.ScanConfig{}, sessions) }()
	for s := range sessions {
		fmt.Println(s.NativeID, s.Stats.InputTokens, s.Stats.OutputTokensSnapshot)
	}
	if err := <-done; err != nil {
		log.Fatal(err)
	}
	// Output: synthetic-spool 16 6
}
