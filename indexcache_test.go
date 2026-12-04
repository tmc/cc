package cc

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tmc/cc/internal/indexredact"
)

// TestSessionCacheVersions loads a cache file written before records carried a
// version and checks that the Claude summary in it is rebuilt while the
// antigravity summary and index entry are reused.
func TestSessionCacheVersions(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CC_INDEX_REDACT", "false") // preserve records written by the pre-redaction cache
	for _, k := range []string{"HOME", "XDG_CACHE_HOME", "CLAUDE_HOME", "CODEX_HOME", "GEMINI_HOME", "OPENCODE_HOME", "PI_CODING_AGENT_DIR"} {
		t.Setenv(k, root)
	}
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
	claudeStamp, brainStamp := oldStamp(claude), oldStamp(transcript)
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
	if s := got.Summaries[indexredact.SourceKey(claude)].Stamp; s != cacheStamp(claudeStamp+"v1;") {
		t.Errorf("claude summary stamp = %q, want %q", s, cacheStamp(claudeStamp+"v1;"))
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
