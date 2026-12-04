package store

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"

	"github.com/tmc/cc"
	"github.com/tmc/cc/cass"
)

func TestReadOnlyDeletePreservesCache(t *testing.T) {
	ctx := t.Context()
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("XDG_CACHE_HOME", root)
	path := filepath.Join(root, "source.jsonl")
	const entry = `{"type":"user","sessionId":"one","message":{"role":"user","content":"saffron"}}`
	if err := os.WriteFile(path, []byte(entry+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := cc.SummarizeFileCached(ctx, path); err != nil {
		t.Fatal(err)
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		t.Fatal(err)
	}
	cache = filepath.Join(cache, "cc", "sessionentries-v1.json")
	before, err := os.ReadFile(cache)
	if err != nil || !bytes.Contains(before, []byte("saffron")) {
		t.Fatalf("cache missing fixture: %v", err)
	}

	index := filepath.Join(root, "index.db")
	writer, err := New(index)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	if err := writer.BatchIndex(ctx, []cass.Session{{ID: "one", Agent: "example", SourcePath: path}}); err != nil {
		t.Fatal(err)
	}
	reader, err := New(index, WithReadOnly())
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if err := reader.DeleteSource(ctx, "example", "one", path); err == nil {
		t.Fatal("read-only index accepted deletion")
	}
	after, err := os.ReadFile(cache)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("read-only deletion changed the entry cache: %v", err)
	}
}
