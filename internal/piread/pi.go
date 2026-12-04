// Package piread decodes pi (pi-coding-agent) JSONL session files into the
// normalized cc data model. pi stores one session per file under
// <agent-dir>/sessions, with tool results recorded as their own entries; this
// package normalizes that layout. [ReadFile] reads a file and [IsSessionPath]
// recognizes one.
//
// This package is internal to cc and imports only ccmodel; cc.ReadFile
// dispatches to it by path.
package piread

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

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

type piEntry struct {
	Type     string `json:"type"`
	ID       string `json:"id"`
	ParentID string `json:"parentId"`
	// Timestamp is the envelope RFC3339 time. It is authoritative: pi also
	// records an inner message.timestamp (epoch millis) that can diverge from
	// the envelope by several seconds, so piMessage deliberately omits it.
	Timestamp    string     `json:"timestamp"`
	Message      *piMessage `json:"message"`
	TokensBefore int        `json:"tokensBefore"`
}

type piMessage struct {
	Role       string          `json:"role"`
	Content    json.RawMessage `json:"content"`
	Model      string          `json:"model"`
	Usage      *piUsage        `json:"usage"`
	StopReason string          `json:"stopReason"`
	ToolCallID string          `json:"toolCallId"`
	IsError    bool            `json:"isError"`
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
	Input      int
	Output     int
	CacheRead  int
	CacheWrite int
}

func (u *piUsage) UnmarshalJSON(data []byte) error {
	var raw struct {
		Input      *int `json:"input"`
		Output     *int `json:"output"`
		CacheRead  *int `json:"cacheRead"`
		CacheWrite *int `json:"cacheWrite"`

		InputTokens      int `json:"InputTokens"`
		OutputTokens     int `json:"OutputTokens"`
		CacheReadTokens  int `json:"CacheReadTokens"`
		CacheWriteTokens int `json:"CacheWriteTokens"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*u = piUsage{
		Input:      raw.InputTokens,
		Output:     raw.OutputTokens,
		CacheRead:  raw.CacheReadTokens,
		CacheWrite: raw.CacheWriteTokens,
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
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Thinking  string          `json:"thinking"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
	Data      string          `json:"data"`
	MIMEType  string          `json:"mimeType"`
}

// IsSessionPath reports whether path is a pi session file. The fast path
// matches pi's default ~/.pi/agent/sessions/<project>/<file>.jsonl layout
// without I/O. For other layouts (a PI_CODING_AGENT_DIR override that is not
// named "agent"), it falls back to sniffing the first line for a pi session
// header, which positively distinguishes pi files from Claude/Codex .jsonl
// files that share the .jsonl extension. The sniff only runs for .jsonl files
// sitting under a "sessions" directory, so the common case stays cheap.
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
		return false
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

func ReadFile(ctx context.Context, path string) ([]ccmodel.Entry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	lines, err := readPiLines(ctx, f)
	if err != nil {
		return nil, err
	}
	if len(lines) == 0 {
		return nil, fmt.Errorf("pi session empty: %s", path)
	}

	var header piSessionHeader
	if err := json.Unmarshal(lines[0], &header); err != nil || header.Type != "session" {
		return nil, fmt.Errorf("pi session missing header: %s", path)
	}
	sessionID := header.ID
	if sessionID == "" {
		return nil, fmt.Errorf("pi session missing id: %s", path)
	}

	version := ""
	if header.Version != 0 {
		version = strconv.Itoa(header.Version)
	}
	entries := []ccmodel.Entry{{
		Type:      "session_meta",
		Subtype:   "session_meta",
		SessionID: sessionID,
		Timestamp: parsePiTime(header.Timestamp),
		CWD:       header.CWD,
		Version:   version,
		Source:    "pi",
	}}

	for _, line := range lines[1:] {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		var pe piEntry
		if json.Unmarshal(line, &pe) != nil {
			continue
		}
		entry, ok := pe.normalize(header, version)
		if !ok {
			continue
		}
		entries = append(entries, entry)
	}
	return entries, nil
}

// ErrTailInvalid reports that an offset is outside the file or is not on a
// line boundary.
var ErrTailInvalid = errors.New("tail offset invalid")

// ReadFileFrom reads messages appended after offset. Offset must be at a line
// boundary returned by a previous call. Pi's header is read separately so the
// appended messages retain the session metadata needed for normalization.
func ReadFileFrom(ctx context.Context, path string, offset int64) ([]ccmodel.Entry, int64, error) {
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
	if offset == 0 {
		entries, err := ReadFile(ctx, path)
		return entries, info.Size(), err
	}
	var b [1]byte
	if _, err := f.ReadAt(b[:], offset-1); err != nil || b[0] != '\n' {
		return nil, 0, ErrTailInvalid
	}
	header, version, err := readHeader(path)
	if err != nil {
		return nil, 0, err
	}
	if _, err := f.Seek(offset, 0); err != nil {
		return nil, 0, err
	}
	s := bufio.NewScanner(f)
	s.Buffer(make([]byte, ccmodel.InitialBufferSize), ccmodel.MaxLineSize)
	var entries []ccmodel.Entry
	for s.Scan() {
		if err := ctx.Err(); err != nil {
			return nil, 0, err
		}
		var entry piEntry
		if json.Unmarshal(s.Bytes(), &entry) != nil {
			continue
		}
		if normalized, ok := entry.normalize(header, version); ok {
			entries = append(entries, normalized)
		}
	}
	if err := s.Err(); err != nil {
		return nil, 0, err
	}
	return entries, info.Size(), nil
}

func readHeader(path string) (piSessionHeader, string, error) {
	f, err := os.Open(path)
	if err != nil {
		return piSessionHeader{}, "", err
	}
	defer f.Close()
	s := bufio.NewScanner(f)
	s.Buffer(make([]byte, ccmodel.InitialBufferSize), ccmodel.MaxLineSize)
	if !s.Scan() {
		return piSessionHeader{}, "", fmt.Errorf("pi session empty: %s", path)
	}
	var header piSessionHeader
	if err := json.Unmarshal(s.Bytes(), &header); err != nil || header.Type != "session" || header.ID == "" {
		return piSessionHeader{}, "", fmt.Errorf("pi session missing header: %s", path)
	}
	version := ""
	if header.Version != 0 {
		version = strconv.Itoa(header.Version)
	}
	return header, version, nil
}

// DecodeRecord normalizes a single pi JSONL record for display. The session
// header and unrecognized control records keep their native types.
func DecodeRecord(raw []byte) (ccmodel.Entry, error) {
	var pe piEntry
	if err := json.Unmarshal(raw, &pe); err != nil {
		return ccmodel.Entry{}, err
	}
	if entry, ok := pe.normalize(piSessionHeader{}, ""); ok {
		return entry, nil
	}
	return ccmodel.Entry{Type: pe.Type, Source: "pi"}, nil
}

func (pe piEntry) normalize(header piSessionHeader, version string) (ccmodel.Entry, bool) {
	entry := ccmodel.Entry{
		SessionID:  header.ID,
		UUID:       pe.ID,
		ParentUUID: pe.ParentID,
		Timestamp:  parsePiTime(pe.Timestamp),
		CWD:        header.CWD,
		Version:    version,
		Source:     "pi",
	}
	if pe.Type == "compaction" {
		entry.Type = "system"
		entry.Subtype = "compact_boundary"
		entry.CompactMetadata = &ccmodel.CompactMetadata{PreTokens: pe.TokensBefore}
		return entry, true
	}
	msg := pe.Message
	if pe.Type != "message" || msg == nil {
		return ccmodel.Entry{}, false
	}
	blocks := piBlocks(msg)
	if msg.ErrorMessage != "" {
		blocks = append(blocks, ccmodel.ContentBlock{Type: "text", Text: "API Error: " + msg.ErrorMessage})
	}
	// A terminal assistant message may record only the stop reason.
	terminal := msg.Role == "assistant" && (msg.StopReason == "error" || msg.StopReason == "aborted")
	if len(blocks) == 0 && !terminal {
		return ccmodel.Entry{}, false
	}
	raw, err := json.Marshal(blocks)
	if err != nil {
		return ccmodel.Entry{}, false
	}

	role := msg.Role
	if role == "toolResult" {
		// Normalize tool results to a user-role message carrying a tool_result
		// block, matching how Claude Code records them, so ToolResults() and
		// IsToolResultOnly() recognize them.
		role = "user"
	}

	var usage *ccmodel.Usage
	if msg.Usage != nil {
		usage = &ccmodel.Usage{
			InputTokens:              msg.Usage.Input,
			OutputTokens:             msg.Usage.Output,
			CacheReadInputTokens:     msg.Usage.CacheRead,
			CacheCreationInputTokens: msg.Usage.CacheWrite,
		}
	}

	entry.Type = role
	// Both aborted and failed requests may carry an error message. Keep
	// this diagnostic marker and the native stop reason independently.
	entry.IsAPIErrorMessage = msg.ErrorMessage != ""
	entry.Usage = usage
	entry.Message = &ccmodel.Message{
		ID:         pe.ID,
		Role:       role,
		Content:    raw,
		Model:      msg.Model,
		StopReason: msg.StopReason,
		Usage:      usage,
	}
	return entry, true
}

// piBlocks converts a pi message into canonical content blocks. Tool-result
// messages (role "toolResult") become a single tool_result block; ordinary
// messages map text/thinking/toolCall/image blocks. A tool call is "toolCall"
// from the TypeScript agent and "tool_use" from the Go one; a message whose
// only block is one the switch does not know yields no blocks and is dropped.
func piBlocks(msg *piMessage) []ccmodel.ContentBlock {
	if msg.Role == "toolResult" {
		content := strings.TrimSpace(piContentText(msg.Content))
		// Drop a tool result that carries nothing useful (no id, no content,
		// no error) rather than emit an empty block.
		if content == "" && msg.ToolCallID == "" && !msg.IsError {
			return nil
		}
		return []ccmodel.ContentBlock{{
			Type:      "tool_result",
			ToolUseID: msg.ToolCallID,
			Content:   content,
			IsError:   msg.IsError,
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
			blocks = append(blocks, ccmodel.ContentBlock{
				Type:  "tool_use",
				ID:    b.ID,
				Name:  piToolName(b.Name),
				Input: b.Arguments,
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

// readPiLines reads the non-empty JSONL lines of a pi session file, using the
// same generous line buffer cc applies to other session files.
func readPiLines(ctx context.Context, f *os.File) ([]json.RawMessage, error) {
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, ccmodel.InitialBufferSize), ccmodel.MaxLineSize)

	var lines []json.RawMessage
	n := 0
	for sc.Scan() {
		n++
		if n%256 == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		b := sc.Bytes()
		if len(strings.TrimSpace(string(b))) == 0 {
			continue
		}
		line := make([]byte, len(b))
		copy(line, b)
		lines = append(lines, line)
	}
	return lines, sc.Err()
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
