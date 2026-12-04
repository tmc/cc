package otelread_test

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/tmc/cc/ccotel"
	"github.com/tmc/cc/ccusage"
	"github.com/tmc/cc/internal/otelread"
	"github.com/tmc/cc/internal/otlpwire"
)

// Each fixture is a synthetic foreign producer's OTLP request. Compare the
// complete entry stream so a lost part or a replayed message changes the file.
func TestGenAIGolden(t *testing.T) {
	for _, name := range []string{"conversation", "exclusive", "sidechain"} {
		t.Run(name, func(t *testing.T) {
			base := filepath.Join("testdata", name)
			data, err := os.ReadFile(base + ".otlp.json")
			if err != nil {
				t.Fatal(err)
			}
			var d otelread.Decoder
			if _, err := d.Add(bytes.NewReader(data)); err != nil {
				t.Fatal(err)
			}
			sessions, err := d.Sessions()
			if err != nil {
				t.Fatal(err)
			}
			if len(sessions) != 1 {
				t.Fatalf("got %d sessions, want 1", len(sessions))
			}
			var got bytes.Buffer
			enc := json.NewEncoder(&got)
			for _, e := range sessions[0].Entries {
				if err := enc.Encode(e); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(base + ".golden.jsonl")
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got.Bytes(), want) {
				t.Errorf("imported entries:\n%s\nwant:\n%s", got.Bytes(), want)
			}
		})
	}
}

func TestTokenSum(t *testing.T) {
	attr := otlpwire.Attr
	read := attr("gen_ai.usage.cache_read.input_tokens", 17)
	write := attr("gen_ai.usage.cache_write.input_tokens", 9)
	legacy := attr("gen_ai.usage.cache_creation.input_tokens", 9)
	seshi := []otlpwire.KeyValue{attr("seshi.schema", "synthetic")}
	inclusive := attr("cc.usage.input_inclusive", true)
	exclusive := attr("cc.usage.input_inclusive", false)
	for _, tt := range []struct {
		name                string
		input               int
		resource, attrs     []otlpwire.KeyValue
		uncached, cw, total int
		wantErr             string
	}{
		{name: "inclusive", input: 100, attrs: []otlpwire.KeyValue{read, write}, uncached: 74, cw: 9, total: 107},
		{name: "legacy", input: 100, attrs: []otlpwire.KeyValue{read, legacy}, uncached: 74, cw: 9, total: 107},
		{name: "both spellings", input: 100, attrs: []otlpwire.KeyValue{read, write, legacy}, uncached: 74, cw: 9, total: 107},
		{name: "conflicting aliases", input: 100, attrs: []otlpwire.KeyValue{read, attr("gen_ai.usage.cache_write.input_tokens", 0), legacy}, wantErr: "cc.usage.inconsistent"},
		{name: "exclusive producer", input: 100, resource: seshi, attrs: []otlpwire.KeyValue{read, write}, uncached: 100, cw: 9, total: 133},
		{name: "explicit exclusive", input: 100, attrs: []otlpwire.KeyValue{read, write, exclusive}, uncached: 100, cw: 9, total: 133},
		{name: "explicit inclusive", input: 100, resource: seshi, attrs: []otlpwire.KeyValue{read, write, inclusive}, uncached: 74, cw: 9, total: 107},
		{name: "all cached", input: 26, attrs: []otlpwire.KeyValue{read, write}, cw: 9, total: 33},
		{name: "inconsistent inclusive input", input: 25, attrs: []otlpwire.KeyValue{read, write}, wantErr: "cc.usage.inconsistent"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			attrs := []otlpwire.KeyValue{
				attr("gen_ai.operation.name", "chat"),
				attr("gen_ai.provider.name", "synthetic"),
				attr("gen_ai.request.model", "meter"),
				attr("gen_ai.usage.input_tokens", tt.input),
				attr("gen_ai.usage.output_tokens", 7),
			}
			span := otlpwire.Span{
				TraceID:    "10000000000000000000000000000001",
				SpanID:     "2000000000000001",
				Name:       "chat meter",
				Kind:       3,
				Attributes: append(attrs, tt.attrs...),
			}
			rs := otlpwire.ResourceSpans{
				Resource:   otlpwire.Resource{Attributes: tt.resource},
				ScopeSpans: []otlpwire.ScopeSpans{{Spans: []otlpwire.Span{span}}},
			}
			data, err := json.Marshal(otlpwire.Request{ResourceSpans: []otlpwire.ResourceSpans{rs}})
			if err != nil {
				t.Fatal(err)
			}
			var d otelread.Decoder
			_, err = d.Add(bytes.NewReader(data))
			var sessions []otelread.Session
			if err == nil {
				sessions, err = d.Sessions()
			}
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("got error %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(sessions) != 1 {
				t.Fatalf("got %d sessions, want 1", len(sessions))
			}
			usage := ccusage.FromEntries("otlp", sessions[0].Entries)
			if len(usage) != 1 {
				t.Fatalf("got %d usage records, want 1", len(usage))
			}
			r := usage[0]
			if r.Input != tt.uncached || r.CacheRead != 17 || r.CacheCreate != tt.cw || r.Output != 7 || r.Total() != tt.total {
				t.Errorf("uncached/read/write/output = %d/%d/%d/%d, total %d; want %d/17/%d/7, total %d",
					r.Input, r.CacheRead, r.CacheCreate, r.Output, r.Total(), tt.uncached, tt.cw, tt.total)
			}
		})
	}
}

// Content-free exports still identify model requests, tool calls and agents.
// Totals here are derived from the synthetic transcripts, including the
// Codex and Gemini providers whose native input counts already include cache.
func TestNoContentProjection(t *testing.T) {
	base, err := filepath.Abs(filepath.Join("..", "..", "ccotel", "testdata"))
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODEX_HOME", filepath.Join(base, "codex"))
	t.Setenv("GEMINI_HOME", t.TempDir())
	type request struct {
		id                         string
		input, read, write, output int
		sidechain                  bool
	}
	for _, tt := range []struct {
		path, model string
		tools       int
		requests    []request
	}{
		{"plain.jsonl", "claude-fixture", 0, []request{{"plain-reply", 5, 3, 2, 4, false}}},
		{"snapshots.jsonl", "claude-fixture", 1, []request{{"m1", 5, 3, 2, 4, false}, {"m2", 5, 3, 2, 6, false}, {"m3", 5, 3, 2, 4, false}, {"m4", 5, 3, 2, 4, false}}},
		{"edge.jsonl", "claude-test", 2, []request{{"msg-repl", 5, 1, 2, 3, false}}},
		{"team.jsonl", "claude-test", 1, []request{{"msg-delegate", 5, 1, 2, 3, false}, {"msg-child", 5, 1, 2, 3, true}, {"msg-finish", 5, 1, 2, 3, false}}},
		{"codex/sessions/rollout-sample.jsonl", "gpt-5", 0, []request{{"", 12, 27, 12, 7, false}}},
		{"gemini/chats/session-sample.json", "gemini-2.5-pro", 1, []request{{"g-read", 28, 32, 0, 9, false}, {"g-finish", 25, 44, 0, 4, false}}},
	} {
		t.Run(tt.path, func(t *testing.T) {
			var spans bytes.Buffer
			if err := ccotel.ExportFile(t.Context(), filepath.Join(base, tt.path), ccotel.None, &spans, nil); err != nil {
				t.Fatal(err)
			}
			var d otelread.Decoder
			if _, err := d.Add(&spans); err != nil {
				t.Fatal(err)
			}
			sessions, err := d.Sessions()
			if err != nil {
				t.Fatal(err)
			}
			if len(sessions) != 1 {
				t.Fatalf("got %d sessions, want 1", len(sessions))
			}
			entries := sessions[0].Entries
			var got []request
			for _, r := range ccusage.FromEntries("otlp", entries) {
				if r.Model != tt.model {
					t.Errorf("request %q model = %q, want %q", r.RequestID, r.Model, tt.model)
				}
				got = append(got, request{r.RequestID, r.Input, r.CacheRead, r.CacheCreate, r.Output, r.IsSidechain})
			}
			if !slices.Equal(got, tt.requests) {
				t.Errorf("requests = %+v, want %+v", got, tt.requests)
			}
			calls := 0
			for _, e := range entries {
				if e.Message == nil {
					continue
				}
				for _, b := range e.Message.ContentBlocks() {
					switch b.Type {
					case "tool_use":
						calls++
						if b.Name == "" || b.ID == "" || len(b.Input) != 0 {
							t.Errorf("unexpected tool metadata: %+v", b)
						}
					case "tool_result":
						if b.ToolUseID == "" || b.Content != "" || len(b.ContentRaw) != 0 {
							t.Errorf("unexpected result metadata: %+v", b)
						}
					default:
						t.Errorf("content-free export produced %q block", b.Type)
					}
				}
			}
			if calls != tt.tools {
				t.Errorf("tool calls = %d, want %d", calls, tt.tools)
			}
		})
	}
}
