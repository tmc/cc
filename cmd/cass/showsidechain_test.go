package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tmc/cc/cass"
	"github.com/tmc/cc/cass/service"
)

func TestShowSidechain(t *testing.T) {
	dir := t.TempDir()
	parent := filepath.Join(dir, "thread.jsonl")
	sidecar := strings.TrimSuffix(parent, ".jsonl")
	const child = "subagents/agent-a.jsonl"
	const plain = "subagents/worker.jsonl"
	const legacy = "subagents/older.jsonl"
	const workflow = "subagents/workflows/wf_1/agent-a.jsonl"
	const unindexed = "subagents/agent-b.jsonl"
	const wrongKind = "subagents/workflows/wf_1/journal.jsonl"
	const dotdot = "subagents/../subagents/agent-a.jsonl"
	const linkFile = "subagents/agent-link.jsonl"
	const linkDir = "subagents/workflows/wf_link/agent-a.jsonl"
	absolute := filepath.Join(sidecar, child)

	write := func(path, marker string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		data := fmt.Sprintf(`{"type":"user","uuid":"shared","message":{"role":"user","content":%q}}
{"type":"user","uuid":"ordinary","message":{"role":"user","content":"ordinary entry"}}
`, marker)
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(parent, "parent decision")
	write(absolute, "child decision")
	write(filepath.Join(sidecar, plain), "worker decision")
	write(filepath.Join(sidecar, workflow), "workflow decision")
	write(filepath.Join(sidecar, unindexed), "unindexed decision")
	write(filepath.Join(sidecar, wrongKind), "journal")
	if err := os.WriteFile(filepath.Join(sidecar, legacy), []byte(`{"type":"user","message":{"role":"user","content":"legacy child decision"}}`+"\n"), 0600); err != nil {
		t.Fatal(err)
	}

	// The unrelated session has the same layout and entry UUID. Its files
	// are accessible on disk but do not carry a matching indexed decision.
	other := filepath.Join(dir, "other.jsonl")
	write(other, "other parent")
	write(filepath.Join(dir, "other", child), "other child")
	linked := filepath.Join(dir, "linked.jsonl")
	write(linked, "parent with symlinked sidecar")
	for _, link := range []struct{ name, target string }{
		{filepath.Join(sidecar, linkFile), filepath.Join(dir, "other", child)},
		{filepath.Dir(filepath.Join(sidecar, linkDir)), filepath.Join(dir, "other", "subagents")},
		{strings.TrimSuffix(linked, ".jsonl"), filepath.Join(dir, "other")},
	} {
		if err := os.Symlink(link.target, link.name); err != nil {
			t.Fatal(err)
		}
	}

	// Seed even malformed locators so that the layout checks exercise a
	// recorded source, independently of the check for a matching decision.
	var decisions []cass.Decision
	for _, path := range []string{"", child, plain, workflow, wrongKind, dotdot, absolute, linkFile, linkDir} {
		decisions = append(decisions, cass.Decision{Kind: "question", Sidechain: path, EntryUUID: "shared", Text: "choose"})
	}
	decisions = append(decisions, cass.Decision{Kind: "question", Sidechain: legacy, Text: "choose"})
	dbPath := mcpFixture(t,
		cass.Session{ID: "thread", Agent: "claude-code", SourcePath: parent, Decisions: decisions},
		cass.Session{ID: "other", Agent: "claude-code", SourcePath: other},
		cass.Session{ID: "linked", Agent: "claude-code", SourcePath: linked, Decisions: []cass.Decision{
			{Kind: "question", Sidechain: child, EntryUUID: "shared", Text: "choose"},
		}},
	)
	svc, err := service.New(service.Config{DBPath: dbPath, ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	client := startMCPClient(t, dbPath)
	links := make(map[string]cass.Decision)
	for _, row := range client.tool(t, "decisions", map[string]any{"session_id": "thread"}, false).Rows {
		var d cass.Decision
		if err := json.Unmarshal(row, &d); err != nil {
			t.Fatal(err)
		}
		links[d.Sidechain] = d
	}
	for _, tc := range []struct {
		name, session, sidechain, entry, want string
	}{
		{"parent", "thread", "", "shared", "parent decision"},
		{"direct child", "thread", child, "shared", "child decision"},
		{"plain child filename", "thread", plain, "shared", "worker decision"},
		{"workflow child", "thread", workflow, "shared", "workflow decision"},
		{"UUID absent from source", "thread", legacy, "", "legacy child decision"},
		{"UUID omitted from request", "thread", child, "", ""},
		{"unindexed UUID", "thread", child, "ordinary", ""},
		{"unindexed child", "thread", unindexed, "shared", ""},
		{"other session", "other", child, "shared", ""},
		{"journal", "thread", wrongKind, "shared", ""},
		{"dot dot", "thread", dotdot, "shared", ""},
		{"absolute", "thread", absolute, "shared", ""},
		{"symlink file", "thread", linkFile, "shared", ""},
		{"symlink directory", "thread", linkDir, "shared", ""},
		{"symlink sidecar", "linked", child, "shared", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var args []string
			params := map[string]any{"session_id": tc.session}
			if tc.entry != "" {
				args = append(args, "-entry", tc.entry, "-context", "0")
				params["entry_uuid"] = tc.entry
				params["context"] = 0
			}
			if tc.sidechain != "" {
				args = append(args, "-sidechain", tc.sidechain)
				params["sidechain"] = tc.sidechain
			}
			var out strings.Builder
			err := runShow(t.Context(), svc, append(args, "--", tc.session), &out)
			reject := tc.want == ""
			if (err != nil) != reject {
				t.Errorf("show error = %v, want rejection %v", err, reject)
			}
			reply := client.tool(t, "read_session", params, reject)
			want := ""
			if !reject {
				link := links[tc.sidechain]
				if link.SessionID != tc.session || link.EntryUUID != tc.entry {
					t.Errorf("MCP decisions link for %q = %q, %q", tc.sidechain, link.SessionID, link.EntryUUID)
				}
				want = "0\t❯ " + tc.want + "\n"
				if tc.entry != "" {
					want += "next: 1\n"
				}
			}
			if got := out.String(); got != want || reply.Text != want {
				t.Errorf("show = %q, read_session = %q, want %q", got, reply.Text, want)
			}
		})
	}
}
