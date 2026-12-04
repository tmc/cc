package main

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/tmc/cc"
)

func walkShowEntries(ctx context.Context, path string, first int, want func(int) bool, visit func(int, []cc.Entry) bool) error {
	f, err := openShowFile(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return walkShowFile(ctx, f, first, want, visit)
}

func TestShowNativeSourceOrdinals(t *testing.T) {
	tests := []struct {
		name, path, data string
		want             [][]string
	}{
		{
			"pi", "agent/sessions/proj/pi.jsonl",
			"{\"type\":\"session\",\"id\":\"s\"}\n" +
				"{\"type\":\"model_change\"}\n" +
				"{\"type\":\"message\",\"message\":{\"role\":\"assistant\",\"content\":\"hi\"}}\n",
			[][]string{{"session"}, {"model_change"}, {"assistant"}},
		},
		{
			"gemini", "chats/session-s.json",
			`{"startTime":"2025-01-01T00:00:00Z","messages":[
				{"type":"user","content":"hi"},
				{"type":"gemini","toolCalls":[{"id":"c","name":"read_file","result":"done"}]},
				{"type":"info"}]}`,
			[][]string{{"user"}, {"assistant", "user"}, {"info"}},
		},
		{
			"antigravity", "session/.system_generated/logs/transcript.jsonl",
			"{\"type\":\"CHECKPOINT\"}\n" +
				"{\"type\":\"PLANNER_RESPONSE\",\"tool_calls\":[{\"name\":\"run_command\"}]}\n" +
				"{\"type\":\"RUN_COMMAND\",\"content\":\"done\"}\n",
			[][]string{{"CHECKPOINT"}, {"assistant"}, {"user"}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), tt.path)
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, []byte(tt.data), 0o600); err != nil {
				t.Fatal(err)
			}
			if tt.name == "antigravity" {
				path = filepath.Dir(filepath.Dir(filepath.Dir(path))) // index stores session directory
			}
			for first := range tt.want {
				for _, limit := range []int{1, len(tt.want) - first} {
					var got [][]string
					err := walkShowEntries(t.Context(), path, first, func(int) bool { return true }, func(seq int, entries []cc.Entry) bool {
						if seq != first+len(got) {
							t.Fatalf("source seq %d, want %d", seq, first+len(got))
						}
						var types []string
						for _, e := range entries {
							types = append(types, e.Type)
						}
						got = append(got, types)
						return len(got) < limit
					})
					if err != nil || !reflect.DeepEqual(got, tt.want[first:first+limit]) {
						t.Fatalf("limit %d: got %v, %v; want %v", limit, got, err, tt.want[first:first+limit])
					}
				}
			}
		})
	}
}

func TestShowNativeUnsupported(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"state.vscdb", "metadata.json", "ses_project.json", "notes.txt"} {
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte("private fixture"), 0o600); err != nil {
			t.Fatal(err)
		}
		err := walkShowEntries(t.Context(), path, 0, func(int) bool { return true }, func(int, []cc.Entry) bool {
			t.Fatal("visited unsupported source")
			return false
		})
		if err == nil {
			t.Errorf("%s: accepted unsupported source", name)
		}
	}
}

func TestShowGeminiLookahead(t *testing.T) {
	// The writer has started, but not finished, the next message.
	input := strings.NewReader(`{"messages":[{"type":"user","content":"hi"},{`)
	next := -1
	want := func(seq int) bool {
		if seq == 1 {
			next = seq
			return false
		}
		return true
	}
	visited := 0
	err := showGemini(t.Context(), input, 0, want, func(seq int, entries []cc.Entry) bool {
		visited++
		return true
	})
	if err != nil || visited != 1 || next != 1 {
		t.Fatalf("visited %d, next %d, err %v", visited, next, err)
	}
}
