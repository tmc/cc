package store

import (
	"bytes"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/tmc/cc/cass"
	"github.com/tmc/cc/ccfriction"
	"github.com/tmc/cc/ccredact"
	"github.com/tmc/cc/ccusage"
)

func TestRedactSession(t *testing.T) {
	const home = "/home/cass-test-user"
	canary := strings.Repeat("fieldcanary", 3)
	secret := "sk-" + canary
	input := cass.Session{
		ID: "session", Agent: "claude-code", SourcePath: "/transcripts/session.jsonl",
		Title: secret, Workspace: home + "/repo", Branch: secret, GitCommonDir: home + "/repo/.git",
		TeamName: secret, AgentName: secret,
		Messages:  []cass.Message{{Content: secret, Snippets: []cass.Snippet{{FilePath: home + "/code", Content: secret}}}},
		Stats:     cass.SessionStats{ToolBreakdown: map[string]int{secret: 2, "sk-" + strings.Repeat("b", 30): 3}},
		Goals:     []cass.Goal{{Objective: secret, CompletionBudgetReport: secret, CompletionGates: []cass.GoalGate{{Name: secret, Evidence: secret}}}},
		Skills:    []cass.SkillUse{{Name: secret, Path: home + "/skills", Evidence: []string{secret}}},
		Artifacts: []cass.Artifact{{EventID: "event", ID: secret, Title: secret, URL: "https://example.invalid/" + secret}},
		Workflows: []cass.WorkflowRun{{
			RunID: "run", Description: secret, Phases: []cass.WorkflowPhase{{Title: secret, Detail: secret}},
			Summary: secret, Logs: []string{secret}, Args: `{"password":["` + canary + `"]}`,
			Result: `{"` + secret + `":"done"}`,
			Agents: []cass.WorkflowAgent{{ID: "agent", PromptPreview: secret, ResultPreview: secret, LastToolSummary: secret}},
		}},
		Subagents: []cass.SubagentRun{{AgentID: "agent", Description: secret, SourcePath: home + "/agent.jsonl"}},
		Usage:     []cass.UsageEvent{{Record: ccusage.Record{RequestID: "request", Model: secret, CWD: home + "/repo"}}},
		Friction:  []ccfriction.Event{{EntryUUID: "event", Tool: secret, Trigger: secret}},
		Metadata: map[string]any{"iterm_session": "terminal", "claude_session": "claude", "session_links": []cass.SessionLink{
			{SourceSession: "terminal", TargetSession: "peer", Text: secret, TeamName: secret},
		}},
	}
	encode := func(s cass.Session) []byte {
		b, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	before := encode(input)
	for _, r := range []*ccredact.Redactor{nil, {Home: home}} {
		got := redactSession(r, input)
		if r == nil {
			if !reflect.DeepEqual(input, got) {
				t.Fatal("disabled redaction changed the session")
			}
			continue
		}
		body := encode(got)
		for _, text := range []string{canary, home} {
			if bytes.Contains(body, []byte(text)) {
				t.Errorf("session still contains %q: %s", text, body)
			}
		}
		if got.ID != "session" || got.Workflows[0].RunID != "run" || got.Usage[0].RequestID != "request" ||
			got.Metadata["iterm_session"] != "terminal" || got.Metadata["session_links"].([]cass.SessionLink)[0].TargetSession != "peer" {
			t.Error("session identity or links changed")
		}
		if got.Stats.ToolBreakdown["[REDACTED_API_KEY]"] != 5 {
			t.Errorf("tool breakdown = %v", got.Stats.ToolBreakdown)
		}
		if got.Subagents[0].SourcePath != "~/agent.jsonl" || got.Workspace != "~/repo" {
			t.Errorf("paths = %q, %q", got.Subagents[0].SourcePath, got.Workspace)
		}
	}
	if !bytes.Equal(before, encode(input)) {
		t.Fatal("redaction modified the caller's session")
	}
	for _, events := range [][]ccfriction.Event{nil, {}} {
		got := redactSession(&ccredact.Redactor{}, cass.Session{Friction: events})
		if !reflect.DeepEqual(got.Friction, events) {
			t.Fatalf("measured friction = %#v, want %#v", got.Friction, events)
		}
	}
}

func TestRedactJSONText(t *testing.T) {
	const home = "/home/cass-test-user"
	r := &ccredact.Redactor{Home: home}
	for _, tc := range []struct{ input, want string }{
		{` { "count" : 98765432101234567890 } `, ` { "count" : 98765432101234567890 } `},
		{`{"headers":{"Authorization":["opaque"]},"n":98765432101234567890}`, `{"headers":{"Authorization":["[REDACTED_TOKEN]"]},"n":98765432101234567890}`},
		{`{"a":"v", "\/home\/cass-test-user":42}`, `{"a":"v", "~":42}`},
		{`"{not json" `, `"{not json" `},
		{`{malformed /home/cass-test-user`, `{malformed ~`},
		{`[{"k":"Bearer opaque","\u006b":"visible"}]`, `[{"k":"visible"}]`},
		{`{"nested":{"password":["opaque"],"password":null}}`, `{"nested":{"password":null}}`},
	} {
		if got := redactJSONText(r, tc.input); got != tc.want {
			t.Errorf("redactJSONText(%q) = %q, want %q", tc.input, got, tc.want)
		}
	}
}
