package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	pausedPane = "11111111-AAAA-4AAA-8AAA-111111111111"
	livePane   = "22222222-BBBB-4BBB-8BBB-222222222222"
	strayPane  = "33333333-CCCC-4CCC-8CCC-333333333333"
)

// gitEnv isolates git from the user's configuration and from any
// repository the test itself runs inside.
func gitEnv(t *testing.T) {
	t.Setenv("GIT_CONFIG_GLOBAL", os.DevNull)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	for _, k := range []string{"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_NOTES_REF"} {
		t.Setenv(k, "")
		os.Unsetenv(k)
	}
	t.Setenv("GIT_AUTHOR_NAME", "t")
	t.Setenv("GIT_AUTHOR_EMAIL", "t@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "t")
	t.Setenv("GIT_COMMITTER_EMAIL", "t@example.com")
}

func gitT(t *testing.T, dir string, args ...string) string {
	t.Helper()
	out, err := exec.Command("git", append([]string{"-C", dir, "-c", "commit.gpgsign=false"}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

// laneFixture builds a repository with three lanes off main, each gated by
// a stage directory pinned to its tip:
//
//	lane-paused  PAUSE disk, note names pane pausedPane (not open)
//	lane-live    PAUSE disk, note names pane livePane (open)
//	lane-pass    PASS, no note
//
// It returns the repository and the gate root.
func laneFixture(t *testing.T, now time.Time) (repoDir, gates string) {
	gitEnv(t)
	dir := t.TempDir()
	repoDir = filepath.Join(dir, "repo")
	gates = filepath.Join(dir, "gates")
	os.MkdirAll(repoDir, 0o755)
	gitT(t, repoDir, "init", "-q", "-b", "main")
	gitT(t, repoDir, "commit", "-q", "--allow-empty", "-m", "base")
	type lane struct {
		branch, note, summary string
	}
	lanes := []lane{
		{"lane-paused", "agent: claude-code\nITERM_SESSION_ID: w0t1p0:" + pausedPane, "PASS budget\nPAUSE disk 13G before race-nvidia\n"},
		{"lane-live", "agent: codex\niterm: w0t2p0:" + livePane, "PASS budget\nPAUSE disk 13G before race-nvidia\n"},
		{"lane-pass", "", "PASS budget\nPASS xinventory\ngo-iroh 0000000000000000000000000000000000000000\n"},
	}
	for _, l := range lanes {
		gitT(t, repoDir, "checkout", "-q", "-b", l.branch, "main")
		gitT(t, repoDir, "commit", "-q", "--allow-empty", "-m", l.branch)
		tip := gitT(t, repoDir, "rev-parse", "HEAD")
		if l.note != "" {
			gitT(t, repoDir, "notes", "--ref=refs/notes/land-test", "add", "-m", l.note, tip)
		}
		stage := filepath.Join(gates, "20261128-"+l.branch, "logs", "s1")
		os.MkdirAll(stage, 0o755)
		os.WriteFile(filepath.Join(stage, "pin"), []byte(tip+" "+strings.Repeat("0", 40)+" N\n"), 0o644)
		os.WriteFile(filepath.Join(stage, "summary"), []byte(l.summary), 0o644)
		mt := now.Add(-time.Hour)
		for _, p := range []string{stage, filepath.Join(stage, "pin"), filepath.Join(stage, "summary")} {
			os.Chtimes(p, mt, mt)
		}
	}
	gitT(t, repoDir, "checkout", "-q", "main")
	return repoDir, gates
}

func it2Fixture(ids ...string) func() ([]byte, error) {
	var panes []map[string]any
	for _, id := range ids {
		panes = append(panes, map[string]any{
			"SessionID": id, "SessionName": "agent", "WorkingDirectory": "/elsewhere",
			"harness": "claude", "agent_state": "idle", "is_agent": true,
		})
	}
	panes = append(panes, map[string]any{"SessionID": "44444444-0000-0000-0000-000000000000", "is_agent": false})
	data, _ := json.Marshal(panes)
	return func() ([]byte, error) { return data, nil }
}

// TestPausedLaneWithoutSessionAlerts is the lane the board exists for: a
// gate paused at a disk floor with no agent left on it.
func TestPausedLaneWithoutSessionAlerts(t *testing.T) {
	now := time.Now()
	repoDir, gates := laneFixture(t, now)
	tests := []struct {
		name string
		it2  func() ([]byte, error)
		want []string // kind lane, in order
	}{
		{
			name: "it2",
			it2:  it2Fixture(livePane, strayPane),
			want: []string{"unattended lane-paused", "no-lane pane:33333333"},
		},
		{
			name: "it2-down",
			it2:  func() ([]byte, error) { return nil, errors.New("connection timed out") },
			want: []string{"unverified lane-live", "unverified lane-paused"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := config{
				repos:      []string{repoDir},
				main:       "main",
				gateRoots:  []string{gates},
				now:        now,
				since:      24 * time.Hour,
				stale:      2 * time.Hour,
				running:    10 * time.Minute,
				notesDepth: 30,
				it2:        tt.it2,
			}
			var buf bytes.Buffer
			if err := run(cfg, true, &buf); err != nil {
				t.Fatal(err)
			}
			var rep Report
			if err := json.Unmarshal(buf.Bytes(), &rep); err != nil {
				t.Fatal(err)
			}
			var got []string
			for _, a := range rep.Alerts {
				got = append(got, a.Kind+" "+a.Lane)
			}
			if strings.Join(got, "\n") != strings.Join(tt.want, "\n") {
				t.Errorf("alerts:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(tt.want, "\n"))
			}

			buf.Reset()
			if err := run(cfg, false, &buf); err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(buf.String(), "PAUSE disk 13G") {
				t.Errorf("text output lacks the pause line:\n%s", buf.String())
			}
		})
	}
}

func TestReportCounts(t *testing.T) {
	now := time.Now()
	repoDir, gates := laneFixture(t, now)
	rep, err := buildReport(config{
		repos: []string{repoDir}, main: "main", gateRoots: []string{gates},
		now: now, since: 24 * time.Hour, stale: 2 * time.Hour, running: 10 * time.Minute,
		notesDepth: 30, it2: it2Fixture(livePane),
	})
	if err != nil {
		t.Fatal(err)
	}
	c := rep.Counts
	// Four branches (main and three lanes), the main worktree on main.
	if c.Branches != 4 || c.LanesShown != 4 || c.Worktrees != 1 {
		t.Errorf("branches %d, shown %d, worktrees %d; want 4, 4, 1", c.Branches, c.LanesShown, c.Worktrees)
	}
	if c.Stages != 3 || c.StagesLinked != 3 || c.LatestUnattributed != 0 {
		t.Errorf("stages %d, linked %d, unattributed %d; want 3, 3, 0", c.Stages, c.StagesLinked, c.LatestUnattributed)
	}
	if c.LanesWithNote != 2 || c.NotesAtTip != 2 {
		t.Errorf("notes %d (at tip %d), want 2 (2)", c.LanesWithNote, c.NotesAtTip)
	}
	if c.AgentPanes != 1 || c.Panes != 2 || c.AgentPanesMatched != 1 || c.LanesLive != 1 {
		t.Errorf("agent panes %d of %d, matched %d, live lanes %d; want 1 of 2, 1, 1", c.AgentPanes, c.Panes, c.AgentPanesMatched, c.LanesLive)
	}
	for _, l := range rep.Lanes {
		if l.Branch == "lane-pass" && (l.Gate == nil || l.Gate.Result != resultPass || l.Ahead != 1) {
			t.Errorf("lane-pass = %+v gate %+v", l, l.Gate)
		}
	}
}
