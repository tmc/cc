//go:build duckdb

package store

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestDuckFilePath(t *testing.T) {
	for _, dsn := range []string{"", "?threads=1", ":memory:", ":memory:?threads=1"} {
		f, err := openDuckFile(dsn)
		if err != nil || f != nil {
			t.Errorf("openDuckFile(%q) = %v, %v, want nil, nil", dsn, f, err)
		}
	}

	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(dir, "an index.db")
	const options = "?threads=1&memory_limit=64MB"
	f, err := openDuckFile(target + options)
	if err != nil {
		t.Fatal(err)
	}
	if f.path != target || f.dsn != target+options {
		t.Errorf("got path %q, DSN %q", f.path, f.dsn)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(target, nil, 0600); err != nil {
		t.Fatal(err)
	}

	alias := filepath.Join(dir, "alias.db")
	if err := os.Symlink(target, alias); err != nil {
		t.Fatal(err)
	}
	f, err = openDuckFile(alias + options)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if f.path != target || f.dsn != target+options {
		t.Errorf("symlink got path %q, DSN %q", f.path, f.dsn)
	}
	if _, err := openDuckFile(target); !errors.Is(err, syscall.EWOULDBLOCK) {
		t.Errorf("opening symlink target while locked: got %v, want EWOULDBLOCK", err)
	}
}

func TestDuckFileLock(t *testing.T) {
	const childPath = "CC_TEST_DUCKDB_LOCK_PATH"
	if path := os.Getenv(childPath); path != "" {
		if _, err := openDuckFile(path); !errors.Is(err, syscall.EWOULDBLOCK) {
			t.Fatalf("concurrent open: got %v, want EWOULDBLOCK", err)
		}
		return
	}
	path := filepath.Join(t.TempDir(), "index.db")
	f, err := openDuckFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestDuckFileLock$")
	cmd.Env = append(os.Environ(), childPath+"="+path)
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("lock in second process: %v\n%s", err, output)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := openDuckFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
}

func TestDuckFileHardLink(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "index.db")
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	f, err := openDuckFile(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	alias := filepath.Join(dir, "copy.db")
	if err := os.Link(path, alias); err != nil {
		t.Fatal(err)
	}
	if _, err := f.stat(); err == nil {
		t.Error("accepted an additional hard link before rewriting")
	}
	if _, err := openDuckFile(alias); err == nil {
		t.Error("opened database through a hard link")
	}
}

func TestDuckFileLegacySidecars(t *testing.T) {
	for _, suffix := range []string{".wal", ".tmp"} {
		t.Run(suffix, func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, "index.db")
			alias := filepath.Join(dir, "legacy.db")
			if err := os.WriteFile(path, nil, 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(path, alias); err != nil {
				t.Fatal(err)
			}
			sidecar := alias + suffix
			var err error
			if suffix == ".tmp" {
				err = os.Mkdir(sidecar, 0700)
			} else {
				err = os.WriteFile(sidecar, []byte("legacy-wal"), 0600)
			}
			if err != nil {
				t.Fatal(err)
			}
			if f, err := openDuckFile(alias); err == nil {
				f.Close()
				t.Fatal("opened a symlink with a separate legacy sidecar")
			} else if !strings.Contains(err.Error(), filepath.Base(sidecar)) {
				t.Errorf("error %q does not name legacy sidecar", err)
			}
			if _, err := os.Stat(sidecar); err != nil {
				t.Fatalf("legacy sidecar lost: %v", err)
			}

			// A symlinked directory and its target name the same sidecar.
			if err := os.Rename(sidecar, path+suffix); err != nil {
				t.Fatal(err)
			}
			parent := filepath.Join(t.TempDir(), "alias-dir")
			if err := os.Symlink(dir, parent); err != nil {
				t.Fatal(err)
			}
			f, err := openDuckFile(filepath.Join(parent, "index.db"))
			if err != nil {
				t.Fatal(err)
			}
			defer f.Close()
		})
	}
}
