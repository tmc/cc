package collector

import (
	"cmp"
	"encoding/json"
	"strconv"
	"strings"

	"github.com/tmc/cc"
	"github.com/tmc/cc/cass"
	"github.com/tmc/cc/ccpeer"
	"github.com/tmc/cc/internal/toolresult"
)

// ExtractDecisions returns the questions, plans, and goal gate observations in
// one transcript. Callers set the session ID and repository at index time.
func ExtractDecisions(entries []cc.Entry) []cass.Decision {
	// Each call owns its rows even if results for concurrent calls arrive
	// in reverse order. An ID-less result requires a single outstanding call.
	var batches []decisionBatch
	type chain struct {
		agent string
		side  bool
	}
	pending := make(map[chain]toolresult.Pending[int])
	var gates decisionGates
	for _, e := range entries {
		if strings.HasPrefix(e.Type, "api-request") {
			continue
		}
		if rows := gates.observe(e); len(rows) > 0 {
			batches = append(batches, decisionBatch{rows: rows})
		}
		if e.IsMeta {
			continue
		}
		role := e.Type
		if e.Message != nil {
			role = e.Message.Role
		}
		key := chain{e.AgentID, e.IsSidechain}
		calls := pending[key]
		switch role {
		case "assistant":
			if e.Message == nil {
				continue
			}
			for _, b := range e.Message.ToolUses() {
				if calls == nil {
					calls = make(toolresult.Pending[int])
					pending[key] = calls
				}
				if b.Name != "AskUserQuestion" && b.Name != "ExitPlanMode" {
					// An unrelated call can make an ID-less result ambiguous.
					calls.Add(e, b.ID, -1)
					continue
				}
				calls.Add(e, b.ID, len(batches))
				batches = append(batches, decisionCall(e, b))
			}
		case "user":
			if len(calls) == 0 {
				continue
			}
			var results []cc.ContentBlock
			if e.Message != nil {
				results = e.Message.ToolResults()
			}
			if len(results) == 0 && e.ToolUseResult != nil {
				results = []cc.ContentBlock{{}}
			}
			for _, b := range results {
				i, ok := calls.Take(e, b.ToolUseID)
				if b.ToolUseID == "" && len(results) == 1 {
					i, ok = calls.TakeOnly()
				}
				if !ok || i < 0 {
					continue
				}
				var detail *cc.ToolUseResult
				if len(results) == 1 {
					detail = e.ToolUseResult
				}
				batches[i].result(e, b, detail)
			}
		}
	}
	var rows []cass.Decision
	for _, g := range batches {
		rows = append(rows, g.rows...)
	}
	return rows
}

type decisionBatch struct {
	name string
	rows []cass.Decision
}

func decisionCall(e cc.Entry, b cc.ContentBlock) decisionBatch {
	var input cc.ToolUseResult
	_ = json.Unmarshal(b.Input, &input)
	if b.Name == "ExitPlanMode" {
		d := cass.Decision{Kind: "plan", Text: stringValue(input.Plan), Time: e.Timestamp, EntryUUID: e.UUID}
		return decisionBatch{b.Name, []cass.Decision{d}}
	}
	// Input records the prompt. A choice requires the user's result.
	rows := applyQuestions(nil, &cc.ToolUseResult{Questions: input.Questions}, e)
	return decisionBatch{b.Name, rows}
}

func (g *decisionBatch) result(e cc.Entry, b cc.ContentBlock, detail *cc.ToolUseResult) {
	if detail == nil {
		// Some producers put the structured output in the block itself.
		var r cc.ToolUseResult
		raw := b.ContentRaw
		if len(raw) == 0 {
			raw = json.RawMessage(strings.TrimSpace(b.Content))
		}
		if len(raw) > 0 && raw[0] == '{' {
			_ = json.Unmarshal(raw, &r)
		}
		detail = &r
	}
	if g.name == "ExitPlanMode" {
		applyPlan(&g.rows[0], e, b, detail)
		return
	}
	if b.IsError || detail.Error != "" {
		return
	}
	r := *detail
	if len(r.Answers) == 0 {
		r.Answers = printedAnswers(b.Content)
	}
	g.rows = applyQuestions(g.rows, &r, e)
}

func applyQuestions(rows []cass.Decision, r *cc.ToolUseResult, e cc.Entry) []cass.Decision {
	// The input and result can each carry the question list. Prefer the
	// presented options from the result when it supplies them.
	for _, q := range r.Questions {
		if q.Question == "" {
			continue
		}
		i := 0
		for i < len(rows) && rows[i].Text != q.Question {
			i++
		}
		if i == len(rows) {
			rows = append(rows, cass.Decision{Kind: "question", Text: q.Question, Time: e.Timestamp, EntryUUID: e.UUID})
		}
		if len(q.Options) > 0 {
			var opts []cass.DecisionOption
			if json.Unmarshal(q.Options, &opts) == nil {
				rows[i].Options = opts
			}
		}
	}
	var annotations map[string]struct {
		Notes string `json:"notes"`
	}
	_ = json.Unmarshal(r.Annotations, &annotations)
	reply := stringValue(r.Response)
	for i := range rows {
		d := &rows[i]
		answer, notes := r.Answers[d.Text], annotations[d.Text].Notes
		if len(rows) == 1 {
			answer = cmp.Or(answer, reply)
		} else if reply != "" {
			// A free-form reply to a batch has no per-question key.
			notes = strings.TrimSpace(notes + "\nDialog response: " + reply)
		}
		if answer != "" || notes != "" {
			d.EntryUUID, d.Time = e.UUID, e.Timestamp
			d.Answer = cmp.Or(answer, d.Answer)
			d.Notes = cmp.Or(notes, d.Notes)
			d.Author = "user"
			if r.AFKTimeoutMs != nil {
				d.Author = "harness"
			} else if env, err := ccpeer.ParseEnvelope(d.Answer); err == nil {
				d.Author = "peer:" + cmp.Or(env.FromName, env.FromSession, env.From, "unknown")
				d.Answer = env.Body
			}
		}
	}
	return rows
}

func applyPlan(d *cass.Decision, e cc.Entry, b cc.ContentBlock, r *cc.ToolUseResult) {
	content := cmp.Or(b.Content, r.Text)
	d.Text = cmp.Or(stringValue(r.Plan), d.Text)
	if r.AwaitingLeaderApproval {
		return
	}
	// A generic tool error or a successful result lacking a verdict does
	// not record the user's choice. Only the harness's approval and denial
	// markers resolve the plan.
	switch {
	case b.Status == "denied" || r.Text == "User rejected tool use" ||
		b.IsError && (content == "User rejected tool use" ||
			strings.HasPrefix(content, "The tool use was rejected") ||
			strings.HasPrefix(content, "The user doesn't want to proceed with this tool use")):
		d.Answer, d.Notes = "rejected", content
	case !b.IsError && r.Error == "" && (content == "User has approved your plan" ||
		strings.HasPrefix(content, "User has approved your plan.") || b.Status == "approved"):
		d.Answer = "accepted"
	default:
		return
	}
	d.Author, d.Time, d.EntryUUID = "user", e.Timestamp, e.UUID
}

func stringValue(raw json.RawMessage) string {
	var s string
	_ = json.Unmarshal(raw, &s)
	return s
}

// printedAnswers recognizes the rendered Claude result when the structured
// copy was omitted. Consume the whole list so stray quotes in prose cannot
// be mistaken for a second answer.
func printedAnswers(text string) map[string]string {
	s, ok := strings.CutPrefix(text, "User has answered your questions: ")
	if !ok {
		return nil
	}
	s = strings.TrimSuffix(s, ". You can now continue with the user's answers in mind.")
	answers := make(map[string]string)
	for {
		question, err := strconv.QuotedPrefix(s)
		if err != nil || question[0] != '"' {
			return nil
		}
		s, ok = strings.CutPrefix(s[len(question):], "=")
		if !ok {
			return nil
		}
		answer, err := strconv.QuotedPrefix(s)
		if err != nil || answer[0] != '"' {
			return nil
		}
		q, _ := strconv.Unquote(question)
		answers[q], _ = strconv.Unquote(answer)
		s = s[len(answer):]
		if s == "" {
			return answers
		}
		s, ok = strings.CutPrefix(s, ", ")
		if !ok {
			return nil
		}
	}
}
