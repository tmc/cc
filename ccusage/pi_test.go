package ccusage_test

import (
	"strings"
	"testing"

	"github.com/tmc/cc"
	"github.com/tmc/cc/ccusage"
)

// The seven usage records here have the shape emitted by SessionManager
// in pi-coding-agent 1.10. AgentSession.getSessionStats counts all seven,
// even the ones on a branch that the user subsequently left.
func TestPiSessionUsage(t *testing.T) {
	const session = `{"type":"session","version":3,"id":"pi-tree"}
{"type":"model_change","id":"a","modelId":"alpha"}
{"type":"message","id":"b","parentId":"a","message":{"role":"assistant","model":"alpha","responseModel":"alpha-2","responseId":"same","content":[{"type":"toolCall","name":"read","id":"read-1","arguments":{"path":"a"}}],"usage":{"input":1,"output":2,"reasoning":1,"cacheRead":1,"cacheWrite":3,"cacheWrite1h":2}}}
{"type":"message","id":"c","parentId":"b","message":{"role":"toolResult","toolName":"read","toolCallId":"read-1","content":"done","usage":{"input":2,"output":2,"cacheRead":1,"cacheWrite":3}}}
{"type":"usage","id":"d","parentId":"c","kind":"cache_warm","model":"warmer","provider":"local","usage":{"input":3,"output":2,"cacheRead":1,"cacheWrite":3}}
{"type":"message","id":"e","parentId":"d","message":{"role":"assistant","model":"bravo","responseModel":"bravo-2","responseId":"same","content":"ok","usage":{"input":4,"output":2,"cacheRead":1,"cacheWrite":3}}}
{"type":"context_edit","id":"f","targetId":"e","replacement":null}
{"type":"compaction","id":"g","summary":"save","tokensBefore":42,"usage":{"input":5,"output":2,"cacheRead":1,"cacheWrite":3}}
{"type":"branch_summary","id":"h","parentId":"a","fromId":"g","summary":"back","usage":{"input":6,"output":2,"cacheRead":1,"cacheWrite":3}}
{"type":"message","id":"i","parentId":"h","message":{"role":"assistant","model":"alpha","content":[],"stopReason":"deferred","deferred":{"id":"x","modelId":"alpha"},"usage":{"input":7,"output":2,"cacheRead":1,"cacheWrite":3}}}`
	es, err := cc.ReadAll(t.Context(), strings.NewReader(session))
	if err != nil {
		t.Fatal(err)
	}
	if len(es) != 10 || es[4].Operation != "cache_warm" || es[2].RequestID != "same" || es[5].RequestID != "same" {
		t.Fatalf("entries = %+v", es)
	}
	if c := es[2].Usage.CacheCreation; c == nil || c.Ephemeral1hInputTokens != 2 {
		t.Fatalf("cache creation = %+v", c)
	}
	reqs := ccusage.FromEntries("pi", es)
	if len(reqs) != 7 {
		t.Fatalf("got %d requests, want 7", len(reqs))
	}
	for i, want := range []string{"alpha-2", "", "warmer", "bravo-2", "", "", "alpha"} {
		r := reqs[i]
		if r.Model != want || r.Input != i+1 || r.Output != 2 || r.CacheRead != 1 || r.CacheCreate != 3 || r.Total() != i+7 {
			t.Errorf("request %d = %+v, want model %q and %d tokens", i, r, want, i+7)
		}
	}
	var messages, requests, tokens int
	for _, run := range ccusage.ModelRuns("pi", es) {
		messages += run.Messages
		requests += run.Requests
		tokens += run.TotalTokens
	}
	if messages != 3 || requests != 7 || tokens != 70 {
		t.Fatalf("runs: %d messages, %d requests, %d tokens", messages, requests, tokens)
	}
}
