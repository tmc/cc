package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tmc/cc/cass"
	"github.com/tmc/cc/cass/service"
	"github.com/tmc/cc/cass/store"
)

func TestResumeCommandQuotesWorkspace(t *testing.T) {
	got := resumeCommand(cass.Hit{
		SessionID: "sid-123",
		Agent:     "codex-cli",
		Workspace: "/Volumes/My Disk/proj",
	})
	want := "cd '/Volumes/My Disk/proj' && codex resume sid-123"
	if got != want {
		t.Fatalf("resumeCommand = %q, want %q", got, want)
	}
}

func TestResumeCommandQuotesShellMetachars(t *testing.T) {
	got := resumeCommand(cass.Hit{
		SessionID: "sid 123",
		Agent:     "codex-app",
		Workspace: "/work/proj's; rm -rf /",
	})
	want := "cd '/work/proj'\\''s; rm -rf /' && codex resume 'sid 123'"
	if got != want {
		t.Fatalf("resumeCommand = %q, want %q", got, want)
	}
}

func TestResumeCommandLeavesSafeWorkspaceBare(t *testing.T) {
	got := resumeCommand(cass.Hit{
		SessionID: "sid-123",
		Agent:     "codex-cli",
		Workspace: "/work/proj",
	})
	want := "cd /work/proj && codex resume sid-123"
	if got != want {
		t.Fatalf("resumeCommand = %q, want %q", got, want)
	}
}

func TestResumeCommandUsesClaudeSourcePathID(t *testing.T) {
	got := resumeCommand(cass.Hit{
		SessionID:  "cass-sha-id",
		Agent:      "claude-code",
		Workspace:  "/work/proj",
		SourcePath: "/Users/me/.claude/projects/-work-proj/11111111-2222-3333-4444-555555555555.jsonl",
	})
	want := "cd /work/proj && claude --resume 11111111-2222-3333-4444-555555555555"
	if got != want {
		t.Fatalf("resumeCommand = %q, want %q", got, want)
	}
}

func TestResumeCommandSkipsClaudeSubagentPath(t *testing.T) {
	got := resumeCommand(cass.Hit{
		SessionID:  "cass-sha-id",
		Agent:      "claude-code",
		Workspace:  "/work/proj",
		SourcePath: "/Users/me/.claude/projects/-work-proj/11111111/subagents/agent-worker.jsonl",
	})
	want := "cd /work/proj && claude --resume"
	if got != want {
		t.Fatalf("resumeCommand = %q, want %q", got, want)
	}
}

func TestResumeCommandUsesHarness(t *testing.T) {
	tests := []struct {
		agent, path, want string
	}{
		{"pi", "/work/pi session.jsonl", "cd /work && pi --session '/work/pi session.jsonl'"},
		{"pi", "", ""},
		{"antigravity", "/work/brain/probe", "cd /work && agy --conversation probe"},
		{"antigravity", "", ""},
		{"openclaw", "/work/probe.jsonl", ""},
		{"cursor", "/work/state.vscdb", ""},
	}
	for _, tt := range tests {
		t.Run(tt.agent, func(t *testing.T) {
			got := resumeCommand(cass.Hit{Agent: tt.agent, SourcePath: tt.path, Workspace: "/work"})
			if got != tt.want {
				t.Fatalf("resumeCommand = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestResumeCommandUsesGeminiTranscriptID(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "chats")
	if err := os.Mkdir(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "session-fixture.json")
	data := []byte(`{"sessionId":"gemini-native-id","messages":[{"type":"user","content":"fixture"}]}`)
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	got := resumeCommand(cass.Hit{Agent: "gemini-cli", SourcePath: path, SessionID: "cass-sha-id"})
	if want := "gemini --resume gemini-native-id"; got != want {
		t.Fatalf("resumeCommand = %q, want %q", got, want)
	}
}

func TestWorkflowEntryFromRowDecodesPhasesAndAgents(t *testing.T) {
	got := workflowEntryFromRow(store.WorkflowRow{
		ParentSessionID: "parent-1",
		RunID:           "wf_1",
		Name:            "review workflow",
		Status:          "completed",
		AgentCount:      2,
		PhasesJSON:      `[{"title":"Review","detail":"lens pass"}]`,
		AgentsJSON:      `[{"id":"agent-a","label":"lens:api","phase":"Review","agent_type":"Explore"}]`,
	})
	if got.ParentSessionID != "parent-1" || got.RunID != "wf_1" || got.Name != "review workflow" {
		t.Fatalf("workflow entry identity = %+v", got)
	}
	if len(got.Phases) != 1 || got.Phases[0].Title != "Review" || got.Phases[0].Detail != "lens pass" {
		t.Fatalf("phases = %+v", got.Phases)
	}
	if len(got.Agents) != 1 || got.Agents[0].Label != "lens:api" ||
		got.Agents[0].Phase != "Review" || got.Agents[0].AgentType != "Explore" {
		t.Fatalf("agents = %+v", got.Agents)
	}
}

func TestWorkflowAgentLabelsSkipPromptTitles(t *testing.T) {
	got := workflowAgentLabels([]cass.WorkflowAgent{{
		ID:        "agent-a",
		Title:     "You are reviewing this workflow transcript. READ THESE FILES FIRST before responding.",
		AgentType: "Explore",
	}})
	if len(got) != 1 || got[0] != "Explore" {
		t.Fatalf("workflowAgentLabels = %v, want [Explore]", got)
	}
}

func TestRunWorkflowsListsIndexedRuns(t *testing.T) {
	ctx := context.Background()
	start := time.Now().Add(-30 * time.Minute).UTC().Truncate(time.Second)
	svc, err := service.New(service.Config{
		DBPath: filepath.Join(t.TempDir(), "index.db"),
		Collectors: []cass.Collector{cassTestCollector{sessions: []cass.Session{{
			ID:        "parent-1",
			Agent:     "claude-code",
			Title:     "workflow parent",
			Workspace: "/work/proj",
			StartedAt: start,
			EndedAt:   start.Add(time.Hour),
			Messages:  []cass.Message{{Role: "user", Content: "run workflow"}},
			Workflows: []cass.WorkflowRun{{
				RunID:       "wf_1",
				Name:        "review workflow",
				Description: "review this branch",
				Status:      "completed",
				Phases: []cass.WorkflowPhase{
					{Title: "Review"},
					{Title: "Synthesize"},
				},
				AgentCount:        2,
				JournalEventCount: 7,
				StartedAt:         start.Add(time.Minute),
				Agents: []cass.WorkflowAgent{
					{ID: "agent-a", Label: "lens:api", Phase: "Review", AgentType: "Explore"},
					{ID: "agent-b", Phase: "Synthesize", AgentType: "Writer"},
				},
			}, {
				RunID:     "wf_old",
				Name:      "old workflow",
				Status:    "completed",
				StartedAt: time.Now().Add(-48 * time.Hour),
			}},
		}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { svc.Close() })
	if n, err := svc.Index(ctx, true); err != nil || n != 1 {
		t.Fatalf("Index = %d, %v; want 1, nil", n, err)
	}

	text, err := captureStdout(t, func() error {
		return runWorkflows(ctx, svc, []string{"--session", "parent-1"}, false)
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"review workflow",
		"completed",
		"phases: Review / Synthesize",
		"agents: lens:api, Writer",
	} {
		if !strings.Contains(text, want) {
			t.Fatalf("workflow text output missing %q:\n%s", want, text)
		}
	}

	raw, err := captureStdout(t, func() error {
		return runWorkflows(ctx, svc, []string{"parent-1"}, true)
	})
	if err != nil {
		t.Fatal(err)
	}
	var got []workflowListEntry
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("decode JSON output: %v\n%s", err, raw)
	}
	recent := workflowByRunID(got, "wf_1")
	if len(got) != 2 || recent == nil || len(recent.Phases) != 2 || len(recent.Agents) != 2 {
		t.Fatalf("workflow JSON output = %+v", got)
	}
	if recent.CompletedAt != 0 {
		t.Fatalf("workflow completed_at = %d, want omitted zero value", recent.CompletedAt)
	}

	raw, err = captureStdout(t, func() error {
		return runWorkflows(ctx, svc, []string{"--since", "24h"}, true)
	})
	if err != nil {
		t.Fatal(err)
	}
	got = nil
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("decode recent JSON output: %v\n%s", err, raw)
	}
	if len(got) != 1 || got[0].RunID != "wf_1" {
		t.Fatalf("recent workflow JSON output = %+v, want only wf_1", got)
	}

	raw, err = captureStdout(t, func() error {
		return runWorkflows(ctx, svc, []string{"--session", "parent-1", "--since", "24h"}, true)
	})
	if err != nil {
		t.Fatal(err)
	}
	got = nil
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("decode recent session JSON output: %v\n%s", err, raw)
	}
	if len(got) != 1 || got[0].RunID != "wf_1" {
		t.Fatalf("recent session workflow JSON output = %+v, want only wf_1", got)
	}
}

func TestRunRequestsNoRequestsMessage(t *testing.T) {
	ctx := context.Background()
	svc, err := service.New(service.Config{
		DBPath: filepath.Join(t.TempDir(), "index.db"),
		Collectors: []cass.Collector{cassTestCollector{sessions: []cass.Session{{
			ID:        "req-empty-1",
			Agent:     "codex-cli",
			Title:     "no requests",
			Workspace: "/work/reqs",
			StartedAt: time.Now().Add(-time.Minute),
			EndedAt:   time.Now(),
			Messages:  []cass.Message{{Role: "user", Content: "hello"}},
		}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { svc.Close() })
	if _, err := svc.Index(ctx, true); err != nil {
		t.Fatalf("Index: %v", err)
	}

	text, err := captureStdout(t, func() error {
		return runRequests(ctx, svc, nil, false)
	})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(text, "no API requests indexed") {
		t.Fatalf("runRequests output missing API request wording:\n%s", text)
	}
}

func TestRunIndexJSONUsesApiRequestsKey(t *testing.T) {
	// The index command also discovers teams, jobs and artifacts.
	t.Setenv("HOME", t.TempDir())
	for _, key := range []string{"CLAUDE_HOME", "GEMINI_HOME", "ANTIGRAVITY_HOME"} {
		t.Setenv(key, "")
	}
	ctx := context.Background()
	svc, err := service.New(service.Config{
		DBPath: filepath.Join(t.TempDir(), "index.db"),
		Collectors: []cass.Collector{cassTestCollector{sessions: []cass.Session{{
			ID:        "index-json-1",
			Agent:     "codex-cli",
			Title:     "index json",
			Workspace: "/work/index",
			StartedAt: time.Now().Add(-time.Minute),
			EndedAt:   time.Now(),
			Messages:  []cass.Message{{Role: "user", Content: "hello"}},
		}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { svc.Close() })

	if _, err := svc.Index(ctx, true); err != nil {
		t.Fatalf("Index: %v", err)
	}

	raw, err := captureStdout(t, func() error {
		return runIndex(ctx, svc, nil, true)
	})
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(raw), &got); err != nil {
		t.Fatalf("decode JSON output: %v\n%s", err, raw)
	}
	if _, ok := got["api_requests"]; !ok {
		t.Fatalf("index JSON missing api_requests key: %#v", got)
	}
	if _, ok := got["har_requests"]; !ok {
		t.Fatalf("index JSON missing legacy har_requests key: %#v", got)
	}
}

func TestRunIndexWrapsApiRequestError(t *testing.T) {
	ctx := context.Background()
	svc, err := service.New(service.Config{
		DBPath: filepath.Join(t.TempDir(), "index.db"),
		Collectors: []cass.Collector{cassTestCollector{sessions: []cass.Session{{
			ID:        "index-error-1",
			Agent:     "codex-cli",
			Title:     "index error",
			Workspace: "/work/index",
			StartedAt: time.Now().Add(-time.Minute),
			EndedAt:   time.Now(),
			Messages:  []cass.Message{{Role: "user", Content: "hello"}},
		}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { svc.Close() })

	if _, err := svc.Index(ctx, true); err != nil {
		t.Fatalf("Index: %v", err)
	}

	err = runIndex(ctx, svc, []string{"--har-dir", filepath.Join(t.TempDir(), "missing")}, false)
	if err == nil || !strings.Contains(err.Error(), "index api requests") {
		t.Fatalf("runIndex error = %v, want wrapped api request wording", err)
	}
}

func TestIndexUsageMentionsApiRequestDir(t *testing.T) {
	fs := newIndexFlagSet()
	var buf bytes.Buffer
	fs.SetOutput(&buf)
	fs.Usage()
	got := buf.String()
	for _, want := range []string{"--api-request-dir", "-api-request-dir", "-har-dir"} {
		if !strings.Contains(got, want) {
			t.Fatalf("index usage missing %q:\n%s", want, got)
		}
	}
}

func TestWebListenAddress(t *testing.T) {
	for _, tt := range []struct {
		name string
		args []string
		want string
	}{
		{"default", nil, "127.0.0.1:8080"},
		{"all interfaces", []string{"-addr", ":8080"}, ":8080"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if got := parseWebFlags(tt.args).Addr; got != tt.want {
				t.Errorf("listen address = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestRewriteIndexArgsMapsApiRequestDir(t *testing.T) {
	got := rewriteIndexArgs([]string{"--api-request-dir", "/tmp/reqs", "--api-request-dir=/tmp/reqs2", "--har-dir", "/tmp/old"})
	want := []string{"--har-dir", "/tmp/reqs", "--har-dir=/tmp/reqs2", "--har-dir", "/tmp/old"}
	if !slicesEqual(got, want) {
		t.Fatalf("rewriteIndexArgs = %#v, want %#v", got, want)
	}
}

func slicesEqual[T comparable](a, b []T) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func workflowByRunID(workflows []workflowListEntry, id string) *workflowListEntry {
	for i := range workflows {
		if workflows[i].RunID == id {
			return &workflows[i]
		}
	}
	return nil
}

type cassTestCollector struct {
	sessions []cass.Session
}

func (c cassTestCollector) Name() string { return "test" }

func (c cassTestCollector) Detect(context.Context) (*cass.DetectionResult, error) {
	return &cass.DetectionResult{Agent: c.Name(), Found: true, Paths: []string{"test"}}, nil
}

func (c cassTestCollector) Scan(ctx context.Context, _ cass.ScanConfig, out chan<- cass.Session) error {
	defer close(out)
	for _, sess := range c.sessions {
		select {
		case out <- sess:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

func captureStdout(t *testing.T, fn func() error) (string, error) {
	t.Helper()
	old := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	readDone := make(chan struct {
		b   []byte
		err error
	}, 1)
	go func() {
		b, err := io.ReadAll(r)
		readDone <- struct {
			b   []byte
			err error
		}{b: b, err: err}
	}()
	os.Stdout = w
	runErr := fn()
	w.Close()
	os.Stdout = old
	read := <-readDone
	r.Close()
	if runErr != nil {
		return string(read.b), runErr
	}
	return string(read.b), read.err
}

func TestBuildSearchRequestSnippet(t *testing.T) {
	tests := []struct {
		name    string
		args    []string
		want    int
		opts    searchOptions
		wantErr bool
	}{
		{name: "default", args: []string{"retry"}, want: 40, opts: searchOptions{snippet: 40}},
		{name: "narrow", args: []string{"-snippet", "8", "retry"}, want: 8, opts: searchOptions{snippet: 8}},
		{name: "max", args: []string{"-snippet", "64", "retry"}, want: 64, opts: searchOptions{snippet: 64}},
		{name: "zero", args: []string{"-snippet", "0", "retry"}, want: 0, opts: searchOptions{snippet: 0}},
		{name: "render", args: []string{"-render", "retry"}, want: 40, opts: searchOptions{snippet: 40, render: true}},
		{name: "too wide", args: []string{"-snippet", "65", "retry"}, wantErr: true},
		{name: "negative", args: []string{"-snippet", "-1", "retry"}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req, opts, err := buildSearchRequest(tt.args)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("buildSearchRequest(%q) = nil error, want error", tt.args)
				}
				return
			}
			if err != nil {
				t.Fatalf("buildSearchRequest(%q): %v", tt.args, err)
			}
			if req.SnippetTokens != tt.want {
				t.Errorf("SnippetTokens = %d, want %d", req.SnippetTokens, tt.want)
			}
			if opts != tt.opts {
				t.Errorf("opts = %+v, want %+v", opts, tt.opts)
			}
			if req.Query != "retry" {
				t.Errorf("Query = %q, want %q", req.Query, "retry")
			}
		})
	}
}

func TestSearchPattern(t *testing.T) {
	tests := []struct{ in, want string }{
		{"", ""},
		{"retry", "retry"},
		{"retry policy", "retry|policy"},
		{"  retry   policy  ", "retry|policy"},
	}
	for _, tt := range tests {
		if got := searchPattern(tt.in); got != tt.want {
			t.Errorf("searchPattern(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

func TestFormatSnippet(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "no markers", in: "plain text here", want: "plain text here"},
		{name: "one pair", in: "a >>>hit<<< b", want: "a hit b"},
		{name: "several pairs", in: ">>>a<<< b >>>c<<<", want: "a b c"},
		{name: "unterminated", in: "a >>>b c", want: "a b c"},
		{name: "punctuation", in: "(>>>hit<<<)", want: "(hit)"},
		{name: "newlines fold out", in: "a\nb\tc", want: "a b c"},
		{name: "multibyte", in: "café → 日本語 🎉", want: "café → 日本語 🎉"},
		{name: "multibyte match", in: "a >>>café<<< b", want: "a café b"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := formatSnippet(tt.in, 100, 4); got != tt.want {
				t.Errorf("formatSnippet(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestFormatSnippetWraps(t *testing.T) {
	got := formatSnippet("aaa bbb ccc ddd", 20, 4)
	want := "aaa bbb ccc ddd"
	if got != want {
		t.Fatalf("formatSnippet = %q, want %q", got, want)
	}
	got = formatSnippet(strings.Repeat("word ", 8), 20, 4)
	if !strings.Contains(got, "\n    ") {
		t.Fatalf("formatSnippet did not fold with indent: %q", got)
	}
}
