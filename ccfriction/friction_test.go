package ccfriction

import (
	"context"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/tmc/cc"
	"github.com/tmc/cc/ccusage"
)

func fixture(t *testing.T) []cc.Entry {
	t.Helper()
	entries, err := cc.ReadFile(context.Background(), "testdata/partition.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	return entries
}

func TestPartition(t *testing.T) {
	entries := fixture(t)
	var numCalls int
	for _, e := range entries {
		if e.Type == "assistant" && e.Message != nil {
			numCalls += len(e.Message.ToolUses())
		}
	}
	events := FromEntries("claude-code", entries)
	c := Count(events)
	if c.ToolCalls() != numCalls {
		t.Errorf("outcome sum = %d, want %d assistant calls", c.ToolCalls(), numCalls)
	}
	// The sum alone survives merging two labels. Check the members of each
	// bucket as well, including distinct calls with identical input.
	for _, tt := range []struct {
		kind string
		ids  []string
	}{
		{"ok", []string{"pass", "retry"}},
		{"failed", []string{"fail"}},
		{"denied", []string{"deny"}},
		{"interrupted", []string{"cancel"}},
		{"unanswered", []string{"pending"}},
	} {
		var got []string
		for _, v := range events {
			if v.Kind == tt.kind {
				got = append(got, v.ToolUseID)
			}
		}
		if !slices.Equal(got, tt.ids) {
			t.Errorf("%s = %v, want %v", tt.kind, got, tt.ids)
		}
	}
}

func TestSignals(t *testing.T) {
	events := FromEntries("claude-code", fixture(t))
	c := Count(events)
	for _, tt := range []struct {
		kind     string
		num, den int
	}{
		{"failed", 1, 6}, {"retry", 1, 1}, {"recovery", 1, 1}, {"compaction", 1, 1},
		{"interrupt", 1, 2}, {"correction_heuristic", 1, 2}, {"api_error", 1, 1},
	} {
		r, ok := c.Rate(tt.kind)
		if !ok || r != (Rate{tt.num, tt.den}) {
			t.Errorf("Rate(%q) = %v, %v, want %d/%d", tt.kind, r, ok, tt.num, tt.den)
		}
	}
	if got, ok := (Counts{"interrupt": 1}).Rate("interrupt"); !ok || got != (Rate{1, 0}) {
		t.Errorf("zero denominator rate = %v, %v", got, ok)
	}
	if _, ok := c.Rate("unknown"); ok {
		t.Error("unknown rate reported")
	}
	for _, v := range events {
		if v.Agent != "claude-code" || v.EntryUUID == "" || v.SessionID != "example" {
			t.Errorf("missing identity in %+v", v)
		}
		switch v.Kind {
		case "failed":
			if v.ExitCode == nil || *v.ExitCode != 7 {
				t.Errorf("missing exit code: %+v", v)
			}
		case "compaction":
			if v.PreTokens != 497 || v.Trigger != "auto" || v.EntryUUID != "compact" {
				t.Errorf("compaction = %+v", v)
			}
		case "retry":
			if v.ToolUseID != "retry" {
				t.Errorf("retry = %+v", v)
			}
		case "recovery":
			if v.ToolUseID != "fail" {
				t.Errorf("recovery = %+v", v)
			}
		case "correction_heuristic":
			if v.EntryUUID != "redirect" {
				t.Errorf("correction = %+v", v)
			}
		}
	}
}

func TestOutcome(t *testing.T) {
	for _, tt := range []struct {
		name         string
		block        cc.ContentBlock
		detail       *cc.ToolUseResult
		want, source string
	}{
		{"passing stderr", cc.ContentBlock{}, &cc.ToolUseResult{Stderr: "error"}, "ok", ""},
		{"ordinary failure", cc.ContentBlock{IsError: true, Content: "permission denied opening file"}, nil, "failed", ""},
		{"structured error", cc.ContentBlock{}, &cc.ToolUseResult{Error: "missing file"}, "failed", ""},
		{"interrupt before denial", cc.ContentBlock{IsError: true, Content: "The tool use was rejected."}, &cc.ToolUseResult{Text: "Interrupted by user"}, "interrupted", ""},
		{"interrupt header", cc.ContentBlock{IsError: true, Content: "[Tool call interrupted by user]"}, nil, "interrupted", ""},
		{"user denial detail", cc.ContentBlock{}, &cc.ToolUseResult{Text: "User rejected tool use"}, "denied", "user"},
		{"hook", cc.ContentBlock{IsError: true, Content: "PreToolUse:Bash hook error"}, nil, "denied", "hook"},
		{"teammate", cc.ContentBlock{IsError: true, Content: "Teammates cannot spawn other teammates"}, nil, "denied", "policy"},
		{"worktree", cc.ContentBlock{IsError: true, Content: "This agent is isolated in the worktree sample"}, nil, "denied", "policy"},
		{"sleep", cc.ContentBlock{}, &cc.ToolUseResult{Text: "Error: Blocked: sleep (example)"}, "denied", "policy"},
		{"quoted marker", cc.ContentBlock{Content: "The tool use was rejected."}, nil, "ok", ""},
		{"native success", cc.ContentBlock{IsError: true, Status: "success"}, &cc.ToolUseResult{Error: "stderr"}, "ok", ""},
		{"native denied", cc.ContentBlock{Status: "denied"}, nil, "denied", "user"},
		{"native cancelled", cc.ContentBlock{Status: "cancelled"}, nil, "interrupted", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			kind, src, _ := outcome(tt.block, tt.detail, "Bash")
			if kind != tt.want || src != tt.source {
				t.Errorf("outcome = %q, %q, want %q, %q", kind, src, tt.want, tt.source)
			}
		})
	}
}

func entry(typ string, blocks ...cc.ContentBlock) cc.Entry {
	content, _ := json.Marshal(blocks)
	return cc.Entry{Type: typ, Message: &cc.Message{Role: typ, Content: content}}
}

func use(id, tool, input string) cc.Entry {
	return entry("assistant", cc.ContentBlock{Type: "tool_use", ID: id, Name: tool, Input: json.RawMessage(input)})
}

func result(id string, failed bool) cc.Entry {
	return entry("user", cc.ContentBlock{Type: "tool_result", ToolUseID: id, IsError: failed})
}

func TestRetryWindow(t *testing.T) {
	side := func(e cc.Entry) cc.Entry { e.IsSidechain = true; e.AgentID = "side"; return e }
	entries := []cc.Entry{
		use("a", "X", "1"), use("b", "X", "1"), result("a", true), result("b", false), // parallel
		side(use("a", "X", "1")), side(result("a", false)), // same ID, separate agent
		use("c", "Y", "1"), result("c", false),
		use("d", "X", "2"), result("d", false), // same tool, different input recovers a
		use("e", "X", "1"), result("e", false), // a outside K=3
	}
	events := FromEntries("test", entries)
	c := Count(events)
	if c["retry"] != 0 || c["recovery"] != 1 || c["ok"] != 5 || c["failed"] != 1 {
		t.Errorf("counts = %v", c)
	}
}

func TestPairing(t *testing.T) {
	side := func(e cc.Entry) cc.Entry { e.IsSidechain = true; e.AgentID = "child"; return e }
	entries := []cc.Entry{
		use("same", "main", "{}"), side(use("same", "child", "{}")), side(result("same", true)),
		result("same", false), result("same", true), result("orphan", true), // second result and orphan ignored
		entry("assistant", cc.ContentBlock{Type: "tool_use", ID: "inline", Name: "read"},
			cc.ContentBlock{Type: "tool_result", ToolUseID: "inline"}),
		use("", "missing", "{}"),
	}
	events := FromEntries("test", entries)
	want := map[string]string{"main": "ok", "child": "failed", "read": "ok", "missing": "unanswered"}
	for _, v := range events {
		if want[v.Tool] != v.Kind || v.Tool == "child" && !v.IsSidechain {
			t.Errorf("unexpected event %+v", v)
		}
		if v.Tool == "missing" && v.ToolUseID != "entry:8/tool:1" {
			t.Errorf("missing ID = %q", v.ToolUseID)
		}
		delete(want, v.Tool)
	}
	if len(want) > 0 {
		t.Errorf("missing calls: %v", want)
	}
}

func TestCorrectionControls(t *testing.T) {
	assistant := entry("assistant", cc.ContentBlock{Type: "text", Text: "sample"})
	user := func(s string) cc.Entry { return entry("user", cc.ContentBlock{Type: "text", Text: s}) }
	meta := user("stop")
	meta.IsMeta = true
	entries := []cc.Entry{user("stop"), assistant, result("z", true), meta, user("# AGENTS.md instructions\nstop"), user("notebook"), user("no"), assistant, user("instead, switch"), assistant,
		entry("user", cc.ContentBlock{Type: "tool_result", Content: "error"}, cc.ContentBlock{Type: "text", Text: "Stop."})}
	c := Count(FromEntries("example", entries))
	if c["user_turn"] != 5 || c["correction_heuristic"] != 2 {
		t.Errorf("counts = %v", c)
	}
}

func TestRequestDenominator(t *testing.T) {
	m := func(id, model string) cc.Entry {
		e := entry("assistant")
		e.Message.ID = id
		e.Message.Model = model
		e.Message.Usage = &cc.Usage{OutputTokens: 3}
		return e
	}
	entries := []cc.Entry{m("group", "test"), m("group", "test"), m("", "test"), m("", "<synthetic>"), {Type: "system", Subtype: "token_count", Usage: &cc.Usage{OutputTokens: 2}}}
	c := Count(FromEntries("example", entries))
	if want := len(ccusage.FromEntries("example", entries)); c["model_request"] != want || want != 3 {
		t.Errorf("model requests = %d, ccusage = %d", c["model_request"], want)
	}
}

func TestCanonicalInput(t *testing.T) {
	if inputKey([]byte(`{"large":9007199254740992}`)) == inputKey([]byte(`{"large":9007199254740993}`)) {
		t.Error("distinct large integers collided")
	}
}

func TestAPIError(t *testing.T) {
	for _, tt := range []struct {
		agent, stop string
		want        bool
	}{{"pi", "aborted", false}, {"pi", "error", true}, {"claude-code", "", true}} {
		e := entry("assistant")
		e.IsAPIErrorMessage = true
		e.Message.StopReason = tt.stop
		if got := Count(FromEntries(tt.agent, []cc.Entry{e}))["api_error"]; (got == 1) != tt.want {
			t.Errorf("api_error(%s, %s) = %d", tt.agent, tt.stop, got)
		}
	}
	got := Count(FromEntries("claude-code", []cc.Entry{{Type: "system", Subtype: "model_refusal_fallback"}, {Type: "system", Subtype: "model_refusal_no_fallback"}}))
	if !reflect.DeepEqual(got, Counts{"api_error": 2}) {
		t.Errorf("model refusal counts: %v", got)
	}
}

func TestNoContent(t *testing.T) {
	secret := "synthetic-private-payload"
	entries := []cc.Entry{use("id", "tool", `"`+secret+`"`), entry("user", cc.ContentBlock{Type: "tool_result", ToolUseID: "id", Content: secret})}
	b, err := json.Marshal(FromEntries("test", entries))
	if err != nil || strings.Contains(string(b), secret) {
		t.Errorf("event payload = %s, %v", b, err)
	}
}

func TestStandaloneDetail(t *testing.T) {
	reject := cc.Entry{Type: "user", ToolUseResult: &cc.ToolUseResult{Text: "User rejected tool use"}}
	counts := Count(FromEntries("test", []cc.Entry{
		reject,                           // no call
		use("one", "Edit", "{}"), reject, // one call
		use("two", "Edit", "{}"), use("three", "Edit", "{}"), reject, // ambiguous
	}))
	if counts.ToolCalls() != 3 || counts["denied"] != 1 || counts["unanswered"] != 2 {
		t.Errorf("ID-less results: %v", counts)
	}
}

func TestDenialSources(t *testing.T) {
	for _, tt := range []struct{ s, want string }{
		{"Permission for this command was denied by a built-in Claude Code safety check", "policy"},
		{"Permission for this tool use was denied. The tool use was rejected", "unknown"},
		{"Permission denied for example: PreToolUse hook", "hook"},
		{"<tool_use_error>Blocked: sleep", "policy"},
		{"Permission denied opening sample", ""},
	} {
		if got := denialSource(tt.s); got != tt.want {
			t.Errorf("denialSource(%q) = %q, want %q", tt.s, got, tt.want)
		}
	}
}

func TestStreamingInterrupt(t *testing.T) {
	a, b := use("a", "Read", "{}"), use("b", "Edit", "{}")
	a.Message.ID, b.Message.ID = "stream", "stream"
	interrupt := entry("user", cc.ContentBlock{Type: "text", Text: "[Request interrupted by user for tool use]"})
	for _, tt := range []struct {
		name    string
		entries []cc.Entry
		wantA   string
	}{
		{"both pending", []cc.Entry{a, b, interrupt}, "interrupted"},
		{"one resolved", []cc.Entry{a, result("a", false), b, interrupt}, "ok"},
		{"new message", []cc.Entry{a, use("b", "Edit", "{}"), interrupt}, "unanswered"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got := map[string]string{}
			for _, v := range FromEntries("claude-code", tt.entries) {
				if v.ToolUseID != "" {
					got[v.ToolUseID] = v.Kind
				}
			}
			if got["a"] != tt.wantA || got["b"] != "interrupted" {
				t.Errorf("call outcomes = %v, want a=%s b=interrupted", got, tt.wantA)
			}
		})
	}
}
