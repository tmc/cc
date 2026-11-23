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
)

// TestSessionCacheVersions loads a cache file written before records carried a
// version and checks that the Claude summary in it is rebuilt while the
// antigravity summary and index entry are reused.
func TestSessionCacheVersions(t *testing.T) {
	root := t.TempDir()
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
	if s := got.Summaries[claude].Stamp; s != claudeStamp+"v1;" {
		t.Errorf("claude summary stamp = %q, want %q", s, claudeStamp+"v1;")
	}
	if s := got.Summaries[brain].Stamp; s != brainStamp {
		t.Errorf("antigravity summary stamp = %q, want unchanged %q", s, brainStamp)
	}
	if s := got.Entries[brain].Stamp; s != brainStamp {
		t.Errorf("antigravity entry stamp = %q, want unchanged %q", s, brainStamp)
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
