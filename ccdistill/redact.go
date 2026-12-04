package ccdistill

import (
	"os"
	"strconv"

	"github.com/tmc/cc/ccredact"
)

// Redact scrubs secrets from a sample's text, tool calls and results, and
// metadata. It returns the number of substitutions. It uses the [ccredact.Builtin]
// rules and rewrites the user's home to "~". Tool IDs that contain secrets
// receive distinct local names so results still refer to the correct call.
func Redact(s *Sample) int {
	if s == nil {
		return 0
	}
	home, _ := os.UserHomeDir()
	x := ccredact.Redactor{Home: home}
	n := 0
	text := func(s string) string {
		out, c := x.String(s)
		n += c.Total()
		return out
	}
	var ids []*string
	for i := range s.Turns {
		t := &s.Turns[i]
		t.Role = text(t.Role)
		for j := range t.Blocks {
			b := &t.Blocks[j]
			b.Text = text(b.Text)
			if u := b.ToolUse; u != nil {
				ids = append(ids, &u.ID)
				u.Name = text(u.Name)
				if len(u.Input) != 0 {
					raw, c := x.JSON(u.Input)
					u.Input = raw
					n += c.Total()
				}
			}
			if r := b.ToolRes; r != nil {
				ids = append(ids, &r.ToolUseID)
				r.Content = text(r.Content)
			}
		}
	}
	redactToolIDs(ids, text)
	m := &s.Meta
	m.SessionID = text(m.SessionID)
	m.Source = text(m.Source)
	m.Harness = text(m.Harness)
	m.Model = text(m.Model)
	m.CWD = text(m.CWD)
	m.GitBranch = text(m.GitBranch)
	m.FirstPrompt = text(m.FirstPrompt)
	return n
}

func redactToolIDs(ids []*string, text func(string) string) {
	// Reserve the original names, including IDs seen only on a result.
	names := make(map[string]string)
	for _, p := range ids {
		names[*p] = *p
	}
	next := 1
	for _, p := range ids {
		id := *p
		if text(id) == id {
			continue
		}
		if names[id] == id {
			for {
				name := "redacted-tool-" + strconv.Itoa(next)
				next++
				if _, used := names[name]; !used {
					names[id] = name
					break
				}
			}
		}
		*p = names[id]
	}
}
