// Package piread decodes pi (pi-coding-agent) JSONL session files into the
// normalized cc data model. pi stores one session per file under
// <agent-dir>/sessions, with tool results recorded as their own entries; this
// package normalizes that layout. [ReadFile] reads a file and [IsSessionPath]
// recognizes one.
//
// The same reader accepts pi --mode json event streams, where only
// message_end carries the final message.
package piread

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/tmc/cc/ccpaths"
	"github.com/tmc/cc/internal/ccmodel"
)

// pi (pi-coding-agent) stores one JSONL file per session under
// <agent-dir>/sessions/<encoded-cwd>/<timestamp>_<uuid>.jsonl. The first line
// is a "session" header; subsequent lines are tree-structured entries keyed by
// id/parentId. Tool results are recorded as their own "message" entries with
// role "toolResult" rather than as content blocks, and reasoning is carried in
// "thinking" blocks. This reader normalizes that layout into the canonical
// ccmodel.Entry/ccmodel.Message/ccmodel.ContentBlock shape with Source "pi".
//
// The format is documented in pi's TypeScript declarations (session-manager,
// pi-ai content blocks); the structs below mirror only the fields cc consumes.

type piSessionHeader struct {
	Type      string `json:"type"`
	Version   int    `json:"version"`
	ID        string `json:"id"`
	Timestamp string `json:"timestamp"`
	CWD       string `json:"cwd"`
}

// parentID distinguishes an explicit root (parentId: null) from the
// linear entries in older files, which have no parentId key.
type parentID struct {
	id      string
	present bool
}

func (p *parentID) UnmarshalJSON(b []byte) error {
	p.present = true
	return json.Unmarshal(b, &p.id)
}

type piEntry struct {
	Type          string          `json:"type"`
	ID            string          `json:"id"`
	ParentID      parentID        `json:"parentId"`
	ModelID       string          `json:"modelId"`
	Model         string          `json:"model"`
	Kind          string          `json:"kind"`
	ThinkingLevel string          `json:"thinkingLevel"`
	Entry         json.RawMessage `json:"entry"`
	Result        json.RawMessage `json:"result"`
	Name          string          `json:"name"`
	Summary       string          `json:"summary"`
	Usage         *piUsage        `json:"usage"`
	TokensBefore  int             `json:"tokensBefore"`
	// Session timestamps are authoritative. JSON mode has only the
	// millisecond timestamp inside the message itself.
	Timestamp string     `json:"timestamp"`
	Message   *piMessage `json:"message"`
}

type piMessage struct {
	Role          string          `json:"role"`
	Content       json.RawMessage `json:"content"`
	Model         string          `json:"model"`
	ResponseModel string          `json:"responseModel"`
	Provider      string          `json:"provider"`
	ResponseID    string          `json:"responseId"`
	ThinkingLevel string          `json:"thinkingLevel"`
	DurationMs    int             `json:"durationMs"`
	Timestamp     int64           `json:"timestamp"`
	Command       string          `json:"command"`
	ToolName      string          `json:"toolName"`
	Usage         *piUsage        `json:"usage"`
	StopReason    string          `json:"stopReason"`
	ToolCallID    string          `json:"toolCallId"`
	IsError       bool            `json:"isError"`
	// ErrorMessage carries the API error when StopReason is "error"; the
	// content array is empty in that case.
	ErrorMessage string `json:"errorMessage"`
}

// piUsage is one pi request's token counts, which the two pi implementations
// serialize under different names: the TypeScript agent writes the lowercase
// keys, the Go agent marshals llm.Usage with its untagged Go field names. Both
// shapes appear on disk, and Go's case-insensitive matching does not bridge
// them, so decode reads whichever is present. The four counts are disjoint in
// both.
type piUsage struct {
	Input        int
	Output       int
	CacheRead    int
	CacheWrite   int
	CacheWrite1h int
}

func (u *piUsage) UnmarshalJSON(data []byte) error {
	var raw struct {
		Input        *int `json:"input"`
		Output       *int `json:"output"`
		CacheRead    *int `json:"cacheRead"`
		CacheWrite   *int `json:"cacheWrite"`
		CacheWrite1h int  `json:"cacheWrite1h"`

		InputTokens      int `json:"InputTokens"`
		OutputTokens     int `json:"OutputTokens"`
		CacheReadTokens  int `json:"CacheReadTokens"`
		CacheWriteTokens int `json:"CacheWriteTokens"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*u = piUsage{
		Input:        raw.InputTokens,
		Output:       raw.OutputTokens,
		CacheRead:    raw.CacheReadTokens,
		CacheWrite:   raw.CacheWriteTokens,
		CacheWrite1h: raw.CacheWrite1h,
	}
	if raw.Input != nil {
		u.Input = *raw.Input
	}
	if raw.Output != nil {
		u.Output = *raw.Output
	}
	if raw.CacheRead != nil {
		u.CacheRead = *raw.CacheRead
	}
	if raw.CacheWrite != nil {
		u.CacheWrite = *raw.CacheWrite
	}
	return nil
}

type piBlock struct {
	Type       string          `json:"type"`
	Text       string          `json:"text"`
	Thinking   string          `json:"thinking"`
	ID         string          `json:"id"`
	Name       string          `json:"name"`
	Arguments  json.RawMessage `json:"arguments"`
	Input      json.RawMessage `json:"input"`
	ToolCallID string          `json:"toolCallId"`
	ToolUseID  string          `json:"tool_use_id"`
	Content    json.RawMessage `json:"content"`
	IsError    bool            `json:"isError"`
	Data       string          `json:"data"`
	MIMEType   string          `json:"mimeType"`
}

// IsSessionPath reports whether path is a pi session. Recognize the
// default layout directly. For custom session directories and files
// named by --session-dir, verify the session header.
func IsSessionPath(path string) bool {
	if !strings.HasSuffix(path, ".jsonl") {
		return false
	}
	parts := strings.Split(filepath.ToSlash(path), "/")
	// A pi session file is sessions/<project>/<file>.jsonl, so "sessions" must
	// be followed by at least a project dir and the file: index <= len-3.
	underSessions := false
	for i := 0; i <= len(parts)-3; i++ {
		if parts[i] == "sessions" {
			underSessions = true
			if i > 0 && parts[i-1] == "agent" {
				// ~/.pi/agent/sessions and PI_CODING_AGENT_DIR/sessions: the
				// "agent" parent is distinctive enough to skip the sniff.
				return true
			}
		}
	}
	if !underSessions {
		// Pi writes <ISO time with dashes>_<id>.jsonl even when
		// --session-dir puts it outside the normal sessions tree.
		if stamp, _, ok := strings.Cut(filepath.Base(path), "_"); ok && len(stamp) == len("2006-01-02T15-04-05-000Z") && stamp[10] == 'T' && stamp[23] == 'Z' {
			return piHeaderSniff(path)
		}
		if os.Getenv("PI_CODING_AGENT_SESSION_DIR") == "" {
			return false
		}
		root, err := ccpaths.SessionsRoot("pi")
		if err != nil || filepath.Dir(path) != filepath.Clean(root) {
			return false
		}
	}
	return piHeaderSniff(path)
}

// piHeaderSniff reports whether the first non-empty line of path is a pi
// session header ({"type":"session",...}). It reads at most one line.
func piHeaderSniff(path string) bool {
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, ccmodel.InitialBufferSize), ccmodel.MaxLineSize)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		var h struct {
			Type string `json:"type"`
		}
		return json.Unmarshal([]byte(line), &h) == nil && h.Type == "session"
	}
	return false
}

// A Decoder reads pi entries in session order. Its zero value expects
// the session header first.
type Decoder struct {
	header  piSessionHeader
	version string
	model   string
	models  map[string]string // active model at each node in the session tree
}

// Started reports whether d has consumed a valid session header.
func (d *Decoder) Started() bool { return d.header.ID != "" }

// Decode converts one pi line. It preserves control records as metadata
// so parent links across model changes and compactions remain meaningful.
func (d *Decoder) Decode(line []byte) (ccmodel.Entry, bool, error) {
	if !d.Started() {
		var h piSessionHeader
		if json.Unmarshal(line, &h) != nil || h.Type != "session" {
			return ccmodel.Entry{}, false, errors.New("pi session missing header")
		}
		if h.ID == "" {
			return ccmodel.Entry{}, false, errors.New("pi session missing id")
		}
		d.header = h
		if h.Version != 0 {
			d.version = strconv.Itoa(h.Version)
		}
		return ccmodel.Entry{
			Type: "session_meta", Subtype: "session_meta", Source: "pi",
			SessionID: h.ID, Timestamp: parsePiTime(h.Timestamp), CWD: h.CWD,
			Version: d.version, Data: bytes.Clone(line),
		}, true, nil
	}
	return d.record(line)
}

// DecodeRecord decodes an individual record without session context.
func DecodeRecord(line []byte) (ccmodel.Entry, error) {
	var d Decoder
	e, _, err := d.record(line)
	return e, err
}

func (d *Decoder) record(line []byte) (ccmodel.Entry, bool, error) {
	var pe piEntry
	if err := json.Unmarshal(line, &pe); err != nil {
		return ccmodel.Entry{}, false, err
	}
	if pe.Type == "" {
		return ccmodel.Entry{}, false, nil
	}

	// In JSON mode, entry_appended wraps a persisted control record and
	// compaction_end reports the result of a successful compaction.
	switch pe.Type {
	case "entry_appended":
		var entry piEntry
		if json.Unmarshal(pe.Entry, &entry) == nil && entry.Type != "" {
			pe = entry
		}
	case "compaction_end":
		var result piEntry
		if json.Unmarshal(pe.Result, &result) == nil && result.Summary != "" {
			pe = result
			pe.Type = "compaction"
		}
	}

	d.selectModel(&pe)
	e := ccmodel.Entry{
		Type: "system", Subtype: pe.Type, Source: "pi", IsMeta: true,
		SessionID: d.header.ID, CWD: d.header.CWD, Version: d.version,
		Timestamp: parsePiTime(pe.Timestamp), UUID: pe.ID, ParentUUID: pe.ParentID.id,
		Data: bytes.Clone(line),
	}
	switch pe.Type {
	case "message", "message_end":
		msg := pe.Message
		if msg == nil {
			return ccmodel.Entry{}, false, nil
		}
		if e.Timestamp.IsZero() && msg.Timestamp != 0 {
			e.Timestamp = time.UnixMilli(msg.Timestamp).UTC()
		}
		switch msg.Role {
		case "system":
			// The first system message declares the tools. Later ones
			// may only update sections, with no visible text at all.
			e.Content = piContentText(msg.Content)
		case "bashExecution":
			// A direct shell command has no assistant tool call.
			e.Subtype, e.Content = msg.Role, msg.Command
		case "user", "assistant", "toolResult":
			if !piMessageEntry(&e, msg) {
				return ccmodel.Entry{}, false, nil
			}
		default:
			// Extensions may add roles outside the built-in set.
			e.Subtype, e.Content = msg.Role, piContentText(msg.Content)
		}
	case "model_change":
		e.Subtype, e.TurnModel = "model_switch", pe.ModelID
	case "thinking_level_change":
		e.Effort = pe.ThinkingLevel
	case "usage":
		e.Operation, e.TurnModel, e.Usage = pe.Kind, pe.Model, pe.Usage.usage()
	case "compaction":
		e.Subtype, e.Summary = "compact_boundary", pe.Summary
		e.CompactMetadata = &ccmodel.CompactMetadata{PreTokens: pe.TokensBefore}
		e.Usage = pe.Usage.usage()
	case "branch_summary":
		e.Summary, e.Usage = pe.Summary, pe.Usage.usage()
	case "session_info", "session_info_changed":
		e.Type, e.CustomTitle = "custom-title", pe.Name
	}
	return e, true, nil
}

// A branch may resume at a node that precedes the latest model change.
// Use its selection for messages without a model. On resume pi can record
// a new model directly on a message without an intervening model_change.
func (d *Decoder) selectModel(pe *piEntry) {
	if pe.ParentID.present {
		d.model = d.models[pe.ParentID.id]
	}
	switch pe.Type {
	case "model_change":
		d.model = pe.ModelID
	case "message", "message_end":
		if m := pe.Message; m != nil && m.Role == "assistant" {
			d.model = cmp.Or(m.Model, d.model)
			m.Model = d.model
		}
	}
	if pe.ID != "" {
		if d.models == nil {
			d.models = make(map[string]string)
		}
		d.models[pe.ID] = d.model
	}
}

func ReadFile(ctx context.Context, path string) ([]ccmodel.Entry, error) {
	entries, _, err := ReadFileFrom(ctx, path, 0)
	return entries, err
}

// ErrTailInvalid reports that an offset is outside the file or is not on a
// line boundary.
var ErrTailInvalid = errors.New("tail offset invalid")

// ReadFileFrom reads entries appended after offset. Read the header for
// session metadata and recover the previous model only if an appended
// assistant message needs it.
func ReadFileFrom(ctx context.Context, path string, offset int64) ([]ccmodel.Entry, int64, error) {
	if err := ctx.Err(); err != nil {
		return nil, 0, err
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, 0, err
	}
	if offset < 0 || offset > info.Size() {
		return nil, 0, ErrTailInvalid
	}
	if offset > 0 {
		var b [1]byte
		if _, err := f.ReadAt(b[:], offset-1); err != nil || b[0] != '\n' {
			return nil, 0, ErrTailInvalid
		}
	}
	return readEntries(ctx, f, info.Size(), offset, false)
}

// Most appended messages name their model. For a branch that resumes at
// an earlier node without doing so, replay the model selections once.
func readEntries(ctx context.Context, f *os.File, size, offset int64, restore bool) ([]ccmodel.Entry, int64, error) {
	var d Decoder
	if offset > 0 {
		sc := scanner(io.NewSectionReader(f, 0, offset))
		for sc.Scan() {
			if err := ctx.Err(); err != nil {
				return nil, 0, err
			}
			if len(bytes.TrimSpace(sc.Bytes())) == 0 {
				continue
			}
			if !d.Started() {
				if _, _, err := d.Decode(sc.Bytes()); err != nil {
					return nil, 0, fmt.Errorf("%w: %s", err, f.Name())
				}
				if !restore {
					break
				}
				continue
			}
			var pe piEntry
			if json.Unmarshal(sc.Bytes(), &pe) == nil {
				d.selectModel(&pe)
			}
		}
		if err := sc.Err(); err != nil {
			return nil, 0, err
		}
	}
	sc := scanner(io.NewSectionReader(f, offset, size-offset))
	var entries []ccmodel.Entry
	for sc.Scan() {
		if err := ctx.Err(); err != nil {
			return nil, 0, err
		}
		if len(bytes.TrimSpace(sc.Bytes())) == 0 {
			continue
		}
		e, ok, err := d.Decode(sc.Bytes())
		if err != nil {
			if !d.Started() {
				return nil, 0, fmt.Errorf("%w: %s", err, f.Name())
			}
			continue
		}
		if !ok {
			continue
		}
		if !restore && offset > 0 && e.Type == "assistant" && e.RequestedModel == "" {
			return readEntries(ctx, f, size, offset, true)
		}
		entries = append(entries, e)
	}
	if err := sc.Err(); err != nil {
		return nil, 0, err
	}
	if !d.Started() {
		return nil, 0, fmt.Errorf("pi session empty: %s", f.Name())
	}
	return entries, size, nil
}

func scanner(r io.Reader) *bufio.Scanner {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, ccmodel.InitialBufferSize), ccmodel.MaxLineSize)
	return sc
}

func (u *piUsage) usage() *ccmodel.Usage {
	if u == nil {
		return nil
	}
	usage := &ccmodel.Usage{
		InputTokens: u.Input, OutputTokens: u.Output, CacheReadInputTokens: u.CacheRead, CacheCreationInputTokens: u.CacheWrite,
	}
	if u.CacheWrite1h > 0 {
		usage.CacheCreation = &ccmodel.CacheCreationDetail{Ephemeral1hInputTokens: u.CacheWrite1h}
	}
	return usage
}

// piMessageEntry maps a completed message into the shared shape.
// Entry.Data retains signatures, diagnostics, nested calls, and other
// provider fields without treating them as additional tool calls.
func piMessageEntry(e *ccmodel.Entry, msg *piMessage) bool {
	blocks := piBlocks(msg)
	if msg.ErrorMessage != "" {
		blocks = append(blocks, ccmodel.ContentBlock{Type: "text", Text: "API Error: " + msg.ErrorMessage})
	}
	if len(blocks) == 0 && msg.Role == "toolResult" {
		return false
	}
	raw, err := json.Marshal(blocks)
	if err != nil {
		return false
	}
	role := msg.Role
	if role == "toolResult" {
		// Normalize tool results to a user-role message carrying a tool_result
		// block, matching how Claude Code records them, so ToolResults() and
		// IsToolResultOnly() recognize them.
		role = "user"
	}

	e.Type, e.IsMeta, e.Subtype = role, false, ""
	e.DurationMs = msg.DurationMs
	e.IsAPIErrorMessage = msg.ErrorMessage != ""
	e.Usage = msg.Usage.usage()
	e.Message = &ccmodel.Message{ID: e.UUID, Role: role, Content: raw, StopReason: msg.StopReason, Usage: e.Usage}
	if msg.Role == "assistant" {
		// A provider may resolve an alias to a concrete model. Some
		// local servers put "keepalive" in the model field of a
		// heartbeat chunk. That value does not identify a model.
		model := msg.Model
		heartbeat := msg.ResponseModel == "keepalive" && strings.HasPrefix(msg.Provider, "omlx")
		if msg.ResponseModel != "" && !heartbeat {
			model = msg.ResponseModel
		}
		e.RequestedModel, e.Message.Model = msg.Model, model
		// Local providers can reuse response IDs across different
		// requests. Keep the session node ID as the accounting key.
		e.RequestID, e.Effort = msg.ResponseID, msg.ThinkingLevel
	}
	return true
}

// piBlocks converts a pi message into canonical content blocks. Tool-result
// messages (role "toolResult") become a single tool_result block; ordinary
// messages map text/thinking/toolCall/image blocks. A tool call is "toolCall"
// from the TypeScript agent and "tool_use" from the Go one.
// Unrecognized blocks remain in Entry.Data.
func piBlocks(msg *piMessage) []ccmodel.ContentBlock {
	if msg.Role == "toolResult" {
		if msg.ToolCallID == "" && !msg.IsError && strings.TrimSpace(piContentText(msg.Content)) == "" {
			return nil
		}
		return []ccmodel.ContentBlock{{
			Type: "tool_result", ToolUseID: msg.ToolCallID, Name: piToolName(msg.ToolName),
			ContentRaw: msg.Content, IsError: msg.IsError,
		}}
	}

	var raw []piBlock
	if json.Unmarshal(msg.Content, &raw) != nil {
		// Content may be a bare string for user/custom messages.
		if text := piContentText(msg.Content); text != "" {
			return []ccmodel.ContentBlock{{Type: "text", Text: text}}
		}
		return nil
	}

	var blocks []ccmodel.ContentBlock
	for _, b := range raw {
		switch b.Type {
		case "text":
			if b.Text != "" {
				blocks = append(blocks, ccmodel.ContentBlock{Type: "text", Text: b.Text})
			}
		case "thinking":
			if b.Thinking != "" {
				blocks = append(blocks, ccmodel.ContentBlock{Type: "thinking", Thinking: b.Thinking})
			}
		case "toolCall", "tool_use": // the TypeScript and Go pi agents differ.
			input := b.Arguments
			if len(input) == 0 {
				input = b.Input
			}
			blocks = append(blocks, ccmodel.ContentBlock{
				Type:  "tool_use",
				ID:    b.ID,
				Name:  piToolName(b.Name),
				Input: input,
			})
		case "tool_result":
			// Go pi puts results in user messages, with nested text
			// blocks and camel-case toolCallId and isError fields.
			id := b.ToolCallID
			if id == "" {
				id = b.ToolUseID
			}
			blocks = append(blocks, ccmodel.ContentBlock{
				Type: "tool_result", ToolUseID: id, ContentRaw: b.Content, IsError: b.IsError,
			})
		case "image":
			blocks = append(blocks, ccmodel.ContentBlock{
				Type:     "image",
				Data:     b.Data,
				MIMEType: b.MIMEType,
			})
		}
	}
	return blocks
}

// piContentText extracts text from a content value that may be a bare string
// or a block array of text blocks (used by user and toolResult messages).
func piContentText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var blocks []piBlock
	if json.Unmarshal(raw, &blocks) != nil {
		return ""
	}
	var parts []string
	for _, b := range blocks {
		switch b.Type {
		case "text":
			if b.Text != "" {
				parts = append(parts, b.Text)
			}
		case "thinking":
			if b.Thinking != "" {
				parts = append(parts, b.Thinking)
			}
		}
	}
	return strings.Join(parts, "\n")
}

// piToolName maps pi's lowercase built-in tool names to the capitalized names
// the rest of cc uses, leaving custom tool names untouched.
func piToolName(name string) string {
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
	case "glob", "find":
		return "Glob"
	case "ls":
		return "LS"
	default:
		return name
	}
}

func parsePiTime(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return time.Time{}
	}
	return t.UTC()
}
