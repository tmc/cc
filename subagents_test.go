package cc

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestSubagents(t *testing.T) {
	for _, tt := range []struct {
		name                      string
		child, meta, notification bool
		want                      int
	}{
		{"none", false, false, false, 0},
		{"child", true, false, false, 1},
		{"joined", true, true, true, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "parent.jsonl")
			parent := `{"type":"user","sessionId":"p","message":{"role":"user","content":"hi"}}` + "\n"
			if tt.notification {
				parent += `{"type":"queue-operation","content":"<task-notification><task-id>a</task-id><tool-use-id>tool1</tool-use-id><status>completed</status></task-notification>"}` + "\n"
			}
			writeTestFile(t, path, parent)
			dir := filepath.Join(filepath.Dir(path), "parent", "subagents")
			if tt.child {
				writeTestFile(t, filepath.Join(dir, "agent-a.jsonl"), `{"type":"assistant","sessionId":"p","message":{"role":"assistant","content":"done"}}`+"\n")
			}
			if tt.meta {
				writeTestFile(t, filepath.Join(dir, "agent-a.meta.json"), `{"agentType":"Explore","description":"look"}`)
			}
			children, err := Subagents(context.Background(), path)
			if err != nil {
				t.Fatal(err)
			}
			if len(children) != tt.want {
				t.Fatalf("children = %d, want %d", len(children), tt.want)
			}
			if tt.want == 0 {
				return
			}
			c := children[0]
			if c.AgentID != "a" || c.ParentSessionID != "p" || len(c.Entries) != 1 || !c.Entries[0].IsSidechain || c.Entries[0].AgentID != "a" {
				t.Fatalf("child = %+v", c)
			}
			if tt.notification && (c.ToolUseID != "tool1" || c.Notification == nil || c.Meta.AgentType != "Explore") {
				t.Fatalf("join = %+v", c)
			}
		})
	}
}

func TestCodexSubagents(t *testing.T) {
	root := filepath.Join(t.TempDir(), "sessions")
	meta := func(id, parent string) string {
		return `{"type":"session_meta","payload":{"id":"` + id + `","source":{"subagent":{"thread_spawn":{"parent_thread_id":"` + parent + `"}}}}}` + "\n"
	}
	parent := filepath.Join(root, "2026", "09", "parent.jsonl")
	writeTestFile(t, parent, meta("p", ""))
	writeTestFile(t, filepath.Join(root, "2026", "10", "child.jsonl"), meta("c", "p"))
	writeTestFile(t, filepath.Join(root, "other.jsonl"), meta("other", "unrelated"))
	writeTestFile(t, filepath.Join(root, "grandchild.jsonl"), meta("g", "c"))
	children, err := Subagents(context.Background(), parent)
	if err != nil {
		t.Fatal(err)
	}
	if len(children) != 1 || children[0].AgentID != "c" || children[0].ParentSessionID != "p" || children[0].ToolUseID != "" {
		t.Fatalf("children = %+v", children)
	}
}

func TestSubagentErrors(t *testing.T) {
	for _, tt := range []struct {
		name string
		read func(context.Context, string) error
	}{
		{"linkage", func(ctx context.Context, p string) error { _, err := Subagents(ctx, p); return err }},
		{"entries", func(ctx context.Context, p string) error { _, err := ReadSubagents(ctx, p); return err }},
		{"merged", func(ctx context.Context, p string) error { _, err := ReadFileWithSubagents(ctx, p); return err }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "p.jsonl")
			writeTestFile(t, path, "{\"type\":\"user\"}\n")
			// A dangling symlink reliably fails even when tests run as a privileged user.
			dir := filepath.Join(filepath.Dir(path), "p", "subagents")
			writeTestFile(t, filepath.Join(dir, "keep"), "")
			if err := os.Symlink(filepath.Join(dir, "missing"), filepath.Join(dir, "agent-broken.jsonl")); err != nil {
				t.Fatal(err)
			}
			if err := tt.read(context.Background(), path); err == nil {
				t.Fatal("missing child error was hidden")
			}
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			if err := tt.read(ctx, path); !errors.Is(err, context.Canceled) {
				t.Fatalf("canceled = %v", err)
			}
		})
	}
}

func TestSubagentMetadataError(t *testing.T) {
	path := filepath.Join(t.TempDir(), "p.jsonl")
	writeTestFile(t, path, "{\"type\":\"user\"}\n")
	dir := filepath.Join(filepath.Dir(path), "p", "subagents")
	writeTestFile(t, filepath.Join(dir, "agent-a.jsonl"), "{\"type\":\"assistant\"}\n")
	writeTestFile(t, filepath.Join(dir, "agent-a.meta.json"), "{")
	if _, err := Subagents(context.Background(), path); err == nil {
		t.Fatal("malformed metadata error hidden")
	}
}

func TestSubagentMetaFieldsAndWorkflows(t *testing.T) {
	path := filepath.Join(t.TempDir(), "parent.jsonl")
	writeTestFile(t, path, `{"type":"user","sessionId":"p","message":{"role":"user","content":"hi"}}`+"\n")

	subDir := filepath.Join(filepath.Dir(path), "parent", "subagents")
	writeTestFile(t, filepath.Join(subDir, "agent-top.jsonl"), `{"type":"assistant","sessionId":"p","message":{"role":"assistant","content":"top"}}`+"\n")
	writeTestFile(t, filepath.Join(subDir, "agent-top.meta.json"), `{
		"agentType":"general-purpose",
		"isBuiltIn":true,
		"description":"top agent",
		"toolUseId":"toolu_top",
		"parentAgentId":"agent-root",
		"spawnDepth":1,
		"requestShape":"background",
		"requestNonInteractive":true,
		"pickedEffortModel":"fable",
		"enclosingToolUseId":"toolu_enclosing",
		"model":"haiku",
		"finished":true
	}`)

	wfDir := filepath.Join(subDir, "workflows", "wf_123")
	writeTestFile(t, filepath.Join(wfDir, "agent-wf1.jsonl"), `{"type":"assistant","sessionId":"p","message":{"role":"assistant","content":"wf"}}`+"\n")
	writeTestFile(t, filepath.Join(wfDir, "agent-wf1.meta.json"), `{
		"agentType":"workflow-worker",
		"isBuiltIn":false,
		"description":"wf worker",
		"toolUseId":"toolu_wf1",
		"parentAgentId":"agent-top",
		"spawnDepth":2,
		"requestShape":"workflow",
		"requestNonInteractive":false,
		"pickedEffortModel":"opus",
		"finished":null
	}`)
	// Non-wf_ directory under workflows should be ignored.
	writeTestFile(t, filepath.Join(subDir, "workflows", "other", "agent-skip.jsonl"), `{"type":"assistant","sessionId":"p","message":{"role":"assistant","content":"skip"}}`+"\n")

	children, err := Subagents(context.Background(), path)
	if err != nil {
		t.Fatalf("Subagents: %v", err)
	}
	if len(children) != 2 {
		t.Fatalf("len(children) = %d, want 2: %+v", len(children), children)
	}

	byID := map[string]Subagent{}
	for _, c := range children {
		byID[c.AgentID] = c
	}

	top, ok := byID["top"]
	if !ok {
		t.Fatalf("missing top subagent: %+v", children)
	}
	if top.ToolUseID != "toolu_top" || !top.Meta.IsBuiltIn || top.Meta.ParentAgentID != "agent-root" ||
		top.Meta.SpawnDepth != 1 || top.Meta.RequestShape != "background" ||
		!top.Meta.RequestNonInteractive || top.Meta.PickedEffortModel != "fable" ||
		top.Meta.EnclosingToolUseID != "toolu_enclosing" || top.Meta.Model != "haiku" ||
		top.Meta.Finished == nil || !*top.Meta.Finished {
		t.Fatalf("top = %+v, meta = %+v", top, top.Meta)
	}

	wf, ok := byID["wf1"]
	if !ok {
		t.Fatalf("missing workflow subagent: %+v", children)
	}
	if wf.ToolUseID != "toolu_wf1" || wf.Meta.IsBuiltIn || wf.Meta.ParentAgentID != "agent-top" ||
		wf.Meta.SpawnDepth != 2 || wf.Meta.RequestShape != "workflow" ||
		wf.Meta.RequestNonInteractive || wf.Meta.PickedEffortModel != "opus" ||
		wf.Meta.Finished != nil {
		t.Fatalf("wf = %+v, meta = %+v", wf, wf.Meta)
	}
}
