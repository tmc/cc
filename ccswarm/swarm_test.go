package ccswarm

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeJSONFile(t *testing.T, path string, v any) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func writeTextFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func seedAntigravitySwarm(t *testing.T, brainRoot, convID, title, cwd string) string {
	t.Helper()
	brainDir := filepath.Join(brainRoot, convID)
	swarmDir := filepath.Join(brainDir, ".system_generated", "swarm")

	writeJSONFile(t, filepath.Join(swarmDir, "swarm.json"), map[string]any{
		"version":    1,
		"backend":    "local",
		"swarm_id":   convID,
		"created_at": "2026-11-14T22:00:00Z",
	})
	writeJSONFile(t, filepath.Join(swarmDir, "members.json"), map[string]any{
		"title": title,
		"members": map[string]any{
			"worker": map[string]any{
				"conversation_id": "worker-conv-1",
				"role":            "worker",
				"desired_state":   "RUNNING",
				"desired_model":   "gemini-4-hydrogen-medium",
				"applied_model":   "gemini-4-hydrogen-medium",
				"workspace_mode":  "inherit",
				"phase":           "RUNNING",
				"last_read_seq":   2,
				"killed":          false,
			},
			"coordinator": map[string]any{
				"conversation_id": convID,
				"role":            "coordinator",
				"desired_state":   "RUNNING",
				"desired_model":   "gemini-4-hydrogen-medium",
				"applied_model":   "gemini-4-hydrogen-medium",
				"workspace_mode":  "inherit",
				"phase":           "RUNNING",
				"last_read_seq":   2,
				"killed":          false,
			},
		},
	})
	board := `{"seq":1,"agent":"coordinator","text":"@worker do thing","time":"2026-11-14T22:01:00Z","kind":"brief","request_id":"req-1"}` + "\n" +
		`{"seq":2,"agent":"worker","text":"@coordinator [done] finished","time":"2026-11-14T22:05:00Z","request_id":"req-2"}` + "\n"
	writeTextFile(t, filepath.Join(swarmDir, "board.jsonl"), board)

	// Coordinator transcript with CWD in user_information.
	transcript := `{"step_index":0,"source":"USER","type":"USER_INPUT","status":"DONE","created_at":"2026-11-14T22:00:00Z","content":"<user_information>\nCommand Working Directory: ` + cwd + `\n</user_information>\nhello"}` + "\n"
	writeTextFile(t, filepath.Join(brainDir, ".system_generated", "logs", "transcript.jsonl"), transcript)
	writeTextFile(t, filepath.Join(brainDir, ".system_generated", "logs", "transcript_full.jsonl"), transcript)

	// Worker only has transcript.jsonl.
	writeTextFile(t, filepath.Join(brainRoot, "worker-conv-1", ".system_generated", "logs", "transcript.jsonl"), transcript)
	return brainDir
}

func seedClaudeTeam(t *testing.T, claudeHome, teamName, cwd string) string {
	t.Helper()
	teamDir := filepath.Join(claudeHome, "teams", teamName)
	writeJSONFile(t, filepath.Join(teamDir, "config.json"), map[string]any{
		"name":          teamName,
		"description":   "Review PR 42",
		"createdAt":     1793225311000,
		"leadAgentId":   "team-lead@" + teamName,
		"leadSessionId": "sess-lead-1",
		"members": []map[string]any{
			{
				"agentId":     "team-lead@" + teamName,
				"name":        "team-lead",
				"agentType":   "team-lead",
				"backendType": "in-process",
				"isActive":    true,
				"joinedAt":    1793225311000,
				"cwd":         cwd,
			},
			{
				"agentId":     "reviewer@" + teamName,
				"name":        "reviewer",
				"agentType":   "general-purpose",
				"model":       "claude-opus-5-5",
				"backendType": "in-process",
				"isActive":    false,
				"joinedAt":    1793225312000,
				"cwd":         cwd,
			},
		},
	})
	writeJSONFile(t, filepath.Join(teamDir, "inboxes", "reviewer.json"), []map[string]any{
		{
			"from":      "team-lead",
			"text":      `{"type":"task_assignment","taskId":"1","subject":"Inspect diff"}`,
			"timestamp": "2026-11-14T22:10:00Z",
			"read":      true,
		},
	})
	writeJSONFile(t, filepath.Join(teamDir, "inboxes", "team-lead.json"), []map[string]any{
		{
			"from":      "reviewer",
			"text":      "LGTM",
			"timestamp": "2026-11-14T22:12:00Z",
			"read":      false,
		},
	})

	tasksDir := filepath.Join(claudeHome, "tasks", teamName)
	writeJSONFile(t, filepath.Join(tasksDir, "1.json"), map[string]any{
		"id":          "1",
		"subject":     "Inspect diff",
		"description": "Check all files",
		"owner":       "reviewer",
		"status":      "completed",
		"blocks":      []string{},
		"blockedBy":   []string{},
	})
	writeTextFile(t, filepath.Join(tasksDir, ".store.lock"), "")
	return teamDir
}

func TestDiscoverAndRead(t *testing.T) {
	root := t.TempDir()
	geminiHome := filepath.Join(root, ".gemini")
	claudeHome := filepath.Join(root, ".claude")

	agBrain := seedAntigravitySwarm(t, filepath.Join(geminiHome, "antigravity-cli", "brain"), "ag-swarm-1", "swarm tools review", "/repo/cc")
	clTeam := seedClaudeTeam(t, claudeHome, "pr-42", "/repo/pr42")

	baseOpts := Options{
		GeminiHome: geminiHome,
		ClaudeHome: claudeHome,
	}

	ctx := context.Background()

	t.Run("discover_all", func(t *testing.T) {
		swarms, err := Discover(ctx, baseOpts)
		if err != nil {
			t.Fatalf("Discover: %v", err)
		}
		if len(swarms) != 2 {
			t.Fatalf("got %d swarms, want 2", len(swarms))
		}
		// Sorted newest first: claude (22:12) before antigravity (22:05).
		if swarms[0].Backend != "claude" || swarms[1].Backend != "antigravity" {
			t.Fatalf("unexpected order: %s, %s", swarms[0].Backend, swarms[1].Backend)
		}
	})

	t.Run("filter_backend_and_since", func(t *testing.T) {
		tests := []struct {
			name string
			opts Options
			want int
		}{
			{
				name: "antigravity_only",
				opts: Options{GeminiHome: geminiHome, ClaudeHome: claudeHome, Backend: "antigravity"},
				want: 1,
			},
			{
				name: "claude_only",
				opts: Options{GeminiHome: geminiHome, ClaudeHome: claudeHome, Backend: "claude"},
				want: 1,
			},
			{
				name: "since_excludes_older",
				opts: Options{GeminiHome: geminiHome, ClaudeHome: claudeHome, Since: time.Date(2026, 11, 14, 22, 10, 0, 0, time.UTC)},
				want: 1,
			},
			{
				name: "explicit_dir",
				opts: Options{Dir: filepath.Join(agBrain, ".system_generated", "swarm")},
				want: 1,
			},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				got, err := Discover(ctx, tc.opts)
				if err != nil {
					t.Fatalf("Discover: %v", err)
				}
				if len(got) != tc.want {
					t.Fatalf("got %d swarms, want %d", len(got), tc.want)
				}
			})
		}
	})

	t.Run("read_targets", func(t *testing.T) {
		tests := []struct {
			name        string
			target      string
			wantID      string
			wantBackend string
			wantErr     bool
		}{
			{name: "by_id_ag", target: "ag-swarm-1", wantID: "ag-swarm-1", wantBackend: "antigravity"},
			{name: "by_title_substr", target: "TOOLS REVIEW", wantID: "ag-swarm-1", wantBackend: "antigravity"},
			{name: "by_brain_dir", target: agBrain, wantID: "ag-swarm-1", wantBackend: "antigravity"},
			{name: "by_swarm_subdir", target: filepath.Join(agBrain, ".system_generated", "swarm"), wantID: "ag-swarm-1", wantBackend: "antigravity"},
			{name: "by_id_claude", target: "pr-42", wantID: "pr-42", wantBackend: "claude"},
			{name: "by_team_dir", target: clTeam, wantID: "pr-42", wantBackend: "claude"},
			{name: "not_found", target: "does-not-exist", wantErr: true},
			{name: "empty_target", target: "", wantErr: true},
		}
		for _, tc := range tests {
			t.Run(tc.name, func(t *testing.T) {
				s, err := Read(ctx, tc.target, baseOpts)
				if tc.wantErr {
					if err == nil {
						t.Fatalf("expected error, got nil")
					}
					return
				}
				if err != nil {
					t.Fatalf("Read(%q): %v", tc.target, err)
				}
				if s.ID != tc.wantID || s.Backend != tc.wantBackend {
					t.Fatalf("got (%s, %s), want (%s, %s)", s.ID, s.Backend, tc.wantID, tc.wantBackend)
				}
			})
		}
	})

	t.Run("antigravity_fields", func(t *testing.T) {
		s, err := Read(ctx, "ag-swarm-1", baseOpts)
		if err != nil {
			t.Fatal(err)
		}
		if s.Workspace != "/repo/cc" {
			t.Errorf("Workspace = %q, want /repo/cc", s.Workspace)
		}
		if len(s.Members) != 2 || s.Members[0].Name != "coordinator" {
			t.Fatalf("unexpected members: %+v", s.Members)
		}
		if filepath.Base(s.Members[0].SessionPath) != "transcript_full.jsonl" {
			t.Errorf("coordinator SessionPath = %q, want transcript_full.jsonl", s.Members[0].SessionPath)
		}
		if filepath.Base(s.Members[1].SessionPath) != "transcript.jsonl" {
			t.Errorf("worker SessionPath = %q, want transcript.jsonl", s.Members[1].SessionPath)
		}
		if s.Members[1].LastPostSeq != 2 {
			t.Errorf("worker LastPostSeq = %d, want 2", s.Members[1].LastPostSeq)
		}
		if len(s.Messages) != 2 {
			t.Errorf("got %d messages, want 2", len(s.Messages))
		}
	})

	t.Run("claude_fields", func(t *testing.T) {
		s, err := Read(ctx, "pr-42", baseOpts)
		if err != nil {
			t.Fatal(err)
		}
		if s.Workspace != "/repo/pr42" {
			t.Errorf("Workspace = %q, want /repo/pr42", s.Workspace)
		}
		if len(s.Members) != 2 {
			t.Fatalf("got %d members, want 2", len(s.Members))
		}
		if len(s.Messages) != 2 || s.Messages[0].Kind != "task_assignment" || s.Messages[0].To != "reviewer" {
			t.Errorf("unexpected messages: %+v", s.Messages)
		}
		if len(s.Tasks) != 1 || s.Tasks[0].Status != "completed" {
			t.Errorf("unexpected tasks: %+v", s.Tasks)
		}
	})
}

func TestClaudeTeamTranscripts(t *testing.T) {
	home := t.TempDir()
	team := seedClaudeTeam(t, home, "docs", "/repo")
	lead := filepath.Join(home, "projects", "-repo", "sess-lead-1")
	writeTextFile(t, lead+".jsonl", `{"type":"assistant","message":{"role":"assistant","model":"lead","content":"go"}}`)
	agent := filepath.Join(lead, "subagents", "agent-1")
	writeTextFile(t, agent+".meta.json", `{"name":"reviewer","teamName":"docs","model":"requested"}`)
	writeTextFile(t, agent+".jsonl", `{"type":"assistant","message":{"role":"assistant","model":"first","content":"x"}}
{"type":"api-request-blob","message":{"role":"assistant","model":"copy","content":"x"}}
{"type":"assistant","message":{"role":"assistant","model":"second","content":"y"}}`)
	other := filepath.Join(lead, "subagents", "agent-2")
	writeTextFile(t, other+".meta.json", `{"name":"reviewer","teamName":"other"}`)
	writeTextFile(t, other+".jsonl", `{"type":"assistant","message":{"role":"assistant","model":"other","content":"z"}}`)
	inbox := filepath.Join(team, "inboxes", "team-lead.json")
	writeTextFile(t, inbox, `[{"msgV":1,"msg_id":"m","type":"message","from":"reviewer","summary":"Review","text":"done","read":false,"color":"blue","timestamp":"2026-12-16T09:31:00Z"}]`)
	s, err := Read(t.Context(), inbox, Options{Inbox: true, Models: true})
	if err != nil {
		t.Fatal(err)
	}
	if s.CoordinatorPath != lead+".jsonl" || s.Members[1].SessionPath != agent+".jsonl" {
		t.Fatalf("transcript paths: %+v", s.Members)
	}
	if runs := s.Members[1].ModelRuns; len(runs) != 2 || runs[0].Model != "first" || runs[1].Model != "second" {
		t.Errorf("reviewer runs = %+v", runs)
	}
	if len(s.Inbox) != 2 || s.Inbox[1].Kind != "message" || s.Inbox[1].Title != "Review" || s.Inbox[1].ID != "m" || *s.Inbox[1].Read {
		t.Errorf("inbox = %+v", s.Inbox)
	}
	writeTextFile(t, other+".meta.json", `{"name":"reviewer","teamName":"docs"}`)
	s, err = Read(t.Context(), team, Options{Models: true})
	if err != nil {
		t.Fatal(err)
	}
	if m := s.Members[1]; m.SessionPath != "" || m.TraceError == "" || len(m.ModelRuns) != 0 {
		t.Errorf("ambiguous member matched: %+v", m)
	}
}
