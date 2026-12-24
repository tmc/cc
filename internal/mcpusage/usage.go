// Package mcpusage counts MCP calls in normalized session records.
package mcpusage

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/tmc/cc"
)

type Report struct {
	Calls   map[string]int `json:"calls"`
	Failed  map[string]int `json:"failed"`
	Files   int            `json:"files"`
	Entries int            `json:"entries"`
	Undated int            `json:"undated"`
}

// Split recognizes names recorded by Claude Code and Codex.
func Split(name string) (string, string, bool) {
	name, ok := strings.CutPrefix(name, "mcp__")
	server, tool, sep := strings.Cut(name, "__")
	return server, tool, ok && sep && server != "" && tool != ""
}

// Read excludes inherited history and events before the cutoff.
func Read(ctx context.Context, paths []string, cutoff time.Time) (Report, error) {
	r := Report{Calls: map[string]int{}, Failed: map[string]int{}}
	for _, path := range paths {
		entries, err := cc.ReadFile(ctx, path)
		if err != nil {
			return r, fmt.Errorf("read session: %w", err)
		}
		r.Files++
		calls := map[string]string{}
		for _, e := range entries {
			if e.Inherited || e.IsCompactSummary || e.Message == nil {
				continue
			}
			if !cutoff.IsZero() && e.Timestamp.IsZero() {
				r.Undated++
				continue
			}
			if e.Timestamp.Before(cutoff) {
				continue
			}
			r.Entries++
			for _, b := range e.Message.ContentBlocks() {
				switch b.Type {
				case "tool_use":
					if _, _, ok := Split(b.Name); !ok || e.Message.Role != "assistant" {
						continue
					}
					r.Calls[b.Name]++
					if b.ID != "" {
						calls[b.ID] = b.Name
					}
				case "tool_result":
					if name, ok := calls[b.ToolUseID]; ok {
						if b.IsError || e.Source == "codex" && b.Status != "" && b.Status != "success" {
							r.Failed[name]++
						}
						delete(calls, b.ToolUseID)
					}
				}
			}
		}
	}
	return r, nil
}
