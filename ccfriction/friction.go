package ccfriction

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"strconv"
	"strings"
	"time"

	"github.com/tmc/cc"
	"github.com/tmc/cc/internal/modelrequest"
	"github.com/tmc/cc/internal/toolresult"
	"github.com/tmc/cc/internal/transcript"
)

// Event records a call outcome, signal or denominator in a session. Call
// outcomes and recoveries refer to the original call. Retries refer to the
// later call. A request uses its first usage-bearing entry's time and UUID.
type Event struct {
	Kind        string    `json:"kind"`
	Agent       string    `json:"agent,omitempty"`
	SessionID   string    `json:"session_id,omitempty"`
	AgentID     string    `json:"agent_id,omitempty"`
	IsSidechain bool      `json:"is_sidechain,omitempty"`
	EntryUUID   string    `json:"entry_uuid"`
	Time        time.Time `json:"time,omitzero"`
	Tool        string    `json:"tool,omitempty"`
	ToolUseID   string    `json:"tool_use_id,omitempty"`
	Source      string    `json:"source,omitempty"`     // denied: user, hook, policy or unknown
	Trigger     string    `json:"trigger,omitempty"`    // compaction trigger
	PreTokens   int       `json:"pre_tokens,omitempty"` // tokens before compaction, when recorded
	ExitCode    *int      `json:"exit_code,omitempty"`  // recorded shell exit status
}

type call struct {
	event      int
	start, end int
	input      [sha256.Size]byte
}

type chain struct {
	session, agent string
	side           bool
}

type chainState struct {
	pending   toolresult.Pending[int]
	lastBatch []int  // calls in the most recent assistant message
	messageID string // streamed entries can belong to the same message
	assistant bool   // an assistant has spoken since the last user turn
}

// FromEntries measures one normalized session. It ignores request copies and
// assigns one outcome to every tool_use in an assistant entry, even if the
// result never arrives. Missing entry IDs become entry:N (one-based entry
// ordinal); missing tool IDs become entry:N/tool:M (one-based block ordinal).
// The returned records contain no prompt, tool input or result text.
func FromEntries(agent string, entries []cc.Entry) []Event {
	var events []Event
	var calls []call
	requests := make(modelrequest.Index)
	nrequests := 0
	chains := make(map[chain]*chainState)
	var session string
	position := 0
	for i, e := range entries {
		if strings.HasPrefix(e.Type, "api-request") {
			continue
		}
		if e.SessionID != "" {
			session = e.SessionID
		}
		e.SessionID = session
		base := Event{Agent: agent, SessionID: session, AgentID: e.AgentID, IsSidechain: e.IsSidechain, Time: e.Timestamp.UTC(), EntryUUID: e.UUID}
		if base.EntryUUID == "" {
			base.EntryUUID = ordinal(i)
		}
		appendSignal := func(kind string) {
			v := base
			v.Kind = kind
			events = append(events, v)
		}
		if m, u := modelrequest.Usage(e); u != nil && requests.Record(m, nrequests) == nrequests {
			appendSignal("model_request")
			nrequests++
		}
		if e.Type == "system" {
			switch e.Subtype {
			case "compact_boundary":
				if m := e.CompactMetadata; m != nil {
					base.Trigger, base.PreTokens = m.Trigger, m.PreTokens
				}
				appendSignal("compaction")
			case "turn_aborted":
				appendSignal("interrupt")
			case "model_refusal_fallback", "model_refusal_no_fallback":
				appendSignal("api_error")
			}
			continue
		}
		if e.Type == "assistant" && apiError(agent, e) {
			appendSignal("api_error")
		}
		if e.Type != "assistant" && e.Type != "user" {
			continue
		}
		k := chain{session, e.AgentID, e.IsSidechain}
		s := chains[k]
		if s == nil {
			s = &chainState{pending: make(toolresult.Pending[int])}
			chains[k] = s
		}
		position++
		var blocks []cc.ContentBlock
		if e.Message != nil {
			blocks = e.Message.ContentBlocks()
		}
		detail := e.ToolUseResult
		nresults := 0
		for _, b := range blocks {
			if b.Type == "tool_result" {
				nresults++
			}
		}
		if nresults == 0 && e.Type == "user" && detail != nil {
			// Some standalone results omit the call ID and the message.
			// Attach one only if this agent has a single outstanding call.
			if n, ok := s.pending.TakeOnly(); ok {
				c := &calls[n]
				c.end = position
				v := &events[c.event]
				v.Kind, v.Source, v.ExitCode = outcome(cc.ContentBlock{}, detail, v.Tool)
			}
		}
		if nresults != 1 {
			detail = nil
		}
		if e.Type == "assistant" {
			s.assistant = !e.IsMeta
			var id string
			if e.Message != nil {
				id = e.Message.ID
			}
			if id == "" || id != s.messageID {
				s.lastBatch = s.lastBatch[:0]
			}
			s.messageID = id
		}
		for j, b := range blocks {
			position++
			switch b.Type {
			case "tool_use":
				if e.Type != "assistant" {
					continue
				}
				v := base
				v.Kind, v.Tool, v.ToolUseID = "unanswered", b.Name, b.ID
				if v.ToolUseID == "" {
					v.ToolUseID = ordinal(i) + "/tool:" + strconv.Itoa(j+1)
				}
				n := len(calls)
				s.pending.Add(e, v.ToolUseID, n)
				s.lastBatch = append(s.lastBatch, n)
				calls = append(calls, call{event: len(events), start: position, input: inputKey(b.Input)})
				events = append(events, v)
			case "tool_result":
				n, ok := s.pending.Take(e, b.ToolUseID)
				if b.ToolUseID == "" && nresults == 1 {
					n, ok = s.pending.TakeOnly()
				}
				if ok {
					c := &calls[n]
					c.end = position
					v := &events[c.event]
					v.Kind, v.Source, v.ExitCode = outcome(b, detail, v.Tool)
				}
			}
		}
		if e.Message == nil || e.Type != "user" || e.IsMeta || e.IsCompactSummary || (len(blocks) > 0 && nresults == len(blocks)) {
			continue
		}
		text := transcript.PromptText(e.Message)
		if strings.HasPrefix(text, "[Request interrupted by user") {
			appendSignal("interrupt")
			if strings.HasPrefix(text, "[Request interrupted by user for tool use]") {
				for _, n := range s.lastBatch {
					v := &events[calls[n].event]
					if calls[n].end == 0 {
						s.pending.Take(e, v.ToolUseID)
						calls[n].end = position
						v.Kind = "interrupted"
					}
				}
			}
			s.assistant = false
			s.lastBatch = nil
			continue
		}
		if !humanPrompt(e, text) {
			continue
		}
		appendSignal("user_turn")
		if s.assistant && correction(text) {
			appendSignal("correction_heuristic")
		}
		s.assistant = false
		s.lastBatch = nil
	}
	return addRetries(events, calls)
}

func apiError(agent string, e cc.Entry) bool {
	// Pi also attaches errorMessage when the caller aborts a request.
	if agent == "pi" && e.Message != nil && e.Message.StopReason != "" {
		return e.Message.StopReason == "error"
	}
	return e.IsAPIErrorMessage
}

func ordinal(i int) string { return "entry:" + strconv.Itoa(i+1) }

func humanPrompt(e cc.Entry, text string) bool {
	if text == "" {
		return !e.IsSidechain && e.AgentID == "" && len(e.Message.ImageBlocks()) != 0
	}
	if cc.IsHarnessPreamble(text) || strings.HasPrefix(text, "<turn_aborted>") || text == "Tool loaded." || strings.HasPrefix(text, "This session is being continued from a previous conversation") {
		return false
	}
	// Classify only the text the user typed; a tool result beside it may
	// contain a task notification or an instruction-file header of its own.
	content, _ := json.Marshal(text)
	e.Message = &cc.Message{Role: "user", Content: content}
	return cc.Classify(e) == "human" && denialSource(text) == ""
}

func correction(text string) bool {
	text = strings.ToLower(strings.TrimSpace(text))
	for _, prefix := range []string{"no", "stop", "instead", "that's wrong", "that’s wrong"} {
		if strings.HasPrefix(text, prefix) {
			rest := text[len(prefix):]
			if rest == "" || strings.ContainsAny(rest[:1], " \t\r\n,.!?:-") {
				return true
			}
		}
	}
	return false
}

// Hash a canonical encoding: object keys are sorted by json.Marshal, and
// UseNumber prevents distinct large integers from collapsing to one float.
func inputKey(raw json.RawMessage) [sha256.Size]byte {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	var v any
	if dec.Decode(&v) == nil {
		raw, _ = json.Marshal(v)
	}
	return sha256.Sum256(raw)
}

// Only a failure already observed at the time of the new call can prompt a
// retry. Two parallel calls with identical inputs are not a retry.
func addRetries(events []Event, calls []call) []Event {
	const window = 3
	history := make(map[chain][]int)
	recovered := make(map[int]bool)
	for i, c := range calls {
		v := events[c.event]
		k := chain{v.SessionID, v.AgentID, v.IsSidechain}
		prev := history[k]
		retry := false
		for _, j := range prev {
			f := calls[j]
			old := events[f.event]
			if old.Kind != "failed" || old.Tool != v.Tool || f.end >= c.start {
				continue
			}
			if f.input == c.input {
				retry = true
			}
			if v.Kind == "ok" && !recovered[j] {
				old.Kind = "recovery"
				events = append(events, old)
				recovered[j] = true
			}
		}
		if retry {
			v.Kind = "retry"
			events = append(events, v)
		}
		if len(prev) == window {
			prev = prev[1:]
		}
		history[k] = append(prev, i)
	}
	return events
}
