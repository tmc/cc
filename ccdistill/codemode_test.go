package ccdistill

import (
	"context"
	"testing"

	"github.com/tmc/cc"
)

func TestTransformSkipsCodeModeToolCalls(t *testing.T) {
	entries, err := cc.ReadFile(context.Background(), "../testdata/repl-session.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	s, err := Transform(entries, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if s == nil {
		t.Fatal("Transform returned no sample")
	}
	if s.Meta.Model != "claude-opus-5-5" {
		t.Errorf("Model = %q, want claude-opus-5-5", s.Meta.Model)
	}
	var names []string
	for _, turn := range s.Turns {
		for _, b := range turn.Blocks {
			if b.ToolUse != nil {
				names = append(names, b.ToolUse.Name)
			}
		}
	}
	want := []string{"REPL", "Poll"}
	if len(names) != len(want) || names[0] != want[0] || names[1] != want[1] {
		t.Errorf("tool uses = %v, want %v", names, want)
	}
}
