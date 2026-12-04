package collector

import (
	"github.com/tmc/cc/cass"
	"github.com/tmc/cc/ccstore"
	"github.com/tmc/cc/ccusage"
)

// Seshi preserves each adapter's token convention. Claude Code reports
// cache tokens separately. Codex includes them in its prompt count.
func addSeshiUsage(s *cass.Session, format string, calls []ccstore.LLMCall) {
	if format != "claude-code" && format != "codex" {
		return
	}
	for _, call := range calls {
		u := call.Usage
		if call.ID == "" || u == nil || u.InputTokens == nil || u.OutputTokens == nil {
			continue
		}
		input := *u.InputTokens
		cacheRead := seshiValue(u.CacheReadInputTokens)
		cacheCreate := seshiValue(u.CacheCreationInputTokens)
		if input < 0 || *u.OutputTokens < 0 || cacheRead < 0 || cacheCreate < 0 {
			continue
		}
		if format == "codex" {
			input -= cacheRead
			if input < cacheCreate {
				continue
			}
			input -= cacheCreate
		}
		t := seshiTime(seshiValue(call.StartedAt))
		if t.IsZero() {
			t = seshiTime(seshiValue(call.EndedAt))
		}
		model := seshiValue(call.Model)
		s.Usage = append(s.Usage, cass.UsageEvent{Record: ccusage.Record{
			SessionID: s.ID, Agent: s.Agent, RequestID: seshiValue(call.RequestID),
			Model: model, Vendor: ccusage.Vendor(model),
			Time: t.UTC(), CWD: s.Workspace,
			Input: input, Output: *u.OutputTokens, CacheRead: cacheRead, CacheCreate: cacheCreate,
		}})
		s.Stats.InputTokens += input
		s.Stats.OutputTokensSnapshot += *u.OutputTokens
		s.Stats.CacheReads += cacheRead
		s.Stats.CacheCreationInputTokens += cacheCreate
	}
}
