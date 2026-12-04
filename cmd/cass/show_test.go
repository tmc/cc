package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tmc/cc"
	"github.com/tmc/cc/cass"
	"github.com/tmc/cc/cass/service"
	"github.com/tmc/cc/cass/store"
)

func showService(t *testing.T, path string) *service.Service {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "index.db")
	db, err := store.New(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	err = db.BatchIndex(t.Context(), []cass.Session{{ID: "sample", Agent: "codex-cli", SourcePath: path}})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	svc, err := service.New(service.Config{DBPath: dbPath})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { svc.Close() })
	return svc
}

func TestShowGolden(t *testing.T) {
	svc := showService(t, "../../testdata/sample-session.jsonl")
	want, err := os.ReadFile("testdata/show-sample.txt")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.SplitAfter(string(want), "\n")
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"all", []string{"sample"}, string(want)},
		{"around", []string{"sample", "-around", "1", "-context", "1"}, string(want)},
		{"first", []string{"sample", "-around", "0", "-context", "0"}, lines[0] + "next: 1\n"},
		{"middle", []string{"sample", "-around", "1", "-context", "0"}, lines[1] + "next: 2\n"},
		{"from", []string{"sample", "-from", "2"}, lines[2]},
		{"past-end", []string{"sample", "-from", "3"}, ""},
		{"max-chars", []string{"sample", "-max-chars", "25"}, lines[0] + "next: 1\n"},
		{"huge-line", []string{"sample", "-from", "1", "-max-chars", "8"}, "truncated: 1\nnext: 2\n"},
		{"flags-first", []string{"-around", "2", "-context", "0", "sample"}, lines[2]},
		{"max-context", []string{"sample", "-around", "1", "-context", fmt.Sprint(math.MaxInt)}, string(want)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			if err := runShow(t.Context(), svc, tt.args, &buf); err != nil {
				t.Fatal(err)
			}
			if buf.String() != tt.want {
				t.Fatalf("got %q, want %q", buf.String(), tt.want)
			}
		})
	}
	for _, args := range [][]string{
		{}, {"../../testdata/sample-session.jsonl"}, {"sample", "extra"},
		{"sample", "-from", "0", "-around", "0"}, {"sample", "-context", "3"},
		{"sample", "-around", "-1"}, {"sample", "-from", "-1"}, {"sample", "-max-chars", "0"},
	} {
		var buf bytes.Buffer
		if err := runShow(t.Context(), svc, args, &buf); err == nil {
			t.Errorf("show %q succeeded with %q", args, buf.String())
		}
	}
}

func TestShowStopsBeforeNextRecord(t *testing.T) {
	file := filepath.Join(t.TempDir(), "live.jsonl")
	svc := showService(t, file)
	first := `{"type":"user","message":{"role":"user","content":"complete"}}` + "\n"
	for _, rest := range []string{`{"type":`, strings.Repeat("x", cc.MaxLineSize+1)} {
		if err := os.WriteFile(file, []byte(first+rest), 0600); err != nil {
			t.Fatal(err)
		}
		seq := 0
		page, err := readSession(t.Context(), svc, "sample", showOptions{Around: &seq, MaxChars: 100})
		if err != nil || page != "0\t❯ complete\nnext: 1\n" {
			t.Fatalf("around 0 = %q, %v", page, err)
		}
	}
}

func TestShowFileOrdinals(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	var content strings.Builder
	for i := range 50 {
		// OpenClaw records use type=message and carry role in the message.
		fmt.Fprintf(&content, "{\"type\":\"message\",\"message\":{\"role\":\"user\",\"content\":[{\"type\":\"text\",\"text\":\"marker %02d\"}]}}\n", i)
	}
	if err := os.WriteFile(path, []byte(content.String()), 0600); err != nil {
		t.Fatal(err)
	}
	subagentDir := filepath.Join(dir, "session", "subagents")
	if err := os.MkdirAll(subagentDir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(subagentDir, "agent-other.jsonl"), []byte(content.String()), 0600); err != nil {
		t.Fatal(err)
	}
	svc := showService(t, path)
	for seq := range 50 {
		page, err := readSession(t.Context(), svc, "sample", showOptions{Around: &seq, MaxChars: 100})
		if err != nil {
			t.Fatal(err)
		}
		want := fmt.Sprintf("%d\t❯ marker %02d\n", seq, seq)
		if seq < 49 {
			want += fmt.Sprintf("next: %d\n", seq+1)
		}
		if page != want {
			t.Fatalf("around %d = %q, want %q", seq, page, want)
		}
	}
}

func TestShowToolOutput(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	sidecar := filepath.Join(dir, "private.txt")
	if err := os.WriteFile(sidecar, []byte("EXTERNAL SECRET"), 0600); err != nil {
		t.Fatal(err)
	}
	body := "-----BEGIN PRIVATE KEY-----\n" + strings.Repeat("PRIVATE MATERIAL\n", 30) +
		"-----END PRIVATE KEY-----\n" + strings.Repeat("line\n", 20) + "last line"
	record := map[string]any{
		"type":      "user",
		"isVirtual": true,
		"message": map[string]any{"role": "user", "content": []any{
			map[string]any{"type": "tool_result", "tool_use_id": "tool1", "content": body},
		}},
		"toolUseResult": map[string]any{"persistedOutputPath": sidecar},
	}
	data, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	svc := showService(t, path)
	read := func(full, redact bool, n int) string {
		t.Helper()
		text, err := readSession(t.Context(), svc, "sample", showOptions{MaxChars: n, Full: full, Redact: redact})
		if err != nil {
			t.Fatal(err)
		}
		return text
	}
	if text := read(false, true, 500); !strings.Contains(text, "[REDACTED_PRIVATE_KEY]") ||
		strings.Contains(text, "PRIVATE MATERIAL") || strings.Contains(text, "last line") {
		t.Errorf("condensed redacted output = %q", text)
	}
	if text := read(true, false, 4096); !strings.Contains(text, "last line") ||
		!strings.Contains(text, "PRIVATE MATERIAL") || strings.Contains(text, "EXTERNAL SECRET") {
		t.Errorf("full output = %q", text)
	}
	if text := read(true, true, 50); !strings.Contains(text, "[REDACTED_PRIVATE_KEY]") ||
		!strings.Contains(text, "truncated: 0\nnext: 1\n") {
		t.Errorf("redacted capped output = %q", text)
	}
	// Claude Code can leave the message block empty and refer to a spill
	// file by path. Even -full must not substitute that file's contents.
	record["message"] = map[string]any{"role": "user", "content": []any{
		map[string]any{"type": "tool_result", "tool_use_id": "tool1", "content": ""},
	}}
	data, err = json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if text := read(true, false, 4096); strings.Contains(text, "EXTERNAL SECRET") {
		t.Fatalf("read spill file: %q", text)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := readSession(ctx, svc, "sample", showOptions{MaxChars: 50}); err == nil {
		t.Error("read canceled session succeeded")
	}
}
