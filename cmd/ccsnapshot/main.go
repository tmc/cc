// Ccsnapshot saves one harness's session files in a local Git repository.
//
//	ccsnapshot -n pi
//	ccsnapshot -init pi
//	ccsnapshot pi
//	git -C ~/.pi/agent/sessions log refs/ccsnapshot/pi
//
// -init creates the repository if necessary and takes the first snapshot.
// Each snapshot is a complete tree. Older versions and removed files remain
// in earlier commits. The first snapshot starts an independent history.
// No checkout, staging area or remote is used from the live repository.
//
// Git LFS stores databases, protobufs and files larger than 10 MiB.
// SQLite databases are copied with the sqlite3 backup command, including
// committed WAL data. Each file is captured separately. Allow temporary
// space for one full copy. Snapshots contain private, unredacted data.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/tmc/cc/ccpaths"
)

func main() {
	log.SetFlags(0)
	log.SetPrefix("ccsnapshot: ")
	mcp := flag.Bool("mcp", false, "snapshot user MCP configuration with ccmcp instead of session files")
	initRepo := flag.Bool("init", false, "create a missing repository before taking a snapshot")
	dry := flag.Bool("n", false, "report candidate count and size without writing")
	dir := flag.String("dir", "", "override the harness session root")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: ccsnapshot [-init] [-n] [-dir root] harness")
		fmt.Fprintln(os.Stderr, "harness: claude codex pi gemini opencode antigravity antigravity-cli antigravity-ide zed hermes")
		flag.PrintDefaults()
	}
	flag.Parse()
	if flag.NArg() != 1 {
		flag.Usage()
		os.Exit(2)
	}
	if *mcp {
		if *initRepo || *dir != "" {
			log.Fatal("-mcp uses the private ccmcp journal, without -init or -dir")
		}
		action := "snapshot"
		if *dry {
			action = "paths"
		}
		h := flag.Arg(0)
		if h == "antigravity-ide" {
			h = "antigravity"
		}
		cmd := exec.Command("ccmcp", action, "-global", "-harness", h)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			log.Fatal(err)
		}
		return
	}
	if err := run(flag.Arg(0), *dir, *initRepo, *dry); err != nil {
		log.Fatal(err)
	}
}

func source(name string) (string, []string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", nil, err
	}
	var root string
	var patterns []string
	switch name {
	case "claude":
		root, err = ccpaths.ClaudeHome()
		patterns = []string{"projects/*/*.jsonl", "projects/*/*/subagents/*.jsonl"}
	case "codex":
		root, err = ccpaths.CodexHome()
		patterns = []string{"sessions/*/*/*/rollout-*.jsonl", "archived_sessions/rollout-*.jsonl"}
	case "pi":
		root, err = ccpaths.SessionsRoot("pi")
		patterns = []string{"*/*.jsonl", "*.jsonl"}
	case "gemini":
		root, err = ccpaths.GeminiHome()
		root = filepath.Join(root, "tmp")
		patterns = []string{"*/chats/session-*.json", "*/chats/session-*.jsonl"}
	case "opencode":
		root, err = ccpaths.SessionsRoot("opencode")
		if filepath.Base(root) == "session" {
			root = filepath.Dir(root)
		}
		patterns = []string{"opencode.db", "session/*/*.json", "message/*/*.json", "part/*/*.json"}
	case "antigravity", "antigravity-cli", "antigravity-ide":
		root, err = ccpaths.AntigravityHome()
		if name != "antigravity" {
			root, err = ccpaths.GeminiHome()
			root = filepath.Join(root, name)
		}
		patterns = []string{"conversations/*.db", "conversations/*.pb", "brain/*/*.md", "brain/*/*.md.metadata.json"}
	case "zed":
		root = filepath.Join(home, "Library/Application Support/Zed/threads")
		patterns = []string{"threads.db"}
	case "hermes":
		root = os.Getenv("HERMES_HOME")
		if root == "" {
			root = filepath.Join(home, ".hermes")
		}
		patterns = []string{"state.db"}
	default:
		return "", nil, fmt.Errorf("unknown harness %q", name)
	}
	return root, patterns, err
}

// Walk only directories that can match a pattern. Unlike Glob, report
// unreadable directories instead of silently recording missing files.
func scan(root string, patterns []string) ([]string, int64, error) {
	var paths []string
	var size int64
	err := fs.WalkDir(os.DirFS(root), ".", func(path string, d fs.DirEntry, err error) error {
		if err != nil || path == "." {
			return err
		}
		if d.IsDir() {
			if d.Name() == ".git" {
				return fs.SkipDir
			}
			if _, err := os.Lstat(filepath.Join(root, path, ".git")); err == nil {
				return fs.SkipDir
			} else if !errors.Is(err, fs.ErrNotExist) {
				return err
			}
			for _, p := range patterns {
				for parent := filepath.Dir(p); parent != "."; parent = filepath.Dir(parent) {
					if ok, _ := filepath.Match(parent, path); ok {
						return nil
					}
				}
			}
			return fs.SkipDir
		}
		if !d.Type().IsRegular() {
			return nil
		}
		for _, p := range patterns {
			if ok, _ := filepath.Match(p, path); ok {
				info, err := d.Info()
				if err != nil {
					return err
				}
				paths = append(paths, path)
				size += info.Size()
				break
			}
		}
		return nil
	})
	return paths, size, err
}

func run(name, dir string, initRepo, dry bool) error {
	root, patterns, err := source(name)
	if err != nil {
		return err
	}
	if dir != "" {
		root = dir
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return err
	}
	files, size, err := scan(root, patterns)
	if err != nil {
		return err
	}
	if len(files) == 0 {
		return fmt.Errorf("no %s sessions under %s", name, root)
	}
	fmt.Printf("%s %s: %d files, %d bytes\n", name, root, len(files), size)
	if dry {
		return nil
	}
	for _, v := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_COMMON_DIR", "GIT_OBJECT_DIRECTORY"} {
		if os.Getenv(v) != "" {
			return fmt.Errorf("unset %s before snapshotting", v)
		}
	}
	dot := filepath.Join(root, ".git")
	info, err := os.Lstat(dot)
	if errors.Is(err, fs.ErrNotExist) && initRepo {
		if _, err := command(root, nil, "git", "init", "-q"); err != nil {
			return err
		}
		if _, err := command(root, nil, "git", "lfs", "install", "--local"); err != nil {
			return err
		}
	} else if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("no repository at %s, use -init", root)
	} else if err != nil {
		return err
	} else if !info.IsDir() {
		return fmt.Errorf("%s is not a standalone Git directory", dot)
	}
	return snapshot(root, name, files)
}

func snapshot(root, name string, files []string) error {
	dot := filepath.Join(root, ".git")
	tmp, err := os.MkdirTemp("", "ccsnapshot-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	// Point Git at the live object store, with a disposable index and tree.
	tree := filepath.Join(tmp, "tree")
	if err := os.Mkdir(tree, 0700); err != nil {
		return err
	}
	repo := func(args ...string) (string, error) {
		return command(tree, []string{"GIT_DIR=" + dot, "GIT_WORK_TREE=" + tree, "GIT_INDEX_FILE=" + filepath.Join(tmp, "index")}, "git", args...)
	}
	ref := "refs/ccsnapshot/" + name
	old, err := repo("for-each-ref", "--format=%(objectname)", ref)
	if err != nil {
		return err
	}
	var attrs strings.Builder
	var large []string
	escape := strings.NewReplacer("\\", "\\\\", "*", "\\*", "?", "\\?", "[", "\\[")
	for _, path := range files {
		lfs, err := copySession(root, tree, path)
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		if lfs {
			large = append(large, path)
			escaped := escape.Replace(path)
			fmt.Fprintf(&attrs, "%s filter=lfs diff=lfs merge=lfs -text\n", strconv.Quote("/"+escaped))
		}
	}
	if err := os.WriteFile(filepath.Join(tree, ".gitattributes"), []byte(attrs.String()), 0600); err != nil {
		return err
	}
	// Local attributes can override the generated rules. Check them before
	// Git writes any binary or oversized blob to its object store.
	for len(large) > 0 {
		n := min(100, len(large))
		got, err := repo(append([]string{"check-attr", "-z", "filter", "--"}, large[:n]...)...)
		if err != nil {
			return err
		}
		for _, path := range large[:n] {
			var ok bool
			got, ok = strings.CutPrefix(got, path+"\x00filter\x00lfs\x00")
			if !ok {
				return fmt.Errorf("%s: missing Git LFS filter", path)
			}
		}
		large = large[n:]
	}
	if _, err := repo("-c", "core.autocrlf=false", "-c", "filter.lfs.required=true", "-c", "filter.lfs.process=git-lfs filter-process", "add", "-f", "--", "."); err != nil {
		return err
	}
	id, err := repo("write-tree")
	if err != nil {
		return err
	}
	args := []string{"commit-tree", id, "-m", name + ": snapshot sessions"}
	if old != "" {
		prev, err := repo("rev-parse", old+"^{tree}")
		if err != nil {
			return err
		}
		if prev == id {
			fmt.Println(ref, old, "unchanged")
			return nil
		}
		args = append(args, "-p", old)
	}
	commit, err := repo(args...)
	if err != nil {
		return err
	}
	if _, err := repo("update-ref", ref, commit, old); err != nil {
		return err
	}
	fmt.Println(ref, commit)
	return nil
}

func command(dir string, env []string, name string, args ...string) (string, error) {
	cmd := exec.Command(name, args...)
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), env...)
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("%s %s: %w", name, args[0], err)
	}
	return strings.TrimSuffix(string(out), "\n"), nil
}

func copySession(root, tree, path string) (bool, error) {
	src, dst := filepath.Join(root, path), filepath.Join(tree, path)
	if err := os.MkdirAll(filepath.Dir(dst), 0700); err != nil {
		return false, err
	}
	if filepath.Ext(path) == ".db" {
		// Keep filenames out of sqlite's dot-command parser.
		if _, err := command(filepath.Dir(tree), nil, "sqlite3", "-init", os.DevNull, "-readonly", src, ".timeout 5000", ".backup .backup.db"); err != nil {
			return false, err
		}
		return true, os.Rename(filepath.Join(filepath.Dir(tree), ".backup.db"), dst)
	}
	in, err := os.Open(src)
	if err != nil {
		return false, err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return false, err
	}
	n, err := io.Copy(out, in)
	closeErr := out.Close()
	return n > 10<<20 || filepath.Ext(path) == ".pb", errors.Join(err, closeErr)
}
