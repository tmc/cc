package indexredact

import (
	"bytes"
	"encoding/json"
	"slices"

	"github.com/tmc/cc/ccredact"
	"github.com/tmc/cc/internal/ccmodel"
)

// NewTranscript starts a projection for one source stream. Collectors
// still need absolute paths to read workflow artifacts and resolve repositories.
// The store applies the home rewrite after those lookups.
func NewTranscript() (*ccredact.Transcript, error) {
	r, err := New()
	if err != nil || r == nil {
		return nil, err
	}
	r.Home = ""
	return &ccredact.Transcript{Redactor: *r}, nil
}

// Entry redacts structured content before TextContent drops JSON keys
// and before summaries shorten recognized secrets. The caller retains the
// original entry for token accounting, friction measurement and file lookups.
func Entry(t *ccredact.Transcript, e ccmodel.Entry) (ccmodel.Entry, error) {
	if t == nil || (e.Message == nil && e.ToolUseResult == nil) {
		return e, nil
	}
	var result any
	if r := e.ToolUseResult; r != nil {
		result = r
		if r.Text != "" {
			result = r.Text // The native field can be a bare JSON string.
		}
	}
	record := struct {
		SessionID string           `json:"sessionId,omitempty"`
		AgentID   string           `json:"agentId,omitempty"`
		Message   *ccmodel.Message `json:"message,omitempty"`
		Result    any              `json:"toolUseResult,omitempty"`
	}{e.SessionID, e.AgentID, e.Message, result}
	raw, err := json.Marshal(record)
	if err != nil {
		return ccmodel.Entry{}, err
	}
	out, counts := t.JSON(raw)
	if len(counts) == 0 {
		return e, nil
	}
	var projected ccmodel.Entry
	if err := json.Unmarshal(out, &projected); err != nil {
		return ccmodel.Entry{}, err
	}
	if e.Message != nil {
		msg := *e.Message
		msg.Content = projected.Message.Content
		e.Message = &msg
	}
	e.ToolUseResult = projected.ToolUseResult
	return e, nil
}

// ObserveEntry records any sensitive tool_use calls in e without redacting e.
// Callers that only need redacted text for a later entry (such as FirstPrompt)
// use this to preserve tool-result withholding while skipping full JSON redaction.
func ObserveEntry(t *ccredact.Transcript, e ccmodel.Entry) {
	if t == nil || e.Message == nil || !bytes.Contains(e.Message.Content, []byte(`"tool_use"`)) {
		return
	}
	for _, tu := range e.Message.ToolUses() {
		t.ObserveToolUse(e.SessionID, e.AgentID, tu.ID, tu.Name, tu.Input)
	}
}

// Entries projects a transcript without modifying the parser's cache.
func Entries(entries []ccmodel.Entry) ([]ccmodel.Entry, error) {
	t, err := NewTranscript()
	if err != nil || t == nil {
		return entries, err
	}
	out := slices.Clone(entries)
	for i, e := range out {
		out[i], err = Entry(t, e)
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}
