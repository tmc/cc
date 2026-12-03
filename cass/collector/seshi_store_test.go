package collector_test

import (
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"testing"

	"github.com/tmc/cc/cass"
	"github.com/tmc/cc/cass/service"
)

func TestSeshiIndexAndSearch(t *testing.T) {
	root := materializeSeshiStore(t)
	t.Setenv("HOME", t.TempDir())
	for _, key := range []string{"CLAUDE_HOME", "GEMINI_HOME", "ANTIGRAVITY_HOME", "CODEX_HOME", "OPENCODE_HOME", "XDG_DATA_HOME", "PI_CODING_AGENT_DIR"} {
		t.Setenv(key, "")
	}
	alias := filepath.Join(t.TempDir(), "archive")
	if err := os.Symlink(root, alias); err != nil {
		t.Fatal(err)
	}
	storeURL := (&url.URL{Scheme: "file", Path: filepath.ToSlash(alias)}).String()
	t.Setenv("SESHI_STORE__URL", storeURL)
	svc, err := service.New(service.Config{DBPath: filepath.Join(t.TempDir(), "index.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	ctx := t.Context()

	if n, err := svc.Index(ctx, true); err != nil || n != 1 {
		t.Fatalf("Index with the configured store = %d, %v, want one indexed session", n, err)
	}

	t.Setenv("SESHI_STORE__URL", "")
	// A native collector walking this store would index this unrelated file.
	other := `{"type":"user","sessionId":"other","message":{"role":"user","content":"orphantranscript"}}`
	if err := os.WriteFile(filepath.Join(root, "other.jsonl"), []byte(other), 0o644); err != nil {
		t.Fatal(err)
	}
	if n, err := svc.Index(ctx, true, root); err != nil || n != 1 {
		t.Fatalf("Index with an explicit store = %d, %v, want one indexed session", n, err)
	}
	res, err := svc.Search(ctx, cass.SearchRequest{Query: "orphantranscript"})
	if err != nil || len(res.Hits) != 0 {
		t.Fatalf("search for unrelated transcript = %+v, %v, want no hits", res, err)
	}
	if n, err := svc.IndexRoots(ctx, []string{root}); err != nil || n != 1 {
		t.Fatalf("IndexRoots = %d, %v, want one indexed session", n, err)
	}
	filter := cass.Filters{Agent: "seshi", Workspace: "/work/indigo"}
	for _, query := range []string{"heliotrope", "crocus"} {
		res, err := svc.Search(ctx, cass.SearchRequest{Query: query, Filters: filter})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Hits) != 1 || res.Hits[0].SessionID != seshiFixtureID {
			t.Errorf("Search(%q) hits = %+v, want session %s", query, res.Hits, seshiFixtureID)
		}
	}

	// The pointer can be tombstoned before its trace objects are removed.
	path := filepath.Join(root, seshiFixtureDir, "metadata.json")
	var meta map[string]json.RawMessage
	if err := json.Unmarshal(readSeshiFile(t, path), &meta); err != nil {
		t.Fatal(err)
	}
	delete(meta, "head")
	meta["traces"] = json.RawMessage("[]")
	meta["status"] = json.RawMessage(`"redacted"`)
	data, err := json.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
	// A serverless store may contain only the owners directory.
	if err := os.Remove(filepath.Join(root, "seshi.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.IndexRoots(ctx, []string{storeURL}); err != nil {
		t.Fatal(err)
	}
	res, err = svc.Search(ctx, cass.SearchRequest{Query: "crocus"})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Hits) != 0 {
		t.Errorf("search after tombstone returned %+v", res.Hits)
	}
}
