package ccotel_test

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/tmc/cc"
	"github.com/tmc/cc/ccotel"
)

func spawnEntry(session, name, toolID string) cc.Entry {
	blocks := fmt.Sprintf(`[{"type":"tool_use","id":%q,"name":%q,"input":{}}]`, toolID, name)
	return cc.Entry{
		UUID: "entry-" + toolID, Type: "assistant", SessionID: session,
		Message: &cc.Message{Role: "assistant", ID: "msg-" + toolID, Model: "test", Content: json.RawMessage(blocks)},
	}
}

func childPrompt(session string) cc.Entry {
	return cc.Entry{Type: "user", SessionID: session, Message: &cc.Message{Role: "user", Content: json.RawMessage(`"hello"`)}}
}

func agentSpans(t *testing.T, parent []cc.Entry, opts ccotel.Options) []span {
	t.Helper()
	data, _ := export(t, parent, opts)
	return readSpans(t, data)
}

func checkSpawn(t *testing.T, child, tool span) {
	t.Helper()
	if child.TraceID == tool.TraceID && child.ParentSpanID != tool.SpanID {
		t.Errorf("%s parent = %q, want %q", child.Name, child.ParentSpanID, tool.SpanID)
	}
	if child.TraceID != tool.TraceID && child.ParentSpanID != "" {
		t.Errorf("%s parent = %q in a separate trace", child.Name, child.ParentSpanID)
	}
	if !child.linksTo(tool) {
		t.Errorf("%s does not link to %s (%s/%s)", child.Name, tool.Name, tool.TraceID, tool.SpanID)
	}
}

func TestNestedAgentJoins(t *testing.T) {
	entries := []cc.Entry{spawnEntry("session", "Task", "top-call")}
	top := cc.Subagent{
		AgentID: "top", ToolUseID: "top-call", ParentSessionID: "session",
		Meta:    cc.SubagentMeta{ParentAgentID: "agent-root", AgentType: "planner", SpawnDepth: 1},
		Entries: []cc.Entry{spawnEntry("session", "Agent", "worker-call")},
	}
	worker := cc.Subagent{
		AgentID: "worker", ToolUseID: "worker-call", ParentSessionID: "session",
		Meta:    cc.SubagentMeta{ParentAgentID: "agent-top", AgentType: "reviewer", SpawnDepth: 2},
		Entries: []cc.Entry{childPrompt("session")},
	}
	all := agentSpans(t, entries, ccotel.Options{Harness: "claude-code", Subagents: []cc.Subagent{worker, top}})
	checkSpawn(t, named(t, all, "invoke_agent planner"), named(t, all, "execute_tool Task"))
	checkSpawn(t, named(t, all, "invoke_agent reviewer"), named(t, all, "execute_tool Agent"))
}

func TestInlineAgentNotification(t *testing.T) {
	notice := func(id string) string {
		return "<task-notification><task-id>kid</task-id><tool-use-id>" + id + "</tool-use-id></task-notification>"
	}
	queue := func(id string) cc.Entry {
		return cc.Entry{Type: "queue-operation", Operation: "enqueue", SessionID: "s", Content: notice(id)}
	}
	quote, _ := json.Marshal(notice("one"))
	text := cc.Entry{Type: "user", SessionID: "s", Message: &cc.Message{Role: "user", Content: quote}}
	for _, tt := range []struct {
		name   string
		events []cc.Entry
		joined bool
	}{
		{"queue", []cc.Entry{queue("one")}, true},
		{"user text", []cc.Entry{text}, false},
		{"ambiguous", []cc.Entry{queue("one"), queue("two")}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			kid := childPrompt("s")
			kid.AgentID, kid.IsSidechain = "kid", true
			entries := []cc.Entry{spawnEntry("s", "Task", "one"), spawnEntry("s", "Agent", "two"), kid}
			all := agentSpans(t, append(entries, tt.events...), ccotel.Options{Harness: "claude-code"})
			child := named(t, all, "invoke_agent subagent")
			if tt.joined {
				checkSpawn(t, child, named(t, all, "execute_tool Task"))
				return
			}
			for _, tool := range []span{named(t, all, "execute_tool Task"), named(t, all, "execute_tool Agent")} {
				if child.ParentSpanID == tool.SpanID || child.linksTo(tool) {
					t.Errorf("attributed child to %s", tool.Name)
				}
			}
		})
	}
}

func TestCodexAgentJoin(t *testing.T) {
	entries := []cc.Entry{
		spawnEntry("parent", "spawn_agent", "spawn-one"),
		{Type: "user", SessionID: "parent", Message: &cc.Message{
			Role: "user", Content: json.RawMessage(`[{"type":"tool_result","tool_use_id":"spawn-one","content":"{\"agent_id\":\"child\",\"nickname\":\"Scout\"}"}]`),
		}},
	}
	for _, parentID := range []string{"parent", "unrelated"} {
		t.Run(parentID, func(t *testing.T) {
			kid := cc.Subagent{
				AgentID: "child", ParentSessionID: parentID,
				Entries: []cc.Entry{
					{Type: "system", Subtype: "session_meta", SessionID: "child", ParentThreadID: parentID},
					childPrompt("child"),
				},
			}
			all := agentSpans(t, entries, ccotel.Options{Harness: "codex", Subagents: []cc.Subagent{kid}})
			tool := named(t, all, "execute_tool spawn_agent")
			child := named(t, all, "invoke_agent subagent")
			if tool.TraceID == child.TraceID {
				t.Fatal("expected distinct parent and child traces")
			}
			if parentID == "parent" {
				checkSpawn(t, child, tool)
			} else if child.linksTo(tool) || child.ParentSpanID == tool.SpanID {
				t.Error("spawn result linked to a child from a different parent")
			}
		})
	}
}

func TestAgentParentCycle(t *testing.T) {
	top := cc.Subagent{
		AgentID: "a", ToolUseID: "spawn-a", Meta: cc.SubagentMeta{ParentAgentID: "b"},
		Entries: []cc.Entry{spawnEntry("s", "Task", "spawn-b")},
	}
	child := cc.Subagent{
		AgentID: "b", ToolUseID: "spawn-b", Meta: cc.SubagentMeta{ParentAgentID: "a"},
		Entries: []cc.Entry{spawnEntry("s", "Task", "spawn-a")},
	}
	all := agentSpans(t, []cc.Entry{childPrompt("s")}, ccotel.Options{Harness: "claude-code", Subagents: []cc.Subagent{top, child}})
	parent := make(map[string]string)
	for _, s := range all {
		parent[s.SpanID] = s.ParentSpanID
	}
	for _, s := range all {
		for id, n := s.SpanID, 0; id != ""; id, n = parent[id], n+1 {
			if n >= len(all) {
				t.Fatalf("cycle in parent chain for span %s (%s)", s.Name, s.SpanID)
			}
		}
	}
}

func TestStandaloneAgent(t *testing.T) {
	kid := spawnEntry("s", "Task", "t")
	kid.IsSidechain, kid.AgentID = true, "worker"
	all := agentSpans(t, []cc.Entry{{Type: "system", SessionID: "s"}, kid}, ccotel.Options{Harness: "claude-code"})
	root := named(t, all, "invoke_agent claude-code")
	if root.ParentSpanID != "" {
		t.Errorf("standalone root has parent %q", root.ParentSpanID)
	}
	var agents int
	for _, s := range all {
		if strings.HasPrefix(s.Name, "invoke_agent ") {
			agents++
		}
	}
	if agents != 1 {
		t.Errorf("standalone export has %d agent spans", agents)
	}
}
