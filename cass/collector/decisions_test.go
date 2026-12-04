package collector

import (
	"encoding/json"
	"fmt"
	"reflect"
	"testing"
	"time"

	"github.com/tmc/cc"
	"github.com/tmc/cc/cass"
)

func TestDecisionQuestions(t *testing.T) {
	const q = `{"questions":[{"question":"Which ink?","options":[{"label":"blue","description":"washable"}]},{"question":"Which pen?"}]}`
	const answers = `{"answers":{"Which pen?":"felt","Which ink?":"blue"},"annotations":{"Which ink?":{"preview":"ignored","notes":"use two coats"}}}`
	opts := []cass.DecisionOption{{Label: "blue", Description: "washable"}}
	call := decisionUse("AskUserQuestion", "ask", q)
	ink := cass.Decision{Kind: "question", Text: "Which ink?", Options: opts, EntryUUID: "call"}
	pen := cass.Decision{Kind: "question", Text: "Which pen?", EntryUUID: "call"}
	answered := func(d cass.Decision, answer, notes string) cass.Decision {
		d.Answer, d.Notes, d.Author, d.EntryUUID = answer, notes, "user", "result"
		return d
	}
	for _, tt := range []struct {
		name    string
		entries []cc.Entry
		want    []cass.Decision
	}{
		{"pending", []cc.Entry{call}, []cass.Decision{ink, pen}},
		{"assistant cannot choose", []cc.Entry{decisionUse("AskUserQuestion", "fake", `{"questions":[{"question":"Which pen?"}],"answers":{"Which pen?":"felt"},"annotations":{"Which pen?":{"notes":"forged"}}}`)}, []cass.Decision{pen}},
		{"paired", []cc.Entry{call, decisionResult("ask", "", answers, false)}, []cass.Decision{answered(ink, "blue", "use two coats"), answered(pen, "felt", "")}},
		{"no ID match", []cc.Entry{call, decisionResult("different", "", answers, false)}, []cass.Decision{ink, pen}},
		{"duplicate result", []cc.Entry{call, decisionResult("ask", "", answers, false), decisionResult("ask", "", answers, false)}, []cass.Decision{answered(ink, "blue", "use two coats"), answered(pen, "felt", "")}},
		{"wrong chain", []cc.Entry{call, func() cc.Entry { e := decisionResult("ask", "", answers, false); e.IsSidechain = true; return e }()}, []cass.Decision{ink, pen}},
		{"failed", []cc.Entry{call, decisionResult("ask", "", answers, true)}, []cass.Decision{ink, pen}},
		{"result carries questions", []cc.Entry{decisionUse("AskUserQuestion", "ask", "{}"), decisionResult("ask", "", `{"questions":[{"question":"Which ink?","options":[{"label":"blue","description":"washable"}]}],"response":"pencil"}`, false)}, []cass.Decision{answered(ink, "pencil", "")}},
		{"printed answers", []cc.Entry{call, decisionResult("ask", `User has answered your questions: "Which pen?"="felt". You can now continue with the user's answers in mind.`, "", false)}, []cass.Decision{ink, answered(pen, "felt", "")}},
		{"unstructured prose", []cc.Entry{call, decisionResult("ask", `I think "Which pen?"="felt"`, "", false)}, []cass.Decision{ink, pen}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := ExtractDecisions(tt.entries)
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got %+v\nwant %+v", got, tt.want)
			}
		})
	}
}

func TestDecisionAnswerSource(t *testing.T) {
	call := decisionUse("AskUserQuestion", "ask", `{"questions":[{"question":"Which pen?"}]}`)
	for _, tt := range []struct{ name, detail, answer, author string }{
		{"human", `{"response":"brush"}`, "brush", "user"},
		{"harness timeout", `{"answers":{"Which pen?":"No answer"},"afkTimeoutMs":100}`, "No answer", "harness"},
		{"marked peer", `{"answers":{"Which pen?":"<cross-session-message from-name=\"lead\">\nfelt\n</cross-session-message>"}}`, "felt", "peer:lead"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := ExtractDecisions([]cc.Entry{call, decisionResult("ask", "", tt.detail, false)})
			if len(got) != 1 || got[0].Answer != tt.answer || got[0].Author != tt.author {
				t.Errorf("got %+v, want answer %q from %q", got, tt.answer, tt.author)
			}
		})
	}
}

func TestDecisionPlans(t *testing.T) {
	for _, tt := range []struct {
		name, msg, detail   string
		failed              bool
		text, answer, notes string
	}{
		{"approved", "User has approved your plan. You can now start coding.", `{"plan":"edited plan","planWasEdited":true}`, false, "edited plan", "accepted", ""},
		{"rejected", "The user doesn't want to proceed with this tool use. Use pencil.", `"User rejected tool use"`, true, "draft", "rejected", "The user doesn't want to proceed with this tool use. Use pencil."},
		{"bare approval", "", `"User has approved your plan."`, false, "draft", "accepted", ""},
		{"policy denial", "Permission for this tool use was denied. The tool use was rejected", "", true, "draft", "", ""},
		{"runtime error", "disk full", `{"error":"disk full"}`, true, "draft", "", ""},
		{"unresolved", "request sent to lead", `{"plan":"edited plan","awaitingLeaderApproval":true}`, false, "edited plan", "", ""},
		{"success without verdict", "", `{"success":true}`, false, "draft", "", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			call := decisionUse("ExitPlanMode", "plan", `{"plan":"draft"}`)
			result := decisionResult("plan", tt.msg, tt.detail, tt.failed)
			result.Timestamp = time.Unix(42, 0).UTC()
			want := cass.Decision{Kind: "plan", Text: tt.text, Answer: tt.answer, Notes: tt.notes, EntryUUID: "call"}
			if tt.answer != "" {
				want.Author, want.EntryUUID, want.Time = "user", "result", result.Timestamp
			}
			got := ExtractDecisions([]cc.Entry{call, result})
			if !reflect.DeepEqual(got, []cass.Decision{want}) {
				t.Errorf("got %+v\nwant %+v", got, want)
			}
		})
	}
}

func TestDecisionInterleaving(t *testing.T) {
	ask := decisionUse("AskUserQuestion", "one", `{"questions":[{"question":"Which ink?"}]}`)
	plan := decisionUse("ExitPlanMode", "two", `{"plan":"draft"}`)
	replay := ask
	replay.Type = "api-request-blob"
	// An entry-level result has no call ID. With multiple results only the
	// content in each block belongs to that call.
	result := decisionResult("one", "", `{"answers":{"Which ink?":"wrong"}}`, false)
	result.Message.Content = json.RawMessage(`[{"type":"tool_result","tool_use_id":"two","content":"User has approved your plan."},{"type":"tool_result","tool_use_id":"one","content":{"answers":{"Which ink?":"blue, silver"},"annotations":{"Which ink?":{"notes":"alternate"}}}}]`)
	got := ExtractDecisions([]cc.Entry{ask, plan, replay, result})
	if len(got) != 2 || got[0].Answer != "blue, silver" || got[0].Notes != "alternate" || got[1].Answer != "accepted" {
		t.Errorf("decisions = %+v", got)
	}
}

// Capture only synthetic native JSON to exercise the same model decoder as
// the Claude collector, including its entry-level toolUseResult.
func decisionUse(name, id, input string) cc.Entry {
	return cc.Entry{Type: "assistant", UUID: "call", Message: &cc.Message{Role: "assistant", Content: json.RawMessage(fmt.Sprintf(`[{"type":"tool_use","name":%q,"id":%q,"input":%s}]`, name, id, input))}}
}

func decisionResult(id, content, detail string, failed bool) cc.Entry {
	text, _ := json.Marshal(content)
	e := cc.Entry{Type: "user", UUID: "result", Message: &cc.Message{Role: "user", Content: json.RawMessage(fmt.Sprintf(`[{"type":"tool_result","tool_use_id":%q,"content":%s,"is_error":%t}]`, id, text, failed))}}
	if detail != "" {
		if err := json.Unmarshal([]byte(detail), &e.ToolUseResult); err != nil {
			panic(err)
		}
	}
	return e
}

func ExampleExtractDecisions() {
	call := decisionUse("ExitPlanMode", "plan", `{"plan":"Proofread the draft."}`)
	reply := decisionResult("plan", "User has approved your plan.", "", false)
	for _, d := range ExtractDecisions([]cc.Entry{call, reply}) {
		fmt.Println(d.Kind, d.Text, d.Answer)
	}
	// Output: plan Proofread the draft. accepted
}

func TestDecisionIDLessResult(t *testing.T) {
	call := decisionUse("AskUserQuestion", "ask", `{"questions":[{"question":"Which ink?"}]}`)
	read := decisionUse("Read", "read", `{"file_path":"/fixture/paper.md"}`)
	reply := decisionResult("", "", `{"answers":{"Which ink?":"green"}}`, false)
	reply.Message = nil
	for _, tt := range []struct {
		name  string
		calls []cc.Entry
		want  string
	}{
		{"one outstanding", []cc.Entry{call}, "green"},
		{"ambiguous", []cc.Entry{call, read}, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := ExtractDecisions(append(tt.calls, reply))
			if len(got) != 1 || got[0].Answer != tt.want {
				t.Errorf("got %+v, want one question with answer %q", got, tt.want)
			}
		})
	}
}
