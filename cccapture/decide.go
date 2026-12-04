package cccapture

import (
	"os"
	"path/filepath"
	"syscall"
)

// Place identifies a session. CWD and Repo are absolute paths with symlinks
// resolved by the caller. An empty Repo means the session has no known repository.
type Place struct {
	Agent, SessionID, Transcript, CWD, Repo string
}

// Config holds the shared capture settings for a place. ProjectDisabled
// represents an explicit project capture.enabled=false. Exclude contains
// absolute directory roots from all scopes, with symlinks resolved.
// The zero value leaves capture off unless a session or directory opts in.
type Config struct {
	ProjectDisabled bool
	Exclude         []string
	GlobalEnabled   bool
}

// Decision reports whether to queue a session and which rule decided.
type Decision struct {
	Capture bool   `json:"capture"`
	Reason  string `json:"reason"`
}

// Decide applies shared exclusions, the native session ID toggle, the
// longest matching directory toggle, then the global setting. Directory
// rules cover their descendants and may match the working directory or repo.
// Equally long matches favor off. A missing or relative working directory
// always disables capture. A nil state has no toggles.
func Decide(st *State, cfg Config, p Place) Decision {
	if !filepath.IsAbs(p.CWD) {
		return Decision{false, "unknown-cwd"}
	}
	if cfg.ProjectDisabled {
		return Decision{false, "project-disabled"}
	}
	var dirs *ancestors
	match := func(dir string) int {
		if dirs == nil {
			dirs = placeAncestors(p)
		}
		return dirs.match(dir)
	}
	for _, dir := range cfg.Exclude {
		if match(dir) > 0 {
			return Decision{false, "exclude"}
		}
	}
	if st != nil {
		st.mu.RLock()
		defer st.mu.RUnlock()
		if on, ok := st.data.Sessions[p.SessionID]; ok {
			return Decision{on, "session"}
		}
		var longest int
		var enabled bool
		for dir, on := range st.data.Paths {
			n := match(dir)
			if n == 0 || n < longest {
				continue
			}
			if n > longest || !on {
				longest, enabled = n, on
			}
		}
		if longest > 0 {
			return Decision{enabled, "path"}
		}
	}
	return Decision{cfg.GlobalEnabled, "global"}
}

// ancestors indexes each enclosing directory once. The file identity matches
// alternate spellings on case- or normalization-insensitive filesystems. Both
// spellings get the same specificity, measured on the session side. The name
// also matches a rule for a directory that does not exist yet.
type ancestors struct {
	names map[string]int
	files map[fileID]int
}

type fileID struct{ dev, ino uint64 }

func directoryID(dir string) (fileID, bool) {
	info, err := os.Stat(dir)
	if err != nil || !info.IsDir() {
		return fileID{}, false
	}
	st := info.Sys().(*syscall.Stat_t)
	return fileID{uint64(st.Dev), uint64(st.Ino)}, true
}

func placeAncestors(p Place) *ancestors {
	a := &ancestors{make(map[string]int), make(map[fileID]int)}
	for _, name := range []string{p.CWD, p.Repo} {
		if !filepath.IsAbs(name) {
			continue
		}
		for dir := filepath.Clean(name); a.names[dir] == 0; dir = filepath.Dir(dir) {
			a.names[dir] = len(dir)
			if id, ok := directoryID(dir); ok {
				a.files[id] = max(a.files[id], len(dir))
			}
		}
	}
	return a
}

func (a *ancestors) match(rule string) int {
	if !filepath.IsAbs(rule) {
		return 0
	}
	n := a.names[filepath.Clean(rule)]
	if id, ok := directoryID(rule); ok {
		n = max(n, a.files[id])
	}
	return n
}
