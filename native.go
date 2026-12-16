package cc

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/tmc/cc/internal/geminiread"
	"github.com/tmc/cc/internal/opencoderead"
	"github.com/tmc/cc/internal/piread"
)

// ErrNoNative indicates that the transcript does not retain its original records.
var ErrNoNative = errors.New("transcript has no native export")

// WriteNative writes the original records of one unfiltered transcript.
// It supports OpenCode exports and run events, pi sessions and JSON output,
// Claude Code and Gemini CLI stream-json, and codex exec --json. For OpenCode
// storage it writes a session export, leaving the database or files alone.
//
// [ReadFileWithNative] also retains saved Claude Code, Codex, Gemini CLI
// and Antigravity logs. WriteNative replays the records stored in the
// Native and Data fields of each [Entry]. It does not apply
// edits to normalized fields or reproduce whitespace. Other formats return
// [ErrNoNative]. Use a [json.Encoder] to write normalized entries instead.
func WriteNative(w io.Writer, entries []Entry) error {
	if len(entries) == 0 {
		return ErrNoNative
	}
	first := entries[0]
	if first.Native != nil {
		return writeRecords(w, entries)
	}
	switch first.Source {
	case "opencode":
		return opencoderead.WriteExport(w, entries)
	case "pi":
		var d piread.Decoder
		if _, ok, err := d.Decode(first.Data); err != nil || !ok {
			return ErrNoNative
		}
	case "gemini":
		if !geminiread.IsHeader(first.Data) {
			return ErrNoNative
		}
	case "codex", "claude":
		if commandStream(first.Data) != first.Source {
			return ErrNoNative
		}
	default:
		return ErrNoNative
	}
	// Reject incomplete or mixed inputs before emitting a partial stream.
	for i, e := range entries {
		if e.Source != first.Source || e.SessionID != first.SessionID {
			return fmt.Errorf("expected a single %s session at entry %d", first.Source, i)
		}
		var tag struct {
			Type      string
			SessionID string `json:"session_id"`
			ThreadID  string `json:"thread_id"`
		}
		if json.Unmarshal(e.Data, &tag) != nil || tag.Type == "" ||
			tag.SessionID != "" && tag.SessionID != e.SessionID ||
			tag.ThreadID != "" && tag.ThreadID != e.SessionID {
			return fmt.Errorf("invalid native %s record at entry %d", first.Source, i)
		}
	}
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	for _, e := range entries {
		if err := enc.Encode(e.Data); err != nil {
			return err
		}
	}
	return nil
}
