package cc

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// tokenCount renders one Codex token_count event: the tokens of the request
// that just finished, beside the session-to-date running total that lets a
// re-sent event be told from a new request.
func tokenCount(ts string, in, cached, out, totalIn, totalCached, totalOut int) string {
	return fmt.Sprintf(`{"timestamp":%q,"type":"event_msg","payload":{"type":"token_count","info":{`+
		`"last_token_usage":{"input_tokens":%d,"cached_input_tokens":%d,"cache_write_input_tokens":0,"output_tokens":%d,"total_tokens":%d},`+
		`"total_token_usage":{"input_tokens":%d,"cached_input_tokens":%d,"cache_write_input_tokens":0,"output_tokens":%d,"total_tokens":%d}}}}`,
		ts, in, cached, out, in+out, totalIn, totalCached, totalOut, totalIn+totalOut)
}

const codexAssistant = `{"timestamp":"2026-02-25T10:00:00Z","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"hi"}]}}`

// usageOf returns the usage on the single assistant entry in entries.
func usageOf(t *testing.T, entries []Entry) *Usage {
	t.Helper()
	var found *Usage
	n := 0
	for _, e := range entries {
		if e.Message != nil && e.Message.Role == "assistant" {
			n++
			found = e.Message.Usage
		}
	}
	if n != 1 {
		t.Fatalf("got %d assistant entries, want 1", n)
	}
	if found == nil {
		t.Fatal("assistant entry carries no usage")
	}
	return found
}

// readBoth reads jsonl through both paths cc offers — the streaming Reader and
// ReadFile's whole-file read — and returns their entries. The two used to
// disagree about which of several token_count events won; they must now agree.
func readBoth(t *testing.T, jsonl string) (streamed, whole []Entry) {
	t.Helper()
	r := NewReader(context.Background(), strings.NewReader(jsonl))
	for r.Next() {
		streamed = append(streamed, r.Entry())
	}
	if err := r.Err(); err != nil {
		t.Fatalf("Reader error: %v", err)
	}

	path := filepath.Join(t.TempDir(), "rollout.jsonl")
	if err := os.WriteFile(path, []byte(jsonl), 0o600); err != nil {
		t.Fatal(err)
	}
	whole, err := ReadFile(context.Background(), path)
	if err != nil {
		t.Fatalf("ReadFile error: %v", err)
	}
	return streamed, whole
}

// TestCodexTokenCountSums checks that several token_count events arriving
// between two assistant entries all land on the preceding one. Keeping only the
// first or only the last, which the two reader paths used to do respectively,
// drops tokens.
func TestCodexTokenCountSums(t *testing.T) {
	jsonl := codexAssistant + "\n" +
		tokenCount("2026-02-25T10:00:01Z", 100, 40, 10, 100, 40, 10) + "\n" +
		tokenCount("2026-02-25T10:00:02Z", 200, 60, 20, 300, 100, 30) + "\n"

	streamed, whole := readBoth(t, jsonl)
	for _, tc := range []struct {
		name    string
		entries []Entry
	}{{"streaming", streamed}, {"whole file", whole}} {
		t.Run(tc.name, func(t *testing.T) {
			u := usageOf(t, tc.entries)
			if u.InputTokens != 300 || u.CacheReadInputTokens != 100 || u.OutputTokens != 30 {
				t.Errorf("usage = in %d, read %d, out %d; want 300, 100, 30",
					u.InputTokens, u.CacheReadInputTokens, u.OutputTokens)
			}
		})
	}
}

// TestCodexTokenCountRepeatIgnored checks that an event whose running total has
// not moved is not counted again. Codex re-sends the last counter when only its
// rate-limit block changed, and summing that would double one request.
func TestCodexTokenCountRepeatIgnored(t *testing.T) {
	jsonl := codexAssistant + "\n" +
		tokenCount("2026-02-25T10:00:01Z", 100, 40, 10, 100, 40, 10) + "\n" +
		tokenCount("2026-02-25T10:00:02Z", 100, 40, 10, 100, 40, 10) + "\n"

	streamed, whole := readBoth(t, jsonl)
	for _, tc := range []struct {
		name    string
		entries []Entry
	}{{"streaming", streamed}, {"whole file", whole}} {
		t.Run(tc.name, func(t *testing.T) {
			u := usageOf(t, tc.entries)
			if u.InputTokens != 100 || u.OutputTokens != 10 {
				t.Errorf("usage = in %d, out %d; want 100, 10 (the repeat must not count)",
					u.InputTokens, u.OutputTokens)
			}
		})
	}
}

// TestCodexTokenCountAcrossEntries checks that events are attributed to the
// most recent assistant entry even with other entries in between, and that a
// second assistant entry starts a fresh attribution.
func TestCodexTokenCountAcrossEntries(t *testing.T) {
	const userTurn = `{"timestamp":"2026-02-25T10:00:03Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"next"}]}}`
	const secondAssistant = `{"timestamp":"2026-02-25T10:00:04Z","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"again"}]}}`

	jsonl := codexAssistant + "\n" +
		tokenCount("2026-02-25T10:00:01Z", 100, 40, 10, 100, 40, 10) + "\n" +
		userTurn + "\n" +
		secondAssistant + "\n" +
		tokenCount("2026-02-25T10:00:05Z", 200, 60, 20, 300, 100, 30) + "\n"

	streamed, whole := readBoth(t, jsonl)
	for _, tc := range []struct {
		name    string
		entries []Entry
	}{{"streaming", streamed}, {"whole file", whole}} {
		t.Run(tc.name, func(t *testing.T) {
			var got []*Usage
			for _, e := range tc.entries {
				if e.Message != nil && e.Message.Role == "assistant" {
					got = append(got, e.Message.Usage)
				}
			}
			if len(got) != 2 {
				t.Fatalf("got %d assistant entries, want 2", len(got))
			}
			if got[0] == nil || got[0].InputTokens != 100 || got[0].OutputTokens != 10 {
				t.Errorf("first assistant usage = %+v, want in 100, out 10", got[0])
			}
			if got[1] == nil || got[1].InputTokens != 200 || got[1].OutputTokens != 20 {
				t.Errorf("second assistant usage = %+v, want in 200, out 20", got[1])
			}
		})
	}
}

// TestCodexTokenCountBeforeAssistant checks that an event with no assistant
// entry before it keeps its tokens without being attributed to a later
// message, which would bill a request to the wrong one. Codex emits these for
// a sub-agent turn whose messages are not in the file, and a tail read starts
// with them; they are returned as their own entry, and ccusage counts them
// unattributed.
func TestCodexTokenCountBeforeAssistant(t *testing.T) {
	jsonl := tokenCount("2026-02-25T10:00:01Z", 100, 40, 10, 100, 40, 10) + "\n" + codexAssistant + "\n"

	streamed, whole := readBoth(t, jsonl)
	for _, tc := range []struct {
		name    string
		entries []Entry
	}{{"streaming", streamed}, {"whole file", whole}} {
		t.Run(tc.name, func(t *testing.T) {
			var loose []*Usage
			for _, e := range tc.entries {
				if e.Message != nil && e.Message.Role == "assistant" && e.Message.Usage != nil {
					t.Errorf("assistant gained usage from an event that preceded it: %+v", e.Message.Usage)
				}
				if e.Type == "system" && e.Subtype == "token_count" && e.Usage != nil {
					loose = append(loose, e.Usage)
				}
			}
			if len(loose) != 1 {
				t.Fatalf("got %d unattributed token_count entries, want 1", len(loose))
			}
			if loose[0].InputTokens != 100 || loose[0].OutputTokens != 10 {
				t.Errorf("unattributed usage = in %d, out %d; want 100, 10",
					loose[0].InputTokens, loose[0].OutputTokens)
			}
		})
	}
}

// TestCodexCacheWrite checks that the tokens Codex reports writing to its cache
// reach Usage.CacheCreationInputTokens. They are a subset of input_tokens, as
// the event's own total_tokens (input+output) shows, which is why ccusage
// subtracts them; the reader carries the provider's numbers through unchanged.
func TestCodexCacheWrite(t *testing.T) {
	// A real event: 34143 prompt tokens of which 32976 were read from cache
	// and 1164 written to it, leaving 3 new.
	const event = `{"timestamp":"2026-02-25T10:00:01Z","type":"event_msg","payload":{"type":"token_count","info":{` +
		`"last_token_usage":{"input_tokens":34143,"cached_input_tokens":32976,"cache_write_input_tokens":1164,"output_tokens":153,"total_tokens":34296},` +
		`"total_token_usage":{"input_tokens":34143,"cached_input_tokens":32976,"cache_write_input_tokens":1164,"output_tokens":153,"total_tokens":34296}}}}`

	streamed, whole := readBoth(t, codexAssistant+"\n"+event+"\n")
	for _, tc := range []struct {
		name    string
		entries []Entry
	}{{"streaming", streamed}, {"whole file", whole}} {
		t.Run(tc.name, func(t *testing.T) {
			u := usageOf(t, tc.entries)
			if u.InputTokens != 34143 || u.CacheReadInputTokens != 32976 ||
				u.CacheCreationInputTokens != 1164 || u.OutputTokens != 153 {
				t.Errorf("usage = %+v; want in 34143, read 32976, create 1164, out 153", u)
			}
		})
	}
}

// TestCodexTurnContextModel checks that the model a turn_context announces is
// stamped onto the turn's assistant messages. It is the only model string a
// rollout carries, so without this every Codex request has an empty model and
// no vendor.
func TestCodexTurnContextModel(t *testing.T) {
	const turnContext = `{"timestamp":"2026-02-25T09:59:00Z","type":"turn_context","payload":{"turn_id":"t1","cwd":"/w","model":"gpt-5.4-codex"}}`
	const toolCall = `{"timestamp":"2026-02-25T10:00:02Z","type":"response_item","payload":{"type":"function_call","name":"shell","call_id":"c1","arguments":"{}"}}`

	streamed, whole := readBoth(t, turnContext+"\n"+codexAssistant+"\n"+toolCall+"\n")
	for _, tc := range []struct {
		name    string
		entries []Entry
	}{{"streaming", streamed}, {"whole file", whole}} {
		t.Run(tc.name, func(t *testing.T) {
			n := 0
			for _, e := range tc.entries {
				if e.Message == nil || e.Message.Role != "assistant" {
					continue
				}
				n++
				if e.Message.Model != "gpt-5.4-codex" {
					t.Errorf("assistant model = %q, want gpt-5.4-codex", e.Message.Model)
				}
			}
			if n != 2 {
				t.Errorf("got %d assistant entries, want 2", n)
			}
		})
	}
}

func TestCodexUsageRecord(t *testing.T) {
	raw, err := os.ReadFile("testdata/codex-usage-record.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	streamed, whole := readBoth(t, strings.TrimSpace(string(raw)))
	for _, entries := range [][]Entry{streamed, whole} {
		s := Summarize("", entries)
		if strings.Join(s.ModelHistory, ",") != "one,two" || s.Model != "two" || s.AsstMessages != 2 || s.UserMessages != 0 {
			t.Fatalf("summary = %+v", s)
		}
		var usage, limits, peer int
		for _, e := range entries {
			switch e.Subtype {
			case "agent_message":
				peer++
				if !strings.Contains(e.Content, "review complete") || !strings.Contains(string(e.Data), "/root/peer") {
					t.Errorf("lost peer message: %+v", e)
				}
			case "token_usage_record":
				usage++
				if e.TurnModel == "" || e.RequestID == "" || len(e.Data) == 0 {
					t.Errorf("lost usage metadata: %+v", e)
				}
				if (e.Usage != nil) != (e.RequestID == "resp-2") {
					t.Errorf("usage for %s = %+v", e.RequestID, e.Usage)
				}
			case "token_count":
				if e.RateLimits != nil {
					limits++
				}
				if e.Usage != nil {
					t.Error("billed repeated counter")
				}
			}
			if e.UUID == "call_1" && e.Type == "assistant" && (e.Message.ID != "call_1" || e.Message.RequestID != "resp-1" || e.Message.Usage == nil) {
				t.Errorf("tool identity or usage lost: %+v", e.Message)
			}
		}
		if usage != 3 || limits != 1 || peer != 1 {
			t.Fatalf("usage %d, limits %d, peers %d", usage, limits, peer)
		}
	}
}

func TestCodexNewSessionResetsModelAndCounter(t *testing.T) {
	_, entries := readBoth(t, `{"type":"turn_context","payload":{"model":"a"}}`+"\n"+codexAssistant+"\n"+`{"type":"session_meta","payload":{"id":"other"}}`+"\n"+tokenCount("2026-12-16T12:00:00Z", 4, 2, 1, 4, 2, 1)+"\n"+codexAssistant+"\n")
	if len(entries) != 5 || entries[1].Message.Usage != nil || entries[3].Usage == nil || entries[4].Message.Model != "" {
		t.Fatalf("carried turn state across session boundary: %+v", entries)
	}
}

func TestCodexSavedCounter(t *testing.T) {
	// A compacted thread can start with a snapshot followed by a copy
	// of the previous request's counter, before any new assistant item.
	const log = `{"type":"session_meta","payload":{"id":"child","session_id":"root","parent_thread_id":"parent","thread_source":"guardian_review","source":{"subagent":{"other":"guardian"}}}}
{"type":"compacted","payload":{"window_id":"w2","latest_token_usage_record":{"usage":{"input_tokens":30,"output_tokens":4},"thread_token_usage":{"input_tokens":100,"output_tokens":25,"cached_input_tokens":20}}}}
{"type":"turn_context","payload":{"model":"a"}}
`
	repeat := tokenCount("2026-12-12T10:00:00Z", 30, 0, 4, 100, 20, 25)
	input := log + repeat + "\n" + codexAssistant + "\n" + `{"type":"token_usage_record","payload":{"response_id":"r","usage":{"input_tokens":30,"output_tokens":4}}}`
	es, err := ReadAll(t.Context(), strings.NewReader(input))
	if err != nil || len(es) != 5 {
		t.Fatalf("got %d entries: %v", len(es), err)
	}
	if e := es[0]; e.SessionID != "child" || e.RootSessionID != "root" || e.ParentThreadID != "parent" || e.ThreadSource != "guardian_review" {
		t.Errorf("session linkage = %+v", e)
	}
	if e := es[1]; e.Subtype != "compact_boundary" || e.UUID != "w2" || e.Usage != nil || e.UsageTotal == nil || e.UsageTotal.InputTokens != 100 {
		t.Errorf("snapshot = %+v", e)
	}
	if m := es[3].Message; m == nil || m.Model != "a" || m.RequestID != "r" || m.Usage == nil || m.Usage.InputTokens != 30 {
		t.Errorf("new request = %+v", m)
	}
}

func TestCodexRealtimeAndSettings(t *testing.T) {
	const log = `{"type":"realtime_item","payload":{"type":"transcript_segment","role":"user","id":"first","text":"hello"}}
{"type":"event_msg","payload":{"type":"thread_settings_applied","thread_settings":{"model":"requested"}}}
{"type":"response_item","payload":{"type":"configuration_update","reasoning":{"effort":"high"}}}
{"type":"event_msg","payload":{"type":"raw_response_completed","token_usage":{"input_tokens":30},"guardian":{}}}`
	es, err := ReadAll(t.Context(), strings.NewReader(log))
	if err != nil || len(es) != 4 {
		t.Fatalf("read %d entries: %v", len(es), err)
	}
	for i, typ := range []string{"transcript_segment", "thread_settings_applied", "configuration_update", "raw_response_completed"} {
		if e := es[i]; e.Subtype != typ || !e.IsMeta || len(e.Data) == 0 || e.Usage != nil {
			t.Errorf("record %d = %+v", i, e)
		}
	}
	if es[0].Content != "hello" || es[1].TurnModel != "requested" || Summarize("", es).Model != "" {
		t.Error("metadata should retain realtime text and requested model without creating a response")
	}
}
