package cc

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/tmc/cc/internal/indexredact"
)

// TestSessionCacheVersions checks that a stale Claude summary is rebuilt
// while current Antigravity records are reused.
func TestSessionCacheVersions(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CC_INDEX_REDACT", "false") // preserve records written by the pre-redaction cache
	for _, k := range []string{"HOME", "XDG_CACHE_HOME", "CLAUDE_HOME", "CODEX_HOME", "GEMINI_HOME", "OPENCODE_HOME", "PI_CODING_AGENT_DIR"} {
		t.Setenv(k, root)
	}
	t.Setenv("ANTIGRAVITY_HOMES", "")
	t.Setenv("ANTIGRAVITY_HOME", filepath.Join(root, "antigravity"))
	t.Setenv("CC_NAC_STORE", filepath.Join(root, "absent.db"))
	sessionCache = entryCache{}
	t.Cleanup(func() { sessionCache = entryCache{} })

	cachePath, err := cacheFile()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(cachePath, root+string(filepath.Separator)) {
		t.Fatalf("cache file %s is outside the test root %s", cachePath, root)
	}

	claude := filepath.Join(root, "projects", "-repo", "repl-session.jsonl")
	data, err := os.ReadFile("testdata/repl-session.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, claude, data)

	brain := filepath.Join(root, "antigravity", "brain", "ag-cached")
	transcript := filepath.Join(brain, ".system_generated", "logs", "transcript_full.jsonl")
	step := fmt.Sprintf(`{"step_index":0,"source":"USER","type":"USER_INPUT","created_at":%q,"content":"inspect main.go"}`+"\n", time.Now().Format(time.RFC3339Nano))
	writeFile(t, transcript, []byte(step))

	// Stamps as written before versions existed.
	oldStamp := func(path string) string {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		return fmt.Sprintf("%s:%d:%d;", filepath.Base(path), info.Size(), info.ModTime().UnixNano())
	}
	claudeStamp, brainStamp := oldStamp(claude), oldStamp(transcript)+"v1;"
	now := time.Now().Format(time.RFC3339Nano)
	old, err := json.Marshal(map[string]any{
		"entries": map[string]any{
			brain: map[string]any{"stamp": brainStamp, "entry": IndexEntry{SessionID: "ag-cached", FullPath: brain, FirstPrompt: "cached entry", Created: now, Modified: now}},
		},
		"summaries": map[string]any{
			claude: map[string]any{"stamp": claudeStamp, "summary": SessionSummary{AsstMessages: 99, CustomTitle: "cached summary"}},
			brain:  map[string]any{"stamp": brainStamp, "summary": SessionSummary{AsstMessages: 99, CustomTitle: "cached summary"}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, cachePath, old)

	tests := []struct {
		name      string
		path      string
		wantAsst  int
		wantTitle string
	}{
		{"claude rebuilt", claude, 2, ""},
		{"antigravity reused", brain, 99, "cached summary"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s, err := SummarizeFileCached(context.Background(), tt.path)
			if err != nil {
				t.Fatal(err)
			}
			if s.AsstMessages != tt.wantAsst || s.CustomTitle != tt.wantTitle {
				t.Errorf("SummarizeFileCached = AsstMessages %d, CustomTitle %q; want %d, %q", s.AsstMessages, s.CustomTitle, tt.wantAsst, tt.wantTitle)
			}
		})
	}

	entries, err := AllIndexEntries(time.Hour, "")
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range entries {
		if e.FullPath == brain {
			found = true
			if e.FirstPrompt != "cached entry" {
				t.Errorf("antigravity entry FirstPrompt = %q, want the cached entry", e.FirstPrompt)
			}
		}
	}
	if !found {
		t.Errorf("AllIndexEntries has no entry for %s", brain)
	}

	data, err = os.ReadFile(cachePath)
	if err != nil {
		t.Fatal(err)
	}
	var got cacheFormat
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatal(err)
	}
	if s := got.Summaries[indexredact.SourceKey(claude)].Stamp; s != cacheStamp(claudeStamp+"v2;") {
		t.Errorf("claude summary stamp = %q, want %q", s, cacheStamp(claudeStamp+"v2;"))
	}
	if s := got.Summaries[indexredact.SourceKey(brain)].Stamp; s != cacheStamp(brainStamp) {
		t.Errorf("antigravity summary stamp = %q, want unchanged %q", s, cacheStamp(brainStamp))
	}
	if s := got.Entries[indexredact.SourceKey(brain)].Stamp; s != cacheStamp(brainStamp) {
		t.Errorf("antigravity entry stamp = %q, want unchanged %q", s, cacheStamp(brainStamp))
	}
}

func writeFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestSessionCacheProtection(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", home)
	t.Setenv("CC_INDEX_REDACT", "false")
	path, err := cacheFile()
	if err != nil {
		t.Fatal(err)
	}
	canary := "canary" + strings.Repeat("w", 24)
	secret := "sk-" + canary
	source := filepath.Join(home, secret+".jsonl")
	survivor := filepath.Join(home, "survivor.jsonl")
	c := new(entryCache)
	e := IndexEntry{SessionID: "session", FullPath: source, ProjectPath: home + "/project", FirstPrompt: "entrycontrol " + secret, Summary: secret}
	s := SessionSummary{File: source, FirstPrompt: secret, CustomTitle: "summarycontrol " + secret, CWD: home + "/project", DistinctCWDs: []string{home + "/project"}, Slug: secret, Model: secret}
	stamp := secret + ":123"
	c.put(source, stamp, e)
	c.putSummary(source, stamp, s)
	c.put(survivor, "789", IndexEntry{FirstPrompt: "survivorcontrol", FullPath: survivor})
	c.flush()
	read := func() string {
		t.Helper()
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	if !strings.Contains(read(), canary) {
		t.Fatal("opted-out cache did not store synthetic secret")
	}
	t.Setenv("CC_INDEX_REDACT", "true")
	if err := RedactSessionCache(); err != nil {
		t.Fatal(err)
	}
	if data := read(); strings.Contains(data, canary) || strings.Contains(data, "entrycontrol") {
		t.Fatalf("unprotected records retained by migration: %s", data)
	}
	c.put(source, stamp, e)
	c.putSummary(source, stamp, s)
	c.put(survivor, "789", IndexEntry{FirstPrompt: "survivorcontrol", FullPath: survivor})
	c.flush()
	if data := read(); strings.Contains(data, canary) || strings.Contains(data, home) || !strings.Contains(data, "entrycontrol") || !strings.Contains(data, "summarycontrol") {
		t.Fatalf("redacted cache = %s", data)
	}
	if got, ok := c.get(source, stamp); !ok || got.FullPath != source || got.ProjectPath != e.ProjectPath || strings.Contains(got.FirstPrompt, canary) {
		t.Fatalf("get after migration = %+v, %t", got, ok)
	}
	if got, ok := c.getSummary(source, stamp); !ok || got.File != source || got.CWD != s.CWD || len(got.DistinctCWDs) != 1 || got.DistinctCWDs[0] != s.CWD || strings.Contains(got.CustomTitle, canary) {
		t.Fatalf("getSummary after migration = %+v, %t", got, ok)
	}
	// Another process holds the protected snapshot and has a write pending.
	c.put("unrelated", "123", IndexEntry{FirstPrompt: "pending"})
	if err := ForgetCachedSessions(indexredact.SourceKey(source)); err != nil {
		t.Fatal(err)
	}
	c.flush()
	if data := read(); strings.Contains(data, "entrycontrol") || strings.Contains(data, "summarycontrol") || !strings.Contains(data, "survivorcontrol") {
		t.Fatalf("cache after forgetting source and flushing a stale snapshot = %s", data)
	}
}

func TestSessionCacheRedactsBeforeTruncating(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", home)
	t.Setenv("CC_INDEX_REDACT", "")
	file := filepath.Join(home, "test.jsonl")
	marker := "lowercasecanary"
	prompt := strings.Repeat("a", 179) + " sk-" + marker + strings.Repeat("z", 40)
	data := fmt.Sprintf("{\"type\":\"user\",\"message\":{\"role\":\"user\",\"content\":%q}}\n", prompt)
	writeFile(t, file, []byte(data))
	raw, err := SummarizeFile(context.Background(), file)
	if err != nil || !strings.Contains(raw.FirstPrompt, marker) {
		t.Fatalf("uncached prompt = %q, %v", raw.FirstPrompt, err)
	}
	if _, err := SummarizeFileCached(context.Background(), file); err != nil {
		t.Fatal(err)
	}
	cache, err := cacheFile()
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(cache)
	if err != nil || strings.Contains(string(b), marker) || !strings.Contains(string(b), "[REDACTED_API_KEY]") {
		t.Fatalf("cache = %s, %v", b, err)
	}
}

func TestSessionCacheWithholdsToolResult(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", home)
	t.Setenv("CC_INDEX_REDACT", "")
	file := filepath.Join(home, "session.jsonl")
	data := `{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"read1","name":"Read","input":{"file_path":".env"}}]}}
{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"read1","content":"unknowntooltoken"},{"type":"text","text":"cachecontrol"}]}}
`
	writeFile(t, file, []byte(data))
	raw, err := SummarizeFile(context.Background(), file)
	if err != nil || !strings.Contains(raw.FirstPrompt, "unknowntooltoken") {
		t.Fatalf("uncached prompt = %q, %v", raw.FirstPrompt, err)
	}
	if _, err := SummarizeFileCached(context.Background(), file); err != nil {
		t.Fatal(err)
	}
	cache, err := cacheFile()
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(cache)
	if err != nil || strings.Contains(string(b), "unknowntooltoken") || !strings.Contains(string(b), "cachecontrol") {
		t.Fatalf("cache = %s, %v", b, err)
	}
}

func TestForgetPendingCacheWrite(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", home)
	t.Setenv("CC_INDEX_REDACT", "")
	source := filepath.Join(home, "pending.jsonl")
	writer := new(entryCache)
	writer.putSummary(source, "stamp", SessionSummary{File: source, FirstPrompt: "pendingvictim"})
	if err := ForgetCachedSessions(source); err != nil {
		t.Fatal(err)
	}
	writer.flush()
	path, err := cacheFile()
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(path)
	if err != nil || strings.Contains(string(b), "pendingvictim") {
		t.Fatalf("cache after flushing concurrent writer = %s, %v", b, err)
	}
}

func TestCachePolicyChangesBeforeFlush(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", home)
	t.Setenv("CC_INDEX_REDACT", "false")
	var writer entryCache
	source := filepath.Join(home, "session.jsonl")
	writer.putSummary(source, "stamp", SessionSummary{FirstPrompt: "Bearer pendingsecret"})
	t.Setenv("CC_INDEX_REDACT", "true")
	writer.flush()
	path, err := cacheFile()
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), "pendingsecret") {
		t.Error("flushing an old snapshot wrote the opt-out secret")
	}
}

func TestEntryCacheConcurrentFlush(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", home)
	t.Setenv("CC_INDEX_REDACT", "false")
	sessionCache = entryCache{}
	t.Cleanup(func() { sessionCache = entryCache{} })

	const n = 24
	paths := make([]string, n)
	for i := range n {
		p := filepath.Join(home, fmt.Sprintf("sess-%02d.jsonl", i))
		data := fmt.Sprintf("{\"type\":\"user\",\"message\":{\"role\":\"user\",\"content\":\"prompt %d\"}}\n", i)
		writeFile(t, p, []byte(data))
		paths[i] = p
	}

	var wg sync.WaitGroup
	errs := make([]error, n)
	for i, p := range paths {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = SummarizeFileCached(context.Background(), p)
		}()
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("SummarizeFileCached[%d]: %v", i, err)
		}
	}

	// Reload from disk into a fresh cache and verify every summary persisted.
	fresh := new(entryCache)
	for i, p := range paths {
		s, ok := fresh.getSummary(p, sessionStamp(p))
		if !ok {
			t.Errorf("summary %d (%s) missing after concurrent flush", i, p)
			continue
		}
		if want := fmt.Sprintf("prompt %d", i); s.FirstPrompt != want {
			t.Errorf("summary %d FirstPrompt = %q, want %q", i, s.FirstPrompt, want)
		}
	}
}

func TestAllIndexEntriesOpenCodeCached(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("XDG_CACHE_HOME", root)
	t.Setenv("CC_INDEX_REDACT", "false")
	t.Setenv("CLAUDE_HOME", filepath.Join(root, "claude-empty"))
	t.Setenv("GEMINI_HOME", filepath.Join(root, "gemini-empty"))
	t.Setenv("CODEX_HOME", filepath.Join(root, "codex-empty"))
	t.Setenv("OPENCODE_HOME", filepath.Join(root, "opencode"))
	t.Setenv("PI_CODING_AGENT_DIR", filepath.Join(root, "pi-empty"))
	t.Setenv("ANTIGRAVITY_HOMES", "")
	t.Setenv("ANTIGRAVITY_HOME", filepath.Join(root, "antigravity-empty"))
	t.Setenv("CC_NAC_STORE", filepath.Join(root, "absent.db"))
	sessionCache = entryCache{}
	t.Cleanup(func() { sessionCache = entryCache{} })

	sessionPath := filepath.Join(root, "opencode", "storage", "session", "proj", "ses_cached.json")
	nowMS := time.Now().UnixMilli()
	writeFile(t, sessionPath, []byte(fmt.Sprintf(`{"id":"ses_cached","directory":"/work/cached","time":{"created":%d,"updated":%d}}`, nowMS, nowMS)))
	writeFile(t, filepath.Join(root, "opencode", "storage", "message", "ses_cached", "msg_1.json"), []byte(fmt.Sprintf(`{"id":"msg_1","sessionID":"ses_cached","role":"user","time":{"created":%d}}`, nowMS)))
	writeFile(t, filepath.Join(root, "opencode", "storage", "part", "msg_1", "prt_1.json"), []byte(`{"id":"prt_1","sessionID":"ses_cached","messageID":"msg_1","type":"text","text":"cached opencode prompt"}`))

	got, err := AllIndexEntries(24*time.Hour, "")
	if err != nil {
		t.Fatalf("AllIndexEntries: %v", err)
	}
	if len(got) != 1 || got[0].FirstPrompt != "cached opencode prompt" || got[0].MessageCount != 1 {
		t.Fatalf("first AllIndexEntries = %+v", got)
	}

	// Verify entry landed in sessionCache on disk.
	fresh := new(entryCache)
	if e, ok := fresh.get(sessionPath, sessionStamp(sessionPath)); !ok || e.FirstPrompt != "cached opencode prompt" {
		t.Fatalf("cached entry = %+v, ok=%v", e, ok)
	}

	// Adding a second message updates message/<id> dir mtime and invalidates cache.
	time.Sleep(10 * time.Millisecond)
	writeFile(t, filepath.Join(root, "opencode", "storage", "message", "ses_cached", "msg_2.json"), []byte(fmt.Sprintf(`{"id":"msg_2","sessionID":"ses_cached","role":"assistant","time":{"created":%d}}`, nowMS+1000)))
	got, err = AllIndexEntries(24*time.Hour, "")
	if err != nil {
		t.Fatalf("second AllIndexEntries: %v", err)
	}
	if len(got) != 1 || got[0].MessageCount != 2 {
		t.Fatalf("second AllIndexEntries = %+v, want MessageCount=2", got)
	}
}

func TestSummarizeSkipsRedactionOnNonCandidateEntries(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", home)
	t.Setenv("CC_INDEX_REDACT", "")
	sessionCache = entryCache{}
	t.Cleanup(func() { sessionCache = entryCache{} })

	file := filepath.Join(home, "late-prompt.jsonl")
	big := strings.Repeat("tool output payload line ", 20000) // ~500 KB
	var b strings.Builder
	// Preamble user message (skipped for FirstPrompt)
	b.WriteString(`{"type":"user","message":{"role":"user","content":"<instructions>system preamble</instructions>"}}` + "\n")
	// Meta user message (skipped for FirstPrompt)
	b.WriteString(`{"type":"user","isMeta":true,"message":{"role":"user","content":"meta message"}}` + "\n")
	// Assistant message with sensitive Read .env tool_use + large text
	fmt.Fprintf(&b, `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":%q},{"type":"tool_use","id":"r1","name":"Read","input":{"file_path":".env"}}]}}`+"\n", big)
	// Tool-result-only user message with large payload (skipped for FirstPrompt)
	fmt.Fprintf(&b, `{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"other","content":%q}]}}`+"\n", big)
	// Actual FirstPrompt candidate referencing both the sensitive tool_result and an API key
	b.WriteString(`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"r1","content":"envsecret"},{"type":"text","text":"real prompt sk-latecanary12345678901234567890"}]}}` + "\n")
	writeFile(t, file, []byte(b.String()))

	s, err := SummarizeFileCached(context.Background(), file)
	if err != nil {
		t.Fatalf("SummarizeFileCached: %v", err)
	}
	if strings.Contains(s.FirstPrompt, "envsecret") {
		t.Errorf("FirstPrompt leaked withheld tool_result: %q", s.FirstPrompt)
	}
	if strings.Contains(s.FirstPrompt, "latecanary") || !strings.Contains(s.FirstPrompt, "[REDACTED_API_KEY]") {
		t.Errorf("FirstPrompt did not redact API key: %q", s.FirstPrompt)
	}
	if !strings.Contains(s.FirstPrompt, "real prompt") {
		t.Errorf("FirstPrompt = %q, want to contain %q", s.FirstPrompt, "real prompt")
	}
}

func TestSummarizeFileCachedTailResumeParity(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", home)
	t.Setenv("CC_INDEX_REDACT", "false")
	sessionCache = entryCache{}
	t.Cleanup(func() { sessionCache = entryCache{} })

	file := filepath.Join(home, ".claude", "projects", "-work", "sess-tail.jsonl")
	initial := strings.Join([]string{
		`{"type":"user","sessionId":"sess-tail","cwd":"/work/a","timestamp":"2026-04-01T10:00:00Z","message":{"role":"user","content":"initial prompt"}}`,
		`{"type":"assistant","sessionId":"sess-tail","cwd":"/work/a","timestamp":"2026-04-01T10:00:01Z","message":{"role":"assistant","model":"claude-sonnet-4-6","content":[{"type":"text","text":"working"},{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"ls"}}]}}`,
		`{"type":"user","sessionId":"sess-tail","cwd":"/work/a","timestamp":"2026-04-01T10:00:02Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}}`,
	}, "\n") + "\n"
	writeFile(t, file, []byte(initial))

	first, err := SummarizeFileCached(context.Background(), file)
	if err != nil {
		t.Fatalf("first SummarizeFileCached: %v", err)
	}
	if first.TotalLines != 3 || first.UserMessages != 1 || first.AsstMessages != 1 || first.ToolUses != 1 {
		t.Fatalf("first summary = %+v", first)
	}

	// Append new events (new cwd, custom-title, compact boundary, new model, tool_use, second user prompt).
	appended := strings.Join([]string{
		`{"type":"custom-title","sessionId":"sess-tail","customTitle":"Tail Title","timestamp":"2026-04-01T10:01:00Z"}`,
		`{"type":"system","subtype":"compact_boundary","sessionId":"sess-tail","timestamp":"2026-04-01T10:01:01Z"}`,
		`{"type":"user","sessionId":"sess-tail","cwd":"/work/b","timestamp":"2026-04-01T10:01:02Z","message":{"role":"user","content":"follow up"}}`,
		`{"type":"assistant","sessionId":"sess-tail","cwd":"/work/b","timestamp":"2026-04-01T10:01:03Z","message":{"role":"assistant","model":"claude-opus-4-6","content":[{"type":"tool_use","id":"t2","name":"Read","input":{"file_path":"a.go"}},{"type":"tool_use","id":"t3","name":"Read","input":{"file_path":"b.go"}}]}}`,
	}, "\n") + "\n"
	f, err := os.OpenFile(file, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(appended); err != nil {
		f.Close()
		t.Fatal(err)
	}
	f.Close()

	resumed, err := SummarizeFileCached(context.Background(), file)
	if err != nil {
		t.Fatalf("resumed SummarizeFileCached: %v", err)
	}
	entries, err := ReadFile(context.Background(), file)
	if err != nil {
		t.Fatalf("ReadFile: %v", err)
	}
	want := Summarize(file, entries)
	if !reflect.DeepEqual(resumed, want) {
		t.Fatalf("tail-resumed summary mismatch:\n got: %+v\nwant: %+v", resumed, want)
	}

	// Rewrite the file with a different prefix and larger size; must invalidate and re-parse from byte 0.
	rewritten := strings.Repeat(`{"type":"user","sessionId":"sess-rewritten","cwd":"/work/c","timestamp":"2026-04-02T10:00:00Z","message":{"role":"user","content":"completely new session content padding"}}`+"\n", 20)
	writeFile(t, file, []byte(rewritten))
	rebuilt, err := SummarizeFileCached(context.Background(), file)
	if err != nil {
		t.Fatalf("rebuilt SummarizeFileCached: %v", err)
	}
	if rebuilt.SessionID != "sess-rewritten" || rebuilt.TotalLines != 20 || rebuilt.CWD != "/work/c" {
		t.Fatalf("rebuilt summary = %+v, want sess-rewritten/20//work/c", rebuilt)
	}
}
