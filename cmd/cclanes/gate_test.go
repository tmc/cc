package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

var testNow = time.Date(2026, 11, 28, 15, 0, 0, 0, time.UTC)

// copyGates copies testdata/gates to a temporary directory and sets every
// file's modification time to testNow minus the age given for its stage
// (default 3h), so results do not depend on when the checkout was made.
func copyGates(t *testing.T, ages map[string]time.Duration) string {
	t.Helper()
	root := t.TempDir()
	if err := os.CopyFS(root, os.DirFS("testdata/gates")); err != nil {
		t.Fatal(err)
	}
	err := filepath.Walk(root, func(path string, fi os.FileInfo, err error) error {
		if err != nil || path == root {
			return err
		}
		age := 3 * time.Hour
		for name, a := range ages {
			if strings.Contains(path, string(filepath.Separator)+name) {
				age = a
			}
		}
		mt := testNow.Add(-age)
		return os.Chtimes(path, mt, mt)
	})
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func TestReadStageDir(t *testing.T) {
	root := copyGates(t, map[string]time.Duration{
		"running":       time.Minute,
		"pinonly-fresh": time.Minute,
	})
	tests := []struct {
		stage      string
		want       string
		wantDetail string
		wantReason string
	}{
		{stage: "pass", want: resultPass, wantDetail: "2 passed"},
		{stage: "fail", want: resultFail, wantDetail: "sass-notables cmd-notables"},
		{stage: "paused", want: resultPaused, wantDetail: "PAUSE disk 13G"},
		{stage: "moved", want: resultFail, wantDetail: "HEAD MOVED"},
		{stage: "partial", want: resultPartial, wantDetail: "no completion line"},
		{stage: "running", want: resultRunning, wantDetail: "so far"},
		{stage: "pinonly-fresh", want: resultRunning},
		{stage: "pinonly-old", want: resultStale, wantDetail: "pin without summary"},
		{stage: "empty", wantReason: "no summary or pin file"},
		{stage: "noresults", wantReason: "no PASS, FAIL or PAUSE lines"},
	}
	for _, tt := range tests {
		t.Run(tt.stage, func(t *testing.T) {
			st, reason := readStageDir(filepath.Join(root, "lane-a", "logs", tt.stage), testNow, 10*time.Minute)
			if tt.wantReason != "" {
				if !strings.Contains(reason, tt.wantReason) {
					t.Fatalf("reason = %q, want %q", reason, tt.wantReason)
				}
				return
			}
			if reason != "" {
				t.Fatalf("unparsed: %s", reason)
			}
			if st.Result != tt.want || !strings.Contains(st.Detail, tt.wantDetail) {
				t.Errorf("got %s %q, want %s %q", st.Result, st.Detail, tt.want, tt.wantDetail)
			}
			if st.Lane != "lane-a" || st.SHA != strings.Repeat("1", 40) {
				t.Errorf("lane, sha = %q, %q", st.Lane, st.SHA)
			}
		})
	}
}

func TestReadPercommit(t *testing.T) {
	root := copyGates(t, map[string]time.Duration{"percommit-running": time.Minute})
	tests := []struct {
		file       string
		want       string
		wantDetail string
		wantSHA    string
		wantReason string
	}{
		// exit=0 after a step failed: the steps decide, not the trailer.
		{file: "percommit-failed.out", want: resultFail, wantDetail: "c1 race examples", wantSHA: strings.Repeat("c", 40)},
		{file: "percommit-paused.out", want: resultPaused, wantDetail: "PAUSE before c2", wantSHA: strings.Repeat("a", 40)},
		{file: "percommit-resumed.out", want: resultPass, wantDetail: "2 commits", wantSHA: strings.Repeat("c", 40)},
		{file: "percommit-running.out", want: resultRunning, wantSHA: strings.Repeat("a", 40)},
		{file: "percommit-other.out", wantReason: "no \"cN <sha>\" commit lines"},
	}
	for _, tt := range tests {
		t.Run(tt.file, func(t *testing.T) {
			st, reason := readPercommit(filepath.Join(root, "lane-b", tt.file), testNow, 10*time.Minute)
			if tt.wantReason != "" {
				if reason != tt.wantReason {
					t.Fatalf("reason = %q, want %q", reason, tt.wantReason)
				}
				return
			}
			if reason != "" {
				t.Fatalf("unparsed: %s", reason)
			}
			if st.Result != tt.want || !strings.Contains(st.Detail, tt.wantDetail) || st.SHA != tt.wantSHA {
				t.Errorf("got %s %q %s, want %s %q %s", st.Result, st.Detail, st.SHA, tt.want, tt.wantDetail, tt.wantSHA)
			}
		})
	}
}

func TestScanGatesCounts(t *testing.T) {
	root := copyGates(t, nil)
	stages, scan := scanGates([]string{root}, testNow, 10*time.Minute)
	if scan.StageDirs != 10 || scan.StageDirsParsed != 8 {
		t.Errorf("stage dirs parsed %d of %d, want 8 of 10", scan.StageDirsParsed, scan.StageDirs)
	}
	if scan.Percommit != 5 || scan.PercommitParsed != 4 {
		t.Errorf("percommit parsed %d of %d, want 4 of 5", scan.PercommitParsed, scan.Percommit)
	}
	if scan.ArchivedDirs != 1 {
		t.Errorf("archived dirs = %d, want 1", scan.ArchivedDirs)
	}
	if len(stages) != 12 || len(scan.Unparsed) != 3 {
		t.Errorf("stages %d, unparsed %d; want 12, 3", len(stages), len(scan.Unparsed))
	}
}
