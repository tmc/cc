// Package geminiread loads Gemini CLI snapshots and JSONL journals
// from ~/.gemini/tmp/<project>/chats and its subagent directories.
package geminiread

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/tmc/cc/ccpaths"
	"github.com/tmc/cc/internal/ccmodel"
)

var chatName = regexp.MustCompile(`^session-[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}-[0-9]{2}-.+\.jsonl?$`)

// IsSessionPath recognizes a chat, a nested subagent journal or a dated
// copy of a chat outside the Gemini CLI storage tree.
func IsSessionPath(path string) bool {
	base := filepath.Base(path)
	dir := filepath.Dir(path)
	if strings.HasSuffix(base, ".jsonl") && filepath.Base(filepath.Dir(dir)) == "chats" {
		return true
	}
	if strings.HasPrefix(base, "session-") && (strings.HasSuffix(base, ".json") || strings.HasSuffix(base, ".jsonl")) &&
		(filepath.Base(dir) == "chats" || chatName.MatchString(base)) {
		return true
	}
	// A copied snapshot may have a user-chosen filename. The recorder
	// and ccimport write both header fields before the message array.
	if !strings.HasSuffix(base, ".json") {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	dec := json.NewDecoder(io.LimitReader(f, 8192))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return false
	}
	var sessionID, projectHash string
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return false
		}
		switch key {
		case "sessionId":
			if dec.Decode(&sessionID) != nil {
				return false
			}
		case "projectHash":
			if dec.Decode(&projectHash) != nil {
				return false
			}
		case "kind", "startTime", "lastUpdated":
			var discard string
			if dec.Decode(&discard) != nil {
				return false
			}
		default:
			return false
		}
		if sessionID != "" && projectHash != "" {
			return true
		}
	}
	return false
}

// Superseded reports whether a migrated JSON snapshot has a newer-format
// sibling. Callers opening a specific file can still read either one.
func Superseded(path string) bool {
	if !strings.HasSuffix(path, ".json") {
		return false
	}
	st, err := os.Stat(path + "l")
	return err == nil && st.Mode().IsRegular() && st.Size() > 0
}

type chatFile struct {
	Kind        string        `json:"kind"`
	Summary     string        `json:"summary"`
	Directories []string      `json:"directories"`
	SessionID   string        `json:"sessionId"`
	ProjectHash string        `json:"projectHash"`
	StartTime   string        `json:"startTime"`
	LastUpdated string        `json:"lastUpdated"`
	Messages    []chatMessage `json:"messages"`
}

type chatMessage struct {
	ID             string          `json:"id"`
	Timestamp      string          `json:"timestamp"`
	Type           string          `json:"type"`
	Content        json.RawMessage `json:"content"`
	DisplayContent json.RawMessage `json:"displayContent"`
	Model          string          `json:"model"`
	Thoughts       []chatThought   `json:"thoughts"`
	ToolCalls      []chatToolCall  `json:"toolCalls"`
	Tokens         struct {
		Input    int `json:"input"`
		Output   int `json:"output"`
		Cached   int `json:"cached"`
		Thoughts int `json:"thoughts"`
		Tool     int `json:"tool"`
	} `json:"tokens"`
}

type chatThought struct {
	Subject     string `json:"subject"`
	Description string `json:"description"`
	Timestamp   string `json:"timestamp"`
}

type chatToolCall struct {
	ID      string          `json:"id"`
	Name    string          `json:"name"`
	Args    json.RawMessage `json:"args"`
	Result  json.RawMessage `json:"result"`
	Status  string          `json:"status"`
	AgentID string          `json:"agentId"`
}

// ReadFile loads a Gemini CLI snapshot or JSONL journal.
func ReadFile(ctx context.Context, path string) ([]ccmodel.Entry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if filepath.Ext(path) == ".jsonl" {
		f, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		defer f.Close()
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, ccmodel.InitialBufferSize), ccmodel.MaxLineSize)
		if !sc.Scan() {
			return nil, sc.Err()
		}
		return ReadJournal(ctx, path, sc)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return ReadSnapshot(ctx, path, data)
}

// ReadSession reads a snapshot and returns its recorded session ID.
func ReadSession(ctx context.Context, path string) ([]ccmodel.Entry, string, error) {
	if err := ctx.Err(); err != nil {
		return nil, "", err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, "", err
	}
	return snapshot(ctx, path, data)
}

// DecodeMessage normalizes one message outside a session.
func DecodeMessage(raw json.RawMessage) ([]ccmodel.Entry, error) {
	var m chatMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	entries, err := normalize(context.Background(), "", chatFile{Messages: []chatMessage{m}})
	if err != nil {
		return nil, err
	}
	entries = entries[1:]
	for i := range entries {
		entries[i].SessionID = ""
	}
	return entries, nil
}

// ReadSnapshot decodes a single Gemini CLI JSON document. An empty path
// indicates that no local workspace metadata is available.
func ReadSnapshot(ctx context.Context, path string, data []byte) ([]ccmodel.Entry, error) {
	entries, _, err := snapshot(ctx, path, data)
	return entries, err
}
func snapshot(ctx context.Context, path string, data []byte) ([]ccmodel.Entry, string, error) {
	var sess chatFile
	if err := json.Unmarshal(data, &sess); err != nil {
		return nil, "", fmt.Errorf("geminiread: decode %s: %w", path, err)
	}
	if sess.SessionID == "" && len(sess.Messages) == 0 {
		return nil, "", fmt.Errorf("geminiread: empty session %s", path)
	}

	entries, err := normalize(ctx, path, sess)
	return entries, sess.SessionID, err
}

func normalize(ctx context.Context, path string, sess chatFile) ([]ccmodel.Entry, error) {
	var cwd string
	if path != "" {
		cwd = workspaceFromPath(path, sess.ProjectHash)
	}
	if cwd == "" && len(sess.Directories) > 0 && sess.Kind == "subagent" {
		cwd = sess.Directories[0]
	}
	sid := sess.SessionID
	if sid == "" {
		sid = strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	}

	var entries []ccmodel.Entry
	startTime := parseTime(sess.StartTime)
	if !startTime.IsZero() || cwd != "" || sess.Summary != "" || sess.Kind != "" || path == "" || filepath.Ext(path) == ".jsonl" {
		entries = append(entries, ccmodel.Entry{
			Type:        "session_meta",
			Subtype:     "session_meta",
			CustomTitle: sess.Summary,
			SessionID:   sid,
			Timestamp:   startTime,
			CWD:         cwd,
			Source:      "gemini",
		})
	}

	for index, m := range sess.Messages {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		ts := parseTime(m.Timestamp)
		switch m.Type {
		case "info", "error", "warning":
			entries = append(entries, ccmodel.Entry{
				Type: "system", Subtype: m.Type, IsMeta: true, IsAPIErrorMessage: m.Type == "error",
				SessionID: sid, UUID: m.ID, Timestamp: ts, CWD: cwd, Source: "gemini",
				Content: extractContentText(m.Content), Data: m.Content,
			})
		case "user":
			text := extractContentText(m.Content)
			var original json.RawMessage
			if display := extractContentText(m.DisplayContent); display != "" && display != text {
				original, text = m.Content, display
			}
			if text == "" {
				continue
			}
			// The CLI records workspace and hook instructions as user
			// messages. Keep the context out of prompt counts and titles.
			trimmed := strings.TrimSpace(text)
			if strings.HasPrefix(trimmed, "<session_context>") || strings.HasPrefix(trimmed, "<hook_context>") {
				kind := "session_context"
				if strings.HasPrefix(trimmed, "<hook_context>") {
					kind = "hook_context"
				}
				entries = append(entries, ccmodel.Entry{
					Type: "system", Subtype: kind, IsMeta: true,
					SessionID: sid, UUID: m.ID, Timestamp: ts, CWD: cwd, Source: "gemini",
					Content: text, Data: original,
				})
				continue
			}
			msgContent, _ := json.Marshal([]ccmodel.ContentBlock{{Type: "text", Text: text}})
			entries = append(entries, ccmodel.Entry{
				Type:      "user",
				Data:      original,
				SessionID: sid,
				UUID:      m.ID,
				Timestamp: ts,
				CWD:       cwd,
				Source:    "gemini",
				Message: &ccmodel.Message{
					ID:      m.ID,
					Role:    "user",
					Content: msgContent,
				},
			})

		case "gemini":
			var blocks []ccmodel.ContentBlock
			for _, th := range m.Thoughts {
				tText := strings.TrimSpace(th.Description)
				if th.Subject != "" && tText != "" {
					tText = th.Subject + ": " + tText
				} else if th.Subject != "" {
					tText = th.Subject
				}
				if tText != "" {
					blocks = append(blocks, ccmodel.ContentBlock{
						Type: "thinking",
						Text: tText,
					})
				}
			}
			if text := extractContentText(m.Content); text != "" {
				blocks = append(blocks, ccmodel.ContentBlock{
					Type: "text",
					Text: text,
				})
			}
			var resultBlocks []ccmodel.ContentBlock
			for i, tc := range m.ToolCalls {
				tcID := tc.ID
				if tcID == "" {
					tcID = fmt.Sprintf("%s-tc-%d-%d", sid, index, i)
				}
				blocks = append(blocks, ccmodel.ContentBlock{
					Type:    "tool_use",
					ID:      tcID,
					Name:    normalizeToolName(tc.Name),
					AgentID: tc.AgentID,
					Input:   tc.Args,
					Status:  tc.Status,
				})
				failed := tc.Status == "error" || tc.Status == "failed" || tc.Status == "cancelled" || tc.Status == "canceled"
				if failed || tc.Status == "success" || len(tc.Result) > 0 && string(tc.Result) != "null" {
					resultBlocks = append(resultBlocks, ccmodel.ContentBlock{
						Type:      "tool_result",
						ToolUseID: tcID,
						Content:   extractToolResultText(tc.Result),
						IsError:   failed,
						Status:    tc.Status,
					})
				}
			}
			var usage *ccmodel.Usage
			if m.Tokens.Input > 0 || m.Tokens.Tool > 0 || m.Tokens.Output > 0 || m.Tokens.Cached > 0 || m.Tokens.Thoughts > 0 {
				usage = &ccmodel.Usage{
					InputTokens:          m.Tokens.Input + m.Tokens.Tool,
					OutputTokens:         m.Tokens.Output + m.Tokens.Thoughts,
					CacheReadInputTokens: m.Tokens.Cached,
				}
			}
			if len(blocks) == 0 && usage == nil && m.Model == "" {
				continue
			}
			msgContent, _ := json.Marshal(blocks)
			entries = append(entries, ccmodel.Entry{
				Type:      "assistant",
				SessionID: sid,
				UUID:      m.ID,
				Timestamp: ts,
				CWD:       cwd,
				Source:    "gemini",
				Message: &ccmodel.Message{
					ID:      m.ID,
					Role:    "assistant",
					Content: msgContent,
					Model:   m.Model,
					Usage:   usage,
				},
			})
			if len(resultBlocks) > 0 {
				resContent, _ := json.Marshal(resultBlocks)
				entries = append(entries, ccmodel.Entry{
					Type:      "user",
					SessionID: sid,
					Timestamp: ts,
					CWD:       cwd,
					Source:    "gemini",
					Message: &ccmodel.Message{
						Role:    "user",
						Content: resContent,
					},
				})
			}
		}
	}
	if sess.Kind == "subagent" {
		var parent string
		if path != "" && filepath.Base(filepath.Dir(filepath.Dir(path))) == "chats" {
			parent = filepath.Base(filepath.Dir(path))
		}
		for i := range entries {
			entries[i].AgentID = sid
			entries[i].IsSidechain = true
			entries[i].ParentThreadID = parent
		}
	}
	return entries, nil
}

func normalizeToolName(name string) string {
	switch strings.ToLower(name) {
	case "run_shell_command", "run_command":
		return "Bash"
	case "read_file":
		return "View"
	case "write_file":
		return "Write"
	case "replace", "edit_file":
		return "Edit"
	case "list_directory", "list_dir":
		return "LS"
	case "search_file_content", "grep_search":
		return "Grep"
	case "glob":
		return "Glob"
	case "google_web_search", "web_search":
		return "WebSearch"
	case "web_fetch":
		return "WebFetch"
	default:
		return name
	}
}

func extractContentText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	type part struct {
		Text string `json:"text"`
	}
	var parts []part
	if json.Unmarshal(raw, &parts) != nil {
		var content struct {
			Parts []part `json:"parts"`
		}
		if json.Unmarshal(raw, &content) != nil {
			return ""
		}
		parts = content.Parts
	}
	var texts []string
	for _, part := range parts {
		if part.Text != "" {
			texts = append(texts, part.Text)
		}
	}
	return strings.Join(texts, "\n")
}

func extractToolResultText(raw json.RawMessage) string {
	if string(raw) == "null" {
		return ""
	}
	if text := extractContentText(raw); text != "" {
		return text
	}
	var items []struct {
		FunctionResponse *struct {
			Response json.RawMessage `json:"response"`
		} `json:"functionResponse"`
	}
	if json.Unmarshal(raw, &items) == nil && len(items) > 0 {
		var parts []string
		for _, item := range items {
			if item.FunctionResponse != nil && len(item.FunctionResponse.Response) > 0 {
				var m map[string]any
				if json.Unmarshal(item.FunctionResponse.Response, &m) == nil {
					if out, ok := m["output"].(string); ok && out != "" {
						parts = append(parts, out)
						continue
					}
					if errStr, ok := m["error"].(string); ok && errStr != "" {
						parts = append(parts, errStr)
						continue
					}
				}
				parts = append(parts, string(item.FunctionResponse.Response))
			}
		}
		if len(parts) > 0 {
			return strings.Join(parts, "\n")
		}
	}
	return string(raw)
}

func workspaceFromPath(path, projectHash string) string {
	projectDir := filepath.Dir(filepath.Dir(path))
	if filepath.Base(projectDir) == "chats" {
		projectDir = filepath.Dir(projectDir)
	}
	if b, err := os.ReadFile(filepath.Join(projectDir, ".project_root")); err == nil {
		if s := strings.TrimSpace(string(b)); s != "" {
			return s
		}
	}
	gh, err := ccpaths.GeminiHome()
	if err != nil {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(gh, "projects.json"))
	if err != nil {
		return ""
	}
	var cfg struct {
		Projects map[string]string `json:"projects"`
	}
	if json.Unmarshal(data, &cfg) != nil {
		return ""
	}
	if projectHash != "" {
		for p := range cfg.Projects {
			h := sha256.Sum256([]byte(p))
			if hex.EncodeToString(h[:]) == projectHash {
				return p
			}
		}
	}

	base := filepath.Base(projectDir)
	var match string
	for p, name := range cfg.Projects {
		if p == "" || name != base {
			continue
		}
		if match != "" {
			return ""
		}
		match = p
	}
	return match
}

func parseTime(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		t, err = time.Parse(time.RFC3339, s)
		if err != nil {
			return time.Time{}
		}
	}
	return t.UTC()
}
