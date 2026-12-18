// Package opencoderead reads OpenCode JSON trees, SQLite databases,
// session exports, and records from opencode run --format json.
package opencoderead

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/tmc/cc/internal/ccmodel"
)

// A Session contains a native OpenCode session and its ordered messages.
type Session struct {
	SourcePath string `json:"-"` // file or database selector returned by Discover
	raw        json.RawMessage
	Location   struct {
		Directory string `json:"directory"`
	} `json:"location"`
	Fork struct {
		SessionID string `json:"sessionID"`
	} `json:"fork"`
	Messages  []Message       `json:"-"`
	ParentID  string          `json:"parentID"`
	ID        string          `json:"id"`
	Slug      string          `json:"slug"`
	Version   string          `json:"version"`
	ProjectID string          `json:"projectID"`
	Directory string          `json:"directory"`
	Title     string          `json:"title"`
	Time      openCodeTime    `json:"time"`
	Summary   openCodeSummary `json:"summary"`
}

type openCodeSummary struct {
	Additions int `json:"additions"`
	Deletions int `json:"deletions"`
	Files     int `json:"files"`
}

// A Message groups the message metadata with its parts.
type Message struct {
	raw              json.RawMessage
	Inherited        bool            `json:"-"`
	Type             string          `json:"type"`
	Text             string          `json:"text"`
	Content          []Part          `json:"content"`
	Files            []Part          `json:"files"`
	Outcome          string          `json:"outcome"`
	Command          string          `json:"command"`
	Output           json.RawMessage `json:"output"`
	CompletionTokens int             `json:"-"` // output including reasoning
	Parts            []Part          `json:"-"`
	Cost             float64         `json:"cost"`
	ID               string          `json:"id"`
	SessionID        string          `json:"sessionID"`
	Role             string          `json:"role"`
	Time             openCodeTime    `json:"time"`
	ParentID         string          `json:"parentID"`
	ModelID          string          `json:"modelID"`
	ProviderID       string          `json:"providerID"`
	Mode             string          `json:"mode"`
	Agent            string          `json:"agent"`
	Path             openCodePath    `json:"path"`
	Tokens           *openCodeTokens `json:"tokens"`
	Summary          json.RawMessage `json:"summary"` // title object on user, boolean on assistant
	Error            json.RawMessage `json:"error"`
	Finish           string          `json:"finish"`
	Model            openCodeModel   `json:"model"`
}

type openCodeMsgSummary struct {
	Title string `json:"title"`
}

type openCodeModel struct {
	ID         string `json:"id"`
	Variant    string `json:"variant"`
	ProviderID string `json:"providerID"`
	ModelID    string `json:"modelID"`
}

type openCodePath struct {
	CWD  string `json:"cwd"`
	Root string `json:"root"`
}

type openCodeTime struct {
	Created   int64 `json:"created"`
	Updated   int64 `json:"updated"`
	Completed int64 `json:"completed"`
}

type openCodeTokens struct {
	Total     *int               `json:"total"`
	Reasoning int                `json:"reasoning"`
	Input     int                `json:"input"`
	Output    int                `json:"output"`
	Cache     openCodeTokenCache `json:"cache"`
}

type openCodeTokenCache struct {
	Read  int `json:"read"`
	Write int `json:"write"`
}

// A Part is one native message component.
type Part struct {
	raw       json.RawMessage
	Name      string                     `json:"name"`
	ID        string                     `json:"id"`
	SessionID string                     `json:"sessionID"`
	MessageID string                     `json:"messageID"`
	Type      string                     `json:"type"`
	CallID    string                     `json:"callID"`
	Text      string                     `json:"text"`
	Tool      string                     `json:"tool"`
	Filename  string                     `json:"filename"`
	MIME      string                     `json:"mime"`
	Data      string                     `json:"data"`
	URL       string                     `json:"url"`
	URI       string                     `json:"uri"`
	State     map[string]json.RawMessage `json:"state"`
	Time      openCodeTime               `json:"time"`
}

// IsSessionPath reports whether path names a stored session or a CLI export.
func IsSessionPath(path string) bool {
	if _, _, ok := DatabasePath(path); ok {
		return true
	}
	base := filepath.Base(path)
	if !strings.HasSuffix(base, ".json") {
		return false
	}
	if strings.HasPrefix(base, "ses_") && strings.Contains("/"+filepath.ToSlash(path), "/storage/session/") {
		return true
	}
	// The CLI writes info before messages. Inspect only the small outer
	// header to recognize an export even when the user chose its name.
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	dec := json.NewDecoder(io.LimitReader(f, 64<<10))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return false
	}
	if t, err := dec.Token(); err != nil || t != "info" {
		return false
	}
	var info struct{ ID string }
	return dec.Decode(&info) == nil && strings.HasPrefix(info.ID, "ses_")
}

// ReadSession loads a native session. An export is self-contained and
// never looks for additional messages or parts on the filesystem.
func ReadSession(ctx context.Context, path string) (Session, error) {
	if err := ctx.Err(); err != nil {
		return Session{}, err
	}
	if db, id, ok := DatabasePath(path); ok {
		var s Session
		if id == "" {
			return s, fmt.Errorf("select an opencode session with %s#ses_ID", path)
		}
		err := readDatabase(ctx, db, id, func(sf Session) { s = sf })
		return s, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return Session{}, err
	}
	var doc export
	if err := json.Unmarshal(data, &doc); err != nil {
		return Session{}, fmt.Errorf("decode opencode session %s: %w", path, err)
	}
	if doc.Info != nil {
		return doc.session(ctx)
	}
	var sf Session
	if err := json.Unmarshal(data, &sf); err != nil {
		return Session{}, fmt.Errorf("decode opencode session %s: %w", path, err)
	}
	sf.raw = data
	return readTree(ctx, path, sf)
}

func (sf *Session) finish() {
	// OpenCode v1.4.4 began subtracting reasoning from output and
	// recording a total. Preserve the output field on older sessions.
	var major, minor, patch int
	fmt.Sscanf(strings.TrimPrefix(sf.Version, "v"), "%d.%d.%d", &major, &minor, &patch)
	split := sf.Location.Directory != "" || major > 1 || major == 1 && (minor > 4 || minor == 4 && patch >= 4)
	for i := range sf.Messages {
		m := &sf.Messages[i]
		if m.Path.CWD == "" {
			m.Path.CWD = sf.Directory
		}
		if t := m.Tokens; t != nil {
			m.CompletionTokens = t.Output
			if split || t.Total != nil && *t.Total == t.Input+t.Output+t.Reasoning+t.Cache.Read+t.Cache.Write {
				m.CompletionTokens += t.Reasoning
			}
		}
	}
}

func readTree(ctx context.Context, path string, sf Session) (Session, error) {
	if !validID(sf.ID) {
		return Session{}, fmt.Errorf("opencode session missing or invalid id: %s", path)
	}

	root := openCodeStorageRoot(path)
	messageDir := filepath.Join(root, "message", sf.ID)
	files, err := os.ReadDir(messageDir)
	if err != nil && !os.IsNotExist(err) {
		return Session{}, err
	}

	var errs []error
	var records []Message
	for _, f := range files {
		if err := ctx.Err(); err != nil {
			return Session{}, err
		}
		if f.IsDir() || !strings.HasSuffix(f.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(messageDir, f.Name()))
		if err != nil {
			errs = append(errs, err)
			continue
		}
		var msg Message
		if err := json.Unmarshal(data, &msg); err != nil {
			errs = append(errs, fmt.Errorf("decode opencode message %s: %w", f.Name(), err))
			continue
		}
		if !validID(msg.ID) {
			errs = append(errs, fmt.Errorf("invalid opencode message id in %s", f.Name()))
			continue
		}
		msg.raw = data
		records = append(records, msg)
	}
	sort.Slice(records, func(i, j int) bool {
		if records[i].Time.Created == records[j].Time.Created {
			return records[i].ID < records[j].ID
		}
		return records[i].Time.Created < records[j].Time.Created
	})

	for i := range records {
		parts, err := readOpenCodeParts(ctx, root, records[i].ID)
		if err != nil {
			if ctx.Err() != nil {
				return Session{}, ctx.Err()
			}
			errs = append(errs, err)
		}
		records[i].Parts = parts
		rawParts := make([]json.RawMessage, len(parts))
		for j := range parts {
			rawParts[j] = parts[j].raw
			parts[j].raw = nil
		}
		records[i].raw, err = json.Marshal(record{Info: records[i].raw, Parts: rawParts})
		if err != nil {
			return Session{}, err
		}
	}
	sf.Messages = records
	sf.finish()
	return sf, errors.Join(errs...)
}

func validID(id string) bool {
	return id != "" && id != "." && id != ".." && filepath.Base(id) == id
}

// ReadFile reads a session into the normalized cc model.
func ReadFile(ctx context.Context, path string) ([]ccmodel.Entry, error) {
	if db, id, ok := DatabasePath(path); ok && id == "" {
		var all []ccmodel.Entry
		err := readDatabase(ctx, db, "", func(sf Session) {
			all = append(all, sf.Entries()...)
		})
		return all, err
	}
	sf, err := ReadSession(ctx, path)
	if err != nil {
		return nil, err
	}
	return sf.Entries(), nil
}

func readOpenCodeParts(ctx context.Context, root, messageID string) ([]Part, error) {
	partDir := filepath.Join(root, "part", messageID)
	files, err := os.ReadDir(partDir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var errs []error
	var parts []Part
	for _, f := range files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if f.IsDir() || !strings.HasSuffix(f.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(partDir, f.Name()))
		if err != nil {
			errs = append(errs, err)
			continue
		}
		var part Part
		if err := json.Unmarshal(data, &part); err != nil {
			errs = append(errs, fmt.Errorf("decode opencode part %s: %w", f.Name(), err))
			continue
		}
		if part.ID == "" {
			errs = append(errs, fmt.Errorf("missing opencode part id in %s", f.Name()))
			continue
		}
		part.raw = data
		parts = append(parts, part)
	}
	sort.Slice(parts, func(i, j int) bool {
		ti, tj := openCodePartMillis(parts[i]), openCodePartMillis(parts[j])
		if ti == tj {
			return parts[i].ID < parts[j].ID
		}
		return ti < tj
	})
	return parts, errors.Join(errs...)
}

func openCodeBlocks(parts []Part) []ccmodel.ContentBlock {
	var blocks []ccmodel.ContentBlock
	for _, part := range parts {
		switch part.Type {
		case "reasoning":
			if part.Text != "" {
				blocks = append(blocks, ccmodel.ContentBlock{Type: "thinking", Thinking: part.Text})
			}
		case "text":
			if part.Text != "" {
				blocks = append(blocks, ccmodel.ContentBlock{Type: "text", Text: part.Text})
			}
		case "file":
			b := ccmodel.ContentBlock{Type: "file", MIMEType: part.MIME, Data: part.Data, Name: part.Name, URL: part.URI}
			if b.Name == "" {
				b.Name = part.Filename
			}
			if b.URL == "" {
				b.URL = part.URL
			}
			if strings.HasPrefix(part.MIME, "image/") {
				b.Type, b.ImageURL, b.URL = "image", b.URL, ""
			}
			blocks = append(blocks, b)
		case "tool":
			input := part.State["input"]
			status, _ := openCodeStateString(part.State, "status")
			toolUseID := part.CallID
			if toolUseID == "" {
				toolUseID = part.ID
			}
			blocks = append(blocks, ccmodel.ContentBlock{
				Type:   "tool_use",
				ID:     toolUseID,
				Name:   openCodeToolName(part.Tool),
				Input:  input,
				Status: status,
			})
			if result, ok := openCodeToolResult(part, toolUseID); ok {
				blocks = append(blocks, result)
			}
		}
	}
	return blocks
}

func openCodeToolResult(part Part, toolUseID string) (ccmodel.ContentBlock, bool) {
	status, _ := openCodeStateString(part.State, "status")
	content, hasOutput := openCodeStateString(part.State, "output")
	errText, hasError := openCodeStateString(part.State, "error")
	// V2 uses an array of text and file blocks. Keep the whole
	// result, including any non-text attachments.
	var raw json.RawMessage
	if !hasOutput && len(part.State["content"]) > 0 && string(part.State["content"]) != "null" {
		raw, hasOutput = part.State["content"], true
	}
	if !hasOutput && !hasError && status != "completed" && status != "error" {
		return ccmodel.ContentBlock{}, false
	}
	if !hasOutput {
		var detail struct{ Message string }
		if json.Unmarshal(part.State["error"], &detail) == nil && detail.Message != "" {
			errText = detail.Message
		}
		content = errText
	}
	return ccmodel.ContentBlock{
		Type:       "tool_result",
		ToolUseID:  toolUseID,
		Content:    content,
		ContentRaw: raw,
		IsError:    hasError || status == "error",
		Status:     status,
	}, true
}

func openCodeStateString(state map[string]json.RawMessage, key string) (string, bool) {
	raw := state[key]
	if len(raw) == 0 || string(raw) == "null" {
		return "", false
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s, true
	}
	return string(raw), true
}

func openCodeToolName(name string) string {
	switch strings.ToLower(name) {
	case "bash":
		return "Bash"
	case "edit":
		return "Edit"
	case "write":
		return "Write"
	case "read":
		return "Read"
	case "grep":
		return "Grep"
	case "glob":
		return "Glob"
	case "task":
		return "Task"
	default:
		return name
	}
}

func openCodePartMillis(part Part) int64 {
	if part.Time.Created != 0 {
		return part.Time.Created
	}
	var stateTime struct{ Start int64 }
	json.Unmarshal(part.State["time"], &stateTime)
	return stateTime.Start
}

func openCodeStorageRoot(path string) string {
	dir := filepath.Dir(path)
	for filepath.Base(dir) != "session" {
		next := filepath.Dir(dir)
		if next == dir {
			return filepath.Dir(filepath.Dir(path))
		}
		dir = next
	}
	return filepath.Dir(dir)
}

func unixMillis(ms int64) time.Time {
	if ms == 0 {
		return time.Time{}
	}
	return time.Unix(ms/1000, (ms%1000)*int64(time.Millisecond)).UTC()
}
