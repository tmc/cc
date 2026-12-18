package cc

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/tmc/cc/internal/antigravityread"
	"github.com/tmc/cc/internal/geminiread"
	"github.com/tmc/cc/internal/opencoderead"
)

// ReadFileWithNative is like [ReadFile] but keeps the original JSON records
// for [WriteNative]. Use it on a single, unfiltered transcript. The records
// can include superseded messages and fields omitted from the normal view.
// For an Antigravity directory it selects the primary transcript only.
// It does not archive sidecars, databases, or other sessions.
func ReadFileWithNative(ctx context.Context, path string) ([]Entry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	kind := snapshotFormat(path)
	switch kind {
	case "opencode":
		if _, id, ok := opencoderead.DatabasePath(path); ok && id == "" {
			return nil, fmt.Errorf("select an opencode session with %s#ses_ID", path)
		}
		if opencoderead.IsSessionPath(path) {
			return ReadFile(ctx, path)
		}
	case "codex", "claude":
		// Command streams already retain their records.
		return ReadFile(ctx, path)
	case "antigravity":
		if info, err := os.Stat(path); err != nil {
			return nil, err
		} else if info.IsDir() && antigravityread.ChunkDir(path) == "" {
			path, _ = antigravityread.TranscriptFile(path)
			if path == "" {
				return nil, ErrNoNative
			}
		}
		f, err := antigravityread.OpenTranscript(path)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		var rows records
		es, err := antigravityread.ReadTranscript(ctx, path, rows.scanner(f))
		if err != nil {
			return nil, err
		}
		// The first normalized entry is synthesized session metadata.
		if len(es) != len(rows)+1 {
			return nil, fmt.Errorf("decoded %d entries from %d antigravity steps", len(es), len(rows))
		}
		for i := range rows {
			es[i+1].Native = &NativeRecords{Rows: rows[i : i+1 : i+1]}
		}
		return retain(es, kind)
	case "gemini":
		if filepath.Ext(path) == ".json" {
			data, err := os.ReadFile(path)
			if err != nil {
				return nil, err
			}
			es, err := geminiread.ReadSnapshot(ctx, path, data)
			if err != nil || len(es) == 0 {
				return es, err
			}
			es[0].Native = &NativeRecords{Rows: []json.RawMessage{data}}
			return retain(es, kind)
		}
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var rows records
	sc := rows.scanner(f)
	if kind == "gemini" {
		for sc.Scan() {
			if len(bytes.TrimSpace(sc.Bytes())) == 0 {
				continue
			}
			es, err := geminiread.ReadJournal(ctx, path, sc)
			if err != nil || len(es) == 0 || geminiread.IsHeader(es[0].Data) {
				return es, err
			}
			// Rewinds can remove every message. Only the session header
			// is guaranteed to survive the entire journal.
			es[0].Native = &NativeRecords{Rows: rows}
			return retain(es, kind)
		}
		if err := sc.Err(); err != nil {
			return nil, err
		}
		return nil, ErrNoNative
	}
	return readRecordedLines(ctx, sc, &rows, kind)
}

// records captures the same rows that the decoder reads, including rows
// folded into another entry. A second pass over a live file could differ.
type records []json.RawMessage

func (r *records) scanner(src io.Reader) *bufio.Scanner {
	sc := bufio.NewScanner(src)
	sc.Buffer(make([]byte, initialBufferSize), MaxLineSize)
	line := 0
	sc.Split(func(data []byte, atEOF bool) (int, []byte, error) {
		advance, token, err := bufio.ScanLines(data, atEOF)
		if token != nil {
			line++
			if b := bytes.TrimSpace(token); len(b) > 0 {
				if b[0] != '{' || !json.Valid(b) {
					return 0, nil, fmt.Errorf("invalid JSON object on line %d", line)
				}
				*r = append(*r, bytes.Clone(b))
			}
		}
		return advance, token, err
	})
	return sc
}

func readRecordedLines(ctx context.Context, sc *bufio.Scanner, rows *records, format string) ([]Entry, error) {
	rd := Reader{ctx: ctx, scanner: sc}
	var es []Entry
	var kind string
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		// Consume to EOF before returning. Use next without the streaming
		// reader's lookahead so rows stay with the entry that consumed them.
		e, ok := rd.next()
		if !ok {
			break
		}
		// pi and OpenCode run events already put each row in Data.
		// The normal reader may skip incomplete rows when tailing, but
		// silently skipping a row would make the export unrestorable.
		if format == "pi" || format == "opencode" {
			if len(*rows) != 1 || !bytes.Equal((*rows)[0], bytes.TrimSpace(e.Data)) {
				return nil, fmt.Errorf("unrecognized %s record after %d entries", format, len(es))
			}
		}
		if len(es) == 0 {
			switch {
			case e.Native != nil:
				kind = "" // already recorded
			case rd.decoder.codex:
				kind = "codex"
			case rd.decoder.steps != 0:
				kind = "antigravity"
			case e.Source == "opencode", e.Source == "pi", commandStream(e.Data) != "", geminiread.IsHeader(e.Data):
				kind = ""
			case e.Type == "", e.Source == "antigravity", e.Source == "codex", e.Source == "gemini", e.Source == "claude":
				return nil, ErrNoNative
			default:
				kind = "claude"
			}
		}
		if kind != "" {
			e.Native = &NativeRecords{Rows: *rows}
		}
		*rows = nil
		es = append(es, e)
	}
	if err := rd.Err(); err != nil {
		return nil, err
	}
	if len(es) == 0 {
		return nil, ErrNoNative
	}
	if kind == "" {
		if len(*rows) != 0 {
			return nil, fmt.Errorf("unrecognized records after %d entries", len(es))
		}
		return es, nil
	}
	// Codex often ends with a usage update or other control record.
	last := es[len(es)-1].Native
	last.Rows = append(last.Rows, *rows...)
	return retain(es, kind)
}

func retain(es []Entry, kind string) ([]Entry, error) {
	if len(es) == 0 {
		return nil, ErrNoNative
	}
	for i := range es {
		if es[i].Native == nil {
			es[i].Native = new(NativeRecords)
		}
		r := es[i].Native
		r.Harness, r.Index, r.Count = kind, i, len(es)
	}
	return es, nil
}

func writeRecords(w io.Writer, entries []Entry) error {
	kind := entries[0].Native.Harness
	n := 0
	for i, e := range entries {
		r := e.Native
		if r == nil || r.Harness != kind || r.Count != len(entries) || r.Index != i {
			return fmt.Errorf("incomplete or reordered %s transcript at entry %d", kind, i)
		}
		for _, row := range r.Rows {
			b := bytes.TrimSpace(row)
			if len(b) == 0 || b[0] != '{' || !json.Valid(b) {
				return fmt.Errorf("invalid native %s record at entry %d", kind, i)
			}
			n++
		}
	}
	if n == 0 {
		return ErrNoNative
	}
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	for _, e := range entries {
		for _, raw := range e.Native.Rows {
			if err := enc.Encode(raw); err != nil {
				return err
			}
		}
	}
	return nil
}
