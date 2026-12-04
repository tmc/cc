package collector

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/tmc/cc/cass"
	"github.com/tmc/cc/ccfriction"
)

func TestFrictionParentAndChildren(t *testing.T) {
	ctx := context.Background()
	const failed = `{"type":"assistant","sessionId":"test","message":{"role":"assistant","content":[{"type":"tool_use","id":"a","name":"Read","input":{"file":"test"}}]}}
{"type":"user","sessionId":"test","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"a","is_error":true,"content":"test failure"}]}}`
	const pending = `{"type":"assistant","sessionId":"test","message":{"role":"assistant","content":[{"type":"tool_use","id":"a","name":"Read","input":{"file":"test"}}]}}`

	for _, tc := range []struct {
		agent string
		parse func(context.Context, cass.ScanConfig, string) (cass.Session, error)
	}{
		{"claude-code", (&ClaudeCode{}).parseSession},
		{"gemini-cli", (&GeminiCLI{}).parseSession},
	} {
		t.Run(tc.agent, func(t *testing.T) {
			root := t.TempDir()
			path := filepath.Join(root, "parent.jsonl")
			dir := filepath.Join(root, "parent", "subagents")
			mkdirAll(t, dir)
			writeFile(t, path, failed)
			writeFile(t, filepath.Join(dir, "agent-child.jsonl"), pending)
			writeFile(t, filepath.Join(dir, "agent-acompact-copy.jsonl"), pending)
			wf := filepath.Join(dir, "workflows", "run")
			mkdirAll(t, wf)
			writeFile(t, filepath.Join(wf, "agent-worker.jsonl"), pending)
			sess, err := tc.parse(ctx, cass.ScanConfig{}, path)
			if err != nil {
				t.Fatal(err)
			}
			want := map[string]string{"": "failed", "child": "unanswered"}
			if tc.agent == "claude-code" {
				want["worker"] = "unanswered"
			}
			for _, e := range sess.Friction {
				if e.Kind != want[e.AgentID] || e.IsSidechain != (e.AgentID != "") {
					t.Errorf("unexpected event %+v", e)
				}
				delete(want, e.AgentID)
			}
			if len(want) != 0 {
				t.Errorf("missing calls %v", want)
			}
			checkFrictionRefresh(t, sess)
			if err := os.Symlink(filepath.Join(root, "missing"), filepath.Join(dir, "agent-broken.jsonl")); err != nil {
				t.Fatal(err)
			}
			incomplete, err := tc.parse(ctx, cass.ScanConfig{}, path)
			if err != nil || incomplete.Friction != nil || incomplete.Stats.ToolCalls != sess.Stats.ToolCalls {
				t.Fatalf("broken child: err=%v friction=%+v tool calls=%d", err, incomplete.Friction, incomplete.Stats.ToolCalls)
			}
			if _, err := FrictionForSource(ctx, sess.ID, tc.agent, path); err == nil {
				t.Error("refresh accepted unreadable child")
			}
		})
	}
}

func checkFrictionRefresh(t *testing.T, s cass.Session) {
	t.Helper()
	got, err := FrictionForSource(context.Background(), s.ID, s.Agent, s.SourcePath)
	if err != nil || s.Friction == nil || !reflect.DeepEqual(got, s.Friction) {
		t.Fatalf("refresh = %+v, %v; indexed %+v", got, err, s.Friction)
	}
	if _, err := FrictionForSource(context.Background(), "different-id", s.Agent, s.SourcePath); err == nil {
		t.Error("refresh accepted replaced session")
	}
}

func TestCodexSidechainFriction(t *testing.T) {
	path := filepath.Join(t.TempDir(), "rollout-test.jsonl")
	writeFile(t, path, `{"type":"session_meta","timestamp":"2026-01-01T00:00:00Z","payload":{"id":"child","forked_from_id":"parent","source":{"subagent":{"thread_spawn":{"parent_thread_id":"parent"}}}}}
{"type":"response_item","timestamp":"2026-01-01T00:00:00Z","payload":{"type":"function_call","call_id":"copied","name":"read","arguments":"{}"}}
{"type":"response_item","timestamp":"2026-01-01T00:00:01Z","payload":{"type":"function_call","call_id":"own","name":"read","arguments":"{}"}}`)
	s, err := (&Codex{}).parseSession(context.Background(), cass.ScanConfig{}, path)
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Friction) != 1 || s.Friction[0].Kind != "unanswered" || !s.Friction[0].IsSidechain || s.Friction[0].AgentID != "child" || s.Friction[0].ToolUseID != "own" {
		t.Errorf("forked child events = %+v", s.Friction)
	}
	checkFrictionRefresh(t, s)
}

func TestFrictionZeroAndMissing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test.jsonl")
	writeFile(t, path, `{"type":"system","subtype":"unused","sessionId":"test"}`)
	got, err := FrictionForSource(context.Background(), sessionID(path), "claude-code", path)
	if err != nil || got == nil || len(got) != 0 {
		t.Fatalf("measured zero = %v, %v", got, err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := FrictionForSource(context.Background(), sessionID(path), "claude-code", path); !os.IsNotExist(err) {
		t.Fatalf("missing = %v", err)
	}
}

func ExampleFrictionForSource() {
	path := "../../ccotel/testdata/codex/sessions/rollout-sample.jsonl"
	events, err := FrictionForSource(context.Background(), "codex-sample", "codex-cli", path)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(ccfriction.Count(events)["user_turn"])
	// Output: 1
}
