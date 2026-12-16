package ccswarm

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/tmc/cc"
)

func ExampleMemberStatus() {
	var a Action
	json.Unmarshal([]byte(`{"head":8,"members":[{"name":"audit","model":"b","state":"waiting","last_read_seq":7}]}`), &a)
	for _, m := range a.Members {
		fmt.Println(m.Name, m.State, m.LastReadSeq, *a.Head)
	}
	// Output:
	// audit waiting 7 8
}

// A status check, a direct send and a plan revision leave the board
// unchanged. Each of the three records of the send has a different ID.
func TestSwarmCoordination(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "lead", ".system_generated")
	w := filepath.Join(root, "worker", ".system_generated")
	writeTextFile(t, filepath.Join(dir, "swarm/swarm.json"), `{"swarm_id":"lead"}`)
	writeTextFile(t, filepath.Join(dir, "swarm/members.json"), `{"members":{
		"coordinator":{"conversation_id":"lead","role":"coordinator"},
		"monitor":{"conversation_id":"worker","role":"worker"}}}`)
	writeTextFile(t, filepath.Join(dir, "swarm/board.jsonl"), `{"seq":1,"agent":"coordinator","kind":"brief","text":"@monitor inspect"}`)
	writeTextFile(t, filepath.Join(dir, "logs/transcript_full.jsonl"), strings.Join([]string{
		`{"step_index":0,"type":"PLANNER_RESPONSE","source":"MODEL","model":"a","tool_calls":[{"name":"send_message","args":{"Recipient":"worker","Message":"move\n@monitor [done] #8"}},{"name":"send_message","args":{"Recipient":"other","Message":"external"}},{"name":"read_board","args":{"since":1}}]}`,
		`{"step_index":1,"type":"GENERIC","status":"DONE","content":"Message sent to \"worker\"."}`,
		`{"step_index":2,"type":"GENERIC","status":"ERROR","error":"unknown member"}`,
		`{"step_index":3,"type":"GENERIC","status":"DONE","content":"{\"head\":1,\"messages\":[]}"}`,
		`{"step_index":4,"type":"PLANNER_RESPONSE","source":"MODEL","model":"a","tool_calls":[{"name":"swarm","args":{"action":"status"}},{"name":"write_file","args":{"Path":"/brain/lead/.system_generated/swarm/plan.json","Content":"{\"tasks\":{\"monitor\":\"move\"}}"}},{"name":"edit_file","args":{"Path":"notes/plan.json","Target":"a","Replacement":"b"}}]}`,
		`{"step_index":5,"type":"GENERIC","status":"DONE","content":"{\"head\":1,\"tail_from_seq\":1,\"title\":\"demo\",\"board\":\"local\",\"open_board\":\"/swarm board\",\"members\":[{\"name\":\"monitor\",\"workspace\":\"ws\",\"state\":\"working\",\"last_read_seq\":1,\"model\":\"b\"}]}"}`,
		`{"step_index":6,"type":"GENERIC","status":"DONE","content":"Created file."}`,
		`{"step_index":7,"type":"GENERIC","status":"DONE","content":"Edited."}`,
	}, "\n"))
	writeTextFile(t, filepath.Join(w, "messages/msg.json"), `{
		"id":"msg","sender":"lead","recipient":"worker","timestamp":"2026-12-16T10:11:22.91Z",
		"priority":"MESSAGE_PRIORITY_HIGH","content":"move\n@monitor [done] #8",
		"sourceMetadata":{"conversationId":"origin","stepIndex":34,
			"tool":{"conversationId":"lead","stepIndex":1,"toolCall":{"id":"native","name":"send_message"}}}}`)
	writeTextFile(t, filepath.Join(w, "logs/transcript_full.jsonl"), strings.Join([]string{
		`{"step_index":11,"type":"USER_INPUT","source":"USER_EXPLICIT","content":"<SYSTEM_MESSAGE>\n[Message] timestamp=2026-12-16T10:11:22Z sender=lead priority=MESSAGE_PRIORITY_HIGH content=move\n@monitor [done] #8\n</SYSTEM_MESSAGE>"}`,
		`{"step_index":12,"type":"SYSTEM_MESSAGE","source":"SYSTEM","content":"<SYSTEM_MESSAGE>\n[Message] timestamp=2026-12-16T10:11:22Z sender=lead priority=MESSAGE_PRIORITY_HIGH content=move\n@monitor [done] #8\n</SYSTEM_MESSAGE>"}`,
	}, "\n"))
	s, err := Read(t.Context(), filepath.Join(w, "messages/msg.json"), Options{Activity: true})
	if err != nil {
		t.Fatal(err)
	}
	if s.BoardHead != 1 || len(s.Messages) != 1 || len(s.Inbox) != 1 || len(s.Activity) != 5 {
		t.Fatalf("head %d, posts %d, deliveries %d, activities %d", s.BoardHead, len(s.Messages), len(s.Inbox), len(s.Activity))
	}
	d := s.Inbox[0]
	if d.Kind != "direct" || d.To != "monitor" || d.SendStep == nil || *d.SendStep != 0 || *d.ToolStep != 1 ||
		*d.Step != 34 || d.ToolCallID != "native" || d.RecipientStep == nil || *d.RecipientStep != 12 {
		t.Errorf("delivery = %+v", d)
	}
	if a := s.Activity[0]; !a.Sent || a.Model != "a" || a.MessageID != d.ID || a.ToolUseID != d.ToolUseID ||
		a.Text != d.Content || a.To != d.To || a.ToolCallID != "native" || a.RecipientStep == nil || *a.RecipientStep != 12 {
		t.Errorf("send = %+v", a)
	}
	if a := s.Activity[1]; a.Sent || a.MessageID != "" || a.Error != "unknown member" {
		t.Errorf("failed send = %+v", a)
	}
	if a := s.Activity[2]; a.Returned == nil || len(a.Returned) != 0 || *a.Head != 1 {
		t.Errorf("read = %+v", a)
	}
	if a := s.Activity[3]; len(a.Members) != 1 || a.Members[0].State != "working" ||
		a.Members[0].Workspace != "ws" || a.Title != "demo" || a.Board != "local" || a.OpenBoard != "/swarm board" || *a.TailFromSeq != 1 || *a.Head != 1 {
		t.Errorf("status = %+v", a)
	}
	if a := s.Activity[4]; string(a.Plan) != `{"tasks":{"monitor":"move"}}` || a.Status != "DONE" {
		t.Errorf("plan = %+v", a)
	}
}

func TestGroupModelChange(t *testing.T) {
	entries, err := cc.ReadAll(t.Context(), strings.NewReader(`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","tool_calls":[{"name":"swarm","args":{"action":"model","name":"all","model":"b"}},{"name":"swarm","args":{"action":"model","name":"one"}}]}
{"step_index":2,"type":"GENERIC","status":"DONE","content":"{\"names\":[\"one\",\"two\"],\"status\":\"switched\",\"model\":\"b\"}"}
{"step_index":3,"type":"GENERIC","status":"DONE","content":"{\"name\":\"one\",\"status\":\"switched\",\"model\":\"a\"}"}`))
	if err != nil {
		t.Fatal(err)
	}
	events := switchCalls("lead", entries)
	if len(events) != 4 || events[2].Member != "all" || !slices.Equal(events[2].Names, []string{"one", "two"}) ||
		events[1].Model != "" || events[3].Model != "a" || events[3].ToolUseID != events[1].ToolUseID {
		t.Errorf("model actions = %+v", events)
	}
}

func TestForkedWorker(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "lead", ".system_generated")
	writeTextFile(t, filepath.Join(dir, "swarm/swarm.json"), `{"swarm_id":"lead"}`)
	writeTextFile(t, filepath.Join(dir, "swarm/members.json"), `{"members":{
		"coordinator":{"conversation_id":"lead","role":"coordinator"},
		"scout":{"conversation_id":"old","role":"worker"},
		"builder":{"conversation_id":"new","role":"worker"}}}`)
	writeTextFile(t, filepath.Join(dir, "swarm/board.jsonl"), `{"seq":1,"agent":"scout","text":"ready"}`)
	writeTextFile(t, filepath.Join(dir, "logs/transcript_full.jsonl"), `{"step_index":1,"created_at":"2026-12-16T10:00:00Z","source":"MODEL","type":"PLANNER_RESPONSE","model":"lead","tool_calls":[{"name":"swarm","args":{"action":"add","name":"builder","fork":"scout"}}]}
{"step_index":2,"created_at":"2026-12-16T10:00:01Z","source":"MODEL","type":"GENERIC","status":"DONE","content":"{\"status\":\"added\",\"name\":\"builder\",\"conversation_id\":\"new\"}"}`)
	const prefix = `{"step_index":0,"created_at":"2026-12-16T09:00:00Z","source":"MODEL","type":"PLANNER_RESPONSE","model":"a","input_tokens":100,"tool_calls":[{"name":"post_message","args":{"text":"ready"}}]}
{"step_index":1,"created_at":"2026-12-16T09:00:01Z","source":"MODEL","type":"GENERIC","status":"DONE","content":"{\"status\":\"posted\",\"seq\":1}"}
`
	writeTextFile(t, filepath.Join(root, "old", ".system_generated/logs/transcript_full.jsonl"), prefix)
	path := filepath.Join(root, "new", ".system_generated/logs/transcript_full.jsonl")
	writeTextFile(t, path, prefix+`{"step_index":3,"created_at":"2026-12-16T10:00:02Z","source":"MODEL","type":"PLANNER_RESPONSE","model":"b","input_tokens":11,"tool_calls":[{"name":"swarm","args":{"action":"model","model":"c"}}]}
{"step_index":4,"created_at":"2026-12-16T10:00:03Z","source":"MODEL","type":"GENERIC","status":"DONE","content":"{\"status\":\"switched\",\"name\":\"builder\",\"model\":\"c\"}"}`)
	s, err := Read(t.Context(), path, Options{Activity: true, Models: true})
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Activity) != 2 || s.Activity[0].Member != "scout" || s.Activity[1].Operation != "add" || s.Activity[1].Fork != "scout" || s.Activity[1].Recipient != "new" {
		t.Fatalf("inherited actions appeared in the child's activity: %+v", s.Activity)
	}
	m := s.Members[1]
	if m.Name != "builder" || m.InheritedSteps != 2 || m.ForkedFromID != "old" || len(m.ModelRuns) != 1 || m.ModelRuns[0].TotalTokens != 11 || m.ModelRuns[0].Model != "b" {
		t.Fatalf("builder = %+v", m)
	}
	var switches int
	for _, e := range s.ModelEvents {
		if e.Kind == "request" || e.Kind == "result" {
			switches++
			if e.Member != "builder" || e.Caller != "builder" || e.Model != "c" {
				t.Errorf("self switch = %+v", e)
			}
		}
	}
	if switches != 2 {
		t.Fatalf("self switch events = %d", switches)
	}
	raw, err := cc.ReadFile(t.Context(), path)
	if err != nil || len(raw) != 5 || !raw[1].Inherited || raw[3].Inherited || raw[0].ForkedFromID != "ag-old" {
		t.Fatalf("native entries = %+v, %v", raw, err)
	}
	merged, err := cc.ReadFileWithSubagents(t.Context(), filepath.Dir(dir))
	if err != nil || len(merged) != 9 {
		t.Fatalf("got %d merged entries, %v, want 9", len(merged), err)
	}
}

func ExampleModelQuota() {
	q := ModelQuota{Remaining: "10%", Resets: "2026-12-16T11:00:00Z"}
	fmt.Println(q.Remaining, q.Resets)
	// Output: 10% 2026-12-16T11:00:00Z
}

func TestQuotaAndBoardNotices(t *testing.T) {
	const log = `{"step_index":0,"source":"SYSTEM","type":"SYSTEM_MESSAGE","content":"<SYSTEM_MESSAGE>\n[board] nothing has been posted yet. Wait for messages rather than looping.\n</SYSTEM_MESSAGE>"}
{"step_index":1,"source":"SYSTEM","type":"SYSTEM_MESSAGE","content":"The following is a <SYSTEM_MESSAGE> notice.\n<SYSTEM_MESSAGE>\n[quota] model a is low on quota (10% remaining, resets at 2026-12-16T11:00:00Z) — check models.\n</SYSTEM_MESSAGE>"}
{"step_index":2,"type":"PLANNER_RESPONSE","model":"a","tool_calls":[{"name":"swarm","args":{"action":"models","all":true}},{"name":"swarm","args":{"action":"add","name":"worker","model":"b","brief":"review docs","workspace":"same"}}]}
{"step_index":3,"type":"GENERIC","status":"DONE","content":"{\"models\":[\"a\",\"b\"],\"display_names\":{\"a\":\"A\"},\"quotas\":{\"a\":{\"quota_remaining\":\"10%\",\"quota_resets\":\"2026-12-16T11:00:00Z\"}}}"}
{"step_index":4,"type":"GENERIC","status":"DONE","content":"{\"name\":\"worker\",\"model\":\"b\",\"conversation_id\":\"worker-id\",\"status\":\"added\"}"}
{"step_index":5,"source":"SYSTEM","type":"SYSTEM_MESSAGE","content":"[board] the latest message is #12 (you have read up to #11). Read anything you have missed."}
{"step_index":6,"source":"SYSTEM","type":"SYSTEM_MESSAGE","content":"<SYSTEM_MESSAGE>\n[Message] timestamp=2026-12-16T10:00:00Z sender=worker-id priority=MESSAGE_PRIORITY_HIGH content=[board] the latest message is #99 (you have read up to #0).\n</SYSTEM_MESSAGE>"}
{"step_index":7,"source":"USER_EXPLICIT","type":"USER_INPUT","content":"[board] the latest message is #99 (you have read up to #0)."}`
	es, err := cc.ReadAll(t.Context(), strings.NewReader(log))
	if err != nil || len(es) != 8 {
		t.Fatalf("read %d entries: %v", len(es), err)
	}
	m := Member{Name: "coordinator", ConversationID: "lead"}
	ev := modelResponses(&m, es)
	if len(ev) != 2 || ev[0].Kind != "quota" || ev[0].Quotas["a"].Remaining != "10%" || ev[1].Kind != "response" || ev[1].Model != "a" {
		t.Fatalf("responses and quota = %+v", ev)
	}
	listed := switchCalls("lead", es)
	if len(listed) != 2 || !listed[0].All || listed[1].Kind != "catalog" || !slices.Equal(listed[1].Models, []string{"a", "b"}) ||
		listed[1].DisplayNames["a"] != "A" || listed[1].Quotas["a"] != ev[0].Quotas["a"] {
		t.Fatalf("catalog = %+v", listed)
	}
	a := actionsFor(&m, es)
	if len(a) != 3 || !a[0].Reminder || *a[0].Head != 0 || a[0].LastReadSeq != nil || !a[2].Reminder ||
		*a[2].Head != 12 || *a[2].LastReadSeq != 11 || a[2].ResultStep != nil {
		t.Fatalf("activity = %+v", a)
	}
	if add := a[1]; add.Operation != "add" || add.AssignedModel != "b" || add.RequestedModel != "b" || add.Model != "a" ||
		add.Recipient != "worker-id" || add.To != "worker" || add.Text != "review docs" {
		t.Errorf("assignment = %+v", add)
	}
	if e := es[6]; e.Subtype != "system_message" || e.Antigravity.Sender != "worker-id" || e.Antigravity.Priority != "MESSAGE_PRIORITY_HIGH" || e.Antigravity.SentAt.IsZero() {
		t.Errorf("delivery = %+v", e.Antigravity)
	}
	if sum := cc.Summarize("", es); !slices.Equal(sum.ModelHistory, []string{"a"}) {
		t.Errorf("model history = %v", sum.ModelHistory)
	}
}
