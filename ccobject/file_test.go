package ccobject

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"
)

func fileURL(dir string) string { return (&url.URL{Scheme: "file", Path: dir}).String() }

func openStore(t *testing.T, dir string) Store {
	t.Helper()
	s, err := Open(t.Context(), fileURL(dir))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestOpen(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "new store")
	for _, tt := range []struct {
		url string
		ok  bool
	}{
		{fileURL(dir), true},
		{(&url.URL{Scheme: "file", Host: "localhost", Path: dir}).String(), true},
		{dir, false},
		{"file:relative", false},
		{"file://remote.example.invalid/share", false},
		{fileURL(dir) + "?q=1", false},
		{fileURL(dir) + "#part", false},
		{"s3://bucket/prefix", false},
	} {
		_, err := Open(t.Context(), tt.url)
		if (err == nil) != tt.ok {
			t.Errorf("Open(%q) error = %v, want success %v", tt.url, err, tt.ok)
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil || len(entries) != 0 {
		t.Fatalf("directory after probes = %v, %v", entries, err)
	}
}

func TestOpenPrefix(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	// A read-only root is typical for a writer confined to one owner.
	owner := filepath.Join(dir, "owners", "alice")
	if err := os.MkdirAll(owner, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0700)
	if os.Geteuid() != 0 {
		if _, err := Open(ctx, fileURL(dir)); err == nil {
			t.Error("Open with a read-only root succeeded")
		}
	}
	s, err := OpenPrefix(ctx, fileURL(dir), "owners/alice")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(ctx, "owners/alice/marker", []byte("ok"), Cond{}); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(owner, "marker")); err != nil || string(b) != "ok" {
		t.Errorf("marker = %q, %v", b, err)
	}
	newDir := filepath.Join(t.TempDir(), "unopened")
	for _, prefix := range []string{"../bad", "/", "x.tmp"} {
		if _, err := OpenPrefix(ctx, fileURL(newDir), prefix); err == nil {
			t.Errorf("OpenPrefix(%q) succeeded", prefix)
		}
	}
	if _, err := os.Stat(newDir); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("invalid prefix created the store: %v", err)
	}
}

func TestFileConditions(t *testing.T) {
	ctx := t.Context()
	s := openStore(t, t.TempDir())
	const abc = "900150983cd24fb0d6963f7d28e17f72"
	const empty = "d41d8cd98f00b204e9800998ecf8427e"
	for _, tt := range []struct {
		name string
		seed bool
		del  bool
		cond Cond
		tag  string // ETag left after the operation. Empty means absent.
		want error
	}{
		{"put", false, false, Cond{}, abc, nil},
		{"replace", true, false, Cond{}, abc, nil},
		{"create", false, false, Cond{IfNoneMatch: true}, abc, nil},
		{"already exists", true, false, Cond{IfNoneMatch: true}, empty, ErrPrecondition},
		{"match", true, false, Cond{IfMatch: empty}, abc, nil},
		{"stale match", true, false, Cond{IfMatch: abc}, empty, ErrPrecondition},
		{"missing match", false, false, Cond{IfMatch: abc}, "", ErrPrecondition},
		{"delete", true, true, Cond{}, "", nil},
		{"delete missing", false, true, Cond{}, "", nil},
		{"delete with match", true, true, Cond{IfMatch: empty}, "", nil},
		{"delete with stale match", true, true, Cond{IfMatch: abc}, empty, ErrPrecondition},
		{"delete missing with match", false, true, Cond{IfMatch: abc}, "", nil},
		{"delete existing if absent", true, true, Cond{IfNoneMatch: true}, empty, ErrPrecondition},
	} {
		t.Run(tt.name, func(t *testing.T) {
			key := "objects/" + tt.name
			if tt.seed {
				tag, err := s.Put(ctx, key, nil, Cond{})
				if err != nil || tag != empty {
					t.Fatalf("empty put = %q, %v", tag, err)
				}
			}
			var err error
			if tt.del {
				err = s.Delete(ctx, key, tt.cond)
			} else {
				var tag string
				tag, err = s.Put(ctx, key, []byte("abc"), tt.cond)
				if err == nil && tag != abc {
					t.Errorf("Put ETag = %q, want %q", tag, abc)
				}
			}
			if !errors.Is(err, tt.want) {
				t.Fatalf("error = %v, want %v", err, tt.want)
			}
			body, tag, err := s.Get(ctx, key)
			if tt.tag == "" {
				if !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("Get after delete = %v, want absent", err)
				}
			} else if err != nil || tag != tt.tag || (tt.tag == abc && string(body) != "abc") || (tt.tag == empty && len(body) != 0) {
				t.Errorf("Get = %q, %q, %v; want ETag %s", body, tag, err, tt.tag)
			}
		})
	}
}

func TestFileAtomicReplacement(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	s := openStore(t, dir)
	tag, err := s.Put(ctx, "snapshot", []byte("first"), Cond{IfNoneMatch: true})
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(filepath.Join(dir, "snapshot"))
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := s.Put(ctx, "snapshot", []byte("second"), Cond{IfMatch: tag}); err != nil {
		t.Fatal(err)
	}
	before, err := io.ReadAll(f)
	if err != nil || string(before) != "first" {
		t.Errorf("already-open object = %q, %v; want first", before, err)
	}
	after, _, err := s.Get(ctx, "snapshot")
	if err != nil || string(after) != "second" {
		t.Errorf("newly-opened object = %q, %v; want second", after, err)
	}
}

func TestFileKey(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	s := openStore(t, dir)
	for _, key := range []string{"", ".", "..", "../s", "a/../s", "/abs", "s/", "s//n", "x.tmp", "x.TMP/n", "s/x.~lock", "bad\x00key", "x\\y"} {
		if _, err := s.Put(ctx, key, nil, Cond{}); err == nil {
			t.Errorf("Put(%q) succeeded", key)
		}
	}
	other := t.TempDir()
	if err := os.Symlink(other, filepath.Join(dir, "elsewhere")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(ctx, "elsewhere/k", nil, Cond{}); err == nil {
		t.Fatal("Put through a symlink outside the store succeeded")
	}
	if _, err := os.Stat(filepath.Join(other, "k")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("outside key stat = %v", err)
	}
	if err := os.Symlink("nonexistent", filepath.Join(dir, "k.cc.~lock")); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Put(ctx, "k", nil, Cond{}); err == nil {
		t.Error("Put over a symlink lock succeeded")
	}
	if _, err := os.Stat(filepath.Join(dir, "nonexistent")); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("following lock symlink created a file: %v", err)
	}
	if _, err := s.Put(ctx, "k", nil, Cond{IfMatch: "x", IfNoneMatch: true}); err == nil {
		t.Error("Put with both conditions succeeded")
	}
	if err := s.Delete(ctx, "k", Cond{IfMatch: "x", IfNoneMatch: true}); err == nil {
		t.Error("Delete with both conditions succeeded")
	}
}

func TestFileHierarchy(t *testing.T) {
	ctx := t.Context()
	s := openStore(t, t.TempDir())
	if _, err := s.Put(ctx, "dir/file", []byte("hello"), Cond{}); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"dir", "dir/file/nested", "absent/file"} {
		if _, _, err := s.Get(ctx, key); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("Get(%q) = %v, want object absent", key, err)
		}
		if err := s.Delete(ctx, key, Cond{}); err != nil {
			t.Errorf("Delete(%q) = %v", key, err)
		}
	}
	if b, _, err := s.Get(ctx, "dir/file"); string(b) != "hello" || err != nil {
		t.Errorf("Get(dir/file) = %q, %v", b, err)
	}
}

func TestFileList(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	s := openStore(t, dir)
	for _, key := range []string{"a/x", "a.json", "a2", "b/y", "b/z", ".visible", "a.tmpx"} {
		if _, err := s.Put(ctx, key, nil, Cond{}); err != nil {
			t.Fatal(err)
		}
	}
	for _, key := range []string{".cc-interrupted.tmp", "a/x.cc.~lock"} {
		if err := os.WriteFile(filepath.Join(dir, key), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, tt := range []struct {
		prefix, after string
		want          []string
	}{
		{"", "", []string{".visible", "a.json", "a.tmpx", "a/x", "a2", "b/y", "b/z"}},
		{"a", "", []string{"a.json", "a.tmpx", "a/x", "a2"}},
		{"a/", "", []string{"a/x"}},
		{"a", "a.json", []string{"a.tmpx", "a/x", "a2"}},
		{"a.tmp", "", []string{"a.tmpx"}},
		{".", "", []string{".visible"}},
		{"b/", "b/x", []string{"b/y", "b/z"}},
		{"zz/", "", nil},
		{"a.json/", "", nil},
		{"b/", "z", nil},
	} {
		var got []string
		for obj, err := range s.List(ctx, tt.prefix, tt.after) {
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, obj.Key)
		}
		if !slices.Equal(got, tt.want) {
			t.Errorf("List(%q, %q) = %v, want %v", tt.prefix, tt.after, got, tt.want)
		}
	}
}

func TestFileConcurrentMatch(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	dir := t.TempDir()
	// Separate clients coordinate through the file lock.
	stores := []Store{openStore(t, dir), openStore(t, dir)}
	const key = "counter"
	if _, err := stores[0].Put(ctx, key, []byte("0"), Cond{IfNoneMatch: true}); err != nil {
		t.Fatal(err)
	}
	const writers = 32
	var ready sync.WaitGroup
	ready.Add(writers)
	start := make(chan struct{})
	errs := make(chan error, writers)
	for w := range writers {
		go func() {
			s := stores[w%len(stores)]
			ready.Done()
			<-start
			for {
				b, tag, err := s.Get(ctx, key)
				if err != nil {
					errs <- err
					return
				}
				n, err := strconv.Atoi(string(b))
				if err != nil {
					errs <- err
					return
				}
				_, err = s.Put(ctx, key, []byte(strconv.Itoa(n+1)), Cond{IfMatch: tag})
				if !errors.Is(err, ErrPrecondition) {
					errs <- err
					return
				}
			}
		}()
	}
	ready.Wait()
	close(start)
	for range writers {
		if err := <-errs; err != nil {
			t.Error(err)
		}
	}
	b, _, err := stores[0].Get(ctx, key)
	if err != nil || string(b) != strconv.Itoa(writers) {
		t.Fatalf("counter after %d If-Match increments = %s, %v; want %d", writers, b, err, writers)
	}
}

func TestFileLockCancellation(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	s := openStore(t, dir)
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	unlock, err := lockKey(ctx, root, "held")
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	wait, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()
	if _, err := s.Put(wait, "held", nil, Cond{}); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("Put waiting on lock = %v, want deadline exceeded", err)
	}
}
