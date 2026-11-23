package cc_test

import (
	"context"
	"testing"

	"github.com/tmc/cc"
)

func TestReadFileVirtualResults(t *testing.T) {
	entries, err := cc.ReadFile(context.Background(), "testdata/repl-session.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	results := map[string]string{}
	for _, e := range entries {
		if e.Message == nil {
			continue
		}
		for _, b := range e.Message.ToolResults() {
			results[b.ToolUseID] = b.Content
		}
	}
	tests := []struct {
		name string
		id   string
		want string
	}{
		{"read", "repl_9b0b3cf9-e41e-437c-bb98-be3c09db43bb", "hello\nthere\n"},
		{"bash", "repl_d69f431c-7a81-4013-a109-7465cc549d78", "nested-bash"},
		{"grep", "repl_1aefae79-4486-462b-b710-70df0251c9b7", "/tmp/scratch/probe.txt"},
		{"repl", "toolu_011MVmuLqdTXsD8xwahqmrjc", "(dispatched #1)"},
	}
	for _, tt := range tests {
		if got := results[tt.id]; got != tt.want {
			t.Errorf("%s: result = %q, want %q", tt.name, got, tt.want)
		}
	}
}

func TestSummarizeVirtualEntries(t *testing.T) {
	s, err := cc.SummarizeFile(context.Background(), "testdata/repl-session.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	// Two model-written messages (REPL, Poll) and three virtual tool calls.
	if s.AsstMessages != 2 {
		t.Errorf("AsstMessages = %d, want 2", s.AsstMessages)
	}
	if s.ToolUses != 5 {
		t.Errorf("ToolUses = %d, want 5", s.ToolUses)
	}
	if s.Model == "<synthetic>" {
		t.Errorf("Model = %q, want the model that wrote the session", s.Model)
	}
}
