package har

import (
	"archive/zip"
	"bytes"
	"compress/gzip"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

const (
	exRequest  = `{"max_tokens":10,"messages":[{"content":"hi","role":"user"}],"model":"claude-test-1"}`
	exResponse = "event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
)

func writeSessionV2(t *testing.T, path string, flows map[string]any) {
	t.Helper()
	var b bytes.Buffer
	zw := zip.NewWriter(&b)
	w, err := zw.Create("SharedFlowStorage")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.NewEncoder(w).Encode(flows); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

func gzipped(t *testing.T, s string) []byte {
	t.Helper()
	var b bytes.Buffer
	zw := gzip.NewWriter(&b)
	zw.Write([]byte(s))
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func TestReadExchanges(t *testing.T) {
	dir := t.TempDir()
	start := 1796637600.25 // a capture time with a fractional second
	flow := func(response []byte) map[string]any {
		return map[string]any{
			"timing": map[string]any{"requestStartedAt": start, "requestEndedAt": start + 1},
			"request": map[string]any{
				"fullPath": "https://api.anthropic.com/v1/messages?beta=true",
				"bodyData": base64.StdEncoding.EncodeToString([]byte(exRequest)),
				"header":   map[string]any{"entries": []any{map[string]any{"key": map[string]any{"name": "x-api-key"}, "value": "synthetic"}}},
			},
			"response": map[string]any{
				"status":   map[string]any{"code": 200},
				"bodyData": base64.StdEncoding.EncodeToString(response),
				"header":   map[string]any{"entries": []any{map[string]any{"key": map[string]any{"name": "request-id"}, "value": "req_9"}}},
			},
		}
	}
	v2 := filepath.Join(dir, "capture.proxymansessionv2")
	writeSessionV2(t, v2, map[string]any{
		"a": flow([]byte(exResponse)),
		"b": flow(gzipped(t, exResponse)),
		"c": map[string]any{"request": map[string]any{"fullPath": "https://example.com/"}},
	})

	ndjson := filepath.Join(dir, "proxy-traffic.1.jsonl")
	line, _ := json.Marshal(map[string]any{
		"timestamp":        time.Unix(1796637600, 250e6),
		"url":              "https://api.anthropic.com/v1/messages",
		"status_code":      200,
		"response_headers": map[string][]string{"request-id": {"req_9"}},
		"request_body":     exRequest,
		"response_body":    exResponse,
	})
	if err := os.WriteFile(ndjson, append(line, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name string
		path string
		want int
	}{
		{"sessionv2", v2, 2},
		{"ndjson", ndjson, 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var got []Exchange
			err := ReadExchanges(tt.path, func(x *Exchange) error {
				got = append(got, *x)
				return nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if len(got) != tt.want {
				t.Fatalf("got %d exchanges, want %d", len(got), tt.want)
			}
			for _, x := range got {
				if string(x.RequestBody) != exRequest || string(x.ResponseBody) != exResponse {
					t.Errorf("bodies = %q, %q", x.RequestBody, x.ResponseBody)
				}
				if x.Request.Model != "claude-test-1" || x.Request.RequestID != "req_9" {
					t.Errorf("request = %+v", x.Request)
				}
				if ms := x.Time.UnixMilli() % 1000; ms != 250 {
					t.Errorf("time %v lost its fraction of a second", x.Time)
				}
			}
		})
	}
}
