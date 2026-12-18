package web

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/fsnotify/fsnotify"
)

func TestOpenCodeWatch(t *testing.T) {
	for _, name := range []string{"opencode.db", "opencode-work.db"} {
		for _, file := range []string{name, name + "-wal"} {
			if !isSessionWatchFile(file) || parentSessionPath(file) != name {
				t.Errorf("%s does not trigger a scan of %s", file, name)
			}
		}
	}
	for _, file := range []string{"opencode.db-shm", "opencode.db-journal", "index.db", "index.db-wal"} {
		if isSessionWatchFile(file) {
			t.Errorf("unexpected trigger for %s", file)
		}
	}
}

func TestSSEBrokerDisconnectsSlowClient(t *testing.T) {
	b := NewSSEBroker()
	ch := b.Subscribe()

	for i := 0; i < cap(ch); i++ {
		ch <- Event{Type: "queued", Data: i}
	}

	b.Publish(Event{Type: "overflow"})

	if _, ok := <-ch; !ok {
		return
	}
	for range ch {
	}
}

func TestSSEBrokerUnsubscribeIsIdempotent(t *testing.T) {
	b := NewSSEBroker()
	ch := b.Subscribe()
	b.Unsubscribe(ch)
	b.Unsubscribe(ch)
}

// TestFileWatcherScheduleSingleFlight verifies that schedule never runs two
// reindex passes concurrently and that files arriving while a pass is in
// flight are drained by a trailing pass (not dropped, not run in parallel).
// This is the guard that prevents an actively-written session from stacking
// dozens of overlapping whole-session reparses across cores.
func TestFileWatcherScheduleSingleFlight(t *testing.T) {
	var inFlight atomic.Int32
	var maxConcurrent atomic.Int32
	var seen sync.Map // file -> times reindexed
	var passes atomic.Int32

	fw := &FileWatcher{
		broker: NewSSEBroker(),
		log:    slog.New(slog.NewTextHandler(io.Discard, nil)),
		reindex: func(ctx context.Context, paths []string) (int, error) {
			n := inFlight.Add(1)
			for {
				m := maxConcurrent.Load()
				if n <= m || maxConcurrent.CompareAndSwap(m, n) {
					break
				}
			}
			passes.Add(1)
			time.Sleep(10 * time.Millisecond) // hold the pass so overlaps would be visible
			for _, p := range paths {
				c, _ := seen.LoadOrStore(p, new(atomic.Int32))
				c.(*atomic.Int32).Add(1)
			}
			inFlight.Add(-1)
			return len(paths), nil
		},
	}

	ctx := context.Background()
	// Fire many batches faster than a pass completes; only one should run at a
	// time and every file must be reindexed at least once.
	for i := 0; i < 20; i++ {
		fw.schedule(ctx, map[string]struct{}{"/p/" + string(rune('a'+i%5)) + ".jsonl": {}})
		time.Sleep(time.Millisecond)
	}

	// Wait for the single-flight chain to drain.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		fw.mu.Lock()
		running := fw.running
		fw.mu.Unlock()
		if !running {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	if got := maxConcurrent.Load(); got > 1 {
		t.Fatalf("reindex ran %d passes concurrently; single-flight guard failed", got)
	}
	for _, f := range []string{"/p/a.jsonl", "/p/b.jsonl", "/p/c.jsonl", "/p/d.jsonl", "/p/e.jsonl"} {
		if _, ok := seen.Load(f); !ok {
			t.Errorf("file %s was never reindexed (dropped by single-flight merge)", f)
		}
	}
	if passes.Load() == 0 {
		t.Fatal("no reindex pass ran")
	}
}

// TestFileWatcherScheduleCancelLeavesQueued verifies that a batch merged into
// the queue while a pass is in flight is not pulled-and-dropped when the context
// is cancelled mid-pass: the queued set is left intact for the next Start to
// reconcile, and running resets so a restart is not blocked.
func TestFileWatcherScheduleCancelLeavesQueued(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())

	enter := make(chan struct{}, 1) // signals the first pass has started
	release := make(chan struct{})  // unblocks the first pass

	fw := &FileWatcher{
		broker: NewSSEBroker(),
		log:    slog.New(slog.NewTextHandler(io.Discard, nil)),
		reindex: func(ctx context.Context, paths []string) (int, error) {
			select {
			case enter <- struct{}{}:
			default:
			}
			<-release // hold the first pass until the test enqueues + cancels.
			return len(paths), nil
		},
	}

	fw.schedule(ctx, map[string]struct{}{"/p/first.jsonl": {}})
	<-enter // first pass is now inside reindex, holding the single-flight slot.

	// Enqueue a second batch (merged into queued) and cancel before releasing.
	fw.schedule(ctx, map[string]struct{}{"/p/second.jsonl": {}})
	cancel()
	close(release)

	// Wait for the goroutine to finish.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		fw.mu.Lock()
		running := fw.running
		fw.mu.Unlock()
		if !running {
			break
		}
		time.Sleep(2 * time.Millisecond)
	}

	fw.mu.Lock()
	defer fw.mu.Unlock()
	if fw.running {
		t.Fatal("running not reset after cancellation")
	}
	// The merged batch must survive (left for the next Start), not be silently
	// pulled-and-dropped.
	if _, ok := fw.queued["/p/second.jsonl"]; !ok {
		t.Fatal("queued batch was dropped on cancellation instead of being left intact")
	}
}

func TestFileWatcherMemoryChanges(t *testing.T) {
	projects := filepath.Join(t.TempDir(), "projects")
	// The project name can itself be a session path segment.
	project := filepath.Join(projects, "subagents")
	memory := filepath.Join(project, "memory")
	topic := filepath.Join(memory, "topic")
	if err := os.MkdirAll(topic, 0o755); err != nil {
		t.Fatal(err)
	}
	var indexed []string
	fw, err := NewFileWatcher(NewSSEBroker(), slog.New(slog.NewTextHandler(io.Discard, nil)), func(ctx context.Context, paths []string) (int, error) {
		indexed = paths
		return 0, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	defer fw.w.Close()
	tests := []struct {
		path string
		op   fsnotify.Op
		want string
	}{
		{filepath.Join(memory, "MEMORY.md"), fsnotify.Write, memory},
		{filepath.Join(topic, "note.md"), fsnotify.Create, memory},
		{filepath.Join(topic, "note.md"), fsnotify.Remove, memory},
		{topic, fsnotify.Create, memory},
		{filepath.Join(memory, "removed"), fsnotify.Rename, memory},
		{memory, fsnotify.Remove, memory},
		{project, fsnotify.Create, memory},
		{filepath.Join(memory, "note.md"), fsnotify.Chmod, ""},
		{filepath.Join(memory, "note.txt"), fsnotify.Write, ""},
		{filepath.Join(project, "other", "memory", "note.md"), fsnotify.Write, ""},
		{filepath.Join(project, "note.md"), fsnotify.Write, ""},
		{filepath.Join(projects+"-other", "proj", "memory", "note.md"), fsnotify.Write, ""},
		{filepath.Join(project, "session.jsonl"), fsnotify.Write, filepath.Join(project, "session.jsonl")},
	}
	for _, tt := range tests {
		got := fw.changedPath(projects, fsnotify.Event{Name: tt.path, Op: tt.op})
		if got != tt.want {
			t.Errorf("changedPath(%s %s) = %q, want %q", tt.op, tt.path, got, tt.want)
		}
	}
	fw.processPending(t.Context(), map[string]struct{}{memory: {}})
	if len(indexed) != 1 || indexed[0] != memory {
		t.Errorf("reindex paths = %q, want %q", indexed, memory)
	}
}
