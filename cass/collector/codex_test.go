package collector

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	cc "github.com/tmc/cc"
	"github.com/tmc/cc/cass"
)

func TestCodexDetectAndScan(t *testing.T) {
	tmp := t.TempDir()
	codexHome := filepath.Join(tmp, ".codex")
	sessionsDir := filepath.Join(codexHome, "sessions", "2026", "02", "25")
	if err := os.MkdirAll(sessionsDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	t.Setenv("CODEX_HOME", codexHome)

	cliPath := filepath.Join(sessionsDir, "rollout-2026-02-25T10-00-00-cli.jsonl")
	appPath := filepath.Join(sessionsDir, "rollout-2026-02-25T11-00-00-app.jsonl")

	writeCollectorJSONL(t, cliPath,
		map[string]any{
			"timestamp": "2026-02-25T10:00:00Z",
			"type":      "session_meta",
			"payload": map[string]any{
				"id":          "codex-cli-session",
				"cwd":         "/work/cli",
				"originator":  "codex_cli_rs",
				"source":      "cli",
				"cli_version": "0.58.0",
			},
		},
		map[string]any{
			"timestamp": "2026-02-25T10:00:01Z",
			"type":      "response_item",
			"payload": map[string]any{
				"type": "message",
				"role": "user",
				"content": []map[string]any{
					{"type": "input_text", "text": "cli prompt"},
				},
			},
		},
	)
	writeCollectorJSONL(t, appPath,
		map[string]any{
			"timestamp": "2026-02-25T11:00:00Z",
			"type":      "session_meta",
			"payload": map[string]any{
				"id":          "codex-app-session",
				"cwd":         "/work/app",
				"originator":  "Codex Desktop",
				"source":      "vscode",
				"cli_version": "0.104.0-alpha.1",
			},
		},
		map[string]any{
			"timestamp": "2026-02-25T11:00:01Z",
			"type":      "response_item",
			"payload": map[string]any{
				"type": "message",
				"role": "user",
				"content": []map[string]any{
					{"type": "input_text", "text": "app prompt"},
				},
			},
		},
	)

	c := &Codex{}
	det, err := c.Detect(context.Background())
	if err != nil {
		t.Fatalf("Detect: %v", err)
	}
	if !det.Found {
		t.Fatalf("Detect.Found = false, want true")
	}
	if len(det.Paths) != 1 || det.Paths[0] != filepath.Join(codexHome, "sessions") {
		t.Fatalf("Detect.Paths = %#v", det.Paths)
	}

	ch := make(chan cass.Session, 8)
	go func() {
		_ = c.Scan(context.Background(), cass.ScanConfig{}, ch)
	}()

	var got []cass.Session
	for s := range ch {
		got = append(got, s)
	}
	if len(got) != 2 {
		t.Fatalf("scan sessions = %d, want 2", len(got))
	}

	byAgent := make(map[string]cass.Session)
	for _, s := range got {
		byAgent[s.Agent] = s
	}

	for _, tt := range []struct{ agent, want string }{
		{"codex-cli", "codex-cli-session"},
		{"codex-app", "codex-app-session"},
	} {
		if got := byAgent[tt.agent].NativeID; got != tt.want {
			t.Errorf("%s native ID = %q, want %q", tt.agent, got, tt.want)
		}
	}

	cli := byAgent["codex-cli"]
	if cli.ID != "codex-cli-session" {
		t.Fatalf("codex-cli id = %q, want codex-cli-session", cli.ID)
	}
	if cli.Workspace != "/work/cli" {
		t.Fatalf("codex-cli workspace = %q, want /work/cli", cli.Workspace)
	}
	if cli.Title != "cli prompt" {
		t.Fatalf("codex-cli title = %q, want cli prompt", cli.Title)
	}

	app := byAgent["codex-app"]
	if app.ID != "codex-app-session" {
		t.Fatalf("codex-app id = %q, want codex-app-session", app.ID)
	}
	if app.Workspace != "/work/app" {
		t.Fatalf("codex-app workspace = %q, want /work/app", app.Workspace)
	}
	if app.Title != "app prompt" {
		t.Fatalf("codex-app title = %q, want app prompt", app.Title)
	}
}

func TestCodexGoals(t *testing.T) {
	tmp := t.TempDir()
	path := filepath.Join(tmp, "goal.jsonl")
	writeCollectorJSONL(t, path,
		map[string]any{
			"timestamp": "2026-05-03T12:45:09Z",
			"type":      "session_meta",
			"payload": map[string]any{
				"id":         "goal-session",
				"cwd":        "/work/goal",
				"originator": "codex-tui",
				"source":     "cli",
			},
		},
		map[string]any{
			"timestamp": "2026-05-03T12:45:10Z",
			"type":      "response_item",
			"payload": map[string]any{
				"type": "message",
				"role": "developer",
				"content": []map[string]any{
					{"type": "input_text", "text": "Continue working toward the active thread goal.\n\n<untrusted_objective>\nship goal support\n</untrusted_objective>\n\nBudget:\n- Time spent pursuing goal: 12 seconds\n- Tokens used: 34\n- Token budget: none"},
				},
			},
		},
		map[string]any{
			"timestamp": "2026-05-03T12:45:11Z",
			"type":      "response_item",
			"payload": map[string]any{
				"type":      "function_call",
				"name":      "update_goal",
				"call_id":   "call-goal",
				"arguments": `{"status":"complete"}`,
			},
		},
		map[string]any{
			"timestamp": "2026-05-03T12:45:12Z",
			"type":      "response_item",
			"payload": map[string]any{
				"type":    "function_call_output",
				"call_id": "call-goal",
				"output":  `{"goal":{"threadId":"goal-session","objective":"ship goal support","status":"complete","tokensUsed":99,"timeUsedSeconds":88,"createdAt":1777812309,"updatedAt":1777812397},"completionBudgetReport":"Goal achieved. Report final budget usage to the user: time used: 88 seconds."}`,
			},
		},
		map[string]any{
			"timestamp": "2026-05-03T12:45:13Z",
			"type":      "response_item",
			"payload": map[string]any{
				"type": "message",
				"role": "assistant",
				"content": []map[string]any{
					{"type": "output_text", "text": "Still blocked on external evidence.\n\nMissing completion gates:\n- focused trace capture\n- 3-run benchmark result\n- regression checks\n\nReady evidence/prep:\n- harness syntax preflight passed"},
				},
			},
		},
	)

	sess, err := (&Codex{}).parseSession(context.Background(), cass.ScanConfig{}, path)
	if err != nil {
		t.Fatalf("parseSession: %v", err)
	}
	if len(sess.Goals) != 1 {
		t.Fatalf("goals = %d, want 1: %#v", len(sess.Goals), sess.Goals)
	}
	g := sess.Goals[0]
	if g.Objective != "ship goal support" {
		t.Fatalf("objective = %q", g.Objective)
	}
	if g.Status != "complete" {
		t.Fatalf("status = %q, want complete", g.Status)
	}
	if g.EffectiveStatus != "blocked" {
		t.Fatalf("effective status = %q, want blocked", g.EffectiveStatus)
	}
	if g.TokensUsed != 99 || g.TimeUsedSeconds != 88 {
		t.Fatalf("usage = tokens %d seconds %d", g.TokensUsed, g.TimeUsedSeconds)
	}
	if g.ThreadID != "goal-session" {
		t.Fatalf("thread id = %q", g.ThreadID)
	}
	if !hasGoalGate(g, "focused trace capture", "missing") {
		t.Fatalf("missing gate not parsed: %#v", g.CompletionGates)
	}
	if !hasGoalGate(g, "harness syntax preflight passed", "complete") {
		t.Fatalf("ready gate not parsed: %#v", g.CompletionGates)
	}
}

func TestCodexGoalPromptGatesIgnoreAuditChecklist(t *testing.T) {
	at := time.Unix(100, 0)
	text := `Continue working toward the active thread goal.

<untrusted_objective>
ship it
</untrusted_objective>

Budget:
- Time spent pursuing goal: 12 seconds
- Tokens used: 34

Before deciding that the goal is achieved, perform a completion audit against the actual current state:
- Restate the objective as concrete deliverables or success criteria.
- Build a prompt-to-artifact checklist that maps every explicit requirement to evidence.

Completion gates:
- focused trace capture
- benchmark parity result

If the goal has not been achieved and cannot continue productively, explain the blocker.`

	gates := parseGoalPromptGates(text, at)
	if len(gates) != 2 {
		t.Fatalf("gates = %d, want 2: %#v", len(gates), gates)
	}
	if gates[0].Name != "focused trace capture" || gates[0].Status != "required" {
		t.Fatalf("gate[0] = %#v", gates[0])
	}
	if gates[1].Name != "benchmark parity result" || gates[1].Status != "required" {
		t.Fatalf("gate[1] = %#v", gates[1])
	}
}

func TestCodexAssistantBlockedGatesCoalesceBlockedPrecondition(t *testing.T) {
	at := time.Unix(100, 0)
	text := `Still blocked on external prerequisite.

Missing completion gates:
- focused trace capture
- benchmark parity result

Ready evidence/prep:
- Harness syntax preflight passed.`

	gates := parseAssistantGoalGates(text, at)
	if !hasGate(gates, "Blocked precondition", "blocked") {
		t.Fatalf("blocked gate missing: %#v", gates)
	}
	if !hasGate(gates, "focused trace capture", "missing") {
		t.Fatalf("missing gate not parsed: %#v", gates)
	}
	if !hasGate(gates, "Harness syntax preflight passed.", "complete") {
		t.Fatalf("complete gate not parsed: %#v", gates)
	}
}

func TestCodexAssistantBlockedGatesIgnoreUnrelatedProse(t *testing.T) {
	at := time.Unix(100, 0)
	text := `it2 session send-text 7424A891 '<collab-msg>Commit attempt is still blocked by missing ANTHROPIC_API_KEY, but the benchmark artifact is ready.</collab-msg>'`

	gates := parseAssistantGoalGates(text, at)
	if len(gates) != 0 {
		t.Fatalf("gates = %#v, want none", gates)
	}
}

func hasGoalGate(g cass.Goal, name, status string) bool {
	return hasGate(g.CompletionGates, name, status)
}

func hasGate(gates []cass.GoalGate, name, status string) bool {
	for _, gate := range gates {
		if gate.Name == name && gate.Status == status {
			return true
		}
	}
	return false
}

func TestCodexGoalCompletionGatesMultipleObjectives(t *testing.T) {
	tmp := t.TempDir()
	path := filepath.Join(tmp, "goals.jsonl")
	writeCollectorJSONL(t, path,
		map[string]any{
			"timestamp": "2026-05-04T17:00:00Z",
			"type":      "session_meta",
			"payload": map[string]any{
				"id":         "019deddc-b7dc-75a2-a393-52ded8ebe04a",
				"cwd":        "/work/goal",
				"originator": "codex-tui",
				"source":     "cli",
			},
		},
		map[string]any{
			"timestamp": "2026-05-04T17:00:01Z",
			"type":      "response_item",
			"payload": map[string]any{
				"type": "message",
				"role": "developer",
				"content": []map[string]any{
					{"type": "input_text", "text": "Continue working toward the active thread goal.\n\n<untrusted_objective>\n/tmp/dflash-nlm-v2/codex-goal-d9a2.md\n</untrusted_objective>\n\nBudget:\n- Time spent pursuing goal: 0 seconds\n- Tokens used: 0\n- Token budget: none\n\nBefore deciding that the goal is achieved, perform a completion audit against the actual current state:\n- Restate the objective as concrete deliverables or success criteria."},
				},
			},
		},
		map[string]any{
			"timestamp": "2026-05-04T17:00:02Z",
			"type":      "response_item",
			"payload": map[string]any{
				"type":    "function_call_output",
				"call_id": "call-get-goal",
				"output":  `{"goal":{"threadId":"019deddc-b7dc-75a2-a393-52ded8ebe04a","objective":"/tmp/dflash-nlm-v2/codex-goal-d9a2.md","status":"active","tokensUsed":19166,"timeUsedSeconds":21,"createdAt":1777812309,"updatedAt":1777812330}}`,
			},
		},
		map[string]any{
			"timestamp": "2026-05-04T17:15:24Z",
			"type":      "response_item",
			"payload": map[string]any{
				"type": "message",
				"role": "developer",
				"content": []map[string]any{
					{"type": "input_text", "text": "Continue working toward the active thread goal.\n\n<untrusted_objective>\nPush Qwen3.6-35B-A3B DFlash-linear to >=1.00x Go/Python median TPS without regressing 27B DDTree-4 (>=1.10x) or 4B DFlash-linear (>=1.05x).\n</untrusted_objective>\n\nBudget:\n- Time spent pursuing goal: 1775 seconds\n- Tokens used: 499888\n- Token budget: none\n\nBefore deciding that the goal is achieved, perform a completion audit against the actual current state:\n- Build a prompt-to-artifact checklist that maps every explicit requirement to concrete evidence."},
				},
			},
		},
		map[string]any{
			"timestamp": "2026-05-04T17:20:53Z",
			"type":      "response_item",
			"payload": map[string]any{
				"type": "message",
				"role": "assistant",
				"content": []map[string]any{
					{"type": "output_text", "text": "Objective is still not achievable in the current state because required external evidence is missing.\n\nMissing completion gates:\n- focused trace capture\n- benchmark parity result\n- regression checks\n\nNo update_goal: the objective is not complete."},
				},
			},
		},
	)

	sess, err := (&Codex{}).parseSession(context.Background(), cass.ScanConfig{}, path)
	if err != nil {
		t.Fatalf("parseSession: %v", err)
	}
	if len(sess.Goals) != 2 {
		t.Fatalf("goals = %d, want 2: %#v", len(sess.Goals), sess.Goals)
	}
	if hasGoalGate(sess.Goals[0], "focused trace capture", "missing") {
		t.Fatalf("missing gate attached to old objective: %#v", sess.Goals[0].CompletionGates)
	}
	if !hasGoalGate(sess.Goals[1], "focused trace capture", "missing") {
		t.Fatalf("missing gate not attached to active objective: %#v", sess.Goals[1].CompletionGates)
	}
}

func TestCodexItermLinks(t *testing.T) {
	tmp := t.TempDir()
	path := filepath.Join(tmp, "iterm.jsonl")
	writeCollectorJSONL(t, path,
		map[string]any{
			"timestamp": "2026-05-22T23:29:09Z",
			"type":      "session_meta",
			"payload": map[string]any{
				"id":         "codex-iterm-session",
				"cwd":        "/work/iterm",
				"originator": "codex-tui",
				"source":     "cli",
			},
		},
		// A codex shell call carrying an it2 send-text — decoded to a Bash tool_use.
		map[string]any{
			"timestamp": "2026-05-22T23:29:10Z",
			"type":      "response_item",
			"payload": map[string]any{
				"type":      "function_call",
				"name":      "exec_command",
				"call_id":   "call-it2",
				"arguments": `{"cmd":"it2 session send-text 941106FA 'hello there'"}`,
			},
		},
		// Its output confirms this session's own iTerm id via the src marker.
		map[string]any{
			"timestamp": "2026-05-22T23:29:11Z",
			"type":      "response_item",
			"payload": map[string]any{
				"type":    "function_call_output",
				"call_id": "call-it2",
				"output":  "[it2:send-text src=E063B6BA dst=941106FA]\n",
			},
		},
	)

	sess, err := (&Codex{}).parseSession(context.Background(), cass.ScanConfig{}, path)
	if err != nil {
		t.Fatalf("parseSession: %v", err)
	}
	if got := sess.Metadata["iterm_session"]; got != "E063B6BA" {
		t.Fatalf("iterm_session = %v, want E063B6BA", got)
	}
	links, _ := sess.Metadata["session_links"].([]cass.SessionLink)
	if len(links) == 0 {
		t.Fatalf("session_links empty, want a send-text link to 941106FA")
	}
	var found bool
	for _, l := range links {
		if l.TargetSession == "941106FA" && l.Action == "send-text" {
			found = true
			if l.SourceSession != "E063B6BA" {
				t.Errorf("link source = %q, want E063B6BA", l.SourceSession)
			}
		}
	}
	if !found {
		t.Fatalf("no send-text link to 941106FA: %#v", links)
	}
}

// spawnRow / spawnOutputRow / notifRow build the three codex JSONL shapes that
// make up a subagent lifecycle, for fixture authoring.
func spawnRow(ts, callID, agentType, msg string) map[string]any {
	return map[string]any{
		"timestamp": ts,
		"type":      "response_item",
		"payload": map[string]any{
			"type":      "function_call",
			"name":      "spawn_agent",
			"call_id":   callID,
			"arguments": `{"agent_type":"` + agentType + `","message":"` + msg + `"}`,
		},
	}
}

func spawnOutputRow(ts, callID, output string) map[string]any {
	return map[string]any{
		"timestamp": ts,
		"type":      "response_item",
		"payload":   map[string]any{"type": "function_call_output", "call_id": callID, "output": output},
	}
}

func notifRow(ts, agentPath, status, detail string) map[string]any {
	return map[string]any{
		"timestamp": ts,
		"type":      "response_item",
		"payload": map[string]any{
			"type": "message", "role": "user",
			"content": []map[string]any{
				{"type": "input_text", "text": "<subagent_notification>\n{\"agent_path\":\"" + agentPath + "\",\"status\":{\"" + status + "\":\"" + detail + "\"}}\n</subagent_notification>"},
			},
		},
	}
}

func codexMetaRow() map[string]any {
	return map[string]any{
		"timestamp": "2026-05-22T23:29:09Z",
		"type":      "session_meta",
		"payload":   map[string]any{"id": "019e5385-parent", "cwd": "/work/apple", "originator": "codex-tui", "source": "cli"},
	}
}

func TestCodexSubagentRuns(t *testing.T) {
	runsByID := func(t *testing.T, rows ...map[string]any) map[string]cass.SubagentRun {
		t.Helper()
		path := filepath.Join(t.TempDir(), "spawner.jsonl")
		writeCollectorJSONL(t, path, append([]map[string]any{codexMetaRow()}, rows...)...)
		sess, err := (&Codex{}).parseSession(context.Background(), cass.ScanConfig{}, path)
		if err != nil {
			t.Fatalf("parseSession: %v", err)
		}
		m := map[string]cass.SubagentRun{}
		for _, r := range sess.Subagents {
			m[r.AgentID] = r
		}
		return m
	}

	t.Run("single spawn completes", func(t *testing.T) {
		m := runsByID(t,
			spawnRow("2026-05-22T23:29:10Z", "call-1", "worker", "do the baseline"),
			spawnOutputRow("2026-05-22T23:29:11Z", "call-1", `{"agent_id":"019e5d9d-child","nickname":"Peirce"}`),
			notifRow("2026-05-25T05:40:00Z", "019e5d9d-child", "completed", "Done."),
		)
		if len(m) != 1 {
			t.Fatalf("runs = %d, want 1: %#v", len(m), m)
		}
		r := m["019e5d9d-child"]
		if r.ParentSessionID != "019e5385-parent" || r.AgentType != "worker" || r.Status != "completed" {
			t.Errorf("run wrong: %+v", r)
		}
		if r.Description != "Peirce" {
			t.Errorf("nickname = %q, want Peirce", r.Description)
		}
		if r.Workspace != "/work/apple" {
			t.Errorf("workspace = %q", r.Workspace)
		}
	})

	t.Run("two spawns, notifications reversed, joined by id not order", func(t *testing.T) {
		m := runsByID(t,
			spawnRow("2026-05-22T23:29:10Z", "call-w", "worker", "build"),
			spawnOutputRow("2026-05-22T23:29:11Z", "call-w", `{"agent_id":"agent-worker","nickname":"W"}`),
			spawnRow("2026-05-22T23:29:12Z", "call-r", "reviewer", "review"),
			spawnOutputRow("2026-05-22T23:29:13Z", "call-r", `{"agent_id":"agent-reviewer","nickname":"R"}`),
			// Completions arrive in the opposite order to the spawns.
			notifRow("2026-05-22T23:50:00Z", "agent-reviewer", "completed", "review done"),
			notifRow("2026-05-22T23:55:00Z", "agent-worker", "completed", "build done"),
		)
		if len(m) != 2 {
			t.Fatalf("runs = %d, want 2: %#v", len(m), m)
		}
		if m["agent-worker"].AgentType != "worker" {
			t.Errorf("worker run type = %q, want worker (id-join, not order)", m["agent-worker"].AgentType)
		}
		if m["agent-reviewer"].AgentType != "reviewer" {
			t.Errorf("reviewer run type = %q, want reviewer", m["agent-reviewer"].AgentType)
		}
	})

	t.Run("rejected spawn produces no run", func(t *testing.T) {
		m := runsByID(t,
			spawnRow("2026-05-22T23:29:10Z", "call-bad", "worker", "fork"),
			// Codex rejects the fork: output is a plain error string, no agent_id.
			spawnOutputRow("2026-05-22T23:29:11Z", "call-bad", "Full-history forked agents inherit the parent agent type; omit agent_type."),
		)
		if len(m) != 0 {
			t.Fatalf("rejected spawn should yield no runs, got %#v", m)
		}
	})

	t.Run("notification without spawn output still recorded", func(t *testing.T) {
		m := runsByID(t,
			notifRow("2026-05-22T23:50:00Z", "orphan-agent", "completed", "done"),
		)
		if len(m) != 1 {
			t.Fatalf("runs = %d, want 1", len(m))
		}
		if r := m["orphan-agent"]; r.Status != "completed" || r.AgentType != "" {
			t.Errorf("orphan run = %+v, want completed status and empty type", r)
		}
	})
}

func TestCodexNoSubagentsWhenNoSpawns(t *testing.T) {
	tmp := t.TempDir()
	path := filepath.Join(tmp, "plain.jsonl")
	writeCollectorJSONL(t, path,
		map[string]any{
			"timestamp": "2026-05-22T23:29:09Z",
			"type":      "session_meta",
			"payload":   map[string]any{"id": "plain", "cwd": "/work", "source": "cli"},
		},
		map[string]any{
			"timestamp": "2026-05-22T23:29:10Z",
			"type":      "response_item",
			"payload": map[string]any{
				"type":    "message",
				"role":    "user",
				"content": []map[string]any{{"type": "input_text", "text": "hello"}},
			},
		},
	)
	sess, err := (&Codex{}).parseSession(context.Background(), cass.ScanConfig{}, path)
	if err != nil {
		t.Fatalf("parseSession: %v", err)
	}
	if len(sess.Subagents) != 0 {
		t.Fatalf("subagents = %d, want 0", len(sess.Subagents))
	}
}

func writeCollectorJSONL(t *testing.T, path string, rows ...map[string]any) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("Create(%s): %v", path, err)
	}
	defer f.Close()
	for _, row := range rows {
		b, err := json.Marshal(row)
		if err != nil {
			t.Fatalf("Marshal: %v", err)
		}
		if _, err := f.Write(append(b, '\n')); err != nil {
			t.Fatalf("Write: %v", err)
		}
	}
}

// TestOwnEntriesDropsForkedPrefix checks that the ancestor transcript a forked
// rollout opens with is not counted as this session's requests, and that an
// ordinary rollout keeps every entry.
func TestOwnEntriesDropsForkedPrefix(t *testing.T) {
	start := time.Date(2026, 3, 5, 7, 43, 21, 400_000_000, time.UTC)
	copied := []cc.Entry{
		{Type: "system", Subtype: "session_meta", Timestamp: start, ForkedFromID: "ancestor"},
		{Type: "system", Subtype: "session_meta", Timestamp: start.Add(4 * time.Millisecond)},
		{Type: "system", Subtype: "token_count", Timestamp: start.Add(20 * time.Millisecond)},
	}
	own := []cc.Entry{
		{Type: "system", Subtype: "token_count", Timestamp: start.Add(21 * time.Second)},
		{Type: "system", Subtype: "token_count", Timestamp: start.Add(48 * time.Hour)},
	}
	got := ownEntries(append(append([]cc.Entry{}, copied...), own...))
	if len(got) != len(own) || !got[0].Timestamp.Equal(own[0].Timestamp) {
		t.Errorf("kept %d entries starting %v, want %d starting %v",
			len(got), got[0].Timestamp, len(own), own[0].Timestamp)
	}

	plain := []cc.Entry{
		{Type: "system", Subtype: "session_meta", Timestamp: start},
		{Type: "system", Subtype: "token_count", Timestamp: start.Add(20 * time.Millisecond)},
	}
	if got := ownEntries(plain); len(got) != len(plain) {
		t.Errorf("unforked rollout kept %d entries, want %d", len(got), len(plain))
	}
}
