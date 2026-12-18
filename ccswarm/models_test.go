package ccswarm

import (
	"context"
	"fmt"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func ExampleModelEvent() {
	s, err := Read(context.Background(), "../testdata/antigravity-switch/brain/lead", Options{Models: true})
	if err != nil {
		fmt.Println(err)
		return
	}
	for _, e := range s.ModelEvents {
		if e.Member == "monitor" && e.Kind == "response" {
			fmt.Println(*e.Step, e.Model)
		}
	}
	// Output:
	// 0 a
	// 4 b
	// 7 a
}

func TestModelSwitches(t *testing.T) {
	const root = "../testdata/antigravity-switch"
	opts := Options{AntigravityHome: root, Models: true}
	for _, target := range []string{
		"lead", "ag-lead",
		filepath.Join(root, "brain", "lead", ".system_generated", "logs", "transcript.jsonl"),
		filepath.Join(root, "brain", "worker", ".system_generated", "logs", "transcript_full.jsonl"),
	} {
		t.Run(filepath.Base(target), func(t *testing.T) {
			s, err := Read(t.Context(), target, opts)
			if err != nil {
				t.Fatal(err)
			}
			if s.ID != "lead" || len(s.Members) != 3 {
				t.Fatalf("got %s with %d members", s.ID, len(s.Members))
			}
			m := s.Members[2]
			if m.Name != "monitor" || m.DesiredModel != "a" || m.AppliedModel != "a" || len(m.ModelRuns) != 3 {
				t.Fatalf("monitor = %+v", m)
			}
			for i, want := range []string{"a", "b", "a"} {
				r := m.ModelRuns[i]
				if r.Model != want || r.TotalTokens != 12 || r.Requests != 1 || r.Messages != 1 || r.OutputEstimated {
					t.Errorf("run %d = %+v", i, r)
				}
			}
			runs := s.Members[1].ModelRuns
			if len(runs) != 4 || runs[2].Model != "" || runs[2].Messages != 0 || runs[2].TotalTokens != 33 {
				t.Fatalf("checkpoint assigned to an assistant: %+v", runs)
			}
			var got []string
			calls := make(map[string]ModelEvent)
			for i, e := range s.ModelEvents {
				if i > 0 && s.ModelEvents[i-1].Time.After(e.Time) {
					t.Errorf("events out of order")
				}
				if e.Step == nil {
					t.Fatalf("missing step for %+v", e)
				}
				switch e.Kind {
				case "request":
					if e.ToolUseID == "" || calls[e.ToolUseID].Kind != "" {
						t.Fatalf("missing or duplicate id: %+v", e)
					}
					calls[e.ToolUseID] = e
				case "result":
					req := calls[e.ToolUseID]
					if req.Member != e.Member || req.Model != e.Model || e.Status != "switched" || e.ConversationID != "lead" {
						t.Errorf("request %+v followed by %+v", req, e)
					}
					delete(calls, e.ToolUseID)
				case "error":
					if e.ConversationID != "worker" || e.Model != "" || !strings.Contains(e.Error, "429") {
						t.Errorf("wrong error attribution: %+v", e)
					}
				}
				if e.Member == "monitor" {
					got = append(got, fmt.Sprintf("%s[%d]%s", e.Kind, *e.Step, e.Model))
				}
			}
			want := []string{
				"response[0]a", "request[3]x", "result[4]x", "notice[1]x", "error[2]",
				"request[7]b", "result[8]b", "notice[3]b", "response[4]b",
				"request[9]a", "result[10]a", "notice[6]a", "response[7]a",
			}
			if !reflect.DeepEqual(got, want) || len(calls) > 0 {
				t.Errorf("got %v with %d pending, want %v", got, len(calls), want)
			}
		})
	}
}
