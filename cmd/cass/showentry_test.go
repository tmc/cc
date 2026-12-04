package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tmc/cc/cass"
)

func TestShowEntryUUID(t *testing.T) {
	const source = `{"type":"metadata","nested":{"uuid":"target"}}
{"type":"user","uuid":"earlier","message":{"role":"user","content":"before"}}
{"type":"user","uuid":"target","message":{"role":"user","content":"chosen option"}}
{"type":"user","uuid":"later","message":{"role":"user","content":"after"}}
`
	path := filepath.Join(t.TempDir(), "synthetic.jsonl")
	if err := os.WriteFile(path, []byte(source), 0600); err != nil {
		t.Fatal(err)
	}
	svc := showService(t, path)
	for _, tc := range []struct {
		name string
		args []string
		want string
		err  string
	}{
		{"entry", []string{"-entry", "target", "-context", "0", "--", "sample"}, "2\t❯ chosen option\nnext: 3\n", ""},
		{"context", []string{"sample", "-entry", "target", "-context", "1"}, "1\t❯ before\n2\t❯ chosen option\n3\t❯ after\n", ""},
		{"missing", []string{"sample", "-entry", "unknown"}, "", "not found"},
		{"empty", []string{"sample", "-entry", ""}, "", "empty entry UUID"},
		{"from", []string{"sample", "-entry", "target", "-from", "0"}, "", "cannot be combined"},
		{"around", []string{"sample", "-entry", "target", "-around", "0"}, "", "cannot be combined"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out strings.Builder
			err := runShow(t.Context(), svc, tc.args, &out)
			if (err == nil) != (tc.err == "") || err != nil && !strings.Contains(err.Error(), tc.err) {
				t.Fatalf("error = %v, want %q", err, tc.err)
			}
			if got := out.String(); got != tc.want {
				t.Errorf("show = %q, want %q", got, tc.want)
			}
		})
	}

	c := startMCPClient(t, mcpFixture(t, cass.Session{ID: "-sample", Agent: "claude-code", SourcePath: path}))
	page := c.tool(t, "read_session", map[string]any{"session_id": "-sample", "entry_uuid": "target", "context": 0}, false)
	if want := "2\t❯ chosen option\nnext: 3\n"; page.Text != want {
		t.Errorf("MCP read_session = %q, want %q", page.Text, want)
	}
	for _, args := range []map[string]any{
		{"session_id": "-sample", "entry_uuid": "unknown"},
		{"session_id": "-sample", "entry_uuid": "target", "around": 2},
		{"session_id": "-sample", "entry_uuid": "target", "from": 2},
	} {
		c.tool(t, "read_session", args, true)
	}
}
