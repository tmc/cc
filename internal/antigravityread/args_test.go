package antigravityread

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
)

// The fixture is a synthetic Antigravity CLI swarm: a
// coordinator brain with its roster, plan, board and subagent records,
// two worker brains, and the CLI's history.jsonl.
var swarmFixture = filepath.Join("..", "..", "ccswarm", "testdata", "agy-swarm", "brain")

const (
	fixtureCoordinator = "00000009-1111-4111-8111-000000000009"
	fixtureWorker      = "00000004-1111-4111-8111-000000000004"
	fixtureWorkspace   = "/home/user/example"
	fixtureTitle       = "Review the example package"
)

func TestDecodeArgValues(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"encoded values", `{"action":"\"add\"","name":"\"interface-reviewer\"","WaitMsBeforeAsync":"5000","Overwrite":"true","Paths":"[\"a\",\"b\"]"}`,
			`{"Overwrite":true,"Paths":["a","b"],"WaitMsBeforeAsync":5000,"action":"add","name":"interface-reviewer"}`},
		{"truncated value kept", `{"Content":"\"# DISPATCH\\n"}`, `{"Content":"\"# DISPATCH\\n"}`},
		{"plain values unchanged", `{"since":7}`, `{"since":7}`},
		{"not an object", `"{\"a\":1}"`, `"{\"a\":1}"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := string(decodeArgValues(json.RawMessage(tt.in))); got != tt.want {
				t.Errorf("decodeArgValues(%s) = %s, want %s", tt.in, got, tt.want)
			}
		})
	}
}

// transcript.jsonl encodes argument values; the reader must hand tools
// the decoded values, both for plain steps and for steps restored from
// transcript_full.jsonl.
func TestReadTranscriptDecodesEncodedArgs(t *testing.T) {
	path := filepath.Join(swarmFixture, fixtureCoordinator, ".system_generated", "logs", "transcript.jsonl")
	entries, err := ReadFile(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	inputs := make(map[string]string)
	for _, e := range entries {
		if e.Message == nil || e.Message.Role != "assistant" {
			continue
		}
		for _, b := range e.Message.ContentBlocks() {
			if b.Type == "tool_use" {
				inputs[b.Name] = string(b.Input)
			}
		}
	}
	if got := inputs["read_board"]; got != `{"since":7}` {
		t.Errorf("read_board input = %s, want {\"since\":7}", got)
	}
	var add struct{ Action, Name string }
	if err := json.Unmarshal([]byte(inputs["swarm"]), &add); err != nil || add.Action != "add" || add.Name != "interface-reviewer" {
		t.Errorf("swarm input = %.120s; want action add, name interface-reviewer", inputs["swarm"])
	}
}
