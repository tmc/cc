package ccswarm

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tmc/cc"
)

func ExampleSwarm_Participants() {
	s := Swarm{
		Members:   []Member{{Name: "lead", Role: "coordinator"}},
		Subagents: []Member{{Name: "audit", Role: "subagent"}},
	}
	for m := range s.Participants() {
		fmt.Println(m.Name, m.Role)
	}
	// Output:
	// lead coordinator
	// audit subagent
}

// Descriptors in one batch share the last spawnStepIndex. The two tool
// results, however, name distinct children. Each inbox refers to the
// particular result that created its conversation.
func TestParallelInvocations(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "brain", "lead", ".system_generated")
	writeTextFile(t, filepath.Join(dir, "swarm/swarm.json"), `{"swarm_id":"lead"}`)
	writeTextFile(t, filepath.Join(dir, "swarm/members.json"), `{"members":{"coordinator":{"conversation_id":"lead","role":"coordinator"}}}`)
	writeTextFile(t, filepath.Join(dir, "logs/transcript_full.jsonl"), `{"step_index":7,"type":"PLANNER_RESPONSE","source":"MODEL","model":"a","tool_calls":[{"name":"invoke_subagent","args":{"Role":"Review","TypeName":"research","Prompt":"Review one"}},{"name":"invoke_subagent","args":{"Role":"Review","TypeName":"research","Prompt":"Review two"}}]}
{"step_index":8,"type":"GENERIC","status":"DONE","content":"Created the following subagent:\n{\"conversationId\":\"one\"}\nWait for its reply."}
{"step_index":9,"type":"GENERIC","status":"DONE","content":"Created the following subagent:\n{\"conversationId\":\"two\"}\nWait for its reply."}
`)
	for i, id := range []string{"one", "two"} {
		child := filepath.Join(root, "brain", id, ".system_generated")
		writeTextFile(t, filepath.Join(dir, "subagents", id+".json"), fmt.Sprintf(`{"conversationId":%q,"subagentDescriptor":{"typeName":"research","role":"Review"},"spawnStepIndex":9}`, id))
		writeTextFile(t, filepath.Join(child, "messages/msg-"+id+".json"), fmt.Sprintf(`{"id":"msg-%s","sender":"lead","recipient":%q,"timestamp":"2026-12-16T10:11:22.91Z","priority":"MESSAGE_PRIORITY_HIGH","content":"Review %s","sourceMetadata":{"tool":{"conversationId":"lead","stepIndex":%d,"toolCall":{"id":"call_%s","name":"invoke_subagent"}}}}`, id, id, id, 8+i, id))
		writeTextFile(t, filepath.Join(child, "logs/transcript_full.jsonl"), fmt.Sprintf(`{"step_index":0,"type":"SYSTEM_MESSAGE","source":"SYSTEM","content":"<SYSTEM_MESSAGE>\n[Message] timestamp=2026-12-16T10:11:22Z sender=lead priority=MESSAGE_PRIORITY_HIGH content=Review %s\n</SYSTEM_MESSAGE>"}
{"step_index":1,"type":"PLANNER_RESPONSE","source":"MODEL","model":"b","content":"ok"}`, id))
	}
	opts := Options{AntigravityHome: root, Models: true, Activity: true}
	s, err := Read(t.Context(), filepath.Join(root, "brain", "one"), opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Members) != 1 || len(s.Subagents) != 2 || len(s.Inbox) != 2 || len(s.Activity) != 2 {
		t.Fatalf("got %d roster, %d children, %d deliveries, %d actions", len(s.Members), len(s.Subagents), len(s.Inbox), len(s.Activity))
	}
	children, err := cc.Subagents(t.Context(), filepath.Dir(dir))
	if err != nil || len(children) != 2 {
		t.Fatalf("subagents: %d, %v", len(children), err)
	}
	for i, m := range s.Subagents {
		id := m.ConversationID
		if m.SubagentType != "research" || m.SpawnStep == nil || *m.SpawnStep != 9 || m.Name != "Review ("+id+")" || len(m.ModelRuns) != 1 || m.ModelRuns[0].Model != "b" {
			t.Errorf("child = %+v", m)
		}
		a, d := s.Activity[i], s.Inbox[i]
		if a.Tool != "invoke_subagent" || a.Step != 7 || a.ResultStep == nil || *a.ResultStep != 8+i || a.Recipient != id || a.MessageID != d.ID || a.ToolCallID != "call_"+id || a.To != m.Name {
			t.Errorf("action = %+v", a)
		}
		if d.Kind != "invocation" || d.SendStep == nil || *d.SendStep != 7 || d.ToolUseID != a.ToolUseID || d.Model != "a" || d.RecipientStep == nil || *d.RecipientStep != 0 {
			t.Errorf("delivery = %+v", d)
		}
		if children[i].ToolUseID != a.ToolUseID || children[i].AgentID != id || children[i].Entries[0].AgentRole != "research" {
			t.Errorf("child %s did not link to its own call", id)
		}
	}
}

func TestFailedSwitchAndRetry(t *testing.T) {
	entries, err := cc.ReadAll(t.Context(), strings.NewReader(`{"step_index":1,"type":"PLANNER_RESPONSE","source":"MODEL","tool_calls":[{"name":"swarm","args":{"action":"model","name":"worker","model":"b"}}]}
{"step_index":2,"type":"GENERIC","status":"ERROR","content":"Encountered error in step execution: worker is mid-turn"}
{"step_index":3,"type":"PLANNER_RESPONSE","source":"MODEL","tool_calls":[{"name":"swarm","args":{"action":"model","name":"worker","model":"b"}}]}
{"step_index":4,"type":"GENERIC","status":"DONE","content":"{\"status\":\"switched\",\"name\":\"worker\",\"model\":\"b\"}"}`))
	if err != nil {
		t.Fatal(err)
	}
	got := switchCalls("lead", entries)
	if len(got) != 4 || got[1].Status != "ERROR" || got[1].RequestedModel != "b" || got[1].Model != "" || !strings.Contains(got[1].Error, "mid-turn") || got[3].Model != "b" || got[1].ToolUseID == got[3].ToolUseID {
		t.Errorf("model events = %+v", got)
	}
}
