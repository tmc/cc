package collector

import (
	"github.com/tmc/cc/cass"
	"github.com/tmc/cc/ccusage"
)

type seshiLLMCall struct {
	ID        string
	Model     string
	RequestID string `json:"request_id"`
	StartedAt string `json:"started_at"`
	EndedAt   string `json:"ended_at"`
	Usage     struct {
		Input       *int `json:"input_tokens"`
		Output      *int `json:"output_tokens"`
		CacheRead   int  `json:"cache_read_input_tokens"`
		CacheCreate int  `json:"cache_creation_input_tokens"`
	}
}

// Seshi preserves each adapter's token convention. Claude Code reports
// cache tokens separately. Codex includes them in its prompt count.
func addSeshiUsage(s *cass.Session, format string, calls []seshiLLMCall) {
	if format != "claude-code" && format != "codex" {
		return
	}
	for _, call := range calls {
		u := call.Usage
		if call.ID == "" || u.Input == nil || u.Output == nil {
			continue
		}
		input := *u.Input
		if input < 0 || *u.Output < 0 || u.CacheRead < 0 || u.CacheCreate < 0 {
			continue
		}
		if format == "codex" {
			input -= u.CacheRead
			if input < u.CacheCreate {
				continue
			}
			input -= u.CacheCreate
		}
		t := seshiTime(call.StartedAt)
		if t.IsZero() {
			t = seshiTime(call.EndedAt)
		}
		s.Usage = append(s.Usage, cass.UsageEvent{Record: ccusage.Record{
			SessionID: s.ID, Agent: s.Agent, RequestID: call.RequestID,
			Model: call.Model, Vendor: ccusage.Vendor(call.Model),
			Time: t.UTC(), CWD: s.Workspace,
			Input: input, Output: *u.Output, CacheRead: u.CacheRead, CacheCreate: u.CacheCreate,
		}})
		s.Stats.InputTokens += input
		s.Stats.OutputTokensSnapshot += *u.Output
		s.Stats.CacheReads += u.CacheRead
		s.Stats.CacheCreationInputTokens += u.CacheCreate
	}
}
