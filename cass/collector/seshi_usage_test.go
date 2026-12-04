package collector

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/tmc/cc/cass"
	"github.com/tmc/cc/ccstore"
	"github.com/tmc/cc/ccusage"
)

func TestSeshiUsage(t *testing.T) {
	const call = `{
		"id":"local-1", "model":"gpt-test", "request_id":"request-1",
		"ended_at":"2026-11-29T04:30:10-08:00",
		"usage":{"input_tokens":70,"cache_read_input_tokens":30,"output_tokens":8,"reasoning_tokens":5}
	}`
	for _, tt := range []struct {
		name, format, call string
		wantRows, input    int
	}{
		{"separate cache", "claude-code", call, 1, 70},
		{"inclusive cache", "codex", call, 1, 40},
		{"other adapter", "otlp", call, 0, 0},
		{"missing breakdown", "codex", `{"id":"c","usage":{"total_tokens":75}}`, 0, 0},
		{"missing output", "claude-code", `{"id":"c","usage":{"input_tokens":75}}`, 0, 0},
		{"inconsistent cache", "codex", `{"id":"c","usage":{"input_tokens":1,"cache_read_input_tokens":2,"output_tokens":4}}`, 0, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// A span adapter can name any harness as its source.
			tr := ccstore.Trace{Source: "claude-code", Format: tt.format}
			if err := json.Unmarshal([]byte(`{"llm_calls":[`+tt.call+`]}`), &tr); err != nil {
				t.Fatal(err)
			}
			s := cass.Session{ID: "archive", Agent: "seshi", Workspace: "/work", Metadata: map[string]any{}}
			if !appendSeshiTrace(&s, &tr) {
				t.Fatal("invalid trace metadata")
			}
			if len(s.Usage) != tt.wantRows {
				t.Fatalf("got %d usage rows, want %d", len(s.Usage), tt.wantRows)
			}
			if tt.wantRows == 0 {
				return
			}
			want := ccusage.Record{
				SessionID: "archive", Agent: "seshi", RequestID: "request-1",
				Model: "gpt-test", Vendor: "openai", CWD: "/work",
				Time:  time.Date(2026, 11, 29, 12, 30, 10, 0, time.UTC),
				Input: tt.input, CacheRead: 30, Output: 8,
			}
			if got := s.Usage[0].Record; got != want {
				t.Errorf("usage = %+v, want %+v", got, want)
			}
			if st := s.Stats; st.InputTokens != tt.input || st.CacheReads != 30 || st.OutputTokensSnapshot != 8 {
				t.Errorf("token stats = (%d, %d, %d), want (%d, 30, 8)", st.InputTokens, st.CacheReads, st.OutputTokensSnapshot, tt.input)
			}
		})
	}
}
