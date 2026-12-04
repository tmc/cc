package ccconfig

import (
	"bufio"
	"bytes"
	"context"
	"encoding/hex"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/tmc/cc/ccfs"
)

// File identifies one configuration file. Scope is "global", "project" or
// "local" for files returned by [Scopes]. Only Path is needed for Read and Write.
type File struct {
	Scope string
	Path  string
}

// Scopes returns files in increasing order of precedence. home is the agent's
// configuration directory. dotDir is its project directory name, such as
// ".claude" or ".gemini". An empty repo omits project scope. An empty cwd
// yields a relative local path.
func Scopes(cwd, repo, home, dotDir string) []File {
	files := []File{{Scope: "global", Path: filepath.Join(home, "config")}}
	if repo != "" {
		files = append(files, File{Scope: "project", Path: filepath.Join(repo, dotDir, "config")})
	}
	return append(files, File{Scope: "local", Path: filepath.Join(cwd, dotDir, "config")})
}

// Worktree returns the physical path of the nearest Git worktree containing
// cwd, or "" outside a worktree. cwd must name an existing absolute directory.
// An invalid .git marker is an error.
func Worktree(cwd string) (string, error) {
	if !filepath.IsAbs(cwd) {
		return "", fmt.Errorf("working directory must be absolute")
	}
	dir, err := filepath.EvalSymlinks(cwd)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(dir)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", fmt.Errorf("%s is not a directory", dir)
	}
	for {
		marker := filepath.Join(dir, ".git")
		info, err := os.Lstat(marker)
		if err == nil {
			if info.IsDir() && ordinaryGitDir(marker) {
				return dir, nil
			}
			if !info.IsDir() && !info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0 {
				return "", fmt.Errorf("invalid worktree marker %s", marker)
			}
			// Let Git validate worktree pointer files and unusual layouts.
			ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
			defer cancel()
			if err := exec.CommandContext(ctx, "git", "rev-parse", "--resolve-git-dir", marker).Run(); err != nil {
				return "", fmt.Errorf("resolve worktree marker %s: %w", marker, err)
			}
			return dir, nil
		}
		if !os.IsNotExist(err) {
			return "", err
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", nil
		}
		dir = parent
	}
}

// ordinaryGitDir recognizes Git's usual layout without running a child process.
func ordinaryGitDir(dir string) bool {
	if _, err := os.Lstat(filepath.Join(dir, "commondir")); !os.IsNotExist(err) {
		return false
	}
	for _, name := range []string{"objects", "refs"} {
		info, err := os.Stat(filepath.Join(dir, name))
		if err != nil || !info.IsDir() {
			return false
		}
	}
	path := filepath.Join(dir, "HEAD")
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() > 255 {
		return false
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return false
	}
	head := strings.TrimSuffix(string(b), "\n")
	if strings.HasPrefix(head, "ref: refs/heads/") && len(head) > len("ref: refs/heads/") {
		return true
	}
	if len(head) != 40 && len(head) != 64 {
		return false
	}
	_, err = hex.DecodeString(head)
	return err == nil
}

// Read returns the file's settings. A missing file is an empty configuration.
// On a read error it returns the keys read so far and the error.
func (f File) Read() (map[string]string, error) {
	values := make(map[string]string)
	in, err := os.Open(f.Path)
	if os.IsNotExist(err) {
		// An existing link whose target disappeared is an unreadable
		// configuration, rather than an absent one.
		if _, statErr := os.Lstat(f.Path); os.IsNotExist(statErr) {
			return values, nil
		}
	}
	if err != nil {
		return values, err
	}
	defer in.Close()
	section := ""
	scanner := bufio.NewScanner(in)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = strings.Trim(line, "[]")
			continue
		}
		idx := strings.IndexByte(line, '=')
		if idx <= 0 {
			continue
		}
		key := strings.TrimSpace(line[:idx])
		if section != "" {
			key = section + "." + key
		}
		value := strings.TrimSpace(line[idx+1:])
		values[key] = strings.Trim(value, "\"'")
	}
	if err := scanner.Err(); err != nil {
		return values, fmt.Errorf("read %s: %w", f.Path, err)
	}
	return values, nil
}

// Write atomically replaces the file with values sorted by section and key.
// It follows existing symlinks and preserves the target's permissions.
func (f File) Write(values map[string]string) error {
	dir := filepath.Dir(f.Path)
	if err := os.MkdirAll(dir, 0755); err != nil {
		return fmt.Errorf("create config directory: %w", err)
	}
	data := formatValues(values)
	path, err := filepath.EvalSymlinks(f.Path)
	if err == nil {
		info, err := os.Stat(path)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("config file %s is not a regular file", path)
		}
		// Rename only requires write access to the directory. Check that the
		// caller also has permission to change this file.
		file, err := os.OpenFile(path, os.O_WRONLY, 0)
		if err != nil {
			return err
		}
		if err := file.Close(); err != nil {
			return err
		}
		return ccfs.WriteFileAtomic(path, data, info.Mode().Perm())
	}
	if !os.IsNotExist(err) {
		return err
	}
	if _, linkErr := os.Lstat(f.Path); !os.IsNotExist(linkErr) {
		return err // Existing symlink with a missing target.
	}
	// Create new configs with the caller's umask, just like os.Create.
	tmp, err := os.MkdirTemp(dir, ".ccconfig-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	stage := filepath.Join(tmp, "config")
	if err := os.WriteFile(stage, data, 0666); err != nil {
		return err
	}
	return os.Rename(stage, f.Path)
}

func formatValues(values map[string]string) []byte {
	sections := make(map[string]map[string]string)
	for k, v := range values {
		section, key, ok := strings.Cut(k, ".")
		if !ok {
			section, key = "", k
		}
		if sections[section] == nil {
			sections[section] = make(map[string]string)
		}
		sections[section][key] = v
	}

	var w bytes.Buffer
	for _, section := range slices.Sorted(maps.Keys(sections)) {
		if section != "" {
			fmt.Fprintf(&w, "[%s]\n", section)
		}
		for _, key := range slices.Sorted(maps.Keys(sections[section])) {
			value := sections[section][key]
			if strings.Contains(value, " ") {
				value = fmt.Sprintf("%q", value)
			}
			fmt.Fprintf(&w, "%s = %s\n", key, value)
		}
		fmt.Fprintln(&w)
	}
	return w.Bytes()
}
