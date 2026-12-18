// Package antigravityread decodes Google Antigravity (agy) session directories
// and transcript logs into the normalized cc data model.
//
// Antigravity stores sessions as directories containing task artifacts and
// structured JSONL step logs. This package normalizes those logs or fallback
// task files into canonical ccmodel.Entry and ccmodel.Message shapes.
package antigravityread

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/tmc/cc/internal/ccmodel"
)

// IsSessionPath reports whether path is an Antigravity session directory or a
// transcript JSONL file.
func IsSessionPath(path string) bool {
	if ChunkDir(path) != "" {
		return true
	}
	info, err := os.Stat(path)
	if err == nil && info.IsDir() {
		if _, transcript := TranscriptFile(path); transcript != nil {
			return true
		}
		if _, err := os.Stat(filepath.Join(path, "task.md")); err == nil {
			return true
		}
		if _, err := os.Stat(filepath.Join(path, "agent_prompt.md")); err == nil {
			return true
		}
		return false
	}
	base := filepath.Base(path)
	if base == "transcript.jsonl" || base == "transcript_full.jsonl" {
		dir := filepath.Dir(path)
		if filepath.Base(dir) == "logs" {
			parentDir := filepath.Dir(dir)
			if filepath.Base(parentDir) == ".system_generated" {
				return true
			}
		}
	}
	return false
}

// TranscriptFile returns the preferred transcript in dir and its file info.
// If neither transcript exists, it returns an empty path and nil.
func TranscriptFile(dir string) (string, os.FileInfo) {
	for _, name := range []string{
		"transcript_full.jsonl", "transcript.jsonl",
		"chunks/transcript_full/00000000.jsonl", "chunks/transcript/00000000.jsonl",
	} {
		path := filepath.Join(dir, ".system_generated", "logs", name)
		info, err := os.Stat(path)
		if err == nil && info.Mode().IsRegular() {
			return path, info
		}
	}
	return "", nil
}

type agStep struct {
	compactOnly     bool
	StepIndex       int             `json:"step_index"`
	Source          string          `json:"source"`
	Type            string          `json:"type"`
	Status          string          `json:"status"`
	CreatedAt       string          `json:"created_at"`
	Model           string          `json:"model,omitempty"`
	InputTokens     int             `json:"input_tokens,omitempty"`
	CacheReadTokens int             `json:"cache_read_tokens,omitempty"`
	OutputTokens    int             `json:"output_tokens,omitempty"`
	Content         string          `json:"content,omitempty"`
	Thinking        string          `json:"thinking,omitempty"`
	ToolCalls       []agToolCall    `json:"tool_calls,omitempty"`
	TruncatedFields []string        `json:"truncated_fields,omitempty"`
	Error           string          `json:"error,omitempty"`
	ErrorCode       int             `json:"error_code,omitempty"`
	ExitCode        *int            `json:"exit_code,omitempty"`
	Media           json.RawMessage `json:"media,omitempty"`
}

type agToolCall struct {
	Name string          `json:"name"`
	Args json.RawMessage `json:"args"`
}

type pendingToolCall struct {
	id        string
	name      string
	questions []string // ask_question question texts, for pairing answers
}

// askQuestions extracts the question texts from ask_question args, whose
// "questions" field arrives double-encoded (a JSON string holding a JSON
// array).
func askQuestions(args json.RawMessage) []string {
	var w struct {
		Questions json.RawMessage `json:"questions"`
	}
	if json.Unmarshal(args, &w) != nil || len(w.Questions) == 0 {
		return nil
	}
	raw := w.Questions
	var s string
	if json.Unmarshal(raw, &s) == nil {
		raw = json.RawMessage(s)
	}
	var qs []struct {
		Question string `json:"question"`
	}
	if json.Unmarshal(raw, &qs) != nil {
		return nil
	}
	var out []string
	for _, q := range qs {
		out = append(out, q.Question)
	}
	return out
}

// askAnswerRe matches the "A1: label" lines an ASK_QUESTION step records.
var askAnswerRe = regexp.MustCompile(`(?m)^A(\d+): (.*)$`)

// parseAskAnswers pairs an ASK_QUESTION step's "A<n>: label" lines with the
// asked questions, producing the same answered shape Claude Code persists.
func parseAskAnswers(questions []string, content string) *ccmodel.ToolUseResult {
	ms := askAnswerRe.FindAllStringSubmatch(content, -1)
	if len(ms) == 0 {
		return nil
	}
	res := &ccmodel.ToolUseResult{Type: "tool_result", Answers: make(map[string]string)}
	for _, q := range questions {
		res.Questions = append(res.Questions, ccmodel.AskedQuestion{Question: q})
	}
	for _, m := range ms {
		i, _ := strconv.Atoi(m[1])
		key := fmt.Sprintf("A%s", m[1])
		if i >= 1 && i <= len(questions) {
			key = questions[i-1]
		}
		res.Answers[key] = m[2]
	}
	return res
}

// ReadFile reads and parses an Antigravity session from a directory or a
// transcript file.
func ReadFile(ctx context.Context, path string) ([]ccmodel.Entry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}

	sessionDir := SessionDir(path)
	directory := info.IsDir() && ChunkDir(path) == ""
	if directory {
		path, _ = TranscriptFile(sessionDir)
		if path == "" {
			return readLegacySession(ctx, sessionDir)
		}
	}
	steps, err := readSteps(ctx, path)
	if err != nil {
		return nil, err
	}
	return normalizeSteps(ctx, sessionDir, path, steps, directory)
}

// ReadTranscript reads one explicit log with the same workspace, roster
// and sidecar lookup as ReadFile. The scanner must be before the first row.
func ReadTranscript(ctx context.Context, path string, sc *bufio.Scanner) ([]ccmodel.Entry, error) {
	steps, err := scanSteps(ctx, sc, compactTranscript(path))
	if err != nil {
		return nil, err
	}
	return normalizeSteps(ctx, SessionDir(path), path, steps, false)
}

func normalizeSteps(ctx context.Context, sessionDir, path string, steps []agStep, directory bool) ([]ccmodel.Entry, error) {
	logs := filepath.Join(sessionDir, ".system_generated", "logs")
	if compactTranscript(path) {
		full := filepath.Join(logs, "transcript_full.jsonl")
		if _, err := os.Stat(full); os.IsNotExist(err) {
			full = filepath.Join(logs, "chunks", "transcript_full")
		}
		if _, err := os.Stat(full); err == nil {
			all, err := readSteps(ctx, full)
			if err != nil {
				return nil, err
			}
			byKey := make(map[string][]agStep)
			for _, step := range all {
				k := antigravityStepKey(step)
				byKey[k] = append(byKey[k], step)
			}
			restoreTruncatedFields(steps, byKey)
		}
	} else if directory {
		// Explicit files preserve the rows in that file. A session directory
		// also has evidence from the compact log, sometimes a few steps ahead.
		var err error
		steps, err = supplementSteps(ctx, steps, filepath.Join(logs, "transcript.jsonl"))
		if err != nil {
			return nil, err
		}
	}

	cwd := antigravityWorkspace(sessionDir)
	if cwd == "" {
		cwd = recordedWorkspace(sessionDir)
	}
	if cwd == "" {
		cwd = extractFallbackCWD(steps)
	}

	var entries []ccmodel.Entry
	sessionID := antigravitySessionID(filepath.Base(sessionDir))
	decoder := StepDecoder{sessionID: sessionID, sessionDir: sessionDir}
	for seq, step := range steps {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		e, err := decoder.entry(seq, step)
		if err != nil {
			return nil, fmt.Errorf("%s: step %d: %w", path, step.StepIndex, err)
		}
		if len(entries) == 0 {
			entries = append(entries, ccmodel.Entry{
				Type:      "session_meta",
				Subtype:   "session_meta",
				SessionID: sessionID,
				Timestamp: e.Timestamp,
				CWD:       cwd,
				Source:    "antigravity",
			})
		}
		e.SessionID, e.CWD = sessionID, cwd
		entries = append(entries, e)
	}

	// The lead has a team name only. A worker also carries its board
	// name, conversation ID and parent, even when opened on its own.
	if m, ok := SwarmMembership(sessionDir); ok {
		if m.Role != "coordinator" && len(entries) > 0 {
			if fork, ok := m.forks()[filepath.Base(sessionDir)]; ok {
				entries[0].ForkedFromID = antigravitySessionID(fork.source)
				entries[0].Timestamp = fork.at
				for i, e := range entries[1:] {
					if e.Timestamp.IsZero() || !e.Timestamp.Before(fork.at) {
						break
					}
					entries[i+1].Inherited = true
				}
			}
		}
		for i := range entries {
			entries[i].TeamName = m.SwarmID
			if m.Role != "coordinator" {
				entries[i].AgentName = m.Name
				entries[i].AgentRole = m.subagentType
				entries[i].AgentID = filepath.Base(sessionDir)
				entries[i].ParentThreadID = antigravitySessionID(filepath.Base(m.coordinatorDir))
			}
		}
	}
	return entries, nil
}

// A StepDecoder pairs each result with its call in transcript order. Its
// zero value starts a new transcript.
type StepDecoder struct {
	inbox      []inboxMessage
	pending    []pendingToolCall
	sessionID  string
	sessionDir string
}

// Decode normalizes one complete step from a transcript_full.jsonl stream.
// The ordinal disambiguates repeated native step indexes.
func (d *StepDecoder) Decode(seq int, raw []byte) (ccmodel.Entry, error) {
	var step agStep
	if err := json.Unmarshal(raw, &step); err != nil {
		return ccmodel.Entry{}, err
	}
	return d.entry(seq, step)
}

func (d *StepDecoder) entry(seq int, step agStep) (ccmodel.Entry, error) {
	e := ccmodel.Entry{
		Source:    "antigravity",
		Timestamp: parseTime(step.CreatedAt),
		Antigravity: &ccmodel.AntigravityStep{
			StepIndex: step.StepIndex, Type: step.Type, Source: step.Source, CompactOnly: step.compactOnly,
			Status: step.Status, Error: step.Error, ErrorCode: step.ErrorCode,
			ExitCode: step.ExitCode, Media: step.Media, TruncatedFields: step.TruncatedFields,
		},
	}
	var usage *ccmodel.Usage
	if step.InputTokens != 0 || step.CacheReadTokens != 0 || step.OutputTokens != 0 {
		usage = &ccmodel.Usage{
			InputTokens:          step.InputTokens,
			CacheReadInputTokens: step.CacheReadTokens,
			OutputTokens:         step.OutputTokens,
		}
	}

	// A system error is an API diagnostic, even when it arrives between
	// a tool call and its result. Older tool errors use source MODEL.
	systemError := step.Type == "ERROR_MESSAGE" && step.Source == "SYSTEM"
	if len(d.pending) > 0 && !systemError && isToolResultStep(step.Type, d.pending[0].name) {
		tc := d.pending[0]
		d.pending = d.pending[1:]
		if step.Type == "GENERIC" {
			step.Content = restoreStepOutput(d.sessionDir, e.Antigravity, step.Content)
		}
		toolResult(&e, tc, step)
		return e, nil
	}

	switch strings.ToUpper(step.Type) {
	case "USER_INPUT":
		e.Type = "user"
		e.Message = textMessage("user", step.Content)
	case "PLANNER_RESPONSE":
		var blocks []ccmodel.ContentBlock
		if step.Thinking != "" {
			blocks = append(blocks, ccmodel.ContentBlock{Type: "thinking", Text: step.Thinking})
		}
		if step.Content != "" {
			blocks = append(blocks, ccmodel.ContentBlock{Type: "text", Text: step.Content})
		}
		if len(step.ToolCalls) > 0 {
			d.pending = nil
		}
		// Member transcripts have independent step counters. Namespace IDs
		// by conversation so a merged swarm cannot pair two members' calls.
		responseID := fmt.Sprintf("%s-response-%d", d.sessionID, seq)
		for i, tc := range step.ToolCalls {
			id := fmt.Sprintf("%s-%d", responseID, i)
			input := cleanArgs(tc.Args)
			d.pending = append(d.pending, pendingToolCall{id: id, name: tc.Name, questions: askQuestions(input)})
			blocks = append(blocks, ccmodel.ContentBlock{
				Type: "tool_use", ID: id, Name: normalizeToolName(tc.Name), Input: input,
			})
		}
		content, err := json.Marshal(blocks)
		if err != nil {
			return ccmodel.Entry{}, fmt.Errorf("encode planner response: %w", err)
		}
		e.Type = "assistant"
		e.IsAPIErrorMessage = step.Status == "ERROR"
		e.Message = &ccmodel.Message{ID: responseID, Role: "assistant", Content: content, Model: step.Model, Usage: usage}
	case "ERROR_MESSAGE":
		text := step.Content
		if text == "" && step.Error != "" {
			text = "Error: " + step.Error
		}
		e.Type, e.Subtype = "assistant", "error_message"
		e.IsAPIErrorMessage = true
		e.Message = textMessage("assistant", text)
	default:
		e.Type, e.Subtype = "system", strings.ToLower(step.Type)
		e.IsMeta, e.Content, e.Usage = true, step.Content, usage
		switch e.Subtype {
		case "compaction", "compaction_boundary", "checkpoint":
			e.Subtype = "compact_boundary"
		case "system_message":
			if step.Source == "SYSTEM" {
				systemNotice(&e)
				d.restoreMessage(&e)
			}
		}
	}
	return e, nil
}

// Even transcript_full.jsonl can contain a preview instead of the
// tool result. Read only the conventional file for this step in this
// conversation. The URI in a copied transcript can name a different host.
func restoreStepOutput(dir string, step *ccmodel.AntigravityStep, text string) string {
	const prefix = "The tool's output was truncated due to being too long. You can find the full output in a file at "
	body := ResultBody(text)
	ref, ok := strings.CutPrefix(body, prefix)
	if !ok {
		return text
	}
	line, _, _ := strings.Cut(ref, "\n")
	step.OutputURI = strings.TrimSuffix(strings.TrimSpace(line), ".")
	path := fmt.Sprintf(".system_generated/steps/%d/output.txt", step.StepIndex)
	if dir == "" || !strings.HasSuffix(step.OutputURI, "/"+path) {
		return text
	}
	f, err := os.OpenInRoot(dir, filepath.FromSlash(path))
	if err != nil {
		return text
	}
	defer f.Close()
	// The normalized line carries both a tool_result and stdout, with
	// JSON escaping. Leave room for both and keep oversized previews.
	const limit = ccmodel.MaxLineSize / 8
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return text
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || len(data) > limit {
		return text
	}
	step.OutputRestored = true
	return string(data)
}

func textMessage(role, text string) *ccmodel.Message {
	content, _ := json.Marshal([]ccmodel.ContentBlock{{Type: "text", Text: text}})
	return &ccmodel.Message{Role: role, Content: content}
}

var (
	boardReminder = regexp.MustCompile(`^\[board\] the latest message is #([0-9]+) \(you have read up to #([0-9]+)\)\.`)
	quotaWarning  = regexp.MustCompile(`^\[quota\] model (\S+) is low on quota \(([0-9]+%) remaining, resets at ([^)]+)\)`)
	messageHeader = regexp.MustCompile(`^\[Message\] timestamp=(\S+) sender=(\S+) priority=(\S+) content=`)
)

// systemNotice handles the outer envelope only. Quoted messages, task
// output and examples in a brief must never change a worker's state.
func systemNotice(e *ccmodel.Entry) {
	step := e.Antigravity
	text := strings.TrimSpace(e.Content)
	if _, body, ok := strings.Cut(text, "<SYSTEM_MESSAGE>\n"); ok {
		text = strings.TrimSuffix(body, "\n</SYSTEM_MESSAGE>")
	}
	if model := switchedModel(text); model != "" {
		e.Subtype, e.TurnModel = "model_switch", model
	} else if m := boardReminder.FindStringSubmatch(text); m != nil {
		head, err1 := strconv.Atoi(m[1])
		read, err2 := strconv.Atoi(m[2])
		if err1 == nil && err2 == nil {
			e.Subtype = "board_reminder"
			step.BoardHead, step.LastReadSeq = &head, &read
		}
	} else if strings.HasPrefix(text, "[board] nothing has been posted yet.") {
		e.Subtype, step.BoardHead = "board_reminder", new(int)
	} else if m := quotaWarning.FindStringSubmatch(text); m != nil {
		e.Subtype, e.TurnModel = "quota_warning", m[1]
		step.QuotaRemaining, step.QuotaResets = m[2], m[3]
	} else if m := messageHeader.FindStringSubmatch(text); m != nil {
		step.SentAt, _ = time.Parse(time.RFC3339Nano, m[1])
		step.Sender, step.Priority = m[2], m[3]
	}
}

// The harness sends this notice to a worker before it tries the new
// model. The next planner response may still use a different model.
func switchedModel(content string) string {
	model, ok := strings.CutPrefix(strings.TrimSpace(content), "The coordinator switched you to the model ")
	if !ok {
		return ""
	}
	model, _, _ = strings.Cut(model, ". ")
	model = strings.TrimSuffix(model, ".")
	if strings.ContainsAny(model, " \t\r\n<>") {
		return ""
	}
	return model
}

func readSteps(ctx context.Context, path string) ([]agStep, error) {
	f, err := OpenTranscript(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return scanSteps(ctx, bufio.NewScanner(f), compactTranscript(path))
}

func scanSteps(ctx context.Context, sc *bufio.Scanner, compact bool) ([]agStep, error) {
	sc.Buffer(make([]byte, ccmodel.InitialBufferSize), ccmodel.MaxLineSize)

	// The compact transcript JSON-encodes each argument value.
	var steps []agStep
	for sc.Scan() {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		line := sc.Bytes()
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}

		var step agStep
		if err := json.Unmarshal(line, &step); err != nil {
			continue
		}
		if compact {
			for i := range step.ToolCalls {
				step.ToolCalls[i].Args = decodeArgValues(step.ToolCalls[i].Args)
			}
		}
		steps = append(steps, step)
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}

	return steps, nil
}

// supplementSteps admits extra compact rows only when the full log is an
// unambiguous ordered subsequence. Indexes can repeat across restarts.
// The full log wins for every shared row, including truncated tool calls.
func supplementSteps(ctx context.Context, full []agStep, path string) ([]agStep, error) {
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return full, nil
	}
	if err != nil {
		return nil, err
	}
	if n := bytes.Count(bytes.TrimSpace(data), []byte{'\n'}) + 1; n <= len(full) {
		return full, nil
	}
	compact, err := scanSteps(ctx, bufio.NewScanner(bytes.NewReader(data)), true)
	if err != nil || len(compact) <= len(full) {
		return full, err
	}
	same := func(a, b agStep) bool {
		return a.StepIndex == b.StepIndex && a.Type == b.Type && a.CreatedAt == b.CreatedAt && a.Source == b.Source
	}
	j := 0
	for i := range compact {
		if j < len(full) && same(compact[i], full[j]) {
			compact[i] = full[j]
			j++
		} else {
			compact[i].compactOnly = true
		}
	}
	if j != len(full) {
		return full, nil
	}
	// Greedy matches from the end must pick the same rows.
	for i := len(compact) - 1; i >= 0 && j > 0; i-- {
		if same(compact[i], full[j-1]) {
			if compact[i].compactOnly {
				return full, nil
			}
			j--
		}
	}
	return compact, nil
}

func antigravityStepKey(step agStep) string {
	return fmt.Sprintf("%d:%s:%s", step.StepIndex, step.Type, step.CreatedAt)
}

func restoreTruncatedFields(steps []agStep, fullSteps map[string][]agStep) {
	for i := range steps {
		matches := fullSteps[antigravityStepKey(steps[i])]
		if len(matches) == 0 {
			continue
		}
		fullSteps[antigravityStepKey(steps[i])] = matches[1:]
		if len(steps[i].TruncatedFields) == 0 {
			continue
		}
		full := matches[0]
		fields := steps[i].TruncatedFields
		steps[i].TruncatedFields = nil
		for _, field := range fields {
			switch strings.ToLower(field) {
			case "content":
				if len(full.Content) > 0 {
					steps[i].Content = full.Content
					continue
				}
			case "thinking":
				if len(full.Thinking) > 0 {
					steps[i].Thinking = full.Thinking
					continue
				}
			case "tool_calls":
				if len(full.ToolCalls) > 0 {
					steps[i].ToolCalls = full.ToolCalls
					continue
				}
			}
			steps[i].TruncatedFields = append(steps[i].TruncatedFields, field)
		}
	}
}

func toolResult(e *ccmodel.Entry, tc pendingToolCall, step agStep) {
	content, exitCode, success := cleanAntigravityOutput(step.Content)
	if step.ExitCode != nil {
		exitCode = step.ExitCode
		success = *exitCode == 0
	}
	failed := !success || step.Error != "" || step.Type == "ERROR_MESSAGE"
	switch step.Status {
	case "ERROR", "INVALID", "CANCELED", "CANCELLED", "FAILED":
		failed = true
	}
	if content == "" {
		content = step.Error
	}
	res := &ccmodel.ToolUseResult{
		Type: "tool_result", Stdout: content, Status: step.Status,
		Success: !failed && (step.Status == "" || step.Status == "DONE"),
	}
	if failed {
		res.Error = step.Error
		if res.Error == "" {
			res.Error = content
		}
	}
	if exitCode != nil {
		res.Task = &ccmodel.TaskResult{ExitCode: exitCode}
	}
	if normalizeToolName(tc.name) == "AskUserQuestion" {
		if answers := parseAskAnswers(tc.questions, step.Content); answers != nil {
			res.Questions, res.Answers = answers.Questions, answers.Answers
		}
	}
	block := ccmodel.ContentBlock{Type: "tool_result", ToolUseID: tc.id, Content: content, IsError: failed, Status: step.Status}
	if tc.name == "invoke_subagent" && res.Success {
		// A creation acknowledgment contains one JSON object followed by prose.
		if body, ok := strings.CutPrefix(ResultBody(content), "Created the following subagent:"); ok {
			var created struct{ ConversationID string }
			if json.NewDecoder(strings.NewReader(body)).Decode(&created) == nil {
				block.AgentID = created.ConversationID
			}
		}
	}
	data, _ := json.Marshal([]ccmodel.ContentBlock{block})
	e.Type = "user"
	e.Message = &ccmodel.Message{Role: "user", Content: data}
	e.ToolUseResult = res
}

func isToolResultStep(stepType, toolName string) bool {
	if strings.EqualFold(stepType, toolName) || normalizeToolName(stepType) == normalizeToolName(toolName) {
		return true
	}
	switch strings.ToUpper(stepType) {
	case "SYSTEM_MESSAGE", "CHECKPOINT", "USER_INPUT", "PLANNER_RESPONSE", "CONVERSATION_HISTORY", "COMPACTION", "COMPACTION_BOUNDARY":
		return false
	default:
		return true
	}
}

func antigravitySessionID(id string) string {
	if strings.HasPrefix(id, "ag-") {
		return id
	}
	return "ag-" + id
}

func parseTime(s string) time.Time {
	if s == "" {
		return time.Time{}
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		t, err = time.Parse(time.RFC3339Nano, s)
		if err != nil {
			return time.Time{}
		}
	}
	return t.UTC()
}

func normalizeToolName(name string) string {
	switch strings.ToLower(name) {
	case "run_command":
		return "Bash"
	case "view_file", "read_file":
		return "View"
	case "write_to_file", "write_file":
		return "Write"
	case "edit_file", "replace_file_content", "multi_replace_file_content":
		return "Edit"
	case "list_dir", "list_directory":
		return "LS"
	case "grep_search":
		return "Grep"
	case "search_web":
		return "WebSearch"
	case "read_url_content":
		return "WebFetch"
	case "invoke_subagent":
		return "Task"
	case "ask_question":
		return "AskUserQuestion"
	case "ask_permission":
		return "Interaction"
	case "call_mcp_tool":
		return "MCP"
	default:
		return name
	}
}

// decodeArgValues decodes the JSON-encoded values of a transcript.jsonl
// tool-call argument object. Values that do not decode, such as those
// truncated in steps restored later from transcript_full.jsonl, are kept.
func decodeArgValues(raw json.RawMessage) json.RawMessage {
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil {
		return raw
	}
	changed := false
	for k, v := range obj {
		var s string
		if json.Unmarshal(v, &s) != nil || !json.Valid([]byte(s)) {
			continue
		}
		obj[k] = json.RawMessage(s)
		changed = true
	}
	if !changed {
		return raw
	}
	out, err := json.Marshal(obj)
	if err != nil {
		return raw
	}
	return out
}

func cleanArgs(raw json.RawMessage) json.RawMessage {
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		s = strings.TrimSpace(s)
		if (strings.HasPrefix(s, "{") && strings.HasSuffix(s, "}")) ||
			(strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]")) ||
			(strings.HasPrefix(s, "\"") && strings.HasSuffix(s, "\"")) {
			if json.Valid([]byte(s)) {
				return json.RawMessage(s)
			}
		}
		b, _ := json.Marshal(s)
		return b
	}
	return raw
}

func cleanAntigravityOutput(s string) (content string, exitCode *int, success bool) {
	success = true
	idx := strings.Index(s, "Output:\n")
	if idx != -1 {
		content = s[idx+len("Output:\n"):]
	} else if idx = strings.Index(s, "Output:\r\n"); idx != -1 {
		content = s[idx+len("Output:\r\n"):]
	} else {
		idx = strings.Index(s, "The following code has been modified")
		if idx != -1 {
			linesIdx := strings.Index(s[idx:], "\n")
			if linesIdx != -1 {
				content = s[idx+linesIdx+1:]
			} else {
				content = s
			}
		} else {
			content = s
		}
	}

	if strings.Contains(s, "The command failed with exit code:") {
		success = false
		lines := strings.Split(s, "\n")
		for _, line := range lines {
			if strings.Contains(line, "The command failed with exit code:") {
				parts := strings.Split(line, "exit code:")
				if len(parts) == 2 {
					valStr := strings.TrimSpace(parts[1])
					if val, err := strconv.Atoi(valStr); err == nil {
						exitCode = &val
					}
				}
			}
		}
	}
	return content, exitCode, success
}

type antigravityArtifact struct {
	name string
	path string
}

type antigravityArtifactMeta struct {
	ArtifactType string `json:"artifactType"`
	Summary      string `json:"summary"`
	UpdatedAt    string `json:"updatedAt"`
	Version      string `json:"version"`
}

type antigravityWorkspaceFile struct {
	Folders []struct {
		Path string `json:"path"`
	} `json:"folders"`
}

func readLegacySession(ctx context.Context, dir string) ([]ccmodel.Entry, error) {
	files, err := antigravityArtifactFiles(dir)
	if err != nil {
		return nil, err
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("empty antigravity brain session: %s", dir)
	}

	id := antigravitySessionID(filepath.Base(dir))
	cwd := antigravityWorkspace(dir)
	if cwd == "" {
		cwd = recordedWorkspace(dir)
	}
	if cwd == "" {
		for _, file := range files {
			if data, err := os.ReadFile(file.path); err == nil {
				if foundCwd := extractCWDFromText(string(data)); foundCwd != "" {
					cwd = foundCwd
					break
				}
			}
		}
	}

	var entries []ccmodel.Entry
	var firstTime time.Time

	for _, file := range files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		data, err := os.ReadFile(file.path)
		if err != nil {
			continue
		}
		text := strings.TrimSpace(string(data))
		if text == "" {
			continue
		}

		meta := readAntigravityArtifactMeta(file.path + ".metadata.json")
		t := antigravityArtifactTime(meta, file.path)
		if firstTime.IsZero() || (!t.IsZero() && t.Before(firstTime)) {
			firstTime = t
		}

		role := "assistant"
		if file.name == "task.md" || file.name == "agent_prompt.md" {
			role = "user"
		}

		msgContent, _ := json.Marshal([]ccmodel.ContentBlock{
			{
				Type: "text",
				Text: text,
			},
		})

		entries = append(entries, ccmodel.Entry{
			Type:      role,
			SessionID: id,
			UUID:      id + ":" + file.name,
			Timestamp: t,
			CWD:       cwd,
			Source:    "antigravity",
			Message: &ccmodel.Message{
				ID:      id + ":" + file.name,
				Role:    role,
				Content: msgContent,
			},
		})
	}

	if len(entries) > 0 {
		// Prepend session_meta
		metaEntry := ccmodel.Entry{
			Type:      "session_meta",
			Subtype:   "session_meta",
			SessionID: id,
			Timestamp: firstTime,
			CWD:       cwd,
			Source:    "antigravity",
		}
		entries = append([]ccmodel.Entry{metaEntry}, entries...)
	}

	return entries, nil
}

func antigravityArtifactFiles(dir string) ([]antigravityArtifact, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var files []antigravityArtifact
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if strings.HasSuffix(name, ".metadata.json") || strings.Contains(name, ".resolved") {
			continue
		}
		ext := strings.ToLower(filepath.Ext(name))
		if ext != ".md" && ext != ".txt" {
			continue
		}
		files = append(files, antigravityArtifact{
			name: name,
			path: filepath.Join(dir, name),
		})
	}
	sort.Slice(files, func(i, j int) bool {
		ri, rj := antigravityArtifactRank(files[i].name), antigravityArtifactRank(files[j].name)
		if ri != rj {
			return ri < rj
		}
		return files[i].name < files[j].name
	})
	return files, nil
}

func antigravityArtifactRank(name string) int {
	switch name {
	case "task.md":
		return 0
	case "agent_prompt.md":
		return 1
	case "implementation_plan.md":
		return 2
	case "walkthrough.md":
		return 3
	}
	if strings.HasSuffix(name, ".md") {
		return 4
	}
	return 5
}

func readAntigravityArtifactMeta(path string) antigravityArtifactMeta {
	data, err := os.ReadFile(path)
	if err != nil {
		return antigravityArtifactMeta{}
	}
	var meta antigravityArtifactMeta
	if err := json.Unmarshal(data, &meta); err != nil {
		return antigravityArtifactMeta{}
	}
	return meta
}

func antigravityArtifactTime(meta antigravityArtifactMeta, path string) time.Time {
	if meta.UpdatedAt != "" {
		if t, err := time.Parse(time.RFC3339Nano, meta.UpdatedAt); err == nil {
			return t
		}
	}
	info, err := os.Stat(path)
	if err != nil {
		return time.Time{}
	}
	return info.ModTime()
}

func antigravityWorkspace(dir string) string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".code-workspace") {
			continue
		}
		path := filepath.Join(dir, entry.Name())
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var ws antigravityWorkspaceFile
		if err := json.Unmarshal(data, &ws); err != nil {
			continue
		}
		for _, folder := range ws.Folders {
			if folder.Path == "" {
				continue
			}
			return cleanAntigravityWorkspacePath(dir, folder.Path)
		}
	}
	return ""
}

func cleanAntigravityWorkspacePath(base, path string) string {
	path = strings.TrimRight(strings.TrimSpace(path), ".,;:")
	path = strings.TrimSpace(path)
	if path == "" {
		return ""
	}
	if path == "~" {
		if home, err := os.UserHomeDir(); err == nil {
			path = home
		}
	} else if strings.HasPrefix(path, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			path = filepath.Join(home, strings.TrimPrefix(path, "~/"))
		}
	}
	if !filepath.IsAbs(path) {
		if base != "" {
			path = filepath.Join(base, path)
		} else {
			return ""
		}
	}
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	return filepath.Clean(path)
}

var (
	userInfoBlockRE      = regexp.MustCompile(`(?is)<user_information>(.*?)</user_information>`)
	userInfoMappingRE    = regexp.MustCompile(`(?m)^\s*([^\n\r]+?)\s+->`)
	userInfoWorkingDirRE = regexp.MustCompile(`(?i)(?:Working directory|CWD|Workspace):\s*([^\n\r]+)`)
	toolArgCwdRE         = regexp.MustCompile(`"(?:Cwd|cwd)"\s*:\s*"([^"]+)"`)
)

func extractFallbackCWD(steps []agStep) string {
	for _, step := range steps {
		if strings.EqualFold(step.Type, "USER_INPUT") && step.Content != "" {
			if cwd := extractCWDFromText(step.Content); cwd != "" {
				return cwd
			}
		}
	}
	for _, step := range steps {
		for _, tc := range step.ToolCalls {
			if len(tc.Args) == 0 {
				continue
			}
			if cwd := extractCWDFromArgs(tc.Args); cwd != "" {
				return cwd
			}
		}
	}
	return ""
}

func extractCWDFromText(text string) string {
	for _, match := range userInfoBlockRE.FindAllStringSubmatch(text, -1) {
		if len(match) > 1 {
			block := match[1]
			if m := userInfoMappingRE.FindStringSubmatch(block); len(m) > 1 {
				p := strings.TrimRight(strings.TrimSpace(m[1]), ".,;:")
				if path := cleanAntigravityWorkspacePath("", p); path != "" && filepath.IsAbs(path) {
					return path
				}
			}
			if m := userInfoWorkingDirRE.FindStringSubmatch(block); len(m) > 1 {
				p := strings.TrimRight(strings.TrimSpace(m[1]), ".,;:")
				if path := cleanAntigravityWorkspacePath("", p); path != "" && filepath.IsAbs(path) {
					return path
				}
			}
		}
	}
	if m := userInfoMappingRE.FindStringSubmatch(text); len(m) > 1 {
		p := strings.TrimRight(strings.TrimSpace(m[1]), ".,;:")
		if path := cleanAntigravityWorkspacePath("", p); path != "" && filepath.IsAbs(path) {
			return path
		}
	}
	if m := userInfoWorkingDirRE.FindStringSubmatch(text); len(m) > 1 {
		p := strings.TrimRight(strings.TrimSpace(m[1]), ".,;:")
		if path := cleanAntigravityWorkspacePath("", p); path != "" && filepath.IsAbs(path) {
			return path
		}
	}
	return ""
}

func extractCWDFromArgs(raw json.RawMessage) string {
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err == nil {
		for k, v := range m {
			if strings.EqualFold(k, "cwd") {
				if s, ok := v.(string); ok && s != "" {
					s = cleanAntigravityString(s)
					if path := cleanAntigravityWorkspacePath("", s); path != "" && filepath.IsAbs(path) {
						return path
					}
				}
			}
		}
	}
	var str string
	if err := json.Unmarshal(raw, &str); err == nil {
		str = cleanAntigravityString(str)
		var m2 map[string]any
		if err := json.Unmarshal([]byte(str), &m2); err == nil {
			for k, v := range m2 {
				if strings.EqualFold(k, "cwd") {
					if s, ok := v.(string); ok && s != "" {
						s = cleanAntigravityString(s)
						if path := cleanAntigravityWorkspacePath("", s); path != "" && filepath.IsAbs(path) {
							return path
						}
					}
				}
			}
		}
		if m := toolArgCwdRE.FindStringSubmatch(str); len(m) > 1 {
			if path := cleanAntigravityWorkspacePath("", m[1]); path != "" && filepath.IsAbs(path) {
				return path
			}
		}
	}
	if m := toolArgCwdRE.FindStringSubmatch(string(raw)); len(m) > 1 {
		if path := cleanAntigravityWorkspacePath("", m[1]); path != "" && filepath.IsAbs(path) {
			return path
		}
	}
	return ""
}

func cleanAntigravityString(s string) string {
	s = strings.TrimSpace(s)
	for range 2 {
		var unquoted string
		if err := json.Unmarshal([]byte(s), &unquoted); err != nil {
			break
		}
		s = strings.TrimSpace(unquoted)
	}
	return s
}
