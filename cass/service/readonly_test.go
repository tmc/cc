package service

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestReadOnlyService(t *testing.T) {
	path := filepath.Join(t.TempDir(), "missing", "index.db")
	if svc, err := New(Config{DBPath: path, ReadOnly: true}); err == nil {
		svc.Close()
		t.Fatal("read-only open created a missing index")
	}
	if _, err := os.Stat(filepath.Dir(path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing database directory: got %v, want not exist", err)
	}

	writer, err := New(Config{DBPath: path})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	last, err := writer.LastIndexed(ctx)
	if err != nil || !last.IsZero() {
		t.Fatalf("empty LastIndexed = %v, %v", last, err)
	}
	if err := writer.store.SetMeta(ctx, "last_indexed_at", "1700000000"); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	reader, err := New(Config{DBPath: path, ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	if got := reader.DBPath(); got != path {
		t.Fatalf("DBPath = %q, want %q", got, path)
	}
	last, err = reader.LastIndexed(ctx)
	if err != nil || !last.Equal(time.Unix(1700000000, 0)) {
		t.Fatalf("LastIndexed = %v, %v", last, err)
	}
	if err := reader.store.SetMeta(ctx, "last_indexed_at", "1710000000"); err == nil {
		t.Fatal("read-only service accepted a write")
	}
}
