package main

import (
	"bytes"
	"fmt"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// A repo is a git repository read through the git command. It never writes.
type repo struct {
	dir  string
	main string // ref lanes are compared against
}

func (r *repo) git(args ...string) ([]byte, error) {
	return r.gitInput(nil, args...)
}

func (r *repo) gitInput(stdin []byte, args ...string) ([]byte, error) {
	cmd := exec.Command("git", append([]string{"-C", r.dir}, args...)...)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, bytes.TrimSpace(stderr.Bytes()))
	}
	return out, nil
}

// A ref is a local branch or a detached worktree HEAD.
type ref struct {
	Branch   string // empty for a detached worktree
	Tip      string
	TipTime  time.Time
	Ahead    int
	Behind   int
	Worktree string
}

// branches returns every local branch with its tip and its distance from
// r.main.
func (r *repo) branches() ([]ref, error) {
	if _, err := r.git("rev-parse", "--verify", "-q", r.main+"^{commit}"); err != nil {
		return nil, fmt.Errorf("main ref %s: %w", r.main, err)
	}
	out, err := r.git("for-each-ref",
		"--format=%(refname:short)%00%(objectname)%00%(committerdate:unix)%00%(ahead-behind:"+r.main+")",
		"refs/heads")
	if err != nil {
		return nil, err
	}
	var refs []ref
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		f := strings.Split(line, "\x00")
		if len(f) != 4 {
			continue
		}
		rf := ref{Branch: f[0], Tip: f[1], TipTime: unixTime(f[2])}
		if ab := strings.Fields(f[3]); len(ab) == 2 {
			rf.Ahead, _ = strconv.Atoi(ab[0])
			rf.Behind, _ = strconv.Atoi(ab[1])
		}
		refs = append(refs, rf)
	}
	return refs, nil
}

// A worktree is one entry of git worktree list --porcelain.
type worktree struct {
	Path   string
	HEAD   string
	Branch string // empty when detached
}

func (r *repo) worktrees() ([]worktree, error) {
	out, err := r.git("worktree", "list", "--porcelain")
	if err != nil {
		return nil, err
	}
	return parseWorktrees(out), nil
}

func parseWorktrees(out []byte) []worktree {
	var wts []worktree
	var cur *worktree
	for _, line := range strings.Split(string(out), "\n") {
		k, v, _ := strings.Cut(line, " ")
		switch k {
		case "worktree":
			wts = append(wts, worktree{Path: v})
			cur = &wts[len(wts)-1]
		case "HEAD":
			if cur != nil {
				cur.HEAD = v
			}
		case "branch":
			if cur != nil {
				cur.Branch = strings.TrimPrefix(v, "refs/heads/")
			}
		}
	}
	return wts
}

// commitTimes returns the committer time of each commit in shas.
func (r *repo) commitTimes(shas []string) (map[string]time.Time, error) {
	out, err := r.logNoWalk(shas, "%H %ct")
	if err != nil {
		return nil, err
	}
	m := make(map[string]time.Time)
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if sha, ts, ok := strings.Cut(line, " "); ok {
			m[sha] = unixTime(ts)
		}
	}
	return m, nil
}

// signatures returns git's %G? signature status for each commit in shas.
func (r *repo) signatures(shas []string) (map[string]string, error) {
	out, err := r.logNoWalk(shas, "%H %G?")
	if err != nil {
		return nil, err
	}
	m := make(map[string]string)
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if sha, sig, ok := strings.Cut(line, " "); ok {
			m[sha] = sig
		}
	}
	return m, nil
}

func (r *repo) logNoWalk(shas []string, format string) ([]byte, error) {
	if len(shas) == 0 {
		return nil, nil
	}
	return r.gitInput([]byte(strings.Join(shas, "\n")+"\n"), "log", "--no-walk=unsorted", "--stdin", "--format="+format)
}

// aheadBehind returns how far sha is ahead of and behind r.main.
func (r *repo) aheadBehind(sha string) (ahead, behind int, err error) {
	out, err := r.git("rev-list", "--left-right", "--count", sha+"..."+r.main)
	if err != nil {
		return 0, 0, err
	}
	f := strings.Fields(string(out))
	if len(f) != 2 {
		return 0, 0, fmt.Errorf("rev-list --count: unexpected output %q", out)
	}
	ahead, _ = strconv.Atoi(f[0])
	behind, _ = strconv.Atoi(f[1])
	return ahead, behind, nil
}

func (r *repo) hasCommit(sha string) bool {
	_, err := r.git("cat-file", "-e", sha+"^{commit}")
	return err == nil
}

// isAncestor reports whether a is an ancestor of b.
func (r *repo) isAncestor(a, b string) bool {
	_, err := r.git("merge-base", "--is-ancestor", a, b)
	return err == nil
}

// containing returns the branches whose history holds sha but r.main's does
// not, each with the number of commits its tip is past sha. It returns nil
// when sha is already in r.main, since every branch cut after it would then
// claim the gate.
func (r *repo) containing(sha string) (map[string]int, error) {
	if r.isAncestor(sha, r.main) {
		return nil, nil
	}
	out, err := r.git("for-each-ref", "--contains", sha, "--format=%(refname:short)", "refs/heads")
	if err != nil {
		return nil, err
	}
	m := make(map[string]int)
	for _, b := range strings.Fields(string(out)) {
		n, err := r.git("rev-list", "--count", sha+".."+"refs/heads/"+b)
		if err != nil {
			return nil, err
		}
		m[b], _ = strconv.Atoi(strings.TrimSpace(string(n)))
	}
	return m, nil
}

// A Note is the agent session a git note attributes a commit to.
type Note struct {
	Commit  string `json:"commit"`
	AtTip   bool   `json:"at_tip"`            // note is on the lane tip, not an earlier lane commit
	ITerm   string `json:"iterm,omitempty"`   // iTerm session UUID
	Session string `json:"session,omitempty"` // agent conversation UUID
	Model   string `json:"model,omitempty"`
	Agent   string `json:"agent,omitempty"`
}

var (
	itermRE   = regexp.MustCompile(`w\d+t\d+p\d+:([0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{12})`)
	sessionRE = regexp.MustCompile(`(?i)\bsession(?:[_ -]?id)?\s*[=:]\s*([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})\b`)
	modelRE   = regexp.MustCompile(`(?im)\bmodel\s*[:=]\s*([^\s,;]+)`)
	agentRE   = regexp.MustCompile(`(?im)^\s*agent\s*:\s*([^\s,;]+(?: [^\s,;:]+)?)`)
)

// parseNote extracts session identifiers from a note's text. Notes are free
// text written by many agents; only the identifiers are reliable.
func parseNote(text string) (Note, bool) {
	var n Note
	if m := itermRE.FindStringSubmatch(text); m != nil {
		n.ITerm = strings.ToUpper(m[1])
	}
	if m := sessionRE.FindStringSubmatch(text); m != nil {
		n.Session = strings.ToLower(m[1])
	}
	if m := modelRE.FindStringSubmatch(text); m != nil {
		n.Model = m[1]
	}
	if m := agentRE.FindStringSubmatch(text); m != nil {
		n.Agent = m[1]
	}
	return n, n.ITerm != "" || n.Session != ""
}

// laneNote returns the session note for the newest commit on the lane that
// has one, searching the tip and up to limit commits the lane adds to
// r.main. It reads every refs/notes/* ref. It reports false when no commit
// carries a note naming a session.
func (r *repo) laneNote(tip string, ahead, limit int) (Note, bool, error) {
	args := []string{"log", "--notes=refs/notes/*", "--format=%x00%H%x01%N"}
	if ahead == 0 {
		args = append(args, "--no-walk", tip)
	} else {
		args = append(args, "--max-count="+strconv.Itoa(limit), tip, "^"+r.main)
	}
	out, err := r.git(args...)
	if err != nil {
		return Note{}, false, err
	}
	for _, rec := range strings.Split(string(out), "\x00") {
		sha, text, ok := strings.Cut(rec, "\x01")
		if !ok {
			continue
		}
		n, ok := parseNote(text)
		if !ok {
			continue
		}
		n.Commit = strings.TrimSpace(sha)
		n.AtTip = n.Commit == tip
		return n, true, nil
	}
	return Note{}, false, nil
}

func unixTime(s string) time.Time {
	n, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
	if err != nil {
		return time.Time{}
	}
	return time.Unix(n, 0)
}
