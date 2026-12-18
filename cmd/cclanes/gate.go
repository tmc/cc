package main

import (
	"bufio"
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Gate results.
const (
	resultPass    = "PASS"
	resultFail    = "FAIL"
	resultPaused  = "PAUSED"
	resultRunning = "RUNNING"
	resultPartial = "PARTIAL" // summary stopped before its completion marker
	resultStale   = "STALE"   // pin written, no summary, nothing written since
)

// A Stage is one gate run: a stage directory holding summary and pin files,
// or a per-commit replay log.
type Stage struct {
	Lane     string    `json:"lane"`  // lane directory name, such as 20261128-l-batch
	Name     string    `json:"stage"` // stage directory or log file name
	Path     string    `json:"path"`
	Format   string    `json:"format"` // "summary" or "percommit"
	Result   string    `json:"result"`
	Detail   string    `json:"detail,omitempty"`
	SHA      string    `json:"sha,omitempty"` // commit the gate ran on
	Modified time.Time `json:"modified"`      // newest write in the stage
}

// An Unparsed records a gate log the scanner found but could not read.
type Unparsed struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

// GateScan counts what the gate scan found and parsed.
type GateScan struct {
	StageDirs       int        `json:"stage_dirs"`
	StageDirsParsed int        `json:"stage_dirs_parsed"`
	Percommit       int        `json:"percommit_logs"`
	PercommitParsed int        `json:"percommit_logs_parsed"`
	ArchivedDirs    int        `json:"archived_log_dirs"` // logs-* directories, not scanned
	Unparsed        []Unparsed `json:"unparsed,omitempty"`
}

var (
	shaRE        = regexp.MustCompile(`^[0-9a-f]{40}$`)
	resultLineRE = regexp.MustCompile(`^(PASS|FAIL) (\S+)`)
	// completeRE matches the lines the gate scripts write after every job
	// has finished. A summary without one was cut short.
	completeRE = regexp.MustCompile(`^(go-iroh |tracked tables: |all\.bash: )| tests pass=|HEAD MOVED`)

	pcCommitRE = regexp.MustCompile(`^c(\d+) ([0-9a-f]{40}) `)
	pcStepRE   = regexp.MustCompile(`^(c\d+ .*?) rc=(\d+)`)
	pcBackRE   = regexp.MustCompile(`^back at ([0-9a-f]{40})`)
	pcExitRE   = regexp.MustCompile(`^exit=(\d+)$`)
)

// scanGates reads every stage directory root/*/logs/*/ and every per-commit
// log root/*/percommit*.out under each root. A stage whose newest write is
// within running of now and has not finished is RUNNING.
func scanGates(roots []string, now time.Time, running time.Duration) ([]Stage, GateScan) {
	var stages []Stage
	var scan GateScan
	for _, root := range roots {
		dirs, _ := filepath.Glob(filepath.Join(root, "*", "logs", "*"))
		for _, dir := range dirs {
			if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
				continue
			}
			scan.StageDirs++
			st, reason := readStageDir(dir, now, running)
			if reason != "" {
				scan.Unparsed = append(scan.Unparsed, Unparsed{dir, reason})
				continue
			}
			scan.StageDirsParsed++
			stages = append(stages, st)
		}
		files, _ := filepath.Glob(filepath.Join(root, "*", "percommit*.out"))
		for _, file := range files {
			scan.Percommit++
			st, reason := readPercommit(file, now, running)
			if reason != "" {
				scan.Unparsed = append(scan.Unparsed, Unparsed{file, reason})
				continue
			}
			scan.PercommitParsed++
			stages = append(stages, st)
		}
		archived, _ := filepath.Glob(filepath.Join(root, "*", "logs-*"))
		for _, dir := range archived {
			if fi, err := os.Stat(dir); err == nil && fi.IsDir() {
				scan.ArchivedDirs++
			}
		}
	}
	sort.Slice(scan.Unparsed, func(i, j int) bool { return scan.Unparsed[i].Path < scan.Unparsed[j].Path })
	return stages, scan
}

// readStageDir reads a stage directory written by the gates.sh family: a
// pin file holding "<sha> <tree> <sig>" and a summary file of PASS and FAIL
// lines. It returns a non-empty reason when the directory is not in that
// format.
func readStageDir(dir string, now time.Time, running time.Duration) (Stage, string) {
	st := Stage{
		Lane:     filepath.Base(filepath.Dir(filepath.Dir(dir))),
		Name:     filepath.Base(dir),
		Path:     dir,
		Format:   "summary",
		Modified: newestWrite(dir),
	}
	pin, pinErr := os.ReadFile(filepath.Join(dir, "pin"))
	summary, sumErr := os.ReadFile(filepath.Join(dir, "summary"))
	if pinErr != nil && sumErr != nil {
		return st, "no summary or pin file"
	}
	if pinErr == nil {
		f := strings.Fields(string(pin))
		if len(f) == 0 || !shaRE.MatchString(f[0]) {
			return st, "pin does not start with a commit hash"
		}
		st.SHA = f[0]
	}
	fresh := now.Sub(st.Modified) < running
	if sumErr != nil || len(bytes.TrimSpace(summary)) == 0 {
		if fresh {
			st.Result = resultRunning
		} else {
			st.Result, st.Detail = resultStale, "pin without summary"
		}
		return st, ""
	}

	var pause, moved string
	var passed, failed []string
	complete := false
	for _, line := range lines(summary) {
		switch {
		case strings.HasPrefix(line, "PAUSE"):
			pause = line
		case strings.Contains(line, "HEAD MOVED"):
			moved = line
		}
		if m := resultLineRE.FindStringSubmatch(line); m != nil {
			if m[1] == "PASS" {
				passed = append(passed, m[2])
			} else {
				failed = append(failed, m[2])
			}
		}
		if completeRE.MatchString(line) {
			complete = true
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "df-end")); err == nil {
		complete = true
	}
	switch {
	case pause != "":
		st.Result, st.Detail = resultPaused, pause
	case moved != "":
		st.Result, st.Detail = resultFail, moved
	case len(failed) > 0:
		st.Result, st.Detail = resultFail, "failed: "+strings.Join(failed, " ")
	case len(passed) == 0:
		return st, "summary has no PASS, FAIL or PAUSE lines"
	case complete:
		st.Result, st.Detail = resultPass, strconv.Itoa(len(passed))+" passed"
	case fresh:
		st.Result, st.Detail = resultRunning, strconv.Itoa(len(passed))+" passed so far"
	default:
		st.Result, st.Detail = resultPartial, strconv.Itoa(len(passed))+" passed, no completion line"
	}
	return st, ""
}

// readPercommit reads a per-commit replay log such as percommit-l.out:
//
//	c7 <sha> <subject> (src <sha>) free=43G
//	c7 race examples rc=1 pass=0 fail=1 skip=0 pkgfail=1;
//	PAUSE before c8: 13 GiB free
//	back at <sha> free=49G
//	exit=0
//
// The result comes from the per-step rc= lines, not the exit= trailer: the
// script exits 0 after a step fails.
func readPercommit(file string, now time.Time, running time.Duration) (Stage, string) {
	st := Stage{
		Lane:   filepath.Base(filepath.Dir(file)),
		Name:   filepath.Base(file),
		Path:   file,
		Format: "percommit",
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return st, err.Error()
	}
	if fi, err := os.Stat(file); err == nil {
		st.Modified = fi.ModTime()
	}
	var commits int
	var failed []string
	var pause, exit, back string
	for _, line := range lines(data) {
		if m := pcCommitRE.FindStringSubmatch(line); m != nil {
			commits++
			st.SHA = m[2]
			pause = "" // a later commit means the replay resumed
			continue
		}
		if m := pcStepRE.FindStringSubmatch(line); m != nil {
			if m[2] != "0" {
				failed = append(failed, m[1])
			}
			continue
		}
		if m := pcBackRE.FindStringSubmatch(line); m != nil {
			back = m[1]
			continue
		}
		if m := pcExitRE.FindStringSubmatch(line); m != nil {
			exit = m[1]
			continue
		}
		if strings.HasPrefix(line, "PAUSE") {
			pause = line
		}
	}
	if commits == 0 {
		return st, "no \"cN <sha>\" commit lines"
	}
	if back != "" {
		st.SHA = back
	}
	switch {
	case pause != "":
		st.Result, st.Detail = resultPaused, pause
		if len(failed) > 0 {
			st.Detail += "; failed: " + strings.Join(failed, ", ")
		}
	case len(failed) > 0:
		st.Result, st.Detail = resultFail, "failed: "+strings.Join(failed, ", ")
	case exit != "" && exit != "0":
		st.Result, st.Detail = resultFail, "exit="+exit
	case exit != "":
		st.Result, st.Detail = resultPass, strconv.Itoa(commits)+" commits"
	case now.Sub(st.Modified) < running:
		st.Result, st.Detail = resultRunning, strconv.Itoa(commits)+" commits so far"
	default:
		st.Result, st.Detail = resultPartial, strconv.Itoa(commits)+" commits, no exit line"
	}
	return st, ""
}

// newestWrite returns the latest modification time of dir and its entries.
func newestWrite(dir string) time.Time {
	var t time.Time
	if fi, err := os.Stat(dir); err == nil {
		t = fi.ModTime()
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if fi, err := e.Info(); err == nil && fi.ModTime().After(t) {
			t = fi.ModTime()
		}
	}
	return t
}

func lines(data []byte) []string {
	var out []string
	s := bufio.NewScanner(bytes.NewReader(data))
	s.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	for s.Scan() {
		out = append(out, s.Text())
	}
	return out
}
