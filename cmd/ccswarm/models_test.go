package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/tmc/cc/ccswarm"
)

func TestModels(t *testing.T) {
	const target = "../../testdata/antigravity-switch/brain/lead"
	var out, stderr bytes.Buffer
	for _, test := range []struct{ command, want string }{
		{"models", "RESOURCE_EXHAUSTED (code 429)"},
		{"show", "a → b → a"},
		{"work", "a → b → a"},
	} {
		out.Reset()
		if err := run(t.Context(), []string{test.command, target}, ccswarm.Options{}, &out, &stderr); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), test.want) {
			t.Errorf("%s: missing %q in %s", test.command, test.want, out.String())
		}
	}
	out.Reset()
	if err := run(t.Context(), []string{"models", target, "-json"}, ccswarm.Options{}, &out, &stderr); err != nil {
		t.Fatal(err)
	}
	var rep modelReport
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatal(err)
	}
	if len(rep.Members) != 3 || len(rep.Events) != 19 || rep.Members[2].ModelRuns[1].Model != "b" || strings.Contains(out.String(), "CommandLine") {
		t.Fatalf("unexpected report: %s", out.String())
	}
}

func TestBoardCommands(t *testing.T) {
	const board = "../../testdata/antigravity-switch/brain/lead/.system_generated/swarm/board.jsonl"
	for _, test := range []struct {
		args          []string
		want, exclude string
	}{
		{[]string{"board", board, "-trace", "-since", "1"}, "[step 7 a]", "brief-req"},
		{[]string{"board", board, "-mentions", "audit", "-json"}, "post-req", "brief-req"},
		{[]string{"board", board, "-agent", "monitor", "-since", "1"}, "#2 ", "Send @audit"},
		{[]string{"messages", board, "-member", "audit", "-kind", "notification", "-json"}, `"board_seq": 2`, "finished"},
		{[]string{"messages", board, "-member", "monitor", "-kind", "worker_error", "-json"}, `"source_member": "monitor"`, "finished"},
		{[]string{"activity", board, "-member", "monitor"}, "posted #2", "seqs=[2]"},
		{[]string{"show", board, "-json"}, `"activity": [`, "CommandLine"},
		{[]string{"show", board, "-json"}, `"inbox": [`, "CommandLine"},
	} {
		var out, stderr bytes.Buffer
		if err := run(t.Context(), test.args, ccswarm.Options{}, &out, &stderr); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(out.String(), test.want) || strings.Contains(out.String(), test.exclude) {
			t.Errorf("%v: %s", test.args, out.String())
		}
	}
}

func TestModelsMember(t *testing.T) {
	const target = "../../testdata/antigravity-switch/brain/lead"
	for _, id := range []string{"monitor", "worker"} {
		var out, stderr bytes.Buffer
		if err := run(t.Context(), []string{"models", target, "-member", id, "-json"}, ccswarm.Options{}, &out, &stderr); err != nil {
			t.Fatal(err)
		}
		var report modelReport
		if err := json.Unmarshal(out.Bytes(), &report); err != nil {
			t.Fatal(err)
		}
		if len(report.Members) != 1 || report.Members[0].Name != "monitor" || len(report.Events) != 13 {
			t.Errorf("member %s: got %d members, %d events", id, len(report.Members), len(report.Events))
		}
		for _, e := range report.Events {
			if e.Member != "monitor" || e.Kind == "request" && e.Caller != "coordinator" {
				t.Errorf("event = %+v", e)
			}
		}
	}
}

func TestModelGroupFilter(t *testing.T) {
	events := []ccswarm.ModelEvent{
		{Kind: "request", Caller: "lead", ToolUseID: "1"},
		{Kind: "request", Caller: "lead", ToolUseID: "2"},
		{Kind: "result", ToolUseID: "1", Names: []string{"x", "y"}},
		{Kind: "result", ToolUseID: "2", Names: []string{"z"}},
	}
	got := memberModelEvents(events, "y")
	if len(got) != 2 || got[0].ToolUseID != "1" || got[1].ToolUseID != "1" {
		t.Fatalf("group events = %+v", got)
	}
}
