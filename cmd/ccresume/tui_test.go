package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/tmc/cc"
	"github.com/tmc/cc/internal/resumetui"
)

func TestForkInvocation(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CLAUDE_HOME", filepath.Join(root, "cl"))
	t.Setenv("CODEX_HOME", filepath.Join(root, "cx"))
	t.Setenv("GEMINI_HOME", filepath.Join(root, "gm"))
	t.Setenv("ANTIGRAVITY_HOMES", "")
	t.Setenv("ANTIGRAVITY_HOME", filepath.Join(root, "agy"))
	t.Setenv("OPENCODE_HOME", filepath.Join(root, "oc"))
	t.Setenv("GROK_HOME", filepath.Join(root, "gk"))
	t.Setenv("PI_CODING_AGENT_DIR", filepath.Join(root, "pi"))

	piPath := filepath.Join(root, "pi", "sessions", "proj", "2026-01-01_pi-1.jsonl")
	writeTextFile(t, piPath, `{"type":"session","id":"pi-1"}`+"\n")

	tests := []struct {
		name     string
		entry    cc.IndexEntry
		wantBin  string
		wantArgs []string
		wantOK   bool
	}{
		{
			name:     "claude session",
			entry:    cc.IndexEntry{SessionID: "abc-123", FullPath: filepath.Join(root, "cl", "projects", "-foo", "abc-123.jsonl")},
			wantBin:  "claude",
			wantArgs: []string{"-r", "abc-123", "--fork-session"},
			wantOK:   true,
		},
		{
			name:     "claude subagent forks parent",
			entry:    cc.IndexEntry{SessionID: "agent-sub1", FullPath: filepath.Join(root, "cl", "projects", "-foo", "parent-1", "subagents", "agent-sub1.jsonl")},
			wantBin:  "claude",
			wantArgs: []string{"-r", "parent-1", "--fork-session"},
			wantOK:   true,
		},
		{
			name:     "codex session",
			entry:    cc.IndexEntry{SessionID: "019a-codex", FullPath: filepath.Join(root, "cx", "sessions", "2026", "01", "01", "rollout-019a.jsonl")},
			wantBin:  "codex",
			wantArgs: []string{"fork", "019a-codex"},
			wantOK:   true,
		},
		{
			name:     "pi session",
			entry:    cc.IndexEntry{SessionID: "pi-1", FullPath: piPath},
			wantBin:  "pi",
			wantArgs: []string{"--fork", piPath},
			wantOK:   true,
		},
		{
			name:     "opencode session",
			entry:    cc.IndexEntry{SessionID: "ses_abc", FullPath: filepath.Join(root, "oc", "storage", "session", "proj", "ses_abc.json")},
			wantBin:  "opencode",
			wantArgs: []string{"run", "-s", "ses_abc", "--fork"},
			wantOK:   true,
		},
		{
			name:   "antigravity unsupported",
			entry:  cc.IndexEntry{SessionID: "ag-1234", FullPath: filepath.Join(root, "agy", "brain", "1234")},
			wantOK: false,
		},
		{
			name:   "gemini unsupported",
			entry:  cc.IndexEntry{SessionID: "gem-1", FullPath: filepath.Join(root, "gm", "projects", "-foo", "gem-1.jsonl")},
			wantOK: false,
		},
		{
			name:   "nac unsupported",
			entry:  cc.IndexEntry{SessionID: "nac-1", FullPath: "/tmp/.nac/store.db#nac:nac-1"},
			wantOK: false,
		},
		{
			name:   "grok unsupported",
			entry:  cc.IndexEntry{SessionID: "grok-1", FullPath: filepath.Join(root, "gk", "sessions", "proj", "grok-1", "updates.jsonl")},
			wantOK: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			bin, args, ok := forkInvocation(tt.entry)
			if ok != tt.wantOK || bin != tt.wantBin || !reflect.DeepEqual(args, tt.wantArgs) {
				t.Fatalf("forkInvocation() = (%q, %v, %v), want (%q, %v, %v)", bin, args, ok, tt.wantBin, tt.wantArgs, tt.wantOK)
			}
		})
	}
}

func TestResumeInvocationGrok(t *testing.T) {
	root := t.TempDir()
	t.Setenv("GROK_HOME", filepath.Join(root, "gk"))
	entry := cc.IndexEntry{
		SessionID: "grok-42",
		FullPath:  filepath.Join(root, "gk", "sessions", "proj", "grok-42", "updates.jsonl"),
	}
	bin, args := resumeInvocation(entry)
	if bin != "grok" || !reflect.DeepEqual(args, []string{"--resume", "grok-42"}) {
		t.Fatalf("resumeInvocation(grok) = (%q, %v), want (grok, [--resume grok-42])", bin, args)
	}
}

func TestPeekJSONLHeadTailLargeFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "large.jsonl")

	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	headLine := `{"type":"user","cwd":"/tmp/work","gitBranch":"feat/tui","timestamp":"2026-12-20T10:00:00Z","message":{"role":"user","content":"Implement interactive ccresume picker"}}` + "\n"
	if _, err := f.WriteString(headLine); err != nil {
		t.Fatal(err)
	}
	// Write > 6 MB of filler lines in the middle so head+tail peek must skip them.
	filler := `{"type":"assistant","timestamp":"2026-12-20T10:05:00Z","message":{"role":"assistant","content":"` + strings.Repeat("x", 4000) + `"}}` + "\n"
	for i := 0; i < 1600; i++ {
		if _, err := f.WriteString(filler); err != nil {
			t.Fatal(err)
		}
	}
	tailLine := `{"type":"custom-title","customTitle":"Interactive TUI Work","timestamp":"2026-12-20T12:30:00Z"}` + "\n"
	if _, err := f.WriteString(tailLine); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	start := time.Now()
	peek := peekJSONLHeadTail(path)
	elapsed := time.Since(start)

	if peek.cwd != "/tmp/work" {
		t.Errorf("cwd = %q, want /tmp/work", peek.cwd)
	}
	if peek.gitBranch != "feat/tui" {
		t.Errorf("gitBranch = %q, want feat/tui", peek.gitBranch)
	}
	if peek.firstPrompt != "Implement interactive ccresume picker" {
		t.Errorf("firstPrompt = %q", peek.firstPrompt)
	}
	if peek.customTitle != "Interactive TUI Work" {
		t.Errorf("customTitle = %q, want Interactive TUI Work", peek.customTitle)
	}
	wantTime, _ := time.Parse(time.RFC3339, "2026-12-20T12:30:00Z")
	if !peek.lastTime.Equal(wantTime) {
		t.Errorf("lastTime = %v, want %v", peek.lastTime, wantTime)
	}
	if elapsed > 200*time.Millisecond {
		t.Errorf("peekJSONLHeadTail took %v on 6MB file; expected fast O(1) peek", elapsed)
	}
}

func TestReadJSONLTailEntries(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tail.jsonl")

	var buf bytes.Buffer
	for i := 0; i < 40; i++ {
		buf.WriteString(`{"type":"user","timestamp":"2026-12-20T10:00:00Z","message":{"role":"user","content":"turn ` + strings.Repeat("a", 80) + `"}}` + "\n")
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	entries, truncated, err := readJSONLTailEntries(context.Background(), path, 1024, 5)
	if err != nil {
		t.Fatalf("readJSONLTailEntries: %v", err)
	}
	if !truncated {
		t.Errorf("truncated = false, want true")
	}
	if len(entries) != 5 {
		t.Errorf("len(entries) = %d, want 5", len(entries))
	}
}

func TestRunInteractiveNonTTYGuard(t *testing.T) {
	orig := isTerminalFn
	t.Cleanup(func() { isTerminalFn = orig })
	isTerminalFn = func(uintptr) bool { return false }

	err := runInteractive()
	if err == nil || !strings.Contains(err.Error(), "-i requires a terminal") {
		t.Fatalf("runInteractive() err = %v, want '-i requires a terminal'", err)
	}
}

func TestExecuteInteractiveActionPrintCmd(t *testing.T) {
	captureStdout := func(fn func() error) (string, error) {
		orig := os.Stdout
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		os.Stdout = w
		runErr := fn()
		_ = w.Close()
		os.Stdout = orig
		out, _ := io.ReadAll(r)
		_ = r.Close()
		return string(out), runErr
	}

	out, err := captureStdout(func() error {
		return executeInteractiveAction(resumetui.Action{
			Kind:    resumetui.ActionPrint,
			Command: "cd ~/proj; claude -r sess-1",
		}, false)
	})
	if err != nil {
		t.Fatalf("ActionPrint err = %v", err)
	}
	if strings.TrimSpace(out) != "cd ~/proj; claude -r sess-1" {
		t.Fatalf("ActionPrint stdout = %q", out)
	}

	out, err = captureStdout(func() error {
		return executeInteractiveAction(resumetui.Action{
			Kind:    resumetui.ActionResume,
			Command: "cd ~/proj; codex resume cx-9",
		}, true)
	})
	if err != nil {
		t.Fatalf("ActionResume printOnly err = %v", err)
	}
	if strings.TrimSpace(out) != "cd ~/proj; codex resume cx-9" {
		t.Fatalf("ActionResume printOnly stdout = %q", out)
	}
}

func TestTUIBackendPreviewAndNormalize(t *testing.T) {
	dir := t.TempDir()
	projDir := filepath.Join(dir, "repo")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	sessionPath := filepath.Join(dir, "sess-1.jsonl")
	content := strings.Join([]string{
		`{"type":"user","cwd":"` + projDir + `","timestamp":"2026-12-20T10:00:00Z","message":{"role":"user","content":"Fix the parser bug"}}`,
		`{"type":"assistant","timestamp":"2026-12-20T10:01:00Z","message":{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Write","input":{"file_path":"` + filepath.Join(projDir, "parser.go") + `","content":"package p"}}]}}`,
		`{"type":"frame-link","frameUrl":"https://claude.ai/artifact/abc123"}`,
	}, "\n") + "\n"
	if err := os.WriteFile(sessionPath, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}

	b := &tuiBackend{sidSide: "src"}
	s := resumetui.Session{
		ID:          "sess-1",
		FullPath:    sessionPath,
		Harness:     "claude",
		FirstPrompt: "Fix the parser bug",
		ProjectPath: projDir,
		Modified:    time.Now(),
	}

	// TabConversation
	conv, err := b.Preview(context.Background(), s, resumetui.TabConversation, "")
	if err != nil {
		t.Fatalf("TabConversation: %v", err)
	}
	if !strings.Contains(conv.Body, "Fix the parser bug") {
		t.Errorf("TabConversation body missing prompt: %q", conv.Body)
	}

	// TabFiles
	files, err := b.Preview(context.Background(), s, resumetui.TabFiles, "")
	if err != nil {
		t.Fatalf("TabFiles: %v", err)
	}
	if len(files.Files) < 2 {
		t.Fatalf("TabFiles got %d files (%v), want >= 2 (wrote + frame-link)", len(files.Files), files.Files)
	}
	if files.Body != "" {
		t.Errorf("TabFiles Body = %q, want empty when Files is populated", files.Body)
	}

	// TabContext
	ctxPreview, err := b.Preview(context.Background(), s, resumetui.TabContext, "")
	if err != nil {
		t.Fatalf("TabContext: %v", err)
	}
	if !strings.Contains(ctxPreview.Body, "claude -r sess-1") || !strings.Contains(ctxPreview.Body, "--fork-session") {
		t.Errorf("TabContext body missing resume/fork commands: %q", ctxPreview.Body)
	}

	// NormalizeQuery
	nq := b.NormalizeQuery("https://claude.ai/artifact/3iU8FUFimT5RCZALkC1T69?foo=bar")
	if nq.Query != "3iU8FUFimT5RCZALkC1T69" || !nq.IsIDResolution {
		t.Errorf("NormalizeQuery(url) = %+v", nq)
	}
}

func BenchmarkDiscoverTier0(b *testing.B) {
	backend := &tuiBackend{sidSide: "src"}
	for i := 0; i < b.N; i++ {
		out := make(chan resumetui.Session, 256)
		start := time.Now()
		var firstDur, fiftyDur time.Duration
		total := 0
		done := make(chan struct{})
		go func() {
			defer close(done)
			for range out {
				total++
				if total == 1 {
					firstDur = time.Since(start)
				} else if total == 50 {
					fiftyDur = time.Since(start)
				}
			}
		}()
		_ = backend.Discover(context.Background(), resumetui.DiscoverOpts{Since: 7 * 24 * time.Hour}, out)
		close(out)
		<-done
		totalDur := time.Since(start)
		b.ReportMetric(float64(firstDur.Microseconds())/1000.0, "first_ms")
		b.ReportMetric(float64(fiftyDur.Microseconds())/1000.0, "fifty_ms")
		b.ReportMetric(float64(totalDur.Microseconds())/1000.0, "total_ms")
		b.ReportMetric(float64(total), "sessions")
	}
}
