package collector

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/tmc/cc"
	"github.com/tmc/cc/cass"
)

func TestDecisionGoalGates(t *testing.T) {
	message := func(role, content string) cc.Entry {
		return cc.Entry{Message: &cc.Message{Role: role, Content: json.RawMessage(content)}}
	}
	attach := func(kind string, met, sentinel bool) cc.Entry {
		return cc.Entry{Attachment: &cc.Attachment{
			Type: kind, Condition: "fixture builds", Reason: "test run", Met: met, Sentinel: sentinel,
		}}
	}
	want := func(text, status, notes, source string) cass.Decision {
		return cass.Decision{Kind: "gate", Text: text, Answer: status, Notes: notes, Author: source}
	}
	goal := message("developer", `[{"type":"text","text":"<untrusted_objective>ship fixture</untrusted_objective>\nCompletion gates:\n- fixture builds"}]`)
	gates := message("assistant", `"Missing completion gates:\n- sample report\nReady evidence/prep:\n- fixture builds"`)
	call := message("assistant", `[{"type":"tool_use","name":"get_goal","id":"g","input":{}}]`)
	result := message("user", `[{"type":"tool_result","tool_use_id":"g","content":"{\"goal\":{\"objective\":\"ship fixture\"}}"}]`)
	states := []cass.Decision{
		want("sample report", "missing", "", "assistant"),
		want("fixture builds", "complete", "", "assistant"),
	}
	for _, tc := range []struct {
		name    string
		history []cc.Entry
		entry   cc.Entry
		want    []cass.Decision
	}{
		{"condition registered", nil, attach("goal_status", false, true), []cass.Decision{want("fixture builds", "required", "test run", "harness")}},
		{"condition unmet", nil, attach("goal_status", false, false), []cass.Decision{want("fixture builds", "missing", "test run", "harness")}},
		{"condition met", nil, attach("goal_status", true, false), []cass.Decision{want("fixture builds", "complete", "test run", "harness")}},
		{"other attachment", nil, attach("synthetic_status", true, false), nil},
		{"required by objective", nil, goal, []cass.Decision{want("fixture builds", "required", "", "developer")}},
		{"assistant status transitions", []cc.Entry{goal}, gates, states},
		{"assistant reports evidence", []cc.Entry{goal}, message("assistant", `"Still blocked on the sample report"`), []cass.Decision{want("Blocked precondition", "blocked", "Still blocked on the sample report", "assistant")}},
		{"ordinary conversation", nil, gates, nil},
		{"paired goal result", []cc.Entry{call, result}, gates, states},
		{"unrelated goal-shaped output", []cc.Entry{result}, gates, nil},
		{"empty objective", []cc.Entry{message("developer", `"<untrusted_objective> </untrusted_objective>"`)}, gates, nil},
		{"tool input quotes gate", []cc.Entry{goal}, message("assistant", `[{"type":"tool_use","id":"s","name":"Write","input":{"content":"Missing completion gates:\n- sample report"}}]`), nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var g decisionGates
			for _, e := range tc.history {
				g.observe(e)
			}
			tc.entry.UUID = "fixture-entry"
			tc.entry.Timestamp = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
			for i := range tc.want {
				tc.want[i].EntryUUID = tc.entry.UUID
				tc.want[i].Time = tc.entry.Timestamp
			}
			if got := g.observe(tc.entry); !reflect.DeepEqual(got, tc.want) {
				t.Errorf("decisions = %+v, want %+v", got, tc.want)
			}
		})
	}
}
