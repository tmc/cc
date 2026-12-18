package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/tmc/cc"
	"github.com/tmc/cc/internal/antigravityread"
	"github.com/tmc/cc/internal/geminiread"
	"github.com/tmc/cc/internal/piread"
)

func openShowFile(path string) (*os.File, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if info.IsDir() {
		// An Antigravity index records the session directory. Its transcript
		// has a fixed location. Older, artifact-only sessions have no log.
		path, info = antigravityread.TranscriptFile(path)
		if info == nil {
			return nil, fmt.Errorf("session directory has no single transcript")
		}
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("session source is not a regular file")
	}
	return os.Open(path)
}

// walkShowFile visits source records before normalization can discard a control
// record or split one record into an assistant call and its tool results.
func walkShowFile(ctx context.Context, f *os.File, first int, want func(int) bool, visit func(int, []cc.Entry) bool) error {
	path := f.Name()
	var decode func(int, []byte) (cc.Entry, error)
	var needsPrefix bool
	switch {
	case antigravityread.IsSessionPath(path):
		decode = new(antigravityread.StepDecoder).Decode
		needsPrefix = true // A tool result refers to an earlier call.
	case piread.IsSessionPath(path):
		decode = func(_ int, raw []byte) (cc.Entry, error) {
			return piread.DecodeRecord(raw)
		}
	case geminiread.IsSessionPath(path) && filepath.Ext(path) == ".json":
		return showGemini(ctx, f, first, want, visit)
	case filepath.Ext(path) == ".jsonl" || filepath.Ext(path) == ".ndjson":
		decode = decodeShowJSONL
	default:
		return fmt.Errorf("session source has no supported single-file transcript")
	}

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), cc.MaxLineSize)
	seq := -1
	// Detect the next record as soon as its first non-space byte arrives.
	// A continuation needs only its ordinal, even if the writer has not
	// finished the line or the record would exceed the scanner's limit.
	sc.Split(func(data []byte, atEOF bool) (int, []byte, error) {
		if len(bytes.TrimSpace(data)) > 0 && !want(seq+1) {
			return 0, nil, bufio.ErrFinalToken
		}
		return bufio.ScanLines(data, atEOF)
	})
	for sc.Scan() {
		if err := ctx.Err(); err != nil {
			return err
		}
		if len(bytes.TrimSpace(sc.Bytes())) == 0 {
			continue
		}
		seq++
		if seq < first && !needsPrefix {
			continue
		}
		e, err := decode(seq, sc.Bytes())
		if err != nil {
			return fmt.Errorf("entry %d: %w", seq, err)
		}
		// Preserve the source label of a control record at its native ordinal.
		if e.Type == "system" {
			if e.Antigravity != nil {
				e.Type = e.Antigravity.Type
			} else if e.Source == "pi" && e.Subtype != "compact_boundary" {
				var h struct{ Type string }
				if json.Unmarshal(sc.Bytes(), &h) == nil && h.Type != "" {
					e.Type = h.Type
				}
			}
		}
		if seq >= first && !visit(seq, []cc.Entry{e}) {
			break
		}
	}
	return sc.Err()
}

// Gemini stores source records in a single messages array. Read one element
// at a time so serving an early range doesn't load the remainder of the chat.
func showGemini(ctx context.Context, r io.Reader, first int, want func(int) bool, visit func(int, []cc.Entry) bool) error {
	dec := json.NewDecoder(r)
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if tok != json.Delim('{') {
		return fmt.Errorf("invalid Gemini session object")
	}
	for dec.More() {
		if err := ctx.Err(); err != nil {
			return err
		}
		key, err := dec.Token()
		if err != nil {
			return err
		}
		var raw json.RawMessage
		if key != "messages" {
			if err := dec.Decode(&raw); err != nil {
				return err
			}
			continue
		}
		tok, err := dec.Token()
		if err != nil {
			return err
		}
		if tok != json.Delim('[') {
			return fmt.Errorf("invalid Gemini messages array")
		}
		for seq := 0; dec.More(); seq++ {
			if !want(seq) {
				return nil
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			if err := dec.Decode(&raw); err != nil {
				return err
			}
			if seq < first {
				continue
			}
			entries, err := geminiread.DecodeMessage(raw)
			if err != nil {
				return fmt.Errorf("entry %d: %w", seq, err)
			}
			for i := range entries {
				if entries[i].Type == "system" {
					entries[i].Type = entries[i].Subtype
				}
			}
			if !visit(seq, entries) {
				return nil
			}
		}
		_, err = dec.Token() // closing ']'
		return err
	}
	return fmt.Errorf("Gemini session has no messages array")
}
