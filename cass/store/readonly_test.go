package store

import (
	"context"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestReadOnly(t *testing.T) {
	ctx := context.Background()
	// URI delimiters in a directory name must reach SQLite as path bytes.
	tmp := filepath.Join(t.TempDir(), "scratch # & %")
	if err := os.Mkdir(tmp, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", tmp)
	t.Setenv("TMP", tmp) // os.TempDir on Windows
	path := filepath.Join(t.TempDir(), "index # %.db")
	writer, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	// A writer's startup cleanup purges this row.
	if _, err := writer.db.Exec("INSERT INTO sessions(id,agent,source_path) VALUES ('sub','claude-code','/old/subagents/agent.jsonl')"); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	// Use a known old timestamp even on filesystems with coarse resolution.
	stamp := time.Unix(1700000000, 0)
	if err := os.Chtimes(path, stamp, stamp); err != nil {
		t.Fatal(err)
	}
	before, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := New(path, WithReadOnly())
	if err != nil {
		t.Fatal(err)
	}
	n, err := reader.SessionCount(ctx)
	if err != nil || n != 1 {
		t.Errorf("session count after read-only open = %d, %v; want 1", n, err)
	}
	if err := reader.SetMeta(ctx, "test", "must fail"); err == nil {
		t.Error("read-only index accepted INSERT")
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
	if reader.snapshot != nil {
		if _, err := os.Stat(reader.snapshot.dir); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("private snapshot after Close: got %v, want not exist", err)
		}
	}
	after, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if before.Size() != after.Size() || before.ModTime() != after.ModTime() {
		t.Errorf("read-only open changed index: size %d -> %d, mtime %s -> %s", before.Size(), after.Size(), before.ModTime(), after.ModTime())
	}
	files, err := os.ReadDir(filepath.Dir(path))
	if err != nil || len(files) != 1 {
		t.Errorf("files after read-only open: %v, %v; want only index.db", files, err)
	}
}

func TestReadOnlyCopy(t *testing.T) {
	path := filepath.Join(t.TempDir(), "index.db")
	writer, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0444); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(path, 0600)
	reader, err := New(path, WithReadOnly())
	if err != nil {
		t.Fatal(err)
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestReadOnlyOldSchema(t *testing.T) {
	for _, stmt := range []string{
		"DROP TABLE session_skills",
		"ALTER TABLE usage_events DROP COLUMN cache_creation_1h_tokens",
	} {
		t.Run(stmt, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "index.db")
			writer, err := New(path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := writer.db.Exec(stmt); err != nil {
				t.Fatal(err)
			}
			if err := writer.Close(); err != nil {
				t.Fatal(err)
			}
			reader, err := New(path, WithReadOnly())
			if err == nil {
				reader.Close()
				t.Fatal("read-only open migrated an old index")
			}
			if !strings.Contains(err.Error(), "schema") {
				t.Fatalf("old index error = %v; want schema diagnostic", err)
			}
		})
	}
}

func TestReadOnlySeesWAL(t *testing.T) {
	path := filepath.Join(t.TempDir(), "index.db")
	writer, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	if err := writer.SetMeta(t.Context(), "test", "in the WAL"); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path + "-wal")
	if err != nil || info.Size() == 0 {
		t.Fatalf("fixture should have a nonempty WAL: %v, %v", info, err)
	}
	reader, err := New(path, WithReadOnly())
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	got, err := reader.Meta(t.Context(), "test")
	if err != nil || got != "in the WAL" {
		t.Errorf("committed WAL row = %q, %v", got, err)
	}

	if changed, err := reader.ReadOnlyIndexChanged(); err != nil || changed {
		t.Fatalf("unchanged WAL: %t, %v", changed, err)
	}
	if err := writer.SetMeta(t.Context(), "test", "new commit"); err != nil {
		t.Fatal(err)
	}
	if changed, err := reader.ReadOnlyIndexChanged(); err != nil || !changed {
		t.Errorf("changed WAL: %t, %v", changed, err)
	}
	got, err = reader.Meta(t.Context(), "test")
	if err != nil || got != "in the WAL" {
		t.Errorf("open snapshot changed after commit: %q, %v", got, err)
	}
	next, err := New(path, WithReadOnly())
	if err != nil {
		t.Fatal(err)
	}
	defer next.Close()
	got, err = next.Meta(t.Context(), "test")
	if err != nil || got != "new commit" {
		t.Errorf("reopened WAL row = %q, %v", got, err)
	}
}

func ExampleWithReadOnly() {
	dir, err := os.MkdirTemp("", "cass-example-")
	if err != nil {
		log.Fatal(err)
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "index.db")
	writer, err := New(path)
	if err != nil {
		log.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		log.Fatal(err)
	}

	reader, err := New(path, WithReadOnly())
	if err != nil {
		log.Fatal(err)
	}
	defer reader.Close()
	count, err := reader.SessionCount(context.Background())
	if err != nil {
		log.Fatal(err)
	}
	changed, err := reader.ReadOnlyIndexChanged()
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(count, changed)
	// Output: 0 false
}
