// Package codexread decodes Codex CLI rollout lines into the normalized cc
// data model. Codex sessions interleave envelope-typed lines (session_meta,
// response_item, event_msg, ...) with native Claude JSONL, so [Decode] reports
// whether a line was a Codex envelope and lets the caller fall back to a plain
// entry decode when it was not.
//
// This package is internal to cc and imports only ccmodel; cc.ReadFile and the
// streaming Reader dispatch to it.
package codexread

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/tmc/cc/internal/ccmodel"
)

// ReadHeader reads only the opening session_meta of a Codex rollout.
// An empty file or another format returns a zero entry. A later header
// may belong to a copied ancestor, so stop after the first nonblank row.
func ReadHeader(r io.Reader) (ccmodel.Entry, error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(nil, ccmodel.MaxLineSize)
	for sc.Scan() {
		b := bytes.TrimSpace(sc.Bytes())
		if len(b) == 0 {
			continue
		}
		if e, _, ok := Decode(b); ok && e.Subtype == "session_meta" {
			return e, nil
		}
		break
	}
	return ccmodel.Entry{}, sc.Err()
}

// Decode decodes one Codex rollout line. isCodex reports whether the line was a
// recognized Codex envelope type; when it is false the caller should decode the
// line as a plain ccmodel.Entry. When isCodex is true, ok reports whether the
// envelope produced a transcript entry (some recognized types, e.g. reasoning,
// carry no content and yield ok=false).
func Decode(line []byte) (entry ccmodel.Entry, isCodex, ok bool) {
	var env codexEnvelope
	if err := json.Unmarshal(line, &env); err != nil {
		return ccmodel.Entry{}, false, false
	}
	return DecodePayload(env.Type, env.Timestamp, env.Payload)
}

// DecodePayload converts an already decoded envelope. A recognized type must
// carry a payload; otherwise it is a normalized entry for the caller to keep.
func DecodePayload(kind string, timestamp time.Time, payload json.RawMessage) (entry ccmodel.Entry, isCodex, ok bool) {
	env := codexEnvelope{Type: kind, Timestamp: timestamp, Payload: payload}
	if !isCodexEnvelopeType(env.Type) {
		return ccmodel.Entry{}, false, false
	}
	// Normalized entries can use names such as session_meta too. A Codex
	// envelope always carries its data in payload; without one, let the caller
	// decode the line as a plain ccmodel.Entry.
	if len(env.Payload) == 0 {
		return ccmodel.Entry{}, false, false
	}
	switch env.Type {
	case "session_meta":
		e, ok := decodeCodexSessionMeta(env)
		return e, true, ok
	case "turn_context":
		e, ok := decodeCodexTurnContext(env)
		return e, true, ok
	case "token_usage_record":
		e, ok := decodeTokenUsageRecord(env)
		return e, true, ok
	case "realtime_item":
		var item struct{ ID, Type, Text string }
		if json.Unmarshal(payload, &item) != nil {
			return ccmodel.Entry{}, true, false
		}
		// A realtime segment can also appear in the turn transcript.
		e := metadata(env, item.Type)
		e.UUID, e.Content = item.ID, item.Text
		return e, true, true
	case "world_state", "inter_agent_communication_metadata":
		return metadata(env, env.Type), true, true
	case "response_item":
		e, ok := decodeCodexResponseItem(env)
		return e, true, ok
	case "web_search_call":
		e, ok := decodeCodexWebSearch(env)
		return e, true, ok
	case "compacted":
		// latest_token_usage_record is a snapshot, not a new response.
		// Omit the repeated history, retaining the boundary's own IDs.
		var p struct {
			ID     string          `json:"compaction_response_id"`
			Window string          `json:"window_id"`
			Latest json.RawMessage `json:"latest_token_usage_record"`
		}
		if json.Unmarshal(payload, &p) != nil {
			return ccmodel.Entry{}, true, false
		}
		e := metadata(env, "compact_boundary")
		e.UUID, e.RequestID, e.Data = p.Window, p.ID, p.Latest
		if len(p.Latest) != 0 {
			latest, _ := decodeTokenUsageRecord(codexEnvelope{Payload: p.Latest})
			e.UsageTotal = latest.UsageTotal
		}
		return e, true, true
	case "event_msg":
		e, ok := decodeCodexEventMsg(env)
		return e, true, ok
	default:
		// reasoning, ghost_snapshot: recognized but no transcript content.
		return ccmodel.Entry{}, true, false
	}
}

type codexEnvelope struct {
	Timestamp time.Time       `json:"timestamp"`
	Type      string          `json:"type"`
	Payload   json.RawMessage `json:"payload"`
}

func isCodexEnvelopeType(t string) bool {
	switch t {
	case "session_meta", "response_item", "event_msg", "turn_context", "reasoning", "ghost_snapshot", "web_search_call", "compacted",
		"token_usage_record", "world_state", "inter_agent_communication_metadata", "realtime_item":
		return true
	default:
		return false
	}
}

func metadata(env codexEnvelope, subtype string) ccmodel.Entry {
	return ccmodel.Entry{
		Type: "system", Subtype: subtype, IsMeta: true, Source: "codex",
		Timestamp: env.Timestamp, Data: env.Payload,
	}
}

// Recent rollouts identify each billable response, including compactions.
// Keep the payload for its turn and thread totals and reasoning breakdown.
func decodeTokenUsageRecord(env codexEnvelope) (ccmodel.Entry, bool) {
	var p struct {
		ThreadID   string           `json:"thread_id"`
		ResponseID string           `json:"response_id"`
		TurnID     string           `json:"turn_id"`
		Model      string           `json:"model"`
		Usage      *codexTokenUsage `json:"usage"`
		Total      *codexTokenUsage `json:"thread_token_usage"`
	}
	if json.Unmarshal(env.Payload, &p) != nil {
		return ccmodel.Entry{}, false
	}
	e := metadata(env, env.Type)
	e.SessionID, e.RequestID, e.UUID, e.TurnModel = p.ThreadID, p.ResponseID, p.TurnID, p.Model
	if p.Usage != nil {
		e.Usage = p.Usage.usage()
	}
	if p.Total != nil {
		e.UsageTotal = p.Total.usage()
	}
	return e, true
}

func decodeCodexSessionMeta(env codexEnvelope) (ccmodel.Entry, bool) {
	// source is a plain string for top-level sessions ("cli", "vscode") but an
	// object for spawned subagent sessions; decode it as raw JSON so neither
	// shape fails the whole entry.
	var payload struct {
		ID             string          `json:"id"`
		ForkedFromID   string          `json:"forked_from_id"`
		ParentThreadID string          `json:"parent_thread_id"`
		SessionID      string          `json:"session_id"`
		ThreadSource   string          `json:"thread_source"`
		Timestamp      string          `json:"timestamp"`
		CWD            string          `json:"cwd"`
		Originator     string          `json:"originator"`
		Source         json.RawMessage `json:"source"`
		CLIVersion     string          `json:"cli_version"`
		AgentNickname  string          `json:"agent_nickname"`
		AgentRole      string          `json:"agent_role"`
	}
	if err := json.Unmarshal(env.Payload, &payload); err != nil {
		return ccmodel.Entry{}, false
	}

	ts := env.Timestamp
	if ts.IsZero() && payload.Timestamp != "" {
		if parsed, err := time.Parse(time.RFC3339, payload.Timestamp); err == nil {
			ts = parsed
		}
	}

	source, spawn, child := codexSource(payload.Source)
	nickname := firstNonEmptyString(payload.AgentNickname, spawn.AgentNickname)
	role := firstNonEmptyString(payload.AgentRole, spawn.AgentRole)

	return ccmodel.Entry{
		Type:           "system",
		Subtype:        "session_meta",
		SessionID:      cmp.Or(payload.ID, payload.SessionID),
		RootSessionID:  payload.SessionID,
		ThreadSource:   payload.ThreadSource,
		IsSidechain:    child || payload.ThreadSource == "subagent" || payload.ParentThreadID != "",
		Timestamp:      ts,
		CWD:            payload.CWD,
		Version:        payload.CLIVersion,
		Originator:     payload.Originator,
		Source:         source,
		ParentThreadID: cmp.Or(payload.ParentThreadID, spawn.ParentThreadID),
		ForkedFromID:   payload.ForkedFromID,
		AgentNickname:  nickname,
		AgentRole:      role,
	}, true
}

// codexThreadSpawn is the spawn metadata carried by a codex subagent session's
// session_meta at source.subagent.thread_spawn.
type codexThreadSpawn struct {
	ParentThreadID string `json:"parent_thread_id"`
	AgentNickname  string `json:"agent_nickname"`
	AgentRole      string `json:"agent_role"`
}

// codexSource decodes the session_meta "source" field, which is a JSON string
// for top-level sessions and an object for spawned subagents. It returns the
// string form (empty when source is an object) and any thread-spawn metadata.
func codexSource(raw json.RawMessage) (source string, spawn codexThreadSpawn, child bool) {
	if len(raw) == 0 || json.Unmarshal(raw, &source) == nil {
		return source, spawn, false
	}
	var obj struct{ Subagent json.RawMessage }
	if json.Unmarshal(raw, &obj) != nil || len(obj.Subagent) == 0 || string(obj.Subagent) == "null" {
		return "", spawn, false
	}
	// Older review threads use a string instead of a thread_spawn.
	var sub struct {
		ThreadSpawn codexThreadSpawn `json:"thread_spawn"`
	}
	_ = json.Unmarshal(obj.Subagent, &sub)
	return "", sub.ThreadSpawn, true
}

func firstNonEmptyString(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// decodeCodexTurnContext decodes the header Codex writes before each turn. It
// carries the model for a turn. Codex does not repeat it on the messages
// themselves, so the entry hands it to the reader as TurnModel and
// the reader stamps it onto the turn's assistant messages.
func decodeCodexTurnContext(env codexEnvelope) (ccmodel.Entry, bool) {
	var payload struct {
		TurnID string `json:"turn_id"`
		CWD    string `json:"cwd"`
		Model  string `json:"model"`
	}
	if err := json.Unmarshal(env.Payload, &payload); err != nil {
		return ccmodel.Entry{}, false
	}
	if payload.CWD == "" && payload.Model == "" {
		return ccmodel.Entry{}, false
	}
	return ccmodel.Entry{
		Type:      "system",
		Subtype:   "turn_context",
		UUID:      payload.TurnID,
		Timestamp: env.Timestamp,
		CWD:       payload.CWD,
		TurnModel: payload.Model,
		IsMeta:    true,
	}, true
}

func decodeCodexResponseItem(env codexEnvelope) (ccmodel.Entry, bool) {
	var payload struct {
		Type      string          `json:"type"`
		ID        string          `json:"id"`
		Role      string          `json:"role"`
		Phase     string          `json:"phase"`
		Content   json.RawMessage `json:"content"`
		Name      string          `json:"name"`
		Status    string          `json:"status"`
		CallID    string          `json:"call_id"`
		Arguments json.RawMessage `json:"arguments"`
		Input     json.RawMessage `json:"input"`
		Output    json.RawMessage `json:"output"`
	}
	if err := json.Unmarshal(env.Payload, &payload); err != nil {
		return ccmodel.Entry{}, false
	}

	switch payload.Type {
	case "agent_message":
		// The author and recipient are agent paths in the native payload.
		// A peer delivery is not a new user turn or a model completion.
		e := metadata(env, payload.Type)
		e.Content = ccmodel.ExtractAnyText(payload.Content)
		return e, true
	case "additional_tools", "configuration_update":
		return metadata(env, payload.Type), true
	case "message":
		if payload.Role != "user" && payload.Role != "assistant" && payload.Role != "developer" {
			return ccmodel.Entry{}, false
		}
		blocks := codexTextBlocks(payload.Content)
		if len(blocks) == 0 {
			return ccmodel.Entry{}, false
		}
		content, _ := json.Marshal(blocks)
		entryType := payload.Role
		if payload.Role == "developer" {
			entryType = "system"
		}
		entry := ccmodel.Entry{
			Type:      entryType,
			UUID:      payload.ID,
			Timestamp: env.Timestamp,
			Source:    "codex",
			Phase:     payload.Phase,
			Message: &ccmodel.Message{
				Role:    payload.Role,
				Content: content,
			},
		}
		if payload.Role == "developer" || payload.Role == "user" && ccmodel.IsHarnessPreamble(blocks[0].Text) {
			entry.IsMeta = true
		}
		return entry, true

	case "function_call", "custom_tool_call", "tool_search_call":
		toolName := payload.Name
		toolInput := payload.Input
		if payload.Type == "function_call" || payload.Type == "tool_search_call" {
			toolInput = payload.Arguments
		}
		if payload.Type == "tool_search_call" {
			toolName = "tool_search"
		}
		toolUseName := toolName
		if toolName == "exec_command" || toolName == "shell" {
			toolUseName = "Bash"
		}
		normalized := normalizeCodexToolInput(toolName, toolInput)
		content, _ := json.Marshal([]ccmodel.ContentBlock{
			{
				Type:   "tool_use",
				ID:     payload.CallID,
				Name:   toolUseName,
				Input:  normalized,
				Status: payload.Status,
			},
		})
		return ccmodel.Entry{
			Type:      "assistant",
			UUID:      payload.CallID,
			Timestamp: env.Timestamp,
			Source:    "codex",
			Phase:     payload.Phase,
			Message: &ccmodel.Message{
				ID:      payload.CallID,
				Role:    "assistant",
				Content: content,
			},
		}, true

	case "function_call_output", "custom_tool_call_output", "tool_search_output":
		output := payload.Output
		if payload.Type == "tool_search_output" && len(output) == 0 {
			output = env.Payload
		}
		res, status := parseCodexToolOutput(output)
		content, _ := json.Marshal([]ccmodel.ContentBlock{
			{
				Type:      "tool_result",
				ToolUseID: payload.CallID,
				Content:   res.Stdout,
				IsError:   !res.Success,
				Status:    status,
			},
		})
		return ccmodel.Entry{
			Type:      "user",
			UUID:      payload.CallID,
			Timestamp: env.Timestamp,
			Source:    "codex",
			Phase:     payload.Phase,
			Message: &ccmodel.Message{
				Role:    "user",
				Content: content,
			},
			ToolUseResult: res,
		}, true
	case "web_search_call":
		return decodeCodexWebSearch(env)
	case "reasoning", "ghost_snapshot":
		return ccmodel.Entry{}, false
	default:
		return ccmodel.Entry{}, false
	}
}

func decodeCodexWebSearch(env codexEnvelope) (ccmodel.Entry, bool) {
	var payload struct {
		ID     string `json:"id"`
		CallID string `json:"call_id"`
		Query  string `json:"query"`
		URL    string `json:"url"`
		Status string `json:"status"`
		Action struct {
			Type    string   `json:"type"`
			Query   string   `json:"query"`
			Queries []string `json:"queries"`
			URL     string   `json:"url"`
			Pattern string   `json:"pattern"`
		} `json:"action"`
	}
	if err := json.Unmarshal(env.Payload, &payload); err != nil {
		return ccmodel.Entry{}, false
	}
	query := payload.Query
	if query == "" {
		query = payload.Action.Query
	}
	if query == "" && len(payload.Action.Queries) > 0 {
		query = payload.Action.Queries[0]
	}
	url := payload.URL
	if url == "" {
		url = payload.Action.URL
	}
	if query == "" && url == "" && payload.Action.Type == "" {
		return ccmodel.Entry{}, false
	}
	inputFields := map[string]any{}
	if query != "" {
		inputFields["query"] = query
	}
	if url != "" {
		inputFields["url"] = url
	}
	if payload.Action.Type != "" {
		inputFields["action"] = payload.Action.Type
	}
	if len(payload.Action.Queries) > 0 {
		inputFields["queries"] = payload.Action.Queries
	}
	if payload.Action.Pattern != "" {
		inputFields["pattern"] = payload.Action.Pattern
	}
	input, _ := json.Marshal(inputFields)
	id := cmp.Or(payload.CallID, payload.ID)
	content, _ := json.Marshal([]ccmodel.ContentBlock{
		{
			Type:   "tool_use",
			ID:     id,
			Name:   "WebSearch",
			Input:  input,
			Status: payload.Status,
		},
	})
	return ccmodel.Entry{
		Type:      "assistant",
		Subtype:   "web_search_call",
		Source:    "codex",
		UUID:      id,
		Data:      env.Payload,
		Timestamp: env.Timestamp,
		Message: &ccmodel.Message{
			Role:    "assistant",
			Content: content,
		},
	}, true
}

func decodeCodexEventMsg(env codexEnvelope) (ccmodel.Entry, bool) {
	var payload struct {
		Type       string              `json:"type"`
		Reason     string              `json:"reason"`
		TurnID     string              `json:"turn_id"`
		Error      json.RawMessage     `json:"error"`
		RateLimits *ccmodel.RateLimits `json:"rate_limits"`
		Info       struct {
			LastTokenUsage  codexTokenUsage `json:"last_token_usage"`
			TotalTokenUsage codexTokenUsage `json:"total_token_usage"`
		} `json:"info"`
	}
	if err := json.Unmarshal(env.Payload, &payload); err != nil {
		return ccmodel.Entry{}, false
	}
	switch payload.Type {
	case "thread_settings_applied":
		e := metadata(env, payload.Type)
		var prefs struct {
			ThreadID string                 `json:"thread_id"`
			Settings struct{ Model string } `json:"thread_settings"`
		}
		if json.Unmarshal(env.Payload, &prefs) == nil {
			e.SessionID, e.TurnModel = prefs.ThreadID, prefs.Settings.Model
		}
		return e, true
	case "thread_goal_updated", "raw_response_completed":
		// A reviewer can report a separate response on the parent's
		// event stream. It is not usage by the parent model.
		return metadata(env, payload.Type), true
	}
	if payload.Type == "turn_aborted" && payload.Reason == "interrupted" && (len(payload.Error) == 0 || string(payload.Error) == "null") {
		return ccmodel.Entry{
			Type:      "system",
			Subtype:   "turn_aborted",
			Source:    "codex",
			UUID:      payload.TurnID,
			Timestamp: env.Timestamp,
		}, true
	}
	if payload.Type != "token_count" {
		return ccmodel.Entry{}, false
	}
	u := payload.Info.LastTokenUsage.usage()
	if u.InputTokens == 0 && u.OutputTokens == 0 && u.CacheReadInputTokens == 0 {
		u = nil
		if payload.RateLimits == nil {
			return ccmodel.Entry{}, false
		}
	}
	entry := ccmodel.Entry{
		Type:       "system",
		Subtype:    "token_count",
		Source:     "codex",
		Timestamp:  env.Timestamp,
		Usage:      u,
		RateLimits: payload.RateLimits,
	}
	if total := payload.Info.TotalTokenUsage; total.TotalTokens != 0 {
		entry.UsageTotal = total.usage()
	}
	return entry, true
}

// codexTokenUsage is one of the two counters a token_count event reports:
// last_token_usage, the tokens of the request just finished, and
// total_token_usage, the session-to-date running total. InputTokens is
// cache-inclusive here — both CachedInputTokens and CacheWriteInputTokens are
// subsets of it, which the event's own TotalTokens confirms by equalling
// InputTokens+OutputTokens — and is carried through verbatim; see the
// ccmodel.Usage doc comment for where that is normalized. Codex folds reasoning
// tokens into OutputTokens already, so ReasoningOutputTokens is a breakdown,
// not an addend.
type codexTokenUsage struct {
	InputTokens           int `json:"input_tokens"`
	CachedInputTokens     int `json:"cached_input_tokens"`
	CacheWriteInputTokens int `json:"cache_write_input_tokens"`
	OutputTokens          int `json:"output_tokens"`
	ReasoningOutputTokens int `json:"reasoning_output_tokens"`
	TotalTokens           int `json:"total_tokens"`
}

func (c codexTokenUsage) usage() *ccmodel.Usage {
	return &ccmodel.Usage{
		InputTokens:              c.InputTokens,
		OutputTokens:             c.OutputTokens,
		CacheReadInputTokens:     c.CachedInputTokens,
		CacheCreationInputTokens: c.CacheWriteInputTokens,
	}
}

func codexTextBlocks(raw json.RawMessage) []ccmodel.ContentBlock {
	if blocks := decodeCodexContentBlocks(raw); len(blocks) > 0 {
		return blocks
	}
	text := strings.TrimSpace(ccmodel.ExtractAnyText(raw))
	if text == "" {
		return nil
	}
	return []ccmodel.ContentBlock{{Type: "text", Text: text}}
}

func decodeCodexContentBlocks(raw json.RawMessage) []ccmodel.ContentBlock {
	var items []map[string]any
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil
	}
	blocks := make([]ccmodel.ContentBlock, 0, len(items))
	for _, item := range items {
		typ, _ := item["type"].(string)
		switch typ {
		case "input_text", "output_text", "text":
			text, _ := item["text"].(string)
			text = strings.TrimSpace(text)
			if text != "" {
				blocks = append(blocks, ccmodel.ContentBlock{Type: "text", Text: text})
			}
		case "input_image", "image", "local_image":
			block := ccmodel.ContentBlock{Type: typ}
			if s, _ := item["path"].(string); s != "" {
				block.Path = s
			}
			if s, _ := item["file_path"].(string); s != "" {
				block.FilePath = s
			}
			if s, _ := item["image_url"].(string); s != "" {
				block.ImageURL = s
			}
			if s, _ := item["url"].(string); s != "" {
				block.URL = s
			}
			if s, _ := item["data"].(string); s != "" {
				block.Data = s
			}
			if s, _ := item["mime_type"].(string); s != "" {
				block.MIMEType = s
			}
			if s, _ := item["media_type"].(string); s != "" {
				block.MediaType = s
			}
			if block.Path != "" || block.FilePath != "" || block.ImageURL != "" || block.URL != "" || block.Data != "" {
				blocks = append(blocks, block)
			}
		}
	}
	return blocks
}

func normalizeCodexToolInput(name string, raw json.RawMessage) json.RawMessage {
	args := decodeCodexArgument(raw)
	switch name {
	case "exec_command":
		command := ""
		if v, ok := args["cmd"].(string); ok {
			command = strings.TrimSpace(v)
		}
		if command == "" {
			if v, ok := args["command"].(string); ok {
				command = strings.TrimSpace(v)
			}
		}
		input := map[string]string{"command": command}
		if workdir, ok := args["workdir"].(string); ok {
			input["workdir"] = workdir
		}
		b, _ := json.Marshal(input)
		return b

	case "shell":
		command := codexShellCommand(args["command"])
		if command == "" {
			if v, ok := args["command"].(string); ok {
				command = strings.TrimSpace(v)
			}
		}
		input := map[string]string{"command": command}
		if workdir, ok := args["workdir"].(string); ok {
			input["workdir"] = workdir
		}
		b, _ := json.Marshal(input)
		return b
	}

	if len(args) > 0 {
		b, _ := json.Marshal(args)
		return b
	}
	var anyVal any
	if err := json.Unmarshal(raw, &anyVal); err == nil {
		b, _ := json.Marshal(map[string]any{"input": anyVal})
		return b
	}
	b, _ := json.Marshal(map[string]string{"input": string(raw)})
	return b
}

func decodeCodexArgument(raw json.RawMessage) map[string]any {
	var str string
	if err := json.Unmarshal(raw, &str); err == nil {
		raw = json.RawMessage(str)
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err == nil {
		return obj
	}
	return nil
}

func codexShellCommand(v any) string {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case []any:
		parts := make([]string, 0, len(x))
		for _, it := range x {
			if s, ok := it.(string); ok && strings.TrimSpace(s) != "" {
				parts = append(parts, s)
			}
		}
		if len(parts) >= 3 && parts[1] == "-lc" {
			return strings.TrimSpace(parts[2])
		}
		return strings.TrimSpace(strings.Join(parts, " "))
	default:
		return ""
	}
}

// parseCodexToolOutput returns the result used by existing transcript tools
// and a verdict based on the harness markers. Older transcripts contain both
// string and content-array forms of the same output.
func parseCodexToolOutput(raw json.RawMessage) (*ccmodel.ToolUseResult, string) {
	text := strings.TrimSpace(decodeCodexOutputString(raw))
	res := &ccmodel.ToolUseResult{Type: "tool_result", Stdout: text, Status: "success", Success: true}
	header := text
	if len(raw) > 0 && raw[0] == '[' {
		var parts []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(raw, &parts) == nil && len(parts) > 0 && (parts[0].Type == "input_text" || parts[0].Type == "text") {
			header = parts[0].Text
		}
	}
	var wrapper struct {
		Output   string `json:"output"`
		Stderr   string `json:"stderr"`
		Error    string `json:"error"`
		ExitCode *int   `json:"exit_code"`
		Metadata struct {
			ExitCode *int `json:"exit_code"`
		} `json:"metadata"`
	}
	var exit *int
	status := "success"
	wrapped := strings.HasPrefix(header, "{") && json.Unmarshal([]byte(header), &wrapper) == nil &&
		(wrapper.Output != "" || wrapper.Stderr != "" || wrapper.Error != "" || strings.Contains(header, `"exit_code"`))
	if wrapped {
		exit = wrapper.Metadata.ExitCode
		if exit == nil {
			exit = wrapper.ExitCode
		}
		if (exit != nil && *exit != 0) || wrapper.Error != "" {
			status = "error"
		}
	} else {
		status, exit = codexResultStatus(header)
	}

	// Keep the legacy message, including its error flag, for ccerr. The
	// native verdict above uses the status header and recorded exit code.
	if wrapped && header == text {
		res.Stdout = cmp.Or(wrapper.Output, wrapper.Stderr, text)
		if (wrapper.Metadata.ExitCode != nil && *wrapper.Metadata.ExitCode != 0) || wrapper.Error != "" || wrapper.Stderr != "" {
			res.Error = cmp.Or(wrapper.Error, wrapper.Stderr, res.Stdout)
		}
	} else {
		first, _, _ := strings.Cut(text, "\n")
		first = strings.ToLower(first)
		if !strings.HasPrefix(text, "Script completed") && (strings.Contains(first, "error") || strings.Contains(first, "failed") || strings.Contains(first, "panic")) {
			res.Error = text
		}
	}
	if res.Error != "" {
		res.Status, res.Success = "error", false
	}
	if exit != nil {
		res.Task = &ccmodel.TaskResult{ExitCode: exit}
	}
	return res, status
}

// codexResultStatus reads the status line of a native tool reply. The command
// can print anything (including another exit header) in the output body.
func codexResultStatus(text string) (string, *int) {
	first, rest, _ := strings.Cut(text, "\n")
	if strings.HasPrefix(first, "Chunk ID: ") {
		first, rest, _ = strings.Cut(rest, "\n")
	}
	second, _, _ := strings.Cut(rest, "\n")
	switch {
	case first == "Script failed", strings.HasPrefix(first, "apply_patch verification failed:"), strings.HasPrefix(first, "exec_command failed:"), strings.HasPrefix(first, "failed to parse apply_patch:"):
		return "error", nil
	case first == "exec command rejected by user", first == "patch rejected by user", first == "rejected by user":
		return "denied", nil
	case strings.HasPrefix(first, "aborted by user after ") && strings.HasSuffix(first, "s"):
		if _, err := time.ParseDuration(strings.TrimPrefix(first, "aborted by user after ")); err == nil {
			return "interrupted", nil
		}
	}

	code := ""
	switch {
	case strings.HasPrefix(first, "Exit code: ") && strings.HasPrefix(second, "Wall time: "):
		code = strings.TrimPrefix(first, "Exit code: ")
	case strings.HasPrefix(first, "Wall time: "):
		if second == "aborted by user" {
			return "interrupted", nil
		}
		if number, ok := strings.CutPrefix(second, "Process exited with code "); ok {
			code = number
		}
	}
	n, err := strconv.Atoi(code)
	if err != nil {
		return "success", nil
	}
	if n != 0 {
		return "error", &n
	}
	return "success", &n
}

func decodeCodexOutputString(raw json.RawMessage) string {
	var str string
	if err := json.Unmarshal(raw, &str); err == nil {
		return str
	}
	var anyVal any
	if err := json.Unmarshal(raw, &anyVal); err == nil {
		b, _ := json.Marshal(anyVal)
		return string(b)
	}
	return string(raw)
}
