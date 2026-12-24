package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/tmc/cc"
	"github.com/tmc/cc/ccpaths"
)

type selection struct {
	harness, dir string
	ids          []string
	list, pick   bool
	n            int
}

func (s selection) matches(agent, cwd string) bool {
	return (s.harness == "" || s.harness == strings.TrimSuffix(agent, "-code")) &&
		(s.dir == "" || sameDir(s.dir, cwd))
}

type candidate struct {
	path           string
	modified       time.Time
	id, agent, cwd string
}

// Only inspect headers as far down the recent list as needed. Never display
// conversation text in the picker.
func (c *candidate) header(ctx context.Context) error {
	f, err := os.Open(c.path)
	if err != nil {
		return err
	}
	defer f.Close()
	r := cc.NewReader(ctx, f)
	c.agent = "claude-code"
	for r.Next() {
		e := r.Entry()
		if e.Inherited {
			continue
		}
		if e.Source == "codex" || e.Subtype == "session_meta" {
			c.agent = "codex"
		}
		if e.SessionID != "" {
			c.id = e.SessionID
		}
		if e.CWD != "" {
			c.cwd = e.CWD
		}
		if c.id != "" && (c.cwd != "" || e.Message != nil) {
			break
		}
	}
	return r.Err()
}

func (s selection) choose(ctx context.Context, roots []string) ([]string, error) {
	if len(s.ids) > 1 {
		for _, id := range s.ids {
			if id == "latest" {
				return nil, errors.New("use -session latest by itself")
			}
		}
	}
	var files []candidate
	seen := make(map[string]bool)
	for _, root := range roots {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if !d.Type().IsRegular() || filepath.Ext(path) != ".jsonl" || seen[path] {
				return nil
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			seen[path] = true
			files = append(files, candidate{path: path, modified: info.ModTime()})
			return nil
		})
		if err != nil {
			return nil, err
		}
	}
	sort.SliceStable(files, func(i, j int) bool { return files[i].modified.After(files[j].modified) })
	var rows []candidate
	for _, c := range files {
		if err := c.header(ctx); errors.Is(err, fs.ErrNotExist) {
			continue
		} else if err != nil {
			return nil, err
		}
		if c.id == "" || !s.matches(c.agent, c.cwd) {
			continue
		}
		if len(s.ids) == 1 && s.ids[0] == "latest" {
			return []string{c.path}, nil
		}
		rows = append(rows, c)
		if len(s.ids) == 0 && len(rows) == s.n {
			break
		}
	}
	if len(s.ids) > 0 {
		var paths []string
		for _, prefix := range s.ids {
			var path string
			for _, c := range rows {
				if !strings.HasPrefix(c.id, prefix) {
					continue
				}
				if path != "" {
					return nil, fmt.Errorf("ambiguous session %q, use -pick or name a file", prefix)
				}
				path = c.path
			}
			if path == "" {
				return nil, fmt.Errorf("no session matches %q", prefix)
			}
			paths = append(paths, path)
		}
		return paths, nil
	}
	var out io.Writer = os.Stdout
	if s.pick {
		out = os.Stderr
	}
	for i, c := range rows {
		fmt.Fprintf(out, "%2d  %s  %-11s  %-36s  %s\n", i+1, c.modified.Local().Format("2006-01-02 15:04"), c.agent, printable(c.id), printable(ccpaths.ShortPath(c.cwd)))
	}
	if s.list {
		return nil, nil
	}
	if len(rows) == 0 {
		return nil, errors.New("no matching sessions")
	}
	fmt.Fprint(out, "Follow session numbers (comma separated) > ")
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && len(line) == 0 {
		return nil, err
	}
	var paths []string
	for _, item := range strings.Split(line, ",") {
		n, err := strconv.Atoi(strings.TrimSpace(item))
		if err != nil || n < 1 || n > len(rows) {
			return nil, fmt.Errorf("expected session number from 1 to %d", len(rows))
		}
		paths = append(paths, rows[n-1].path)
	}
	return paths, nil
}

// Keep a transcript field from adding terminal escapes or extra menu rows.
func printable(s string) string {
	return strings.Map(func(r rune) rune {
		if !strconv.IsPrint(r) {
			return '?'
		}
		return r
	}, s)
}
