package opencoderead

import (
	"bytes"
	"encoding/json"
	"strings"

	"github.com/tmc/cc/internal/ccmodel"
)

// Entries returns the normalized transcript, including session metadata.
func (s Session) Entries() []ccmodel.Entry {
	meta := ccmodel.Entry{
		Type: "session_meta", Subtype: "session_meta", SessionID: s.ID,
		Source: "opencode", CWD: s.Directory, Slug: s.Slug, Version: s.Version,
		Timestamp: unixMillis(s.Time.Created), ForkedFromID: s.Fork.SessionID, Data: s.raw,
	}
	if s.Location.Directory != "" && len(s.Messages) > 0 {
		meta.CWD = s.Messages[0].Path.CWD
	}
	if meta.Timestamp.IsZero() && len(s.Messages) > 0 {
		meta.Timestamp = unixMillis(s.Messages[0].Time.Created)
	}
	entries := []ccmodel.Entry{meta}
	if s.Title != "" {
		entries = append(entries, ccmodel.Entry{
			Type: "custom-title", SessionID: s.ID, Timestamp: meta.Timestamp,
			Source: "opencode", CWD: meta.CWD, Slug: s.Slug, Version: s.Version,
			CustomTitle: s.Title,
		})
	}
	for _, m := range s.Messages {
		e := m.entry(s)
		// V1 represents a compaction as a part of a user message. Only
		// emit a separate boundary when that message also has content.
		for _, p := range m.Parts {
			if p.Type != "compaction" {
				continue
			}
			if e.Message == nil {
				e.Subtype = "compact_boundary"
			} else {
				entries = append(entries, ccmodel.Entry{
					Type: "system", Subtype: "compact_boundary", Source: "opencode",
					SessionID: s.ID, UUID: m.ID, ParentUUID: m.ParentID,
					Timestamp: e.Timestamp, CWD: e.CWD, IsMeta: true, Inherited: m.Inherited,
				})
			}
			break
		}
		entries = append(entries, e)
	}
	if s.ParentID != "" {
		for i := range entries {
			entries[i].ParentThreadID = s.ParentID
			entries[i].IsSidechain = true
			entries[i].AgentID = s.ID
		}
	}
	return entries
}

func (m Message) modelName() string {
	if m.Model.ID != "" {
		if m.Model.ProviderID != "" {
			return m.Model.ProviderID + "/" + m.Model.ID
		}
		return m.Model.ID
	}
	if m.ModelID != "" {
		return m.ModelID
	}
	return m.Model.ModelID
}

func (m Message) entry(s Session) ccmodel.Entry {
	e := ccmodel.Entry{
		Type: "system", Subtype: m.Type, SessionID: s.ID, UUID: m.ID, ParentUUID: m.ParentID,
		Timestamp: unixMillis(m.Time.Created), CWD: s.Directory, Slug: s.Slug, Version: s.Version,
		Source: "opencode", AgentRole: m.Agent, Inherited: m.Inherited, IsMeta: true, Data: m.raw,
	}
	if m.Path.CWD != "" {
		e.CWD = m.Path.CWD
	}
	if t := m.Tokens; t != nil {
		e.Usage = &ccmodel.Usage{
			InputTokens: t.Input, OutputTokens: m.CompletionTokens,
			CacheReadInputTokens: t.Cache.Read, CacheCreationInputTokens: t.Cache.Write,
		}
	}
	e.IsAPIErrorMessage = len(m.Error) > 0 && string(m.Error) != "null"
	switch m.Type {
	case "", "assistant", "user":
	case "model-switched":
		e.Subtype, e.TurnModel, e.Effort = "model_switch", m.modelName(), m.Model.Variant
		return e
	case "compaction":
		e.Subtype, e.TurnModel = "compact_boundary", m.modelName()
		json.Unmarshal(m.Summary, &e.Summary)
		return e
	case "shell":
		e.Content = strings.TrimSpace(m.Command + "\n" + ccmodel.ExtractAnyText(m.Output))
		return e
	case "idle":
		e.Operation = m.Outcome
		return e
	default:
		e.Content = m.Text
		return e
	}
	blocks := openCodeBlocks(m.Parts)
	var summary openCodeMsgSummary
	if len(blocks) == 0 && json.Unmarshal(m.Summary, &summary) == nil && summary.Title != "" {
		blocks = append(blocks, ccmodel.ContentBlock{Type: "text", Text: summary.Title})
	}
	if e.IsAPIErrorMessage {
		blocks = append(blocks, ccmodel.ContentBlock{Type: "text", Text: "API Error: " + ccmodel.ExtractAnyText(m.Error)})
	}
	if len(blocks) == 0 && m.Role != "assistant" && m.Type != "user" {
		e.Subtype = "opencode_message"
		return e
	}
	e.Type, e.Subtype, e.IsMeta = m.Role, "", false
	e.IsCompactSummary = string(m.Summary) == "true"
	e.Effort = m.Model.Variant
	raw, _ := json.Marshal(blocks)
	e.Message = &ccmodel.Message{
		ID: m.ID, Role: m.Role, Model: m.modelName(), Content: raw, StopReason: m.Finish, Usage: e.Usage,
	}
	return e
}

// DecodeEvent recognizes one OpenCode run --format json event. These events
// carry individual parts, without the model or user prompt of an export.
func DecodeEvent(line []byte) (ccmodel.Entry, bool) {
	var event struct {
		Type      string
		Timestamp int64
		SessionID string
		Error     json.RawMessage
		Part      struct {
			Part
			PartID string
			Tokens *openCodeTokens
			Reason string
		}
	}
	if json.Unmarshal(line, &event) != nil || !strings.HasPrefix(event.SessionID, "ses_") || event.Type == "" {
		return ccmodel.Entry{}, false
	}
	p := event.Part
	if p.Type == "" && event.Type != "error" || p.SessionID != "" && p.SessionID != event.SessionID {
		return ccmodel.Entry{}, false
	}
	e := ccmodel.Entry{
		Type: "system", Subtype: "opencode_run", Operation: event.Type, Source: "opencode", SessionID: event.SessionID,
		Timestamp: unixMillis(event.Timestamp), UUID: p.ID, Data: bytes.Clone(line), IsMeta: true,
	}
	if event.Type == "error" {
		e.IsAPIErrorMessage = true
		e.Content = ccmodel.ExtractAnyText(event.Error)
		return e, true
	}
	if p.PartID != "" {
		e.UUID = p.PartID
	}
	blocks := openCodeBlocks([]Part{p.Part})
	if p.Tokens != nil {
		t := p.Tokens
		e.Usage = &ccmodel.Usage{InputTokens: t.Input, OutputTokens: t.Output + t.Reasoning,
			CacheReadInputTokens: t.Cache.Read, CacheCreationInputTokens: t.Cache.Write}
	}
	if len(blocks) > 0 {
		e.Type, e.IsMeta = "assistant", false
		raw, _ := json.Marshal(blocks)
		e.Message = &ccmodel.Message{ID: p.MessageID, Role: "assistant", Content: raw, StopReason: p.Reason, Usage: e.Usage}
	}
	e.RequestID = p.MessageID
	return e, true
}
