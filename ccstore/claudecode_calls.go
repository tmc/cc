package ccstore

import (
	"cmp"
	"math"
	"strings"

	"github.com/tmc/cc"
)

// Claude Code writes one row per streamed block. A synthetic reply can have
// a message ID and usage of its own, but it describes no model request.
func claudeCallID(e cc.Entry) string {
	m := e.Message
	if e.Type != "assistant" || m == nil || e.IsAPIErrorMessage || m.Model == "<synthetic>" {
		return ""
	}
	return strings.ReplaceAll(cmp.Or(e.RequestID, m.ID, e.UUID), "\x00", "")
}

// claudeCalls keeps the first-seen order and the last reported fields of each
// request. The returned IDs let every block refer to its call, even when only
// a later block supplied the model or usage.
func claudeCalls(entries []cc.Entry) ([]LLMCall, map[string]bool) {
	var ordered []string
	byID := make(map[string]LLMCall)
	for _, e := range entries {
		id := claudeCallID(e)
		if id == "" {
			continue
		}
		c, ok := byID[id]
		if !ok {
			c.ID = id
			ordered = append(ordered, id)
		}
		m := e.Message
		if s := strings.ReplaceAll(m.Model, "\x00", ""); s != "" {
			c.Model = &s
		}
		if s := strings.ReplaceAll(e.RequestID, "\x00", ""); s != "" {
			c.RequestID = &s
		}
		if s := strings.ReplaceAll(m.StopReason, "\x00", ""); s != "" {
			c.StopReason = &s
		}
		if u := claudeUsage(m.Usage); u != nil {
			c.Usage = u
		}
		byID[id] = c
	}

	var calls []LLMCall
	known := make(map[string]bool)
	for _, id := range ordered {
		c := byID[id]
		if c.Model != nil || c.Usage != nil {
			calls = append(calls, c)
			known[id] = true
		}
	}
	return calls, known
}

func claudeUsage(u *cc.Usage) *TokenUsage {
	if u == nil {
		return nil
	}
	// Match cc.Usage's wire representation: input and output are present
	// even at zero. Its optional cache counts do not distinguish an absent
	// count from an explicit zero. A negative count is unusable.
	var t TokenUsage
	if n := u.InputTokens; n >= 0 {
		t.InputTokens = &n
	}
	if n := u.OutputTokens; n >= 0 {
		t.OutputTokens = &n
	}
	if n := u.CacheReadInputTokens; n > 0 {
		t.CacheReadInputTokens = &n
	}
	if n := u.CacheCreationInputTokens; n > 0 {
		t.CacheCreationInputTokens = &n
	}
	if t == (TokenUsage{}) {
		return nil
	}
	return &t
}

// claudeUsageSummary sums reported counts once per call. Omit the summary
// when there are no usable counts or their total cannot fit in TokenUsage.
func claudeUsageSummary(calls []LLMCall) *TokenUsage {
	var t TokenUsage
	add := func(dst **int, n *int) bool {
		if n == nil {
			return true
		}
		if *dst == nil {
			*dst = new(int)
		}
		if **dst > math.MaxInt-*n {
			return false
		}
		**dst += *n
		return true
	}
	for _, c := range calls {
		u := c.Usage
		if u != nil && (!add(&t.InputTokens, u.InputTokens) || !add(&t.OutputTokens, u.OutputTokens) ||
			!add(&t.CacheReadInputTokens, u.CacheReadInputTokens) || !add(&t.CacheCreationInputTokens, u.CacheCreationInputTokens)) {
			return nil
		}
	}
	if t == (TokenUsage{}) {
		return nil
	}
	return &t
}
