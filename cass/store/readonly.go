package store

import (
	"database/sql"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// SQLite opens even a read-only WAL database with O_CREAT on its -wal file,
// and may create or update -shm. immutable=1 skips locking but misses commits
// in a live WAL. Open a private copy instead. SQLite builds its own WAL index
// there from the committed frames; copying the writer's -shm is unnecessary.
func openReadOnly(path string, cfg config) (_ *DB, err error) {
	path, err = filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	source, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, fmt.Errorf("open read-only index: %w", err)
	}
	dir, err := os.MkdirTemp("", "cass-readonly-")
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			os.RemoveAll(dir)
		}
	}()
	copyPath := filepath.Join(dir, "index.db")
	files, err := copyIndex(source, copyPath)
	if err != nil {
		return nil, fmt.Errorf("snapshot index: %w", err)
	}

	query := url.Values{"mode": {"ro"}, "_pragma": {fmt.Sprintf("busy_timeout(%d)", cfg.busyTimeout.Milliseconds())}}
	u := url.URL{Scheme: "file", Path: "/" + strings.TrimPrefix(filepath.ToSlash(copyPath), "/"), RawQuery: query.Encode()}
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(cfg.maxOpenConns)
	db.SetMaxIdleConns(1)
	db.SetConnMaxIdleTime(30 * time.Second)
	// Existing indexes have no version number. session_skills is the most
	// recent schema addition; keep this probe in step with future migrations.
	// Preparing a zero-row query checks the schema without scanning the index.
	rows, err := db.Query("SELECT evidence_json FROM session_skills INDEXED BY idx_session_skills_kind LIMIT 0")
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("check index schema (run cass index to update an older index): %w", err)
	}
	if err := rows.Close(); err != nil {
		db.Close()
		return nil, err
	}
	return &DB{db: db, snapshot: &indexSnapshot{dir: dir, path: path, files: files}}, nil
}

var indexSuffixes = [...]string{"", "-wal", "-journal"}

// copyIndex retries if a writer checkpointed, replaced a journal, or appended
// frames while the files were being copied. A hot rollback journal is included
// so SQLite can detect that the copy needs recovery and refuse a read-only open.
func copyIndex(src, dst string) (indexFiles, error) {
	for range 3 {
		before, err := indexFileStats(src)
		if err != nil {
			return indexFiles{}, err
		}
		var copyErr error
		for i, suffix := range indexSuffixes {
			if before[i] != nil {
				copyErr = copyIndexFile(src+suffix, dst+suffix)
			} else {
				copyErr = os.Remove(dst + suffix)
				if errors.Is(copyErr, os.ErrNotExist) {
					copyErr = nil
				}
			}
			if copyErr != nil {
				break
			}
		}
		after, err := indexFileStats(src)
		if err != nil {
			return indexFiles{}, err
		}
		if sameIndexFiles(before, after) {
			return after, copyErr
		}
	}
	return indexFiles{}, errors.New("index changed during three snapshot attempts")
}

type indexFiles [len(indexSuffixes)]os.FileInfo

func indexFileStats(path string) (indexFiles, error) {
	var files indexFiles
	for i, suffix := range indexSuffixes {
		fi, err := os.Stat(path + suffix)
		if i > 0 && errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return files, err
		}
		if !fi.Mode().IsRegular() {
			return files, fmt.Errorf("%s is not a regular file", path+suffix)
		}
		files[i] = fi
	}
	return files, nil
}

func sameIndexFiles(a, b indexFiles) bool {
	for i, x := range a {
		y := b[i]
		if x == nil || y == nil {
			if x != y {
				return false
			}
		} else if !os.SameFile(x, y) || x.Size() != y.Size() || !x.ModTime().Equal(y.ModTime()) {
			return false
		}
	}
	return true
}

type indexSnapshot struct {
	dir, path string
	files     indexFiles
}

// ReadOnlyIndexChanged reports whether the source files have changed since the
// snapshot was opened. It returns an error for a writable store.
func (s *DB) ReadOnlyIndexChanged() (bool, error) {
	if s.snapshot == nil {
		return false, errors.New("index is not a read-only snapshot")
	}
	path, err := filepath.EvalSymlinks(s.snapshot.path)
	if err != nil {
		return false, err
	}
	now, err := indexFileStats(path)
	if err != nil {
		return false, err
	}
	return !sameIndexFiles(s.snapshot.files, now), nil
}
