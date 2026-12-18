package web

import (
	"context"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func TestNACFileWatcherWAL(t *testing.T) {
	root := t.TempDir()
	store := filepath.Join(root, "custom.db")
	t.Setenv("CC_NAC_STORE", store)
	for _, name := range []string{"CLAUDE_HOME", "GEMINI_HOME", "CODEX_HOME", "OPENCODE_HOME", "PI_CODING_AGENT_DIR", "NAC_HOME"} {
		t.Setenv(name, filepath.Join(root, "absent", name))
	}
	callbacks := make(chan []string, 1)
	watcher, err := NewFileWatcher(NewSSEBroker(), slog.New(slog.NewTextHandler(io.Discard, nil)), func(_ context.Context, paths []string) (int, error) { callbacks <- paths; return 1, nil })
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { watcher.Start(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	deadline := time.NewTimer(2 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
ready:
	for {
		for _, path := range watcher.w.WatchList() {
			if path == root {
				break ready
			}
		}
		select {
		case <-deadline.C:
			t.Fatal("NAC store directory was not watched")
		case <-tick.C:
		}
	}
	if err := os.WriteFile(store+"-wal", []byte("fixture WAL event"), 0o600); err != nil {
		t.Fatal(err)
	}
	select {
	case paths := <-callbacks:
		if len(paths) != 1 || paths[0] != store+"-wal" {
			t.Fatalf("callbacks=%v", paths)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("WAL change did not trigger reindex")
	}
}

func TestNACBrowserHelpers(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node unavailable")
	}
	output, err := exec.Command(node, "testdata/nac.js", "static/index.html").CombinedOutput()
	if err != nil {
		t.Fatalf("browser helper checks: %v\n%s", err, output)
	}
}
