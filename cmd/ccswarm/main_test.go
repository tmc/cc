package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tmc/cc/ccswarm"
)

func setupTestEnv(t *testing.T) ccswarm.Options {
	t.Helper()
	root := t.TempDir()
	geminiHome := filepath.Join(root, "gemini")
	claudeHome := filepath.Join(root, "claude")
	teamsDir := filepath.Join(claudeHome, "teams")
	tasksDir := filepath.Join(claudeHome, "tasks")

	// Antigravity swarm fixture.
	brainID := "11111111-2222-3333-4444-555555555555"
	brainDir := filepath.Join(geminiHome, "antigravity-cli", "brain", brainID)
	swarmDir := filepath.Join(brainDir, ".system_generated", "swarm")
	logsDir := filepath.Join(brainDir, ".system_generated", "logs")
	if err := os.MkdirAll(swarmDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(logsDir, 0o755); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	ts1 := now.Add(-10 * time.Minute).Format("2006-01-02 15:04:05")
	ts2 := now.Add(-5 * time.Minute).Format("2006-01-02 15:04:05")

	writeTestFile(t, filepath.Join(swarmDir, "swarm.json"), `{
  "version": 1,
  "swarm_id": "`+brainID+`",
  "created_at": "`+ts1+`"
}`)
	writeTestFile(t, filepath.Join(swarmDir, "members.json"), `{
  "title": "Build ccswarm CLI",
  "members": {
    "coordinator": {
      "conversation_id": "`+brainID+`",
      "role": "coordinator",
      "desired_state": "working",
      "model": "gemini-2.5-pro",
      "last_read_seq": 2
    },
    "cli": {
      "conversation_id": "aaaa1111-2222-3333-4444-555555555555",
      "role": "worker",
      "desired_state": "waiting",
      "model": "claude-sonnet-4-5",
      "last_read_seq": 2
    }
  }
}`)
	writeTestFile(t, filepath.Join(swarmDir, "board.jsonl"),
		`{"seq":1,"agent":"coordinator","text":"@cli implement cmd/ccswarm","kind":"brief","time":"`+ts1+`"}`+"\n"+
			`{"seq":2,"agent":"cli","text":"@coordinator [done] implemented cmd/ccswarm","time":"`+ts2+`"}`+"\n")

	// Worker Claude-style transcript fixture for cc.ReadFile + ccusage.FromEntries.
	workerBrainLogs := filepath.Join(geminiHome, "antigravity-cli", "brain", "aaaa1111-2222-3333-4444-555555555555", ".system_generated", "logs")
	if err := os.MkdirAll(workerBrainLogs, 0o755); err != nil {
		t.Fatal(err)
	}
	// Use Claude-format JSONL in a Claude team member session to also exercise ccusage.FromEntries,
	// and an Antigravity-format transcript for the antigravity worker.
	writeTestFile(t, filepath.Join(workerBrainLogs, "transcript.jsonl"),
		`{"step_index":0,"source":"USER_EXPLICIT","type":"USER_INPUT","status":"DONE","created_at":"`+now.Add(-9*time.Minute).Format(time.RFC3339)+`","content":"implement cmd/ccswarm"}`+"\n"+
			`{"step_index":1,"source":"MODEL","type":"PLANNER_RESPONSE","status":"DONE","created_at":"`+now.Add(-8*time.Minute).Format(time.RFC3339)+`","model":"claude-sonnet-4-5","input_tokens":500,"cache_read_tokens":200,"output_tokens":100,"content":"writing main.go","tool_calls":[{"name":"write_to_file","args":{"TargetFile":"/repo/cmd/ccswarm/main.go","CodeContent":"package main\n"}}]}`+"\n")

	// Claude team fixture.
	teamName := "alpha-team"
	teamDir := filepath.Join(teamsDir, teamName)
	inboxDir := filepath.Join(teamDir, "inboxes")
	taskDir := filepath.Join(tasksDir, teamName)
	for _, d := range []string{inboxDir, taskDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	// Claude transcript with token usage and Write tool call.
	claudeSessPath := filepath.Join(claudeHome, "projects", "test", "lead.jsonl")
	if err := os.MkdirAll(filepath.Dir(claudeSessPath), 0o755); err != nil {
		t.Fatal(err)
	}
	writeTestFile(t, claudeSessPath,
		`{"type":"user","uuid":"u1","sessionId":"sess-lead","timestamp":"`+now.Add(-6*time.Minute).Format(time.RFC3339)+`","cwd":"/repo","message":{"role":"user","content":"go"}}`+"\n"+
			`{"type":"assistant","uuid":"a1","sessionId":"sess-lead","timestamp":"`+now.Add(-5*time.Minute).Format(time.RFC3339)+`","cwd":"/repo","message":{"id":"msg_1","role":"assistant","model":"claude-sonnet-4-5-20250929","usage":{"input_tokens":100,"cache_read_input_tokens":50,"cache_creation_input_tokens":20,"output_tokens":30},"content":[{"type":"tool_use","id":"t1","name":"Write","input":{"file_path":"/repo/foo.go","content":"package foo\n"}}]}}`+"\n")

	writeTestFile(t, filepath.Join(teamDir, "config.json"), `{
  "name": "`+teamName+`",
  "description": "Alpha team",
  "createdAt": `+jsonInt64(now.Add(-20*time.Minute).UnixMilli())+`,
  "leadAgentId": "lead@`+teamName+`",
  "leadSessionId": "sess-lead",
  "members": [
    {
      "agentId": "lead@`+teamName+`",
      "name": "lead",
      "agentType": "coordinator",
      "model": "claude-sonnet-4-5-20250929",
      "joinedAt": `+jsonInt64(now.Add(-20*time.Minute).UnixMilli())+`,
      "cwd": "/repo"
    },
    {
      "agentId": "dev@`+teamName+`",
      "name": "dev",
      "agentType": "general-purpose",
      "joinedAt": `+jsonInt64(now.Add(-15*time.Minute).UnixMilli())+`,
      "cwd": "/repo"
    }
  ]
}`)
	writeTestFile(t, filepath.Join(inboxDir, "dev.json"), `[
  {"from":"lead","text":"please review foo.go","timestamp":"`+now.Add(-4*time.Minute).Format(time.RFC3339)+`"}
]`)
	writeTestFile(t, filepath.Join(taskDir, "1.json"), `{
  "id": "1",
  "subject": "Write foo.go",
  "status": "completed",
  "owner": "lead"
}`)

	return ccswarm.Options{
		GeminiHome: geminiHome,
		ClaudeHome: claudeHome,
		TeamsDir:   teamsDir,
		TasksDir:   tasksDir,
	}
}

func jsonInt64(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestListCommand(t *testing.T) {
	opts := setupTestEnv(t)

	tests := []struct {
		name      string
		args      []string
		wantCount int
		wantSub   string
	}{
		{
			name:      "all backends json",
			args:      []string{"list", "-json"},
			wantCount: 2,
		},
		{
			name:      "antigravity only",
			args:      []string{"list", "-backend", "antigravity", "-json"},
			wantCount: 1,
		},
		{
			name:      "claude only",
			args:      []string{"list", "-backend", "claude", "-json"},
			wantCount: 1,
		},
		{
			name:    "text output",
			args:    []string{"list"},
			wantSub: "Build ccswarm CLI",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var out, errBuf bytes.Buffer
			if err := run(context.Background(), tt.args, opts, &out, &errBuf); err != nil {
				t.Fatalf("run(%v): %v (stderr: %s)", tt.args, err, errBuf.String())
			}
			if tt.wantSub != "" {
				if !strings.Contains(out.String(), tt.wantSub) {
					t.Errorf("output missing %q:\n%s", tt.wantSub, out.String())
				}
				return
			}
			var got []ccswarm.Swarm
			if err := json.Unmarshal(out.Bytes(), &got); err != nil {
				t.Fatalf("unmarshal json: %v\n%s", err, out.String())
			}
			if len(got) != tt.wantCount {
				t.Errorf("got %d swarms, want %d", len(got), tt.wantCount)
			}
		})
	}
}

func TestShowBoardSearchDot(t *testing.T) {
	opts := setupTestEnv(t)

	t.Run("show", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		if err := run(context.Background(), []string{"show", "Build ccswarm", "-json"}, opts, &out, &errBuf); err != nil {
			t.Fatalf("show: %v", err)
		}
		var s ccswarm.Swarm
		if err := json.Unmarshal(out.Bytes(), &s); err != nil {
			t.Fatalf("unmarshal show: %v", err)
		}
		if s.Title != "Build ccswarm CLI" || len(s.Members) != 2 {
			t.Errorf("unexpected swarm: %+v", s)
		}
	})

	t.Run("board since", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		if err := run(context.Background(), []string{"feed", "Build ccswarm", "-since", "1", "-json"}, opts, &out, &errBuf); err != nil {
			t.Fatalf("board: %v", err)
		}
		var msgs []ccswarm.Message
		if err := json.Unmarshal(out.Bytes(), &msgs); err != nil {
			t.Fatalf("unmarshal board: %v", err)
		}
		if len(msgs) != 1 || msgs[0].Seq != 2 {
			t.Errorf("got %+v, want single msg seq=2", msgs)
		}
	})

	t.Run("search", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		if err := run(context.Background(), []string{"search", "cmd/ccswarm", "-json"}, opts, &out, &errBuf); err != nil {
			t.Fatalf("search: %v", err)
		}
		var hits []searchHit
		if err := json.Unmarshal(out.Bytes(), &hits); err != nil {
			t.Fatalf("unmarshal search: %v", err)
		}
		if len(hits) != 1 || len(hits[0].Matches) != 2 {
			t.Errorf("got %+v, want 1 hit with 2 matches", hits)
		}
	})

	t.Run("dot", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		if err := run(context.Background(), []string{"dot", "Build ccswarm"}, opts, &out, &errBuf); err != nil {
			t.Fatalf("dot: %v", err)
		}
		dot := out.String()
		for _, want := range []string{`digraph "Build ccswarm CLI"`, `"coordinator" -> "cli"`, `@ x1`} {
			if !strings.Contains(dot, want) {
				t.Errorf("dot output missing %q:\n%s", want, dot)
			}
		}
	})

	t.Run("dot json", func(t *testing.T) {
		var out, errBuf bytes.Buffer
		if err := run(context.Background(), []string{"dot", "alpha-team", "-json"}, opts, &out, &errBuf); err != nil {
			t.Fatalf("dot json: %v", err)
		}
		var rep dotReport
		if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
			t.Fatalf("unmarshal dot: %v", err)
		}
		if rep.SwarmID != "alpha-team" || len(rep.Nodes) < 2 {
			t.Errorf("unexpected dot report: %+v", rep)
		}
	})
}

func TestWorkCommand(t *testing.T) {
	opts := setupTestEnv(t)

	// Point alpha-team's lead session path explicitly via a claude project layout
	// or test antigravity worker's write_to_file extraction.
	var out, errBuf bytes.Buffer
	if err := run(context.Background(), []string{"work", "Build ccswarm", "-json"}, opts, &out, &errBuf); err != nil {
		t.Fatalf("work: %v", err)
	}
	var rep workReport
	if err := json.Unmarshal(out.Bytes(), &rep); err != nil {
		t.Fatalf("unmarshal work: %v", err)
	}
	if len(rep.Members) != 2 {
		t.Fatalf("got %d members, want 2", len(rep.Members))
	}
	var cliMember *memberWork
	for i := range rep.Members {
		if rep.Members[i].Name == "cli" {
			cliMember = &rep.Members[i]
		}
	}
	if cliMember == nil {
		t.Fatalf("missing cli member in %+v", rep.Members)
	}
	if cliMember.ToolCalls != 1 {
		t.Errorf("cli ToolCalls = %d, want 1", cliMember.ToolCalls)
	}
	if cliMember.Requests != 1 || cliMember.Output != 100 || cliMember.TotalTokens == 0 {
		t.Errorf("cli usage = %+v, want Requests=1 Output=100 TotalTokens>0", cliMember)
	}
	if len(cliMember.FilesWritten) != 1 || cliMember.FilesWritten[0] != "/repo/cmd/ccswarm/main.go" {
		t.Errorf("cli FilesWritten = %v, want [/repo/cmd/ccswarm/main.go]", cliMember.FilesWritten)
	}
}

func TestBoardFollow(t *testing.T) {
	opts := setupTestEnv(t)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	var out, errBuf bytes.Buffer
	if err := run(ctx, []string{"board", "Build ccswarm", "-follow", "-json"}, opts, &out, &errBuf); err != nil {
		t.Fatalf("board follow: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 2 {
		t.Fatalf("got %d NDJSON lines, want 2:\n%s", len(lines), out.String())
	}
}

func TestParseSince(t *testing.T) {
	now := time.Date(2026, 11, 14, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		in      string
		want    time.Time
		wantErr bool
	}{
		{"7d", now.Add(-7 * 24 * time.Hour), false},
		{"24h", now.Add(-24 * time.Hour), false},
		{"2w", now.Add(-14 * 24 * time.Hour), false},
		{"all", time.Time{}, false},
		{"0", time.Time{}, false},
		{"-5h", time.Time{}, true},
		{"bogus", time.Time{}, true},
	}
	for _, tt := range tests {
		got, err := parseSince(tt.in, now)
		if (err != nil) != tt.wantErr {
			t.Errorf("parseSince(%q) err = %v, wantErr %v", tt.in, err, tt.wantErr)
			continue
		}
		if !got.Equal(tt.want) {
			t.Errorf("parseSince(%q) = %v, want %v", tt.in, got, tt.want)
		}
	}
}
