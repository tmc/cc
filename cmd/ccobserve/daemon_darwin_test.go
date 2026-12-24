package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestChanges(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "single.jsonl")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	c := changes(ctx, []string{dir})
	if c == nil {
		t.Skip("no FSEvents stream")
	}
	if err := os.WriteFile(path, []byte("{}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	for {
		select {
		case <-ctx.Done():
			t.Fatal("no FSEvents notification")
		case got, ok := <-c:
			if !ok {
				t.Fatal("stream closed")
			}
			if got == path {
				cancel()
				for range c {
				}
				return
			}
		}
	}
}

func TestRoots(t *testing.T) {
	roots := []string{"/watch", "/single.jsonl"}
	for _, tt := range []struct {
		path string
		want bool
	}{
		{"/watch/nested/entry.jsonl", true},
		{"/watch-other/entry.jsonl", false},
		{"/single.jsonl", true},
		{"/other.jsonl", false},
	} {
		if got := inRoots(tt.path, roots); got != tt.want {
			t.Errorf("inRoots(%q) = %t", tt.path, got)
		}
	}
}

func TestHookTimeout(t *testing.T) {
	dir := t.TempDir()
	err := invoke(t.Context(), 200*time.Millisecond, dir, nil, "/bin/sh", "-c", "(sleep 0.5; echo late > child) & wait")
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("hook: %v", err)
	}
	time.Sleep(600 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(dir, "child")); !os.IsNotExist(err) {
		t.Errorf("child survived: %v", err)
	}
}
