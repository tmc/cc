package cc

import (
	"bytes"
	"context"
	"encoding/json"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestSampleSessionsRoundTripNormalizedJSONL(t *testing.T) {
	paths, err := filepath.Glob(filepath.Join("testdata", "*.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) == 0 {
		t.Fatal("no sample session jsonl files")
	}

	for _, path := range paths {
		t.Run(filepath.Base(path), func(t *testing.T) {
			entries, err := ReadFile(context.Background(), path)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) == 0 {
				t.Fatalf("%s decoded no entries", path)
			}

			var buf bytes.Buffer
			enc := json.NewEncoder(&buf)
			for i, entry := range entries {
				if err := enc.Encode(entry); err != nil {
					t.Fatalf("encode entry %d: %v", i, err)
				}
			}

			got, err := ReadAll(context.Background(), bytes.NewReader(buf.Bytes()))
			if err != nil {
				t.Fatalf("decode encoded session: %v", err)
			}
			if len(got) != len(entries) {
				t.Fatalf("decoded %d entries after round trip, want %d", len(got), len(entries))
			}
			// Compare canonical JSON rather than the decoded values: raw
			// message content keeps its source bytes, and the encoder
			// escapes characters such as < and > that the source did not.
			for i := range entries {
				wantJSON, _ := json.Marshal(entries[i])
				gotJSON, _ := json.Marshal(got[i])
				if !bytes.Equal(gotJSON, wantJSON) {
					t.Fatalf("entry %d mismatch after round trip\nwant %s\n got %s", i, wantJSON, gotJSON)
				}
			}
		})
	}
}

func TestEntryLinkFieldsRoundTrip(t *testing.T) {
	for _, tt := range []struct {
		name  string
		input string
	}{
		{"rate limits", `{"type":"system","rateLimits":{"primary":{"used_percent":0,"window_minutes":300,"resets_at":1790000000}}}`},
		{"origin", `{"type":"user","origin":"human"}`},
		{"bridge", `{"type":"bridge-session","bridgeSessionId":"cse_123"}`},
		{"pull request", `{"type":"pr-link","prNumber":42,"prUrl":"https://example.com/pr/42","prRepository":"tmc/cc"}`},
		{"frame", `{"type":"frame-link","frameUrl":"https://example.com/frame","path":"/work","title":"session"}`},
		{"timestamp", `{"type":"user","timestamp":"2026-09-29T12:00:00Z"}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var entry Entry
			if err := json.Unmarshal([]byte(tt.input), &entry); err != nil {
				t.Fatal(err)
			}
			data, err := json.Marshal(entry)
			if err != nil {
				t.Fatal(err)
			}
			var got, want map[string]any
			if err := json.Unmarshal(data, &got); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(tt.input), &want); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("round trip = %s, want %s", data, tt.input)
			}
		})
	}
}

func TestClaudeRequestRoundTrip(t *testing.T) {
	const input = `{"type":"user","origin":{"kind":"task-notification","producer":"worker","runId":"r"},"message":{"role":"user","content":"ready"}}
{"type":"assistant","message":{"role":"assistant","model":"one","content":[{"type":"tool_use","name":"Read","id":"t"}]}}
{"type":"api-request-blob","hash":"h","message":{"role":"assistant","content":[{"type":"tool_use","name":"Read","id":"t"}]}}
{"type":"api-request","tail":[]}
{"type":"user","toolUseResult":"rejected"}
{"type":"user","toolUseResult":{"type":{"release":"v1"},"title":"doc"}}
`
	entries, err := ReadAll(t.Context(), strings.NewReader(input))
	if err != nil || len(entries) != 6 {
		t.Fatalf("read %d entries, %v", len(entries), err)
	}
	if got := Summarize("", entries); got.AsstMessages != 1 || got.ToolUses != 1 {
		t.Fatalf("counted an API history copy as a new action: %+v", got)
	}
	var buf bytes.Buffer
	for _, e := range entries {
		if err := json.NewEncoder(&buf).Encode(e); err != nil {
			t.Fatal(err)
		}
	}
	got, err := ReadAll(t.Context(), &buf)
	if err != nil || !reflect.DeepEqual(entries, got) {
		t.Fatalf("round trip changed entries: %v, got %+v", err, got)
	}
	if got[0].Origin != "task-notification" || !strings.Contains(string(got[0].OriginData), `"runId":"r"`) ||
		got[3].Tail == nil || got[4].ToolUseResult.Text != "rejected" || got[5].ToolUseResult.Title != "doc" {
		t.Fatal("lost origin, tail or tool result")
	}
}

func TestClaudeRequestAndModelMetadata(t *testing.T) {
	const input = `{"type":"api-request-shape","shapeHash":"s","shape":{"tools":[]}}
{"type":"api-request","id":"q","shapeHash":"s","params":{"model":"requested"},"keep":0,"tail":[]}
{"type":"assistant","requestedModel":"requested","advisorModel":"other","effort":"high","perTurnEffort":"medium","apiBlockIndex":0,"requestRef":"q","message":{"model":"actual","role":"assistant","content":"answer"}}
{"type":"data-flow-records","records":[{"id":"r"}]}
{"type":"cost-state","modelUsage":{"actual":{"inputTokens":10}}}`
	es, err := ReadAll(t.Context(), strings.NewReader(input))
	if err != nil || len(es) != 5 {
		t.Fatalf("read %d records: %v", len(es), err)
	}
	if e := es[2]; e.RequestedModel != "requested" || e.AdvisorModel != "other" || e.Effort != "high" || e.PerTurnEffort != "medium" ||
		e.APIBlockIndex == nil || *e.APIBlockIndex != 0 || e.RequestRef != "q" || Summarize("", es).Model != "actual" {
		t.Fatalf("assistant = %+v", e)
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	for _, e := range es {
		if err := enc.Encode(e); err != nil {
			t.Fatal(err)
		}
	}
	copy, err := ReadAll(t.Context(), &buf)
	if err != nil || len(copy) != len(es) || copy[1].Tail == nil {
		t.Fatalf("reread %d records: %v", len(copy), err)
	}
	for i, line := range strings.Split(input, "\n") {
		if i != 2 && string(copy[i].Data) != line {
			t.Errorf("record %d data = %s, want %s", i, copy[i].Data, line)
		}
	}
}
