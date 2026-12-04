package service

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/tmc/cc/cass"
	"github.com/tmc/cc/cass/store"
	"github.com/tmc/cc/internal/otlpwire"
)

const otlpSessionID = "59d92a32-0000-4000-8000-000000000001"

// writeOTLPSpool writes two Collector file-exporter batches for one conversation.
// Neither batch contains a prompt, response, tool arguments, or tool result.
func writeOTLPSpool(t *testing.T, dir string) {
	t.Helper()
	f, err := os.Create(filepath.Join(dir, "traces.json"))
	if err != nil {
		t.Fatal(err)
	}
	span := otlpwire.Span{
		TraceID: "11111111111111111111111111111111", SpanID: "2222222222222222",
		StartTimeUnixNano: 1735689600000000000, EndTimeUnixNano: 1735689601000000000,
		Name: "chat fixture-model", Kind: 3,
		Attributes: []otlpwire.KeyValue{
			otlpwire.Attr("gen_ai.conversation.id", otlpSessionID),
			otlpwire.Attr("gen_ai.operation.name", "chat"),
			otlpwire.Attr("gen_ai.provider.name", "fixture"),
			otlpwire.Attr("gen_ai.request.model", "fixture-model"),
			otlpwire.Attr("gen_ai.response.id", "fixture-request"),
			otlpwire.Attr("gen_ai.usage.input_tokens", 21),
			otlpwire.Attr("gen_ai.usage.cache_read.input_tokens", 5),
			otlpwire.Attr("gen_ai.usage.cache_write.input_tokens", 3),
			otlpwire.Attr("gen_ai.usage.output_tokens", 7),
		},
	}
	tool := otlpwire.Span{
		TraceID: span.TraceID, SpanID: "3333333333333333", ParentSpanID: span.SpanID,
		StartTimeUnixNano: span.EndTimeUnixNano, EndTimeUnixNano: 1735689602000000000,
		Name: "execute_tool fixture_tool", Kind: 1,
		Attributes: []otlpwire.KeyValue{
			otlpwire.Attr("gen_ai.conversation.id", otlpSessionID),
			otlpwire.Attr("gen_ai.operation.name", "execute_tool"),
			otlpwire.Attr("gen_ai.tool.name", "fixture_tool"),
			otlpwire.Attr("gen_ai.tool.call.id", "fixture-call"),
		},
	}
	enc := json.NewEncoder(f)
	for _, s := range []otlpwire.Span{span, tool} {
		req := otlpwire.Request{ResourceSpans: []otlpwire.ResourceSpans{{
			ScopeSpans: []otlpwire.ScopeSpans{{Spans: []otlpwire.Span{s}}},
		}}}
		if err := enc.Encode(req); err != nil {
			f.Close()
			t.Fatal(err)
		}
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestIndexOTLPSpool(t *testing.T) {
	home, spool := t.TempDir(), t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "cache"))
	t.Setenv("CASS_OTLP_DIR", spool)
	writeOTLPSpool(t, spool)

	// Run the registered spool collector without detecting any other local sources.
	var registered cass.Collector
	for _, c := range defaultCollectors() {
		if c.Name() == "otlp" {
			registered = c
		}
	}
	if registered == nil {
		t.Fatal("OTLP collector is missing from service defaults")
	}
	svc, err := New(Config{
		DBPath: filepath.Join(home, "index.db"), Collectors: []cass.Collector{registered},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	for range 2 {
		if _, err := svc.Index(t.Context(), true); err != nil {
			t.Fatal(err)
		}
		id := checkOTLPIndex(t, svc, "otlp", 13, 5, 3, 7)
		hit, err := svc.Session(t.Context(), id)
		if err != nil || hit.ToolCalls != 1 || hit.ToolBreakdown["fixture_tool"] != 1 {
			t.Fatalf("Session = %+v, %v; want one fixture_tool call", hit, err)
		}
	}
}

// checkOTLPIndex checks both usage_events and the hourly rollup. A
// non-hour-aligned lower bound forces the query to read individual events.
func checkOTLPIndex(t *testing.T, svc *Service, agent string, input, read, write, output int) string {
	t.Helper()
	stats, err := svc.Stats(t.Context())
	if err != nil || stats["session_count"] != 1 {
		t.Fatalf("Stats = %v, %v; want one session", stats, err)
	}
	var id string
	for _, f := range []store.UsageFilter{{}, {After: time.Unix(1, 0)}} {
		rows, err := svc.UsageBySession(t.Context(), f)
		if err != nil || len(rows) != 1 {
			t.Fatalf("UsageBySession(%+v) = %+v, %v; want one session", f, rows, err)
		}
		r := rows[0]
		if r.Agent != agent || r.Requests != 1 || r.Input != input || r.CacheRead != read || r.CacheCreate != write || r.Output != output {
			t.Fatalf("UsageBySession(%+v) = %+v; want one %s request with %d/%d/%d/%d tokens", f, r, agent, input, read, write, output)
		}
		if id != "" && id != r.SessionID {
			t.Fatalf("rollup session %q differs from usage event session %q", id, r.SessionID)
		}
		id = r.SessionID
	}
	return id
}

func TestIndexOTLPWithNativeTranscript(t *testing.T) {
	for _, first := range []string{"native", "telemetry"} {
		t.Run(first+" first", func(t *testing.T) {
			home, spool, native := t.TempDir(), t.TempDir(), t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "cache"))
			t.Setenv("CASS_OTLP_DIR", spool)
			writeOTLPSpool(t, spool)
			// Neither the filename nor the path-derived cass ID is the conversation ID.
			data := `{"type":"assistant","uuid":"native-message","sessionId":"` + otlpSessionID + `","timestamp":"2025-01-01T00:00:01Z","message":{"id":"fixture-request","model":"fixture-model","role":"assistant","content":[{"type":"text","text":"native fixture reply"}],"usage":{"input_tokens":11,"output_tokens":6}}}
`
			if err := os.WriteFile(filepath.Join(native, "renamed.jsonl"), []byte(data), 0600); err != nil {
				t.Fatal(err)
			}

			// Open the index afresh for each source, as separate cass invocations do.
			paths := []string{native, spool, spool}
			if first == "telemetry" {
				paths = []string{spool, native, spool}
			}
			cfg := Config{DBPath: filepath.Join(home, "index.db")}
			for i, path := range paths {
				svc, err := New(cfg)
				if err != nil {
					t.Fatal(err)
				}
				var n int
				if i == 2 {
					n, err = svc.IndexPaths(t.Context(), []string{filepath.Join(spool, "traces.json")})
				} else {
					n, err = svc.IndexRoots(t.Context(), []string{path})
				}
				want := 1
				if path == spool && i > 0 {
					want = 0 // Already covered by the native transcript.
				}
				if err != nil || n != want {
					svc.Close()
					t.Fatalf("scan %d indexed %d, %v; want %d", i+1, n, err, want)
				}
				if i == 0 && first == "telemetry" {
					checkOTLPIndex(t, svc, "otlp", 13, 5, 3, 7)
				} else {
					checkOTLPIndex(t, svc, "claude-code", 11, 0, 0, 6)
				}
				if err := svc.Close(); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}
