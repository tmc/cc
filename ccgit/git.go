package ccgit

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// GitContext describes the git worktree at a given path.
// GitDir and GitCommonDir differ for linked worktrees: GitDir is
// .git/worktrees/<name>, GitCommonDir is the main repo's .git.
type GitContext struct {
	WorktreePath string `json:"worktree_path,omitempty"`
	GitDir       string `json:"git_dir,omitempty"`
	GitCommonDir string `json:"git_common_dir,omitempty"`
	Branch       string `json:"branch,omitempty"`
}

type gitContextCacheEntry struct {
	ctx        GitContext
	err        error
	headPath   string
	headMod    time.Time
	headSize   int64
	dirMissing bool
	dirMod     time.Time
	cachedAt   time.Time
}

type gitContextCall struct {
	done chan struct{}
	ctx  GitContext
	err  error
}

var gitContextCache struct {
	mu       sync.Mutex
	entries  map[string]gitContextCacheEntry
	inflight map[string]*gitContextCall
}

// ResolveGitContext returns the GitContext for path. An empty path
// resolves against the current working directory.
func ResolveGitContext(path string) (GitContext, error) {
	absDir, absErr := filepath.Abs(gitDirArg(path))
	if absErr != nil {
		return resolveGitContextUncached(path)
	}
	absDir = filepath.Clean(absDir)

	gitContextCache.mu.Lock()
	if ent, ok := gitContextCache.entries[absDir]; ok {
		gitContextCache.mu.Unlock()
		if gitContextCacheValid(absDir, ent) {
			return ent.ctx, ent.err
		}
		gitContextCache.mu.Lock()
	}
	if call, ok := gitContextCache.inflight[absDir]; ok {
		gitContextCache.mu.Unlock()
		<-call.done
		return call.ctx, call.err
	}
	if gitContextCache.inflight == nil {
		gitContextCache.inflight = make(map[string]*gitContextCall)
	}
	call := &gitContextCall{done: make(chan struct{})}
	gitContextCache.inflight[absDir] = call
	gitContextCache.mu.Unlock()

	ctx, err := resolveGitContextUncached(absDir)
	call.ctx, call.err = ctx, err
	close(call.done)

	ent, cacheable := makeGitContextCacheEntry(absDir, ctx, err)
	gitContextCache.mu.Lock()
	delete(gitContextCache.inflight, absDir)
	if cacheable {
		if gitContextCache.entries == nil {
			gitContextCache.entries = make(map[string]gitContextCacheEntry)
		}
		gitContextCache.entries[absDir] = ent
	} else {
		delete(gitContextCache.entries, absDir)
	}
	gitContextCache.mu.Unlock()

	return ctx, err
}

func makeGitContextCacheEntry(absDir string, ctx GitContext, err error) (gitContextCacheEntry, bool) {
	if err == nil {
		// Unborn or detached HEAD can transition without modifying HEAD's
		// mtime (e.g. first commit creates refs/heads/<branch>), so only
		// cache resolved branch contexts.
		if ctx.Branch == "" || ctx.GitDir == "" {
			return gitContextCacheEntry{}, false
		}
		headPath := filepath.Join(ctx.GitDir, "HEAD")
		fi, statErr := os.Stat(headPath)
		if statErr != nil {
			return gitContextCacheEntry{}, false
		}
		return gitContextCacheEntry{
			ctx:      ctx,
			headPath: headPath,
			headMod:  fi.ModTime(),
			headSize: fi.Size(),
		}, true
	}
	fi, statErr := os.Stat(absDir)
	if os.IsNotExist(statErr) {
		return gitContextCacheEntry{
			err:        err,
			dirMissing: true,
		}, true
	}
	if statErr != nil {
		return gitContextCacheEntry{}, false
	}
	return gitContextCacheEntry{
		err:      err,
		dirMod:   fi.ModTime(),
		cachedAt: time.Now(),
	}, true
}

func gitContextCacheValid(absDir string, ent gitContextCacheEntry) bool {
	if ent.err == nil {
		if _, err := os.Stat(absDir); err != nil {
			return false
		}
		fi, err := os.Stat(ent.headPath)
		return err == nil && fi.ModTime().Equal(ent.headMod) && fi.Size() == ent.headSize
	}
	if ent.dirMissing {
		_, err := os.Stat(absDir)
		return os.IsNotExist(err)
	}
	if time.Since(ent.cachedAt) > 2*time.Second {
		return false
	}
	fi, err := os.Stat(absDir)
	if err != nil || !fi.ModTime().Equal(ent.dirMod) {
		return false
	}
	_, err = os.Stat(filepath.Join(absDir, ".git"))
	return os.IsNotExist(err)
}

func resolveGitContextUncached(path string) (GitContext, error) {
	var ctx GitContext
	out, err := gitRevParse(path, "--show-toplevel", "--git-dir", "--git-common-dir", "--abbrev-ref", "HEAD")
	if err == nil {
		lines := strings.Split(out, "\n")
		if len(lines) == 4 {
			ctx.WorktreePath = strings.TrimSpace(lines[0])
			ctx.GitDir = absoluteGitPath(path, strings.TrimSpace(lines[1]))
			ctx.GitCommonDir = absoluteGitPath(path, strings.TrimSpace(lines[2]))
			if branch := strings.TrimSpace(lines[3]); branch != "HEAD" {
				ctx.Branch = branch
			}
			return ctx, nil
		}
	}
	// Fallback for unborn HEAD (freshly initialized repo with no commits),
	// where --abbrev-ref HEAD fails even though the worktree paths exist.
	out, err = gitRevParse(path, "--show-toplevel", "--git-dir", "--git-common-dir")
	if err != nil {
		return ctx, err
	}
	lines := strings.Split(out, "\n")
	if len(lines) != 3 {
		return ctx, fmt.Errorf("git rev-parse: unexpected output %q", out)
	}
	ctx.WorktreePath = strings.TrimSpace(lines[0])
	ctx.GitDir = absoluteGitPath(path, strings.TrimSpace(lines[1]))
	ctx.GitCommonDir = absoluteGitPath(path, strings.TrimSpace(lines[2]))
	return ctx, nil
}

func gitRevParse(path string, args ...string) (string, error) {
	cmdArgs := []string{"-C", gitDirArg(path), "rev-parse"}
	cmdArgs = append(cmdArgs, args...)
	out, err := exec.Command("git", cmdArgs...).Output()
	if err != nil {
		return "", fmt.Errorf("git rev-parse %s: %w", strings.Join(args, " "), err)
	}
	return strings.TrimSpace(string(out)), nil
}

func gitDirArg(path string) string {
	if path == "" {
		return "."
	}
	return path
}

// absoluteGitPath resolves a path git printed against the directory git ran
// in. git rev-parse reports --git-dir and --git-common-dir relative to its own
// working directory, not to the top of the worktree, so resolving them against
// the worktree misplaces every lookup made from a subdirectory.
func absoluteGitPath(dir, p string) string {
	if filepath.IsAbs(p) {
		return p
	}
	abs, err := filepath.Abs(filepath.Join(gitDirArg(dir), p))
	if err != nil {
		return filepath.Join(gitDirArg(dir), p)
	}
	return abs
}

// OriginRemote returns the origin remote of the repository at path,
// normalized to "host/path" with any scheme, credentials, and .git suffix
// removed, so that an ssh and an https clone of one repository compare equal.
// It returns an empty string when the repository has no origin.
func OriginRemote(path string) (string, error) {
	out, err := exec.Command("git", "-C", gitDirArg(path), "config", "--get", "remote.origin.url").Output()
	if err != nil {
		var exitErr *exec.ExitError
		// Git reports an unset key with status 1 and no diagnostic.
		if errors.As(err, &exitErr) && exitErr.ExitCode() == 1 && len(exitErr.Stderr) == 0 {
			return "", nil
		}
		return "", fmt.Errorf("git config remote.origin.url: %w", err)
	}
	return NormalizeRemote(strings.TrimSpace(string(out))), nil
}

// NormalizeRemote reduces a git remote URL to "host/path". It leaves anything
// it does not recognize, such as a bare local path, unchanged.
func NormalizeRemote(url string) string {
	u := strings.TrimSuffix(strings.TrimSpace(url), ".git")
	if u == "" {
		return ""
	}
	if i := strings.Index(u, "://"); i >= 0 {
		u = u[i+3:]
	} else if i := strings.Index(u, "@"); i >= 0 && strings.Contains(u, ":") {
		// scp-style: git@github.com:tmc/cc
		u = strings.Replace(u[i+1:], ":", "/", 1)
	}
	if i := strings.Index(u, "@"); i >= 0 {
		u = u[i+1:] // strip credentials from an https URL
	}
	return strings.TrimSuffix(u, "/")
}
