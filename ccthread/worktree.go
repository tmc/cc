package ccthread

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"strings"
)

// MaxFileSize is the largest file TakeSnapshot records. Larger changed files
// are listed in Snapshot.Skipped.
const MaxFileSize = 16 << 20

// A Snapshot is a checkout's changes relative to a base commit.
type Snapshot struct {
	Base    string   `json:"base"`             // commit the files apply to
	Remote  string   `json:"remote,omitempty"` // origin URL, for fetching Base
	Branch  string   `json:"branch,omitempty"`
	Files   []File   `json:"files"`
	Skipped []string `json:"skipped,omitempty"` // changed files too large to record
}

// A File is one changed path. Path is slash-separated and relative to the
// repository root.
type File struct {
	Path    string      `json:"path"`
	Mode    fs.FileMode `json:"mode,omitempty"` // 0644, 0755, or fs.ModeSymlink
	Data    []byte      `json:"data,omitempty"` // contents, or the target of a symlink
	Deleted bool        `json:"deleted,omitempty"`
}

// TakeSnapshot records the checkout containing dir: every tracked file that
// differs from the base, every untracked file that is not ignored, and every
// deletion.
//
// The base is the merge base of HEAD and its upstream when there is one, so
// that unpushed commits are carried as file changes and the base is a commit
// peers can fetch. Without an upstream the base is HEAD.
func TakeSnapshot(ctx context.Context, dir string) (*Snapshot, error) {
	root, err := git(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, fmt.Errorf("take snapshot: %w", err)
	}
	root = strings.TrimSpace(root)
	base, err := git(ctx, root, "merge-base", "HEAD", "@{upstream}")
	if err != nil {
		base, err = git(ctx, root, "rev-parse", "HEAD")
		if err != nil {
			return nil, fmt.Errorf("take snapshot: %w", err)
		}
	}
	s := &Snapshot{Base: strings.TrimSpace(base)}
	if out, err := git(ctx, root, "remote", "get-url", "origin"); err == nil {
		s.Remote = strings.TrimSpace(out)
	}
	if out, err := git(ctx, root, "symbolic-ref", "--short", "-q", "HEAD"); err == nil {
		s.Branch = strings.TrimSpace(out)
	}

	changed, err := git(ctx, root, "diff", "--name-status", "--no-renames", "-z", s.Base)
	if err != nil {
		return nil, fmt.Errorf("take snapshot: %w", err)
	}
	var paths []string
	deleted := map[string]bool{}
	fields := strings.Split(strings.TrimSuffix(changed, "\x00"), "\x00")
	for i := 0; i+1 < len(fields); i += 2 {
		status, p := fields[i], fields[i+1]
		if status == "D" {
			deleted[p] = true
		}
		paths = append(paths, p)
	}
	untracked, err := git(ctx, root, "ls-files", "--others", "--exclude-standard", "-z")
	if err != nil {
		return nil, fmt.Errorf("take snapshot: %w", err)
	}
	for p := range strings.SplitSeq(untracked, "\x00") {
		if p != "" {
			paths = append(paths, p)
		}
	}

	for _, p := range paths {
		if deleted[p] {
			s.Files = append(s.Files, File{Path: p, Deleted: true})
			continue
		}
		f, err := readFile(root, p)
		if err != nil {
			return nil, fmt.Errorf("take snapshot: %w", err)
		}
		if f == nil {
			s.Skipped = append(s.Skipped, p)
			continue
		}
		s.Files = append(s.Files, *f)
	}
	return s, nil
}

func readFile(root, p string) (*File, error) {
	name := filepath.Join(root, filepath.FromSlash(p))
	info, err := os.Lstat(name)
	if err != nil {
		return nil, err
	}
	switch {
	case info.Mode()&fs.ModeSymlink != 0:
		target, err := os.Readlink(name)
		if err != nil {
			return nil, err
		}
		return &File{Path: p, Mode: fs.ModeSymlink, Data: []byte(target)}, nil
	case !info.Mode().IsRegular():
		return nil, nil // submodules and other special files are not carried
	case info.Size() > MaxFileSize:
		return nil, nil
	}
	data, err := os.ReadFile(name)
	if err != nil {
		return nil, err
	}
	mode := fs.FileMode(0o644)
	if info.Mode()&0o111 != 0 {
		mode = 0o755
	}
	return &File{Path: p, Mode: mode, Data: data}, nil
}

// Apply writes the snapshot's files into the checkout containing dir, which
// should be at s.Base. It refuses paths that are absolute, contain "..", lie
// under .git, or resolve through a symlink outside the checkout.
func (s *Snapshot) Apply(ctx context.Context, dir string) error {
	root, err := git(ctx, dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return fmt.Errorf("apply snapshot: %w", err)
	}
	root = strings.TrimSpace(root)
	for _, f := range s.Files {
		if err := CheckPath(f.Path); err != nil {
			return fmt.Errorf("apply snapshot: %w", err)
		}
	}
	for _, f := range s.Files {
		name := filepath.Join(root, filepath.FromSlash(f.Path))
		if err := insideRoot(root, filepath.Dir(name)); err != nil {
			return fmt.Errorf("apply snapshot: %s: %w", f.Path, err)
		}
		if f.Deleted {
			if err := os.Remove(name); err != nil && !os.IsNotExist(err) {
				return fmt.Errorf("apply snapshot: %w", err)
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil {
			return fmt.Errorf("apply snapshot: %w", err)
		}
		os.Remove(name) // replace symlinks rather than writing through them
		if f.Mode&fs.ModeSymlink != 0 {
			err = os.Symlink(string(f.Data), name)
		} else {
			mode := f.Mode.Perm()
			if mode == 0 {
				mode = 0o644
			}
			err = os.WriteFile(name, f.Data, mode)
		}
		if err != nil {
			return fmt.Errorf("apply snapshot: %w", err)
		}
	}
	return nil
}

// CheckPath reports whether p is acceptable as a snapshot path: relative,
// slash-separated, clean, and outside .git.
func CheckPath(p string) error {
	switch {
	case p == "" || strings.ContainsRune(p, '\x00') || strings.ContainsRune(p, '\\'):
		return fmt.Errorf("invalid path %q", p)
	case path.IsAbs(p) || filepath.IsAbs(p) || filepath.VolumeName(p) != "":
		return fmt.Errorf("absolute path %q", p)
	case path.Clean(p) != p || p == "." || p == ".." || strings.HasPrefix(p, "../"):
		return fmt.Errorf("unclean path %q", p)
	}
	for elem := range strings.SplitSeq(p, "/") {
		if strings.EqualFold(elem, ".git") {
			return fmt.Errorf("path %q is inside .git", p)
		}
	}
	return nil
}

// insideRoot reports an error if dir, after resolving symlinks in its existing
// prefix, is not root or below it.
func insideRoot(root, dir string) error {
	realRoot, err := filepath.EvalSymlinks(root)
	if err != nil {
		return err
	}
	d := dir
	for {
		real, err := filepath.EvalSymlinks(d)
		if err == nil {
			rel, err := filepath.Rel(realRoot, real)
			if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
				return fmt.Errorf("escapes the checkout")
			}
			return nil
		}
		parent := filepath.Dir(d)
		if parent == d {
			return err
		}
		d = parent
	}
}

func git(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %v: %s", args[0], err, bytes.TrimSpace(stderr.Bytes()))
	}
	return string(out), nil
}
