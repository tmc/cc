package cc_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tmc/cc"
	"github.com/tmc/cc/ccusage"
	_ "modernc.org/sqlite"
)

func TestNACWorksetMetadata(t *testing.T) {
	db, store, fixtures := nacStore(t)
	f := fixtures[0]
	_, err := db.Exec(`CREATE TABLE worksets (id TEXT, session_id TEXT, kind TEXT, instruction TEXT, status TEXT, summary TEXT, verification_recipe TEXT, created_at TEXT, updated_at TEXT);
CREATE TABLE workset_items (workset_id TEXT, session_id TEXT, position INTEGER, title TEXT, status TEXT, acceptance TEXT, updated_at TEXT);
ALTER TABLE sessions ADD COLUMN extra_headers_json TEXT;
ALTER TABLE sessions ADD COLUMN api_key_env TEXT;
ALTER TABLE sessions ADD COLUMN backend TEXT;
UPDATE sessions SET extra_headers_json='{"Authorization":"hidden secret"}',api_key_env='SECRET_KEY',backend='fireworks-chat';`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO worksets VALUES ('plan',?,'plan','inspect files','planned','fixture',NULL,?,?)", f.ID, f.Created, f.Updated); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT INTO workset_items VALUES ('plan',?,0,'inspect','planned','readable',?)", f.ID, f.Updated); err != nil {
		t.Fatal(err)
	}
	entries, err := cc.ReadFile(context.Background(), store+"#nac:"+f.ID)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(entries)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "hidden secret") || strings.Contains(string(raw), "SECRET_KEY") {
		t.Fatal("authentication metadata exposed")
	}
	if !strings.Contains(string(raw), "fireworks-chat") || !strings.Contains(string(raw), "nac_workset_item") || !strings.Contains(string(raw), "readable") {
		t.Fatalf("missing metadata: %s", raw)
	}
}

type nacFixture struct {
	ID       string          `json:"session_id"`
	CWD      string          `json:"cwd"`
	Model    string          `json:"model"`
	Messages json.RawMessage `json:"messages"`
	Usages   json.RawMessage `json:"usages"`
	Created  string          `json:"created_at"`
	Updated  string          `json:"updated_at"`
}

func nacStore(t *testing.T) (*sql.DB, string, []nacFixture) {
	t.Helper()
	raw, err := os.ReadFile("internal/nacread/testdata/sessions.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixtures []nacFixture
	if err := json.Unmarshal(raw, &fixtures); err != nil {
		t.Fatal(err)
	}
	store := filepath.Join(t.TempDir(), "custom # store.db")
	db, err := sql.Open("sqlite", store)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	_, err = db.Exec(`PRAGMA journal_mode=WAL;
CREATE TABLE sessions (session_id TEXT PRIMARY KEY, cwd TEXT, model TEXT, messages_json TEXT, token_usages_json TEXT, created_at TEXT, updated_at TEXT);
CREATE TABLE episodes (id INTEGER PRIMARY KEY, thread_name TEXT, session_id TEXT, action TEXT, content TEXT, created_at TEXT);`)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range fixtures {
		_, err := db.Exec("INSERT INTO sessions VALUES (?, ?, ?, ?, ?, ?, ?)", f.ID, f.CWD, f.Model, string(f.Messages), string(f.Usages), f.Created, f.Updated)
		if err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("CC_NAC_STORE", store)
	t.Setenv("ANTIGRAVITY_HOMES", "")
	for _, name := range []string{"CLAUDE_HOME", "GEMINI_HOME", "CODEX_HOME", "OPENCODE_HOME", "PI_CODING_AGENT_DIR", "ANTIGRAVITY_HOME"} {
		t.Setenv(name, filepath.Join(t.TempDir(), "empty"))
	}
	return db, store, fixtures
}

func TestNACSnapshots(t *testing.T) {
	_, store, fixtures := nacStore(t)
	ctx := context.Background()
	for _, f := range fixtures {
		t.Run(f.ID, func(t *testing.T) {
			path := store + "#nac:" + f.ID
			entries, err := cc.ReadFile(ctx, path)
			if err != nil {
				t.Fatal(err)
			}
			var messages []struct {
				Role    string            `json:"role"`
				Content *string           `json:"content"`
				Calls   []json.RawMessage `json:"tool_calls"`
			}
			if err := json.Unmarshal(f.Messages, &messages); err != nil {
				t.Fatal(err)
			}
			if len(entries) != len(messages)+2 {
				t.Fatalf("entries=%d, messages=%d", len(entries), len(messages))
			}
			responses, calls, results := 0, 0, 0
			for i, m := range messages {
				e := entries[i+1]
				if e.Source != "nac" || e.SessionID != f.ID || !e.Timestamp.IsZero() {
					t.Errorf("message metadata=%+v", e)
				}
				if m.Role == "tool" {
					results++
					if e.Message.Role != "user" || len(e.Message.ToolResults()) != 1 {
						t.Errorf("tool result=%+v", e)
					}
				}
				if m.Role == "assistant" {
					calls += len(m.Calls)
					if len(m.Calls) != len(e.Message.ToolUses()) {
						t.Errorf("lost tool calls")
					}
					if len(m.Calls) > 0 && e.Message.Usage != nil {
						t.Errorf("usage attached to intermediate tool call")
					}
					if len(m.Calls) == 0 {
						responses++
					}
				}
				if m.Content != nil && m.Role != "tool" {
					var texts []string
					for _, b := range e.Message.ContentBlocks() {
						if b.Type == "text" {
							texts = append(texts, b.Text)
						}
					}
					if strings.Join(texts, "\n") != *m.Content {
						t.Errorf("content changed")
					}
				}
			}
			if calls != results {
				t.Errorf("calls=%d results=%d", calls, results)
			}
			summary, err := cc.SummarizeFile(ctx, path)
			if err != nil {
				t.Fatal(err)
			}
			if summary.FirstPrompt == "" || summary.SessionID != f.ID || summary.ToolUses != calls || summary.Model != f.Model {
				t.Errorf("summary=%+v", summary)
			}
			if cc.Harness(path) != "nac" {
				t.Fatal("wrong harness")
			}
			var want []*struct {
				Input  int `json:"input_tokens"`
				Output int `json:"output_tokens"`
				Read   int `json:"cache_read_tokens"`
				Write  int `json:"cache_write_tokens"`
			}
			if err := json.Unmarshal(f.Usages, &want); err != nil {
				t.Fatal(err)
			}
			input, output, cache := 0, 0, 0
			for _, u := range want {
				if u != nil {
					input += u.Input
					output += u.Output
					cache += u.Read + u.Write
				}
			}
			gotInput, gotOutput, gotCache := 0, 0, 0
			for _, r := range ccusage.FromEntries("nac", entries) {
				gotInput += r.Input
				gotOutput += r.Output
				gotCache += r.CacheRead + r.CacheCreate
			}
			// Responses without recorded usage may be estimated by ccusage.
			if gotInput != input || gotCache != cache || (input > 0 && gotOutput != output) {
				t.Errorf("usage=(%d,%d,%d), want=(%d,%d,%d), responses=%d", gotInput, gotOutput, gotCache, input, output, cache, responses)
			}
		})
	}
}

func TestNACDiscoveryTailAndWAL(t *testing.T) {
	db, store, fixtures := nacStore(t)
	ctx := context.Background()
	f := fixtures[0]
	path := store + "#nac:" + f.ID
	if got, err := cc.ResolveSessionFile(ctx, path, time.Hour); err != nil || got != path {
		t.Fatalf("resolve=%q,%v", got, err)
	}
	files, err := cc.FindSessionFiles(ctx, 100*365*24*time.Hour, "session-data")
	if err != nil {
		t.Fatal(err)
	}
	nac := 0
	for _, p := range files {
		if cc.Harness(p) == "nac" {
			nac++
		}
	}
	if nac != len(fixtures) {
		t.Fatalf("discovered=%d want=%d", nac, len(fixtures))
	}
	before, err := cc.SummarizeFileCached(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	tail, err := cc.NewTail(path)
	if err != nil {
		t.Fatal(err)
	}
	first, err := tail.Poll(ctx)
	if err != nil || !first.Replace {
		t.Fatalf("poll=%+v,%v", first, err)
	}
	raw := `[{"role":"user","content":"changed in WAL"},{"role":"assistant","content":"new reply"}]`
	if _, err := db.Exec("UPDATE sessions SET messages_json=?, updated_at=? WHERE session_id=?", raw, "2026-10-05 23:59:59.123456789", f.ID); err != nil {
		t.Fatal(err)
	}
	after, err := cc.SummarizeFileCached(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if before.FirstPrompt == after.FirstPrompt || after.FirstPrompt != "changed in WAL" {
		t.Fatalf("stale WAL cache: %+v", after)
	}
	second, err := tail.Poll(ctx)
	if err != nil || !second.Replace || second.Summary.FirstPrompt != after.FirstPrompt {
		t.Fatalf("second poll=%+v,%v", second, err)
	}
	if _, _, _, err := cc.ReadFileFrom(ctx, path, 1); err != cc.ErrTailInvalid {
		t.Fatalf("offset error=%v", err)
	}
	if _, err := cc.ReadFile(ctx, store+"#nac:missing"); err == nil {
		t.Fatal("missing session accepted")
	}
	if _, err := cc.ReadFile(ctx, filepath.Join(t.TempDir(), "missing.db")+"#nac:x"); err == nil {
		t.Fatal("missing store accepted")
	}
	if _, err := db.Exec("INSERT INTO episodes VALUES (1, 'worker', ?, 'inspect', 'retained summary', '2026-10-05 23:00:00')", f.ID); err != nil {
		t.Fatal(err)
	}
	episodes, err := cc.ReadSubagents(ctx, path)
	if err != nil || len(episodes) != 1 || !episodes[0].IsSidechain || episodes[0].Message.TextContent() != "retained summary" {
		t.Fatalf("episodes=%+v,%v", episodes, err)
	}
	merged, err := cc.ReadFileWithSubagents(ctx, path)
	if err != nil || merged[1].Message.TextContent() != "changed in WAL" {
		t.Fatalf("conversation reordered: %+v,%v", merged, err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := cc.ReadFile(cancelled, path); err == nil {
		t.Fatal("cancellation ignored")
	}
	if _, err := db.Exec("ALTER TABLE sessions DROP COLUMN token_usages_json"); err != nil {
		t.Fatal(err)
	}
	if _, err := cc.ReadFile(ctx, path); err != nil {
		t.Fatalf("legacy store: %v", err)
	}
	if _, err := db.Exec("UPDATE sessions SET messages_json='broken' WHERE session_id=?", f.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := cc.ReadFile(ctx, path); err == nil || !strings.Contains(err.Error(), "decode nac messages") {
		t.Fatalf("corrupt snapshot=%v", err)
	}
}
