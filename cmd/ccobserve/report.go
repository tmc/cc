package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

//go:embed report.html
var reportPage string

var page = template.Must(template.New("session").Funcs(template.FuncMap{
	"clock": func(t time.Time) string {
		if t.IsZero() {
			return "—"
		}
		return t.Local().Format("15:04:05")
	},
	"date": func(t time.Time) string {
		if t.IsZero() {
			return ""
		}
		return t.Local().Format("2 Jan 2006 · MST")
	},
	"output": func(text string) string {
		var parts []struct{ Text string }
		if !strings.HasPrefix(text, "[") || json.Unmarshal([]byte(text), &parts) != nil || len(parts) == 0 {
			return text
		}
		var out []string
		for _, p := range parts {
			if p.Text == "" {
				return text
			}
			var cmd struct {
				Output   string
				ExitCode *int `json:"exit_code"`
			}
			if json.Unmarshal([]byte(p.Text), &cmd) == nil && cmd.ExitCode != nil {
				p.Text = fmt.Sprintf("Exit %d\n%s", *cmd.ExitCode, cmd.Output)
			}
			out = append(out, p.Text)
		}
		return strings.Join(out, "\n")
	},
	"input": func(raw json.RawMessage) string {
		var v struct {
			Input   string
			Command string
		}
		if json.Unmarshal(raw, &v) == nil {
			if v.Input != "" {
				return v.Input
			}
			if v.Command != "" {
				return v.Command
			}
		}
		return string(raw)
	},
}).Parse(reportPage))

type history struct {
	Start                   event
	Turns                   []*turn
	Count, Calls, Snapshots int
	Repo                    string
}

type turn struct {
	N              int
	First, Stop    event
	Tools          []event
	OID, Base      string
	Files          []patch
	Added, Deleted int
}

func (h *history) add(e event) {
	if h.Count == 0 {
		h.Start = e
	}
	h.Count++
	if e.Event == "SessionStart" {
		return
	}
	if len(h.Turns) == 0 || e.Event == "UserPromptSubmit" || h.Turns[len(h.Turns)-1].Stop.Event != "" {
		h.Turns = append(h.Turns, &turn{N: len(h.Turns) + 1, First: e})
	}
	t := h.Turns[len(h.Turns)-1]
	switch e.Event {
	case "Stop":
		t.Stop = e
	case "PostToolUse", "PostToolUseFailure":
		t.Tools = append(t.Tools, e)
		h.Calls++
	}
}

func render(ctx context.Context, path, repo, dst string, sel selection) error {
	var h history
	var mixed bool
	w := watcher{emit: func(e event) {
		if !sel.matches(e.Agent, e.CWD) {
			return
		}
		if h.Count > 0 && h.Start.Session != e.Session {
			mixed = true
		}
		h.add(e)
	}}
	if err := w.scan(ctx, []string{path}, false); err != nil {
		return err
	}
	if mixed || len(h.Turns) == 0 {
		return errors.New("expected one session with recorded turns")
	}
	if repo != "" {
		abs, err := filepath.Abs(repo)
		if err != nil {
			return err
		}
		h.Repo = filepath.Base(abs)
		if err := h.checkpoints(ctx, repo); err != nil {
			return err
		}
	}
	if dst == "-" {
		return page.Execute(os.Stdout, h)
	}
	f, err := os.OpenFile(dst, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	err = page.Execute(f, h)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		os.Remove(dst)
	}
	return err
}

func gitOutput(ctx context.Context, dir string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	out, err := cmd.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return nil, fmt.Errorf("git %s: %w: %s", args[0], err, bytes.TrimSpace(exit.Stderr))
		}
		return nil, err
	}
	return out, nil
}

// Use the noted checkpoint commits, never the current worktree or @latest.
// A Stop can have more than one checkpoint if two observers were running.
func (h *history) checkpoints(ctx context.Context, repo string) error {
	notes := os.Getenv("GIT_CHECKPOINT_NOTES_REF")
	if notes == "" {
		ref, err := gitOutput(ctx, repo, "config", "--default", "refs/notes/checkpoints", "--get", "checkpoint.notesRef")
		if err != nil {
			return err
		}
		notes = strings.TrimSpace(string(ref))
	}
	raw, err := gitOutput(ctx, repo, "log", "--no-walk", "--no-show-signature", "--format=%H%x00%N%x00", "--notes="+notes, "--glob=refs/checkpoints/*")
	if err != nil {
		return err
	}
	if err := h.matchNotes(raw); err != nil {
		return err
	}
	prev := ""
	for _, t := range h.Turns {
		if t.OID == "" {
			continue
		}
		from := t.OID + ":index"
		t.Base = "Captured index"
		if prev != "" {
			from = prev + ":workspace"
			t.Base = prev[:10]
		}
		diff, err := gitOutput(ctx, repo, "diff", "--no-ext-diff", "--no-textconv", "--no-color", "--no-renames", "--src-prefix=a/", "--dst-prefix=b/", from, t.OID+":workspace", "--")
		if err != nil {
			return err
		}
		t.Files = patches(string(diff))
		for _, p := range t.Files {
			t.Added += p.Added
			t.Deleted += p.Deleted
		}
		prev = t.OID
		h.Snapshots++
	}
	return nil
}

type patch struct {
	Name           string
	Added, Deleted int
	Lines          []line
}
type line struct {
	Old, New   int
	Kind, Text string
}

// Preserve hunk headers, binary markers and mode changes. Only count
// +/- lines inside a hunk, where even +++ can be source code.
func patches(diff string) []patch {
	var files []patch
	var p *patch
	var old, newLine int
	inHunk := false
	for text := range strings.SplitSeq(strings.TrimSuffix(diff, "\n"), "\n") {
		if strings.HasPrefix(text, "diff --git ") {
			files = append(files, patch{Name: strings.TrimPrefix(text, "diff --git ")})
			p = &files[len(files)-1]
			inHunk = false
			continue
		}
		if p == nil {
			continue
		}
		l := line{Kind: "meta", Text: text}
		switch {
		case strings.HasPrefix(text, "@@ "):
			f := strings.Fields(text)
			if len(f) >= 3 {
				fmt.Sscanf(f[1], "-%d", &old)
				fmt.Sscanf(f[2], "+%d", &newLine)
			}
			inHunk = true
		case !inHunk:
			if strings.HasPrefix(text, "--- a/") {
				p.Name = strings.TrimPrefix(text, "--- a/")
				continue
			}
			if strings.HasPrefix(text, "+++ b/") {
				p.Name = strings.TrimPrefix(text, "+++ b/")
				continue
			}
			if strings.HasPrefix(text, "index ") || text == "--- /dev/null" || text == "+++ /dev/null" {
				continue
			}
		case strings.HasPrefix(text, "+"):
			l.New, l.Kind = newLine, "add"
			newLine++
			p.Added++
		case strings.HasPrefix(text, "-"):
			l.Old, l.Kind = old, "del"
			old++
			p.Deleted++
		case strings.HasPrefix(text, " "):
			l.Old, l.New, l.Kind = old, newLine, "context"
			old++
			newLine++
		}
		p.Lines = append(p.Lines, l)
	}
	return files
}

// matchNotes joins each note to its exact transcript position.
func (h *history) matchNotes(raw []byte) error {
	byEnd := make(map[int64]*turn)
	for _, t := range h.Turns {
		if t.Stop.Event != "" {
			byEnd[t.Stop.Offset] = t
		}
	}
	fields := bytes.Split(raw, []byte{0})
	for len(fields) >= 2 {
		oid := string(bytes.TrimSpace(fields[0]))
		var note struct{ OID, Description string }
		var pos position
		data := fields[1]
		fields = fields[2:]
		if json.Unmarshal(data, &note) != nil || note.OID != oid || json.Unmarshal([]byte(note.Description), &pos) != nil {
			continue
		}
		t := byEnd[pos.Offset]
		if t == nil || !pos.Time.Equal(t.Stop.Time) {
			continue
		}
		pos.Time = t.Stop.Time
		if pos != t.Stop.position {
			continue
		}
		if t.OID != "" && t.OID != oid {
			return fmt.Errorf("multiple checkpoints for offset %d", pos.Offset)
		}
		t.OID = oid
	}
	return nil
}
