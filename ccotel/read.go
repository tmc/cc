package ccotel

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/tmc/cc"
)

// ExportFile reads a session at path and writes its spans and linked items as
// described by [Export]. It preserves native Claude request records for replay
// and includes the subagent transcripts discovered alongside the session.
func ExportFile(ctx context.Context, path string, content ContentMode, spans, items io.Writer) error {
	entries, opts, err := readSession(ctx, path)
	if err != nil {
		return err
	}
	opts.Content = content
	return Export(entries, opts, spans, items)
}

func readSession(ctx context.Context, path string) ([]cc.Entry, Options, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, Options{}, err
	}
	entries, err := cc.ReadFile(ctx, path)
	if err != nil {
		return nil, Options{}, fmt.Errorf("read session: %w", err)
	}
	opts := Options{Harness: cc.Harness(path)}
	// A copied Codex rollout retains its session_meta even outside CODEX_HOME.
	if opts.Harness == "unknown" {
		for _, e := range entries {
			if e.Subtype == "session_meta" {
				opts.Harness = "codex"
				break
			}
		}
	}
	switch opts.Harness {
	case "codex":
		if !slices.Contains(strings.Split(filepath.Dir(path), string(filepath.Separator)), "sessions") {
			return entries, opts, nil
		}
	case "claude", "unknown":
		// Native Claude files can be copied outside the harness home.
	default:
		return entries, opts, nil
	}
	opts.Subagents, err = cc.Subagents(ctx, path)
	if err != nil {
		return nil, opts, err
	}
	if opts.Harness == "claude" || opts.Harness == "unknown" {
		entries, opts.RawRequests, err = requestRows(ctx, path, entries, "")
		if err != nil {
			return nil, opts, err
		}
		opts.RawSubagentRequests = make(map[string]map[int]json.RawMessage)
		for i := range opts.Subagents {
			c := &opts.Subagents[i]
			c.Entries, opts.RawSubagentRequests[c.AgentID], err = requestRows(ctx, c.SourcePath, c.Entries, c.AgentID)
			if err != nil {
				return nil, opts, err
			}
		}
	}
	return entries, opts, nil
}

// requestRows joins Claude's native fields to the normalized entries in file
// order. cc.ReadFile skips unrecognized records and folds token_count rows.
func requestRows(ctx context.Context, path string, entries []cc.Entry, agent string) ([]cc.Entry, map[int]json.RawMessage, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	s := bufio.NewScanner(f)
	s.Buffer(make([]byte, 64*1024), cc.MaxLineSize)
	out := make([]cc.Entry, 0, len(entries))
	raw := make(map[int]json.RawMessage)
	next := 0
	sessionID := ""
	for line := 1; s.Scan(); line++ {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		if len(bytes.TrimSpace(s.Bytes())) == 0 {
			continue
		}
		var row struct {
			Type      string
			UUID      string
			RequestID string `json:"requestId"`
			Hash      string
			Tail      []string
			Origin    json.RawMessage
		}
		if err := json.Unmarshal(s.Bytes(), &row); err != nil {
			return nil, nil, fmt.Errorf("%s:%d: invalid transcript row: %w", path, line, err)
		}

		// Recent Claude sessions can record a message origin as an object.
		// The reader expects a string and drops the whole row in that case.
		var e cc.Entry
		if next < len(entries) && entries[next].Type == row.Type && entries[next].UUID == row.UUID &&
			entries[next].RequestID == row.RequestID && entries[next].Hash == row.Hash && slices.Equal(entries[next].Tail, row.Tail) {
			e = entries[next]
			next++
		} else if requestRow(row.Type) && len(row.Origin) > 0 && row.Origin[0] == '{' {
			var recovered struct {
				cc.Entry
				Origin json.RawMessage `json:"origin"`
			}
			if err := json.Unmarshal(s.Bytes(), &recovered); err != nil {
				return nil, nil, fmt.Errorf("%s:%d: decode message: %w", path, line, err)
			}
			e = recovered.Entry
			if agent != "" {
				e.IsSidechain, e.AgentID = true, agent
			}
		} else if requestRow(row.Type) {
			return nil, nil, fmt.Errorf("%s:%d: native request row does not match normalized entry", path, line)
		} else {
			continue
		}
		if e.SessionID == "" {
			e.SessionID = sessionID
		} else {
			sessionID = e.SessionID
		}
		if requestRow(row.Type) {
			raw[len(out)] = bytes.Clone(s.Bytes())
		}
		out = append(out, e)
	}
	if err := s.Err(); err != nil {
		return nil, nil, err
	}
	if next != len(entries) {
		return nil, nil, fmt.Errorf("%s: native row missing at entry %d", path, next)
	}
	return out, raw, nil
}

func requestRow(typ string) bool {
	switch typ {
	case "api-request", "api-request-blob", "user", "assistant":
		return true
	}
	return false
}
