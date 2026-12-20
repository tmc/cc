package opencoderead

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/tmc/cc/internal/ccmodel"
)

// Summary holds the metadata needed to index a legacy OpenCode session tree
// without loading assistant parts or tool outputs.
type Summary struct {
	SessionID    string
	CWD          string
	CustomTitle  string
	FirstPrompt  string
	UserMessages int
	AsstMessages int
	TotalLines   int
	FirstTime    time.Time
	LastTime     time.Time
}

// MessageDir returns the legacy message directory for a stored OpenCode session
// file, or "" when path is not a legacy storage session file.
func MessageDir(path string) string {
	base := filepath.Base(path)
	if !strings.HasPrefix(base, "ses_") || !strings.HasSuffix(base, ".json") {
		return ""
	}
	if !strings.Contains("/"+filepath.ToSlash(path), "/storage/session/") {
		return ""
	}
	id := strings.TrimSuffix(base, ".json")
	if !validID(id) {
		return ""
	}
	return filepath.Join(openCodeStorageRoot(path), "message", id)
}

// ReadTreeSummary computes index metadata for a legacy OpenCode storage tree
// without reading assistant parts or marshaling raw message records.
// It returns ok=false when path is a SQLite database or a self-contained CLI
// export rather than a legacy tree.
func ReadTreeSummary(ctx context.Context, path string) (Summary, bool, error) {
	if err := ctx.Err(); err != nil {
		return Summary{}, false, err
	}
	if _, _, ok := DatabasePath(path); ok {
		return Summary{}, false, nil
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Summary{}, false, err
	}
	var probe struct {
		Info json.RawMessage `json:"info"`
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		return Summary{}, false, fmt.Errorf("decode opencode session %s: %w", path, err)
	}
	if len(probe.Info) > 0 && string(probe.Info) != "null" {
		return Summary{}, false, nil
	}
	var sf Session
	if err := json.Unmarshal(data, &sf); err != nil {
		return Summary{}, false, fmt.Errorf("decode opencode session %s: %w", path, err)
	}
	if !validID(sf.ID) {
		return Summary{}, false, fmt.Errorf("opencode session missing or invalid id: %s", path)
	}

	root := openCodeStorageRoot(path)
	messageDir := filepath.Join(root, "message", sf.ID)
	files, err := os.ReadDir(messageDir)
	if err != nil && !os.IsNotExist(err) {
		return Summary{}, false, err
	}

	var records []Message
	for _, f := range files {
		if err := ctx.Err(); err != nil {
			return Summary{}, false, err
		}
		if f.IsDir() || !strings.HasSuffix(f.Name(), ".json") {
			continue
		}
		mdata, err := os.ReadFile(filepath.Join(messageDir, f.Name()))
		if err != nil {
			continue
		}
		var msg Message
		if err := json.Unmarshal(mdata, &msg); err != nil || !validID(msg.ID) {
			continue
		}
		records = append(records, msg)
	}
	sort.Slice(records, func(i, j int) bool {
		if records[i].Time.Created == records[j].Time.Created {
			return records[i].ID < records[j].ID
		}
		return records[i].Time.Created < records[j].Time.Created
	})

	var sum Summary
	sum.SessionID = sf.ID
	sum.CustomTitle = sf.Title
	sum.CWD = sf.Directory
	if sf.Location.Directory != "" && len(records) > 0 && records[0].Path.CWD != "" {
		sum.CWD = records[0].Path.CWD
	}
	sum.TotalLines = 1 + len(records)
	if sf.Title != "" {
		sum.TotalLines++
	}

	metaTS := unixMillis(sf.Time.Created)
	if metaTS.IsZero() && len(records) > 0 {
		metaTS = unixMillis(records[0].Time.Created)
	}
	if !metaTS.IsZero() {
		sum.FirstTime = metaTS
		sum.LastTime = metaTS
	}

	for i := range records {
		m := &records[i]
		if m.Inherited {
			continue
		}
		cwd := sf.Directory
		if m.Path.CWD != "" {
			cwd = m.Path.CWD
		}
		if cwd != "" {
			sum.CWD = cwd
		}
		if ts := unixMillis(m.Time.Created); !ts.IsZero() {
			if sum.FirstTime.IsZero() {
				sum.FirstTime = ts
			}
			sum.LastTime = ts
		}
		if m.Type != "" && m.Type != "assistant" && m.Type != "user" {
			continue
		}
		if string(m.Summary) == "true" {
			continue
		}
		if m.Role == "assistant" {
			sum.AsstMessages++
			continue
		}
		if m.Role != "user" {
			continue
		}

		isErr := len(m.Error) > 0 && string(m.Error) != "null"
		var msgSummary openCodeMsgSummary
		hasSummaryTitle := json.Unmarshal(m.Summary, &msgSummary) == nil && msgSummary.Title != ""

		if sum.FirstPrompt != "" {
			// Prompt already found; only need to know if this user message has
			// content (always true when m.Type == "user", summary title, or API error).
			if m.Type == "user" || hasSummaryTitle || isErr || hasRenderablePart(ctx, root, m.ID) {
				sum.UserMessages++
			}
			continue
		}

		parts, err := readOpenCodeParts(ctx, root, m.ID)
		if err != nil && ctx.Err() != nil {
			return Summary{}, false, ctx.Err()
		}
		blocks := openCodeBlocks(parts)
		if len(blocks) == 0 && hasSummaryTitle {
			blocks = append(blocks, ccmodel.ContentBlock{Type: "text", Text: msgSummary.Title})
		}
		if isErr {
			blocks = append(blocks, ccmodel.ContentBlock{Type: "text", Text: "API Error: " + ccmodel.ExtractAnyText(m.Error)})
		}
		if len(blocks) == 0 && m.Type != "user" {
			continue
		}
		sum.UserMessages++
		raw, _ := json.Marshal(blocks)
		if text := ccmodel.ExtractAnyText(raw); text != "" && !ccmodel.IsHarnessPreamble(text) {
			sum.FirstPrompt = text
		}
	}
	return sum, true, nil
}

// hasRenderablePart reports whether messageID has at least one part that
// openCodeBlocks turns into a ContentBlock, stopping at the first match.
func hasRenderablePart(ctx context.Context, root, messageID string) bool {
	partDir := filepath.Join(root, "part", messageID)
	files, err := os.ReadDir(partDir)
	if err != nil {
		return false
	}
	for _, f := range files {
		if ctx.Err() != nil {
			return false
		}
		if f.IsDir() || !strings.HasSuffix(f.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(partDir, f.Name()))
		if err != nil {
			continue
		}
		var p struct {
			ID   string `json:"id"`
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(data, &p) != nil || p.ID == "" {
			continue
		}
		switch p.Type {
		case "reasoning", "text":
			if p.Text != "" {
				return true
			}
		case "file", "tool":
			return true
		}
	}
	return false
}
