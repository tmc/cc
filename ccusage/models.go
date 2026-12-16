package ccusage

import (
	"time"

	"github.com/tmc/cc"
)

// A ModelRun covers consecutive responses by one model in one transcript.
// Requests counts metered requests. Messages counts assistant entries,
// including entries without usage. A checkpoint or unattached counter has
// no assistant message and may have no known model.
type ModelRun struct {
	Model           string    `json:"model"`
	FirstTime       time.Time `json:"first_time,omitzero"`
	LastTime        time.Time `json:"last_time,omitzero"`
	FirstStep       *int      `json:"first_step,omitempty"`
	LastStep        *int      `json:"last_step,omitempty"`
	Messages        int       `json:"messages"`
	Requests        int       `json:"requests"`
	Input           int       `json:"input_tokens"`
	CacheRead       int       `json:"cache_read_tokens"`
	CacheCreate     int       `json:"cache_create_tokens"`
	Output          int       `json:"output_tokens"`
	TotalTokens     int       `json:"total_tokens"`
	OutputEstimated bool      `json:"output_estimated,omitempty"`
	Aggregate       bool      `json:"aggregate,omitempty"` // stream total without per-request counters
}

// ModelRuns groups responses in file order, including returns to a
// previous model. Announcements and roster settings never start a run.
// Counts follow [FromEntries]. Gemini CLI and Codex exec streams report totals
// only. Those runs set Aggregate and leave Requests at zero. Pass one
// conversation at a time.
func ModelRuns(agent string, entries []cc.Entry) []ModelRun {
	var runs []ModelRun
	recs, first := requests(agent, entries)
	for i, e := range entries {
		if e.Inherited {
			continue
		}
		metered := len(first) > 0 && first[0] == i
		aggregate := e.UsageTotal != nil && (e.Source == "gemini" && e.Subtype == "gemini_result" ||
			e.Source == "codex" && e.Subtype == "turn.completed")
		m := e.Message
		var model string
		switch {
		case m != nil && m.Role == "assistant" && e.Type != "api-request-blob" &&
			!e.IsVirtual && !e.IsCompactSummary && m.Model != syntheticModel:
			if e.IsAPIErrorMessage && !metered {
				continue
			}
			model = m.Model
		case metered:
			model = recs[0].Model
		case aggregate:
			model = e.TurnModel
		default:
			continue
		}
		var step *int
		if e.Antigravity != nil {
			step = &e.Antigravity.StepIndex
		}
		if len(runs) == 0 || runs[len(runs)-1].Model != model {
			runs = append(runs, ModelRun{Model: model, FirstTime: e.Timestamp, FirstStep: step})
		}
		run := &runs[len(runs)-1]
		run.LastTime, run.LastStep = e.Timestamp, step
		if m != nil && m.Role == "assistant" && !e.IsAPIErrorMessage {
			run.Messages++
		}
		if aggregate {
			u := e.UsageTotal
			run.Aggregate = true
			run.Input += max(0, u.InputTokens-u.CacheReadInputTokens-u.CacheCreationInputTokens)
			run.CacheRead += u.CacheReadInputTokens
			run.CacheCreate += u.CacheCreationInputTokens
			run.Output += u.OutputTokens
			run.TotalTokens += u.InputTokens + u.OutputTokens
		}
		if metered {
			r := recs[0]
			run.Requests++
			run.Input += r.Input
			run.CacheRead += r.CacheRead
			run.CacheCreate += r.CacheCreate
			run.Output += r.Output
			run.TotalTokens += r.Total()
			run.OutputEstimated = run.OutputEstimated || r.OutputEstimated
			recs, first = recs[1:], first[1:]
		}
	}
	return runs
}
