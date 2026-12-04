//go:build duckdb

package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// A duckFile holds the writer lock across replacements of the database inode.
type duckFile struct {
	path string
	dsn  string
	lock *os.File
}

func openDuckFile(dsn string) (*duckFile, error) {
	// The driver splits its DSN at the first question mark.
	name, _, _ := strings.Cut(dsn, "?")
	if name == "" || name == ":memory:" {
		return nil, nil
	}

	// Resolve directory symlinks even if this open will create the database.
	dir, base := filepath.Split(name)
	if dir == "" {
		dir = "."
	}
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, fmt.Errorf("resolve duckdb directory: %w", err)
	}
	path, err := filepath.Abs(filepath.Join(dir, base))
	if err != nil {
		return nil, err
	}
	info, err := os.Lstat(path)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	if err == nil && info.Mode()&os.ModeSymlink != 0 {
		// Older versions opened the symlink itself. DuckDB names recovery
		// and spill files after the supplied path, even for a symlink.
		// Opening the target would bypass the old WAL. The directory is
		// already canonical here, so directory aliases share sidecars.
		for _, suffix := range []string{".wal", ".tmp"} {
			sidecar := path + suffix
			if _, err := os.Lstat(sidecar); err == nil {
				return nil, fmt.Errorf("duckdb symlink has a legacy sidecar %q: recover the index through its original path", sidecar)
			} else if !errors.Is(err, os.ErrNotExist) {
				return nil, err
			}
		}
		path, err = filepath.EvalSymlinks(path)
		if err != nil {
			return nil, fmt.Errorf("resolve duckdb file: %w", err)
		}
	}
	if strings.Contains(path, "?") {
		return nil, fmt.Errorf("duckdb cannot open a file with '?' in its resolved path: %q", path)
	}

	// Keep the sidecar when the handle closes. Unlinking it would let another
	// opener lock a different inode while a peer still holds the old one.
	lock, err := os.OpenFile(path+".lock", os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, fmt.Errorf("open duckdb lock: %w", err)
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		return nil, fmt.Errorf("lock duckdb %q: %w", path, err)
	}
	f := &duckFile{path: path, dsn: path + dsn[len(name):], lock: lock}
	if _, err := f.stat(); err != nil && !errors.Is(err, os.ErrNotExist) {
		f.Close()
		return nil, err
	}
	return f, nil
}

// Replacing one name cannot retract text accessible through another hard link.
func (f *duckFile) stat() (os.FileInfo, error) {
	info, err := os.Lstat(f.path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("duckdb file %q is not a regular file", f.path)
	}
	if info.Sys().(*syscall.Stat_t).Nlink != 1 {
		return nil, fmt.Errorf("cannot erase duckdb file %q with multiple hard links", f.path)
	}
	return info, nil
}

func (f *duckFile) Close() error {
	if f == nil || f.lock == nil {
		return nil
	}
	err := f.lock.Close()
	f.lock = nil
	return err
}
