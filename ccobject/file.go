package ccobject

import (
	"context"
	"crypto/md5"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"iter"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

// Open opens or creates the directory named by a local file:// URL.
// It returns a writable store only after Probe succeeds. The file store's
// ETag is the unquoted lowercase hexadecimal MD5 of the object's bytes.
func Open(ctx context.Context, rawURL string) (Store, error) {
	return OpenPrefix(ctx, rawURL, "")
}

// OpenPrefix is like Open but runs the probe under prefix. Use a prefix
// such as "owners/alice" when write access is confined to that directory.
// Object keys are still relative to the URL.
func OpenPrefix(ctx context.Context, rawURL, prefix string) (Store, error) {
	if prefix != "" && !validKey(strings.TrimSuffix(prefix, "/")) {
		return nil, fmt.Errorf("invalid probe prefix %q", prefix)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, err
	}
	if u.Scheme != "file" || !strings.HasPrefix(rawURL, "file://") ||
		(u.Host != "" && u.Host != "localhost") || u.User != nil ||
		u.ForceQuery || u.RawQuery != "" || u.Fragment != "" || !filepath.IsAbs(u.Path) {
		return nil, errors.New("object store requires a local file URL")
	}
	if err := makeStoreDir(filepath.Clean(u.Path)); err != nil {
		return nil, err
	}
	s := &fileStore{dir: u.Path}
	if err := Probe(ctx, s, prefix); err != nil {
		return nil, err
	}
	return s, nil
}

// Start at the first existing ancestor; makeParents syncs the entry for
// each new directory, including the store root.
func makeStoreDir(dir string) error {
	parent := dir
	for {
		info, err := os.Stat(parent)
		if err == nil {
			if !info.IsDir() {
				return fmt.Errorf("%s: not a directory", parent)
			}
			break
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		parent = filepath.Dir(parent)
	}
	if parent == dir {
		return nil
	}
	root, err := os.OpenRoot(parent)
	if err != nil {
		return err
	}
	defer root.Close()
	sub, err := filepath.Rel(parent, dir)
	if err != nil {
		return err
	}
	return makeParents(root, filepath.ToSlash(sub))
}

type fileStore struct {
	dir string
}

func reserved(name string) bool {
	name = strings.ToLower(name)
	return strings.HasSuffix(name, ".tmp") || strings.HasSuffix(name, ".~lock")
}

func validKey(key string) bool {
	if key == "." || !fs.ValidPath(key) || strings.ContainsAny(key, "\\\x00") {
		return false
	}
	for part := range strings.SplitSeq(key, "/") {
		if reserved(part) {
			return false
		}
	}
	return true
}

func etag(data []byte) string {
	sum := md5.Sum(data)
	return hex.EncodeToString(sum[:])
}

// Open only regular files. A named pipe must not block an object read.
func readObject(root *os.Root, key string) ([]byte, error) {
	info, err := root.Lstat(key)
	if errors.Is(err, syscall.ENOTDIR) || (err == nil && !info.Mode().IsRegular()) {
		return nil, fmt.Errorf("get %q: %w", key, fs.ErrNotExist)
	}
	if err != nil {
		return nil, err
	}
	f, err := root.OpenFile(key, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err = f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: not a regular file", key)
	}
	return io.ReadAll(f)
}

func (s *fileStore) Get(ctx context.Context, key string) ([]byte, string, error) {
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	if !validKey(key) {
		return nil, "", fmt.Errorf("invalid key %q", key)
	}
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return nil, "", err
	}
	defer root.Close()
	data, err := readObject(root, key)
	if err != nil {
		return nil, "", err
	}
	return data, etag(data), nil
}

// The lock sits beside the object so filesystem aliases select the same
// lock. Take it on a separate inode: renaming an object changes its inode.
func lockKey(ctx context.Context, root *os.Root, key string) (func(), error) {
	name := key + ".cc.~lock"
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		info, err := root.Lstat(name)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		flags := os.O_RDWR | syscall.O_NONBLOCK
		if errors.Is(err, fs.ErrNotExist) {
			flags |= os.O_CREATE | os.O_EXCL
		} else if !info.Mode().IsRegular() {
			return nil, fmt.Errorf("lock %s: not a regular file", key)
		}
		f, err := root.OpenFile(name, flags, 0600)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		if errors.Is(err, fs.ErrNotExist) {
			// Some filesystems return ENOENT if an unlink races open(O_CREAT).
			if _, dirErr := root.Stat(path.Dir(key)); dirErr == nil {
				continue
			}
		}
		if err != nil {
			return nil, err
		}
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			held, err := f.Stat()
			if err != nil {
				f.Close()
				return nil, err
			}
			current, err := root.Lstat(name)
			if err == nil && !current.Mode().IsRegular() {
				f.Close()
				return nil, fmt.Errorf("lock %s: not a regular file", key)
			}
			if err == nil && os.SameFile(held, current) {
				return func() {
					root.Remove(name)
					f.Close()
				}, nil
			}
			// A previous holder unlinked its lock after we opened it.
			f.Close()
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return nil, err
			}
			continue
		}
		f.Close()
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EINTR) {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(2 * time.Millisecond):
		}
	}
}

func syncDir(root *os.Root, dir string) error {
	f, err := root.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

// makeParents creates the enclosing directories and persists each new entry.
func makeParents(root *os.Root, dir string) error {
	if dir == "." {
		return nil
	}
	if info, err := root.Stat(dir); err == nil && info.IsDir() {
		return nil
	}
	parent := path.Dir(dir)
	if err := makeParents(root, parent); err != nil {
		return err
	}
	if err := root.Mkdir(dir, 0700); err != nil && !errors.Is(err, fs.ErrExist) {
		return err
	}
	return syncDir(root, parent)
}

func (s *fileStore) mutate(ctx context.Context, key string, cond Cond, deleting bool, change func(*os.Root) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if !validKey(key) {
		return fmt.Errorf("invalid key %q", key)
	}
	if cond.IfMatch != "" && cond.IfNoneMatch {
		return errors.New("conflicting write conditions")
	}
	root, err := os.OpenRoot(s.dir)
	if err != nil {
		return err
	}
	defer root.Close()
	dir := path.Dir(key)
	if !deleting {
		if err := makeParents(root, dir); err != nil {
			return err
		}
	}
	unlock, err := lockKey(ctx, root, key)
	if deleting && (errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)) {
		return nil
	}
	if err != nil {
		return err
	}
	defer unlock()
	info, err := root.Lstat(key)
	exists := err == nil
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if deleting && exists && !info.Mode().IsRegular() {
		return nil
	}
	if exists && !info.Mode().IsRegular() {
		return fmt.Errorf("%s: not a regular file", key)
	}
	if deleting && !exists {
		return nil
	}
	if (cond.IfNoneMatch && exists) || (cond.IfMatch != "" && !exists) {
		return ErrPrecondition
	}
	if cond.IfMatch != "" {
		data, err := readObject(root, key)
		if err != nil {
			return err
		}
		if etag(data) != cond.IfMatch {
			return ErrPrecondition
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := change(root); err != nil {
		return err
	}
	return syncDir(root, dir)
}

func (s *fileStore) Put(ctx context.Context, key string, body []byte, cond Cond) (string, error) {
	err := s.mutate(ctx, key, cond, false, func(root *os.Root) error {
		// The temp and object must share a directory for atomic rename.
		tmp := path.Join(path.Dir(key), ".cc-"+rand.Text()+".tmp")
		f, err := root.OpenFile(tmp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if err != nil {
			return err
		}
		defer root.Remove(tmp)
		if _, err = f.Write(body); err == nil {
			err = f.Sync()
		}
		if closeErr := f.Close(); err == nil {
			err = closeErr
		}
		if err != nil {
			return err
		}
		return root.Rename(tmp, key)
	})
	if err != nil {
		return "", fmt.Errorf("put %q: %w", key, err)
	}
	return etag(body), nil
}

func (s *fileStore) Delete(ctx context.Context, key string, cond Cond) error {
	err := s.mutate(ctx, key, cond, true, func(root *os.Root) error {
		return root.Remove(key)
	})
	if err != nil {
		return fmt.Errorf("delete %q: %w", key, err)
	}
	return nil
}

func (s *fileStore) List(ctx context.Context, prefix, startAfter string) iter.Seq2[Object, error] {
	return func(yield func(Object, error) bool) {
		if err := ctx.Err(); err != nil {
			yield(Object{}, err)
			return
		}
		dir, tail := path.Split(prefix)
		if (dir != "" && !validKey(strings.TrimSuffix(dir, "/"))) || strings.ContainsAny(tail, "\\\x00") {
			yield(Object{}, fmt.Errorf("invalid prefix %q", prefix))
			return
		}
		root, err := os.OpenRoot(s.dir)
		if err != nil {
			yield(Object{}, err)
			return
		}
		defer root.Close()
		// Walk just the enclosing directory for the requested prefix.
		dir = path.Clean(dir)
		var keys []string
		err = fs.WalkDir(root.FS(), dir, func(p string, d fs.DirEntry, err error) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
				return nil
			}
			if err != nil {
				return err
			}
			if d.IsDir() && reserved(d.Name()) {
				return fs.SkipDir
			}
			if d.Type().IsRegular() && validKey(p) && p > startAfter && strings.HasPrefix(p, prefix) {
				keys = append(keys, p)
			}
			return nil
		})
		if err != nil {
			yield(Object{}, err)
			return
		}
		// WalkDir visits directories depth-first; e.g. a/x before a.json.
		slices.Sort(keys)
		for _, key := range keys {
			if err := ctx.Err(); err != nil {
				yield(Object{}, err)
				return
			}
			if !yield(Object{Key: key}, nil) {
				return
			}
		}
	}
}
