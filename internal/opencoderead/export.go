package opencoderead

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/tmc/cc/internal/ccmodel"
)

// OpenCode 1 exports {info, parts} records. OpenCode 2 exports messages
// directly. Keep each record intact for fields such as provider replay
// data, attachments, and future message types.
type export struct {
	Info     json.RawMessage   `json:"info"`
	Messages []json.RawMessage `json:"messages"`
}

type record struct {
	Info  json.RawMessage   `json:"info"`
	Parts []json.RawMessage `json:"parts"`
}

// ReadExport decodes an OpenCode session export without consulting the filesystem.
func ReadExport(ctx context.Context, data []byte) ([]ccmodel.Entry, error) {
	var doc export
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("decode opencode export: %w", err)
	}
	sf, err := doc.session(ctx)
	if err != nil {
		return nil, err
	}
	return sf.entries(), nil
}

func (doc export) session(ctx context.Context) (Session, error) {
	var sf Session
	if err := json.Unmarshal(doc.Info, &sf); err != nil {
		return Session{}, fmt.Errorf("decode opencode info: %w", err)
	}
	if !validID(sf.ID) || !strings.HasPrefix(sf.ID, "ses_") || doc.Messages == nil {
		return Session{}, fmt.Errorf("incomplete opencode export")
	}
	sf.raw = doc.Info
	if sf.Location.Directory != "" {
		sf.Directory = sf.Location.Directory
	}
	var cwd string
	for i, raw := range doc.Messages {
		if err := ctx.Err(); err != nil {
			return Session{}, err
		}
		m, err := decodeMessage(raw, sf.ID)
		if err != nil {
			return Session{}, fmt.Errorf("opencode message %d: %w", i, err)
		}
		// The projector copies the prefix using msg_<fork event>_<original seq>.
		// Its boundary refers to an ID in the parent, not the new IDs.
		// Import in OpenCode 2.5.1 discards info.fork, but preserves
		// the generated IDs and the original timestamps.
		m.Inherited = copiedID(m.ID) && (sf.Fork.SessionID != "" ||
			m.Time.Created > 0 && m.Time.Created < sf.Time.Created)
		m.SessionID = sf.ID
		// info.location is the latest workspace. The first move
		// identifies the directory used before it.
		if m.Type == "location-switched" {
			type location struct{ Directory string }
			var move struct {
				Location location
				Previous struct{ Location location }
			}
			if err := json.Unmarshal(raw, &move); err != nil {
				return Session{}, fmt.Errorf("opencode location at message %d: %w", i, err)
			}
			if cwd == "" && move.Previous.Location.Directory != "" {
				for j := range sf.Messages {
					if sf.Messages[j].Path.CWD == "" {
						sf.Messages[j].Path.CWD = move.Previous.Location.Directory
					}
				}
			}
			cwd = move.Location.Directory
		}
		if m.Path.CWD == "" {
			m.Path.CWD = cwd
		}
		sf.Messages = append(sf.Messages, m)
	}
	sf.finish()
	return sf, nil
}

func copiedID(id string) bool {
	s, ok := strings.CutPrefix(id, "msg_")
	event, seq, found := strings.Cut(s, "_")
	return ok && found && event != "" && seq != "" && strings.Trim(seq, "0123456789") == ""
}

func decodeMessage(raw json.RawMessage, sessionID string) (Message, error) {
	var r struct {
		Info  *Message `json:"info"`
		Parts []Part   `json:"parts"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return Message{}, err
	}
	if r.Info != nil {
		m := r.Info
		if m.ID == "" || m.SessionID != "" && m.SessionID != sessionID {
			return Message{}, fmt.Errorf("invalid message ID or session ID")
		}
		m.Parts = r.Parts
		m.raw = raw
		for _, p := range m.Parts {
			if p.MessageID != "" && p.MessageID != m.ID || p.SessionID != "" && p.SessionID != sessionID {
				return Message{}, fmt.Errorf("part %s belongs to a different message or session", p.ID)
			}
		}
		return *m, nil
	}
	var m Message
	if err := json.Unmarshal(raw, &m); err != nil {
		return Message{}, err
	}
	if m.Type == "" || m.ID == "" || m.SessionID != "" && m.SessionID != sessionID {
		return Message{}, fmt.Errorf("invalid message type, ID or session ID")
	}
	m.raw = raw
	m.Role = m.Type
	m.ModelID, m.ProviderID = m.Model.ID, m.Model.ProviderID
	m.Parts = m.Content
	for i := range m.Parts {
		p := &m.Parts[i]
		if p.Type == "tool" {
			p.Tool, p.CallID = p.Name, p.ID
		}
	}
	if m.Text != "" {
		m.Parts = append(m.Parts, Part{Type: "text", Text: m.Text})
	}
	if m.Type == "user" {
		for _, file := range m.Files {
			file.Type = "file"
			m.Parts = append(m.Parts, file)
		}
	}
	return m, nil
}

// WriteExport reconstructs one native session export or a stream of
// opencode run events from a normalized transcript.
func WriteExport(w io.Writer, entries []ccmodel.Entry) error {
	if len(entries) == 0 || entries[0].Source != "opencode" {
		return fmt.Errorf("expected an opencode transcript")
	}
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	if entries[0].Subtype == "opencode_run" {
		for _, e := range entries {
			event, ok := DecodeEvent(e.Data)
			if !ok || e.Source != "opencode" || e.Subtype != "opencode_run" ||
				e.SessionID != entries[0].SessionID ||
				event.SessionID != e.SessionID || event.UUID != e.UUID || event.Operation != e.Operation {
				return fmt.Errorf("mixed or incomplete opencode run stream")
			}
		}
		for _, e := range entries {
			if err := enc.Encode(e.Data); err != nil {
				return err
			}
		}
		return nil
	}
	first := entries[0]
	var header struct{ ID string }
	if first.Subtype != "session_meta" || json.Unmarshal(first.Data, &header) != nil ||
		!strings.HasPrefix(header.ID, "ses_") || !validID(header.ID) || header.ID != first.SessionID {
		return fmt.Errorf("missing native opencode session metadata")
	}
	doc := export{Info: first.Data, Messages: []json.RawMessage{}}
	seen := make(map[string]bool)
	for _, e := range entries[1:] {
		if e.Source != "opencode" || e.SessionID != first.SessionID || e.Subtype == "session_meta" {
			return fmt.Errorf("expected a single opencode session")
		}
		if len(e.Data) == 0 {
			if e.Type == "custom-title" || e.Subtype == "compact_boundary" {
				continue
			}
			return fmt.Errorf("missing native opencode message %q", e.UUID)
		}
		m, err := decodeMessage(e.Data, first.SessionID)
		if err != nil {
			return fmt.Errorf("decode native opencode message %q: %w", e.UUID, err)
		}
		if m.ID != e.UUID || seen[m.ID] {
			return fmt.Errorf("mismatched or duplicate opencode message %q", m.ID)
		}
		seen[m.ID] = true
		doc.Messages = append(doc.Messages, e.Data)
	}
	enc.SetIndent("", "  ")
	return enc.Encode(doc)
}
