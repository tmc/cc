package service

import (
	"bytes"
	"crypto/rand"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tmc/cc"
	"github.com/tmc/cc/cass"
	"github.com/tmc/cc/cass/collector"
)

// A canary and its control are separate unicode61 tokens. A MATCH query can
// find the canary even when punctuation in the surrounding credential is lost.
type leakProbe struct {
	canary, control string
}

func newLeakProbe(field string) leakProbe {
	suffix := strings.ToLower(rand.Text())
	return leakProbe{field + "secret" + suffix, field + "public" + suffix}
}

func (p leakProbe) text() string {
	return p.control + " pk_test_" + p.canary
}

func TestIndexLeak(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	homeToken := "home" + strings.ToLower(rand.Text())
	home := filepath.Join(root, homeToken)
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(home, "cache"))
	t.Setenv("CC_INDEX_REDACT", "")
	// AllIndexEntries discovers several harnesses. Keep every root inside
	// the fixture, including when the invoking shell set its own overrides.
	t.Setenv("ANTIGRAVITY_HOMES", "")
	for _, env := range []string{"CLAUDE_HOME", "GEMINI_HOME", "CODEX_HOME", "PI_CODING_AGENT_DIR", "OPENCODE_HOME", "ANTIGRAVITY_HOME"} {
		t.Setenv(env, filepath.Join(root, env))
	}
	t.Setenv("CC_NAC_STORE", filepath.Join(root, "absent.db"))

	title, prompt := newLeakProbe("title"), newLeakProbe("prompt")
	input, output := newLeakProbe("input"), newLeakProbe("output")
	cwd, skill := newLeakProbe("cwd"), newLeakProbe("skill")
	survivor := newLeakProbe("survivor")
	probes := []leakProbe{title, prompt, input, output, cwd}

	// Claude Code derives the indexed workspace from the encoded project
	// directory. The cache also stores the decoded cwd from the transcript.
	projects := filepath.Join(root, "projects")
	workspace := "/" + cwd.control + "/pk_test_" + cwd.canary
	path := filepath.Join(projects, strings.ReplaceAll(workspace, "/", "-"), "victim.jsonl")
	// Make the content span overflow pages. Logical deletion can lose the
	// row and its FTS postings while leaving this control in a freed page.
	body := output.text() + " " + strings.Repeat(output.control+" ", 4096)
	writeLeakSession(t, path, home+workspace, title.text(), prompt.text()+" "+home,
		input.text(), body)
	// Antigravity exercises the other map in the same cache: AllIndexEntries
	// caches an IndexEntry here, while a Claude transcript caches a summary.
	agHome := os.Getenv("ANTIGRAVITY_HOME")
	logs := filepath.Join(agHome, "brain", "survivor", ".system_generated", "logs")
	if err := os.MkdirAll(logs, 0o700); err != nil {
		t.Fatal(err)
	}
	step := fmt.Sprintf(`{"step_index":0,"source":"USER","type":"USER_INPUT","created_at":%q,"content":%q}`+"\n", time.Now().UTC().Format(time.RFC3339Nano), survivor.text())
	if err := os.WriteFile(filepath.Join(logs, "transcript_full.jsonl"), []byte(step), 0o600); err != nil {
		t.Fatal(err)
	}

	svc, err := New(Config{
		DBPath: filepath.Join(root, "index.db"),
		Collectors: []cass.Collector{
			&collector.ClaudeCode{Root: projects},
			&collector.Antigravity{Root: agHome},
			// A collector may supply normalized text without parsing a Claude
			// transcript. Skill names go into both FTS and a child table.
			collectorFunc{name: "synthetic", sessions: []cass.Session{{
				ID: "normalized", Agent: "synthetic",
				Skills: []cass.SkillUse{{Name: skill.text(), Kind: "selected"}},
			}}},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	if n, err := svc.Index(ctx, true); err != nil || n != 3 {
		t.Fatalf("index: %d sessions, %v; want 3", n, err)
	}
	if _, err := cc.SummarizeFileCached(ctx, path); err != nil {
		t.Fatal(err)
	}
	if entries, err := cc.AllIndexEntries(time.Hour, ""); err != nil || len(entries) != 1 {
		t.Fatalf("entry cache: %d entries, %v; want 1", len(entries), err)
	}
	cacheDir, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	cachePath := filepath.Join(cacheDir, "cc", "sessionentries-v1.json")
	raw := openLeakSQL(t, svc.DBPath())

	check := func(t *testing.T, deleted bool) {
		t.Helper()
		// Read the live files before any query or Close can checkpoint them.
		files := readLeakFiles(t, svc.DBPath())
		cache := readLeakFile(t, cachePath)
		sidecars, err := filepath.Glob(cachePath + ".*")
		if err != nil {
			t.Fatal(err)
		}
		for _, sidecar := range sidecars {
			cache = append(cache, 0)
			cache = append(cache, readLeakFile(t, sidecar)...)
		}
		for _, p := range append([]leakProbe{survivor, skill}, probes...) {
			checkLeakToken(t, raw, files, p.canary, false)
			if bytes.Contains(cache, []byte(p.canary)) {
				t.Errorf("cache contains %s", p.canary)
			}
			checkLeakToken(t, raw, files, p.control, !deleted || p == survivor || p == skill)
		}
		// A cache hit must be independently observable on disk. Tool payloads
		// and normalized skill rows are outside the summary's schema.
		for _, p := range []leakProbe{prompt, title, cwd, survivor} {
			if got, want := bytes.Contains(cache, []byte(p.control)), !deleted || p == survivor; got != want {
				t.Errorf("cache contains %s = %v, want %v", p.control, got, want)
			}
		}
		checkLeakToken(t, raw, files, homeToken, false)
		if bytes.Contains(cache, []byte(homeToken)) {
			t.Errorf("cache contains home directory")
		}
	}
	t.Run("indexed", func(t *testing.T) { check(t, false) })
	var id string
	if err := raw.QueryRow("SELECT id FROM sessions WHERE title LIKE ?", "%"+title.control+"%").Scan(&id); err != nil {
		t.Fatal(err)
	}
	// Force a pre-deletion copy into the main database. The next scan must
	// catch stale database pages even when every WAL frame was truncated.
	if _, err := raw.Exec("PRAGMA wal_checkpoint(FULL)"); err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(readLeakFile(t, svc.DBPath()), []byte(output.control)) {
		t.Fatal("overflow control absent from main database before deletion")
	}
	if err := svc.store.Delete(ctx, cass.DeleteFilter{IDs: []string{id}}); err != nil {
		t.Fatal(err)
	}
	t.Run("deleted", func(t *testing.T) { check(t, true) })
}

func TestIndexLeakForce(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CACHE_HOME", home)
	p, removed := newLeakProbe("legacy"), newLeakProbe("removed")
	root := t.TempDir()
	path := filepath.Join(root, "projects", "-repo", "legacy.jsonl")
	writeLeakSession(t, path, "/repo", p.text(), p.text(), "", strings.Repeat(p.text()+" ", 1024))
	victim := filepath.Join(filepath.Dir(path), "raw.jsonl")
	writeLeakSession(t, victim, "/repo", removed.text(), removed.text(), "", strings.Repeat(removed.text()+" ", 1024))
	cfg := Config{
		DBPath:     filepath.Join(root, "index.db"),
		Collectors: []cass.Collector{&collector.ClaudeCode{Root: filepath.Dir(path)}},
	}

	t.Setenv("CC_INDEX_REDACT", "false")
	legacy, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if n, err := legacy.Index(t.Context(), false); err != nil || n != 2 {
		legacy.Close()
		t.Fatalf("index legacy: %d sessions, %v; want 2", n, err)
	}
	raw := openLeakSQL(t, cfg.DBPath)
	files := readLeakFiles(t, cfg.DBPath)
	checkLeakToken(t, raw, files, p.canary, true)
	checkLeakToken(t, raw, files, removed.canary, true)
	if err := legacy.Close(); err != nil {
		t.Fatal(err)
	}

	t.Setenv("CC_INDEX_REDACT", "")
	svc, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	// A retraction must erase an unredacted row created by an older writer.
	// Keep its source out of the forced scan below, as a retracting source would.
	var id string
	if err := raw.QueryRow("SELECT id FROM sessions WHERE title LIKE ?", "%"+removed.control+"%").Scan(&id); err != nil {
		t.Fatal(err)
	}
	if err := svc.store.DeleteSource(t.Context(), "claude-code", id, victim); err != nil {
		t.Fatal(err)
	}
	t.Run("raw deleted", func(t *testing.T) {
		files := readLeakFiles(t, cfg.DBPath)
		checkLeakToken(t, raw, files, removed.canary, false)
		checkLeakToken(t, raw, files, removed.control, false)
		checkLeakToken(t, raw, files, p.canary, true)
	})
	if err := os.Remove(victim); err != nil {
		t.Fatal(err)
	}
	// Seed an opt-out cache after the deletion so only the forced reindex
	// can remove its copy of the survivor's secret.
	t.Setenv("CC_INDEX_REDACT", "false")
	if _, err := cc.SummarizeFileCached(t.Context(), path); err != nil {
		t.Fatal(err)
	}
	cacheDir, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	cachePath := filepath.Join(cacheDir, "cc", "sessionentries-v1.json")
	if !bytes.Contains(readLeakFile(t, cachePath), []byte(p.canary)) {
		t.Fatal("legacy canary absent from opt-out cache")
	}
	t.Setenv("CC_INDEX_REDACT", "")
	if n, err := svc.Index(t.Context(), true); err != nil || n != 1 {
		t.Fatalf("force index: %d sessions, %v; want 1", n, err)
	}
	files = readLeakFiles(t, cfg.DBPath)
	checkLeakToken(t, raw, files, p.canary, false)
	checkLeakToken(t, raw, files, p.control, true)
	if bytes.Contains(readLeakFile(t, cachePath), []byte(p.canary)) {
		t.Error("legacy canary survived forced reindex in cache")
	}
}

func writeLeakSession(t *testing.T, path, cwd, title, prompt, input, output string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	data := fmt.Sprintf(`{"type":"custom-title","customTitle":%q}
{"type":"user","uuid":"u1","timestamp":"2026-01-01T12:00:00Z","cwd":%q,"message":{"role":"user","content":%q}}
{"type":"assistant","uuid":"a1","timestamp":"2026-01-01T12:01:00Z","message":{"role":"assistant","content":[{"type":"tool_use","name":"Bash","id":"call","input":{"command":%q}}]}}
{"type":"user","uuid":"u2","timestamp":"2026-01-01T12:02:00Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"call","content":%q}]}}
`, title, cwd, prompt, "echo "+input, output)
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func openLeakSQL(t *testing.T, path string) *sql.DB {
	t.Helper()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

func readLeakFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return bytes.ToLower(data)
}

func readLeakFiles(t *testing.T, dbPath string) map[string][]byte {
	t.Helper()
	files := make(map[string][]byte)
	for _, suffix := range []string{"", "-wal", "-shm"} {
		path := dbPath + suffix
		files[filepath.Base(path)] = readLeakFile(t, path)
	}
	return files
}

func checkLeakToken(t *testing.T, db *sql.DB, files map[string][]byte, token string, want bool) {
	t.Helper()
	found := false
	for name, data := range files {
		if bytes.Contains(data, []byte(token)) {
			found = true
			if !want {
				t.Errorf("%s still contains %s", name, token)
			}
		}
	}
	if want && !found {
		t.Errorf("cannot find %s in database or journals", token)
	}
	var n int
	if err := db.QueryRow("SELECT count(*) FROM session_fts WHERE session_fts MATCH ?", token).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if (n > 0) != want {
		t.Errorf("FTS MATCH %s returned %d rows, want hit = %v", token, n, want)
	}
}
