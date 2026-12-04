package store

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"github.com/tmc/cc/cass"
	"github.com/tmc/cc/ccfriction"
	"github.com/tmc/cc/ccredact"
)

// prepareIndexBatch runs after collection and repository attribution, before
// either backend builds its search document or writes any derived rows.
func prepareIndexBatch(r *ccredact.Redactor, sessions []cass.Session) []cass.Session {
	out := make([]cass.Session, len(sessions))
	for i, sess := range sessions {
		out[i] = redactSession(r, sess)
	}
	return out
}

// redactSession returns the session to persist. Collectors and their callers
// may reuse the original. Keep the identifiers used to join records intact.
func redactSession(r *ccredact.Redactor, s cass.Session) cass.Session {
	s.SourcePath = storedSourcePath(r, s.SourcePath)
	if r == nil {
		return s
	}

	redactStrings(r, &s.Title, &s.Workspace, &s.GitCommonDir, &s.Branch, &s.TeamName, &s.AgentName)
	redactStrings(r, &s.Stats.Sparkline)
	s.Stats.ToolBreakdown = redactCounts(r, s.Stats.ToolBreakdown)
	s.Messages = copyEdit(s.Messages, func(m *cass.Message) {
		redactStrings(r, &m.Role, &m.Content)
		m.Snippets = copyEdit(m.Snippets, func(sn *cass.Snippet) {
			redactStrings(r, &sn.FilePath, &sn.Content, &sn.Language)
		})
	})
	s.Goals = copyEdit(s.Goals, func(g *cass.Goal) {
		redactStrings(r, &g.Objective, &g.Status, &g.EffectiveStatus, &g.CompletionBudgetReport)
		g.CompletionGates = copyEdit(g.CompletionGates, func(gate *cass.GoalGate) {
			redactStrings(r, &gate.Name, &gate.Status, &gate.Source, &gate.Evidence)
		})
	})
	s.Decisions = copyEdit(s.Decisions, func(d *cass.Decision) {
		d.Sidechain = storedSourcePath(r, d.Sidechain)
		if d.Kind == "question" && d.Answer != "" {
			// AskUserQuestion keys its answers by prompt. Preserve the
			// JSON field rules for prompts such as "password" before the
			// relational index separates the prompt and answer.
			raw, _ := json.Marshal(map[string]string{d.Text: d.Answer})
			clean, _ := r.JSON(raw)
			var answer map[string]string
			json.Unmarshal(clean, &answer)
			d.Answer = answer[d.Text]
		}
		redactStrings(r, &d.EntryUUID, &d.Kind, &d.Text, &d.Answer, &d.Notes, &d.Author)
		d.Options = copyEdit(d.Options, func(o *cass.DecisionOption) {
			redactStrings(r, &o.Label, &o.Description)
		})
	})
	s.Skills = copyEdit(s.Skills, func(sk *cass.SkillUse) {
		redactStrings(r, &sk.Name, &sk.Path, &sk.Source, &sk.Kind)
		sk.Evidence = copyEdit(sk.Evidence, func(text *string) { redactStrings(r, text) })
	})
	s.Artifacts = copyEdit(s.Artifacts, func(a *cass.Artifact) {
		redactStrings(r, &a.Kind, &a.URL, &a.ID, &a.Path, &a.Title, &a.Source)
	})
	s.Workflows = copyEdit(s.Workflows, func(w *cass.WorkflowRun) {
		redactStrings(r, &w.Name, &w.Description, &w.Status, &w.Summary, &w.Model, &w.Args, &w.Result)
		w.ScriptPath = storedSourcePath(r, w.ScriptPath)
		w.TranscriptDir = storedSourcePath(r, w.TranscriptDir)
		w.SourcePath = storedSourcePath(r, w.SourcePath)
		w.Phases = copyEdit(w.Phases, func(p *cass.WorkflowPhase) {
			redactStrings(r, &p.Title, &p.Detail)
		})
		w.Agents = copyEdit(w.Agents, func(a *cass.WorkflowAgent) {
			a.SourcePath = storedSourcePath(r, a.SourcePath)
			redactStrings(r, &a.Label, &a.Phase, &a.AgentType, &a.Title,
				&a.Status, &a.Model, &a.Isolation, &a.WorktreePath, &a.PromptPreview,
				&a.ResultPreview, &a.LastToolName, &a.LastToolSummary, &a.Result)
		})
		w.Logs = copyEdit(w.Logs, func(text *string) { redactStrings(r, text) })
	})
	s.Subagents = copyEdit(s.Subagents, func(a *cass.SubagentRun) {
		redactStrings(r, &a.Workspace, &a.GitCommonDir, &a.AgentType, &a.Description, &a.Model,
			&a.Status, &a.WorktreePath, &a.WorktreeBranch)
		a.OutputFile = storedSourcePath(r, a.OutputFile)
		a.SourcePath = storedSourcePath(r, a.SourcePath)
		a.MetaPath = storedSourcePath(r, a.MetaPath)
	})
	s.Usage = copyEdit(s.Usage, func(u *cass.UsageEvent) {
		redactStrings(r, &u.Model, &u.Vendor, &u.CWD, &u.GitCommonDir, &u.Attribution)
	})
	s.Friction = copyEdit(s.Friction, func(e *ccfriction.Event) {
		redactStrings(r, &e.Kind, &e.Tool, &e.Source, &e.Trigger)
	})

	// Of the metadata the store reads, claude_session and iterm_session
	// are join keys. Links carry excerpts from inter-session messages.
	if links, ok := s.Metadata["session_links"].([]cass.SessionLink); ok {
		s.Metadata = maps.Clone(s.Metadata)
		s.Metadata["session_links"] = copyEdit(links, func(l *cass.SessionLink) {
			redactStrings(r, &l.SourceSession, &l.TargetSession, &l.Kind, &l.Action, &l.EdgeType, &l.Text, &l.TeamName)
		})
	}
	return s
}

func copyEdit[T any](items []T, edit func(*T)) []T {
	items = slices.Clone(items)
	for i := range items {
		edit(&items[i])
	}
	return items
}

// redactCounts preserves totals when two tool names redact to the same name.
func redactCounts(r *ccredact.Redactor, counts map[string]int) map[string]int {
	if r == nil || counts == nil {
		return counts
	}
	out := make(map[string]int, len(counts))
	for name, n := range counts {
		redactStrings(r, &name)
		out[name] += n
	}
	return out
}

func redactStrings(r *ccredact.Redactor, fields ...*string) {
	if r == nil {
		return
	}
	for _, field := range fields {
		if *field != "" {
			*field = redactJSONText(r, *field)
		}
	}
}

// redactJSONText also recognizes a JSON value embedded as a complete field,
// for example a workflow result. Keep its formatting when nothing changes.
func redactJSONText(r *ccredact.Redactor, text string) string {
	if r == nil || text == "" {
		return text
	}
	trim := strings.TrimSpace(text)
	if trim == "" || !strings.ContainsRune(`[{"`, rune(trim[0])) || !json.Valid([]byte(trim)) {
		out, _ := r.String(text)
		return out
	}
	redacted, counts := r.JSON([]byte(text))
	if counts.Total() == 0 {
		// A duplicate key may have hidden an earlier secret value from
		// Redactor.JSON's object decoder. Use the decoded result in that case.
		if out, unique := redactJSONKeys(r, text); unique {
			return out
		}
	}
	out, _ := redactJSONKeys(r, string(redacted))
	return out
}

// Redactor.JSON protects values and leaves object keys intact. Workflow results
// can use free-form text as keys, including paths and credentials. unique is
// false if a duplicate key made an earlier value invisible to the redactor.
func redactJSONKeys(r *ccredact.Redactor, text string) (outText string, unique bool) {
	dec := json.NewDecoder(strings.NewReader(text))
	dec.UseNumber()
	var out strings.Builder
	var objects []map[string]bool
	last := 0
	for {
		start := int(dec.InputOffset())
		token, err := dec.Token()
		if err != nil {
			break // EOF: the input is valid JSON.
		}
		switch token {
		case json.Delim('{'):
			objects = append(objects, make(map[string]bool))
		case json.Delim('}'):
			objects = objects[:len(objects)-1]
		}
		key, ok := token.(string)
		end := int(dec.InputOffset())
		if !ok || !strings.HasPrefix(strings.TrimLeft(text[end:], " \r\n\t"), ":") {
			continue
		}
		keys := objects[len(objects)-1]
		if keys[key] {
			return "", false
		}
		keys[key] = true
		key, hits := r.String(key)
		if hits.Total() == 0 {
			continue
		}
		// InputOffset before the token precedes any separator and whitespace.
		start += strings.IndexByte(text[start:end], '"')
		out.WriteString(text[last:start])
		quoted, _ := json.Marshal(key)
		out.Write(quoted)
		last = end
	}
	if last == 0 {
		return text, true
	}
	out.WriteString(text[last:])
	return out.String(), true
}
