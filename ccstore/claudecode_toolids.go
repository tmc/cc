package ccstore

import (
	"strconv"
	"strings"
)

// linkClaudeTools gives each call a unique ID and pairs results for a repeated
// native ID in order. A result may precede its call in the transcript. Match
// on the original IDs, since two distinct IDs may coincide after NUL removal.
func linkClaudeTools(records []claudeRecord) []claudeRecord {
	reserved := make(map[string]bool)
	for _, r := range records {
		for _, c := range r.ToolCalls {
			reserved[strings.ReplaceAll(c.ID, "\x00", "")] = true
		}
		if r.Role == "tool" {
			reserved[strings.ReplaceAll(r.ToolCallID, "\x00", "")] = true
		}
	}
	// A generated suffix must not take another native ID, including the ID
	// of an orphan result. Remember the next suffix for long runs of repeats.
	next := make(map[string]int)
	allocate := func(raw string) string {
		base := strings.ReplaceAll(raw, "\x00", "")
		if base == "" {
			return "" // Leave an invalid ID for record validation.
		}
		if next[base] == 0 {
			next[base] = 2
			return base
		}
		for {
			id := base + "__" + strconv.Itoa(next[base])
			next[base]++
			if !reserved[id] {
				reserved[id] = true
				return id
			}
		}
	}

	pending := make(map[string][]string)
	for _, r := range records {
		for i, c := range r.ToolCalls {
			id := allocate(c.ID)
			pending[c.ID] = append(pending[c.ID], id)
			r.ToolCalls[i].ID = id
		}
	}
	orphans := make(map[string]string)
	out := records[:0]
	for _, r := range records {
		if r.Role == "tool" {
			raw := r.ToolCallID
			if ids, known := pending[raw]; known {
				if len(ids) == 0 {
					continue // The source sent more results than calls.
				}
				r.ToolCallID, pending[raw] = ids[0], ids[1:]
			} else {
				id, ok := orphans[raw]
				if !ok {
					id = allocate(raw)
					orphans[raw] = id
				}
				r.ToolCallID = id
			}
		}
		out = append(out, r)
	}
	return out
}
