// Package ccmodel holds the normalized session data model shared by the cc
// package and its internal per-format readers (codexread, opencoderead,
// piread). It depends on nothing else in the module, so the readers can
// construct [Entry] values without importing cc and creating an import cycle.
//
// The cc package re-exports these types (type Entry = ccmodel.Entry, etc.), so
// callers continue to use cc.Entry, cc.Message, and the rest; this package is
// an implementation detail and is not meant to be imported directly.
package ccmodel

import (
	"bytes"
	"encoding/json"
	"strings"
	"time"
)

// Line-buffer sizes shared by every reader. Tool-result payloads can be large,
// so the scanner buffer grows up to MaxLineSize.
const (
	InitialBufferSize = 256 * 1024
	// A single pi thinking block with its signature can exceed 30 MB.
	MaxLineSize = 64 << 20
)

// NativeRecords holds the input records consumed while producing an entry.
// A single entry can account for several rows or none. Index and Count
// refer to the normalized entries, in file order.
type NativeRecords struct {
	Harness string            `json:"harness"`
	Index   int               `json:"index"`
	Count   int               `json:"count"`
	Rows    []json.RawMessage `json:"rows,omitempty"`
}

// Entry is a normalized session record.
type Entry struct {
	Type       string          `json:"type"`
	SessionID  string          `json:"sessionId,omitempty"`
	UUID       string          `json:"uuid,omitempty"`
	Timestamp  time.Time       `json:"timestamp,omitzero"`
	Origin     string          `json:"origin,omitempty"`
	OriginData json.RawMessage `json:"originData,omitempty"` // structured Claude origin, including producer and runId
	Originator string          `json:"originator,omitempty"`
	Source     string          `json:"source,omitempty"`
	Phase      string          `json:"phase,omitempty"`

	// Session links emitted by Claude Code.
	BridgeSessionID string `json:"bridgeSessionId,omitempty"`
	PRNumber        int    `json:"prNumber,omitempty"`
	PRURL           string `json:"prUrl,omitempty"`
	PRRepository    string `json:"prRepository,omitempty"`
	FrameURL        string `json:"frameUrl,omitempty"`
	Path            string `json:"path,omitempty"`
	Title           string `json:"title,omitempty"`

	// User/assistant message fields.
	ParentUUID      string   `json:"parentUuid,omitempty"`
	ParentToolUseID string   `json:"parentToolUseId,omitempty"` // enclosing Claude SDK agent call
	LeafUUID        string   `json:"leafUuid,omitempty"`
	IsSidechain     bool     `json:"isSidechain,omitempty"`
	UserType        string   `json:"userType,omitempty"`
	CWD             string   `json:"cwd,omitempty"`
	Version         string   `json:"version,omitempty"`
	GitBranch       string   `json:"gitBranch,omitempty"`
	Slug            string   `json:"slug,omitempty"`
	Message         *Message `json:"message,omitempty"`

	// Less-common JSONL fields preserved for callers that need request and
	// entry-linkage details beyond the normalized Message.
	ThinkingMetadata        json.RawMessage `json:"thinkingMetadata,omitempty"`
	Todos                   json.RawMessage `json:"todos,omitempty"`
	RequestID               string          `json:"requestId,omitempty"`
	SourceToolAssistantUUID string          `json:"sourceToolAssistantUUID,omitempty"`
	RateLimits              *RateLimits     `json:"rateLimits,omitempty"`
	Usage                   *Usage          `json:"usage,omitempty"`

	// Antigravity identifies the native step, including failures, media
	// references and any fields still truncated in a compact transcript.
	Antigravity *AntigravityStep `json:"antigravity,omitempty"`

	// Request records. An api-request-blob entry stores one message sent to
	// the API under its content Hash; an api-request entry lists, in Tail,
	// the hashes of the messages it appended to the conversation.
	Hash string   `json:"hash,omitempty"`
	Tail []string `json:"tail,omitzero"`

	// Claude Code can request a different model from the one that answered.
	// The response model is in Message.Model.
	RequestedModel string `json:"requestedModel,omitempty"`
	AdvisorModel   string `json:"advisorModel,omitempty"`
	Effort         string `json:"effort,omitempty"`
	PerTurnEffort  string `json:"perTurnEffort,omitempty"`
	RequestRef     string `json:"requestRef,omitempty"`
	APIBlockIndex  *int   `json:"apiBlockIndex,omitempty"`

	// UsageHarness identifies the token convention of an imported entry.
	// A linked archive preserves native counts; projected OTLP entries use
	// the disjoint, completed-request counts of the "otlp" reader.
	UsageHarness string `json:"-"`

	// TurnModel is an announced model (Codex turn_context or Antigravity
	// model_switch). An announcement alone is not an assistant response.
	TurnModel string `json:"turnModel,omitempty"`

	// UsageTotal is a cumulative counter. Codex token_count events
	// include the session total to distinguish a repeated update.
	// Gemini stream results include the total for one invocation
	// without per-request Usage.
	UsageTotal *Usage `json:"usageTotal,omitempty"`

	// Custom title set via /rename command.
	CustomTitle string `json:"customTitle,omitempty"`
	AITitle     string `json:"aiTitle,omitempty"`

	// Subtype distinguishes entry variants (e.g. "compact_boundary").
	Subtype string `json:"subtype,omitempty"`

	// Summary fields.
	Summary          string           `json:"summary,omitempty"`
	IsCompactSummary bool             `json:"isCompactSummary,omitempty"`
	CompactMetadata  *CompactMetadata `json:"compactMetadata,omitempty"`

	// Visibility hints.
	IsVisibleInTranscriptOnly bool `json:"isVisibleInTranscriptOnly,omitempty"`
	IsMeta                    bool `json:"isMeta,omitempty"`

	// IsAPIErrorMessage marks a synthetic assistant message carrying an API
	// error (Claude Code writes these with model "<synthetic>"; other
	// readers set it when the harness records an error field).
	IsAPIErrorMessage bool `json:"isApiErrorMessage,omitempty"`

	// IsVirtual marks an entry recording a tool call made from inside a
	// code-mode (REPL) script rather than by the model. The assistant half
	// has model "<synthetic>" and a "repl_" tool-use ID; the user half keeps
	// the call's output only in ToolUseResult.
	IsVirtual bool `json:"isVirtual,omitempty"`

	// Agent teams fields.
	TeamName  string `json:"teamName,omitempty"`
	AgentName string `json:"agentName,omitempty"`

	// Subagent fields (entries inside subagents/<uuid>/ directories).
	AgentID string `json:"agentId,omitempty"` // UUID of the subagent instance.

	// Codex subagent linkage, captured from a spawned session's session_meta
	// (source.subagent.thread_spawn). ParentThreadID is the spawning session's
	// id; AgentNickname and AgentRole describe the spawned agent.
	ParentThreadID string `json:"parentThreadId,omitempty"`
	RootSessionID  string `json:"rootSessionId,omitempty"` // Codex session_id shared across threads
	ThreadSource   string `json:"threadSource,omitempty"`
	AgentNickname  string `json:"agentNickname,omitempty"`
	AgentRole      string `json:"agentRole,omitempty"`

	// ForkedFromID is the session a Codex or Antigravity trace was forked from, set on the
	// fork's own session_meta. A fork's file opens with a verbatim copy of the
	// ancestor's transcript, so readers that count requests must not count the
	// copied prefix twice.
	ForkedFromID string `json:"forkedFromId,omitempty"`
	Inherited    bool   `json:"inherited,omitempty"` // copied prefix from a parent conversation

	// Permission mode for the turn (e.g. "plan", "default").
	PermissionMode string `json:"permissionMode,omitempty"`

	// Progress fields.
	Operation  string `json:"operation,omitempty"` // queue-operation variant (enqueue, dequeue, remove, popAll).
	Content    string `json:"content,omitempty"`
	Level      string `json:"level,omitempty"`
	DurationMs int    `json:"durationMs,omitempty"` // turn_duration system entries
	// Data holds a native progress payload or a harness-specific control
	// record, including request details with no counterpart in Message.
	Data json.RawMessage `json:"data,omitempty"`

	// Native is present only when the reader was asked to retain source
	// records that would otherwise be lost during normalization.
	Native *NativeRecords `json:"nativeRecords,omitempty"`

	// Tool result fields.
	ToolUseResult *ToolUseResult `json:"toolUseResult,omitempty"`

	// File history snapshot.
	Snapshot         json.RawMessage `json:"snapshot,omitempty"`
	IsSnapshotUpdate bool            `json:"isSnapshotUpdate,omitempty"`

	// Attachment carries typed event payloads emitted by the CLI itself
	// (not the model). Known types include "goal_status", "skill_listing",
	// "task_reminder", "command_permissions", "deferred_tools_delta",
	// "edited_text_file", "queued_command".
	Attachment *Attachment `json:"attachment,omitempty"`
}

// AntigravityStep records the native identity and outcome of a log step.
// StepIndex can skip numbers or repeat. Entries remain in file order.
type AntigravityStep struct {
	CompactOnly       bool            `json:"compact_only,omitempty"` // worker step recovered from the compact transcript
	StepIndex         int             `json:"step_index"`
	Type              string          `json:"type"`
	Source            string          `json:"source,omitempty"`
	Status            string          `json:"status,omitempty"`
	Error             string          `json:"error,omitempty"`
	ErrorCode         int             `json:"error_code,omitempty"`
	ExitCode          *int            `json:"exit_code,omitempty"`
	Media             json.RawMessage `json:"media,omitempty"`
	OutputURI         string          `json:"output_uri,omitempty"`          // native reference to steps/<index>/output.txt
	RestoredMessageID string          `json:"restored_message_id,omitempty"` // inbox source for a truncated system receipt
	OutputRestored    bool            `json:"output_restored,omitempty"`
	TruncatedFields   []string        `json:"truncated_fields,omitempty"`

	// The system can report a board position, quota warning, or inbox
	// delivery without a tool call. The original text remains in Entry.Content.
	BoardHead      *int      `json:"board_head,omitempty"`
	LastReadSeq    *int      `json:"last_read_seq,omitempty"`
	QuotaRemaining string    `json:"quota_remaining,omitempty"`
	QuotaResets    string    `json:"quota_resets,omitempty"`
	Sender         string    `json:"sender,omitempty"`
	Priority       string    `json:"priority,omitempty"`
	SentAt         time.Time `json:"sent_at,omitzero"`
}

// Attachment is a CLI-emitted event payload attached to an entry.
// The Type field tags the variant; type-specific fields are populated when
// recognized, and Raw preserves the original JSON for forward compatibility.
type Attachment struct {
	Type string `json:"type"`

	// goal_status fields. See https://go.dev/doc/comment — these are zero
	// when the attachment is a different variant.
	Condition string `json:"condition,omitempty"`
	Met       bool   `json:"met,omitempty"`
	Reason    string `json:"reason,omitempty"`
	Sentinel  bool   `json:"sentinel,omitempty"`

	// Raw is the full original attachment JSON, preserved for variants we
	// do not yet have typed fields for.
	Raw json.RawMessage `json:"-"`
}

// UnmarshalJSON keeps the raw payload alongside the typed decode so callers
// can recover fields specific to less common attachment variants.
func (a *Attachment) UnmarshalJSON(data []byte) error {
	type alias Attachment
	var v alias
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	*a = Attachment(v)
	a.Raw = append(a.Raw[:0], data...)
	return nil
}

// MarshalJSON restores fields retained in Raw and overlays the typed fields.
// This preserves attachment variants that this version does not yet know.
func (a Attachment) MarshalJSON() ([]byte, error) {
	type alias Attachment
	typed, err := json.Marshal(alias(a))
	if err != nil || len(a.Raw) == 0 {
		return typed, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(a.Raw, &fields); err != nil {
		return nil, err
	}
	var known map[string]json.RawMessage
	if err := json.Unmarshal(typed, &known); err != nil {
		return nil, err
	}
	for name, value := range known {
		fields[name] = value
	}
	return json.Marshal(fields)
}

// Message is the core message object with role and content.
type Message struct {
	ID         string          `json:"id,omitempty"`
	RequestID  string          `json:"request_id,omitempty"` // Codex response ID, distinct from a tool call ID
	Role       string          `json:"role"`
	Content    json.RawMessage `json:"content"`
	Model      string          `json:"model,omitempty"`
	StopReason string          `json:"stop_reason,omitempty"`
	Usage      *Usage          `json:"usage,omitempty"`
}

// ContentBlock is a single block within a message's content array.
type ContentBlock struct {
	AgentID   string          `json:"agentId,omitempty"` // child session of a delegated tool call or result
	Type      string          `json:"type"`
	Text      string          `json:"text,omitempty"`
	Thinking  string          `json:"thinking,omitempty"`
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Input     json.RawMessage `json:"input,omitempty"`
	ToolUseID string          `json:"tool_use_id,omitempty"`
	Content   string          `json:"content,omitempty"`
	IsError   bool            `json:"is_error,omitempty"`
	Status    string          `json:"status,omitempty"` // native tool status, when recorded
	Path      string          `json:"path,omitempty"`
	FilePath  string          `json:"file_path,omitempty"`
	ImageURL  string          `json:"image_url,omitempty"`
	URL       string          `json:"url,omitempty"`
	Data      string          `json:"data,omitempty"`
	MIMEType  string          `json:"mime_type,omitempty"`
	MediaType string          `json:"media_type,omitempty"`

	// ContentRaw holds the original content field when it is an array of
	// nested blocks rather than a string. Content then carries the text
	// extracted from it, which is empty for payloads that hold no text.
	ContentRaw json.RawMessage `json:"-"`
}

// UnmarshalJSON accepts a content field that is either a string or an array of
// nested blocks. Claude Code writes the array form for structured tool results,
// such as the tool_reference lists returned by ToolSearch. Because a message's
// blocks are decoded as one array, a single such block would otherwise fail the
// decode and discard every block in the message.
func (b *ContentBlock) UnmarshalJSON(data []byte) error {
	type alias ContentBlock
	var v struct {
		alias
		Content json.RawMessage `json:"content,omitempty"`
	}
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	*b = ContentBlock(v.alias)
	raw := bytes.TrimLeft(v.Content, " \t\r\n")
	switch {
	case len(raw) == 0:
	case raw[0] == '"':
		if err := json.Unmarshal(raw, &b.Content); err != nil {
			return err
		}
	default:
		b.ContentRaw = append(b.ContentRaw[:0], raw...)
		b.Content = ExtractAnyText(raw)
	}
	return nil
}

// MarshalJSON keeps nested tool results structured.
func (b ContentBlock) MarshalJSON() ([]byte, error) {
	type block ContentBlock
	if len(b.ContentRaw) == 0 {
		return json.Marshal(block(b))
	}
	return json.Marshal(struct {
		block
		Content json.RawMessage `json:"content"`
	}{block(b), b.ContentRaw})
}

// Usage holds token usage information for one model request, in the Anthropic
// convention: the four counts are disjoint, so the prompt the model read is
// InputTokens+CacheReadInputTokens+CacheCreationInputTokens and the whole
// request is that plus OutputTokens.
//
// Providers do not agree on this. Codex and Gemini report cached prompt tokens
// as a subset of their input count; their readers record that number verbatim,
// so a Usage from those formats is provider-shaped, not normalized. Package
// ccusage does the subtraction and is the only place a cross-provider total
// should be summed from. A future reader must either subtract the cached
// tokens itself or be added to ccusage's list of formats that have not.
type Usage struct {
	// InputTokens counts prompt tokens the provider processed uncached.
	// It never includes cache reads or cache creations.
	InputTokens int `json:"input_tokens"`
	// OutputTokens counts completion tokens, reasoning included. The entries
	// Claude Code writes for one message usually repeat its final count; an
	// entry written before the completion finished carries the streaming-start
	// snapshot of 0 or 1 instead, which package ccusage estimates over.
	OutputTokens int `json:"output_tokens"`
	// CacheReadInputTokens counts prompt tokens served from a provider cache.
	CacheReadInputTokens int `json:"cache_read_input_tokens,omitempty"`
	// CacheCreationInputTokens counts prompt tokens written to a provider
	// cache. It is 0 for providers with no such notion.
	CacheCreationInputTokens int `json:"cache_creation_input_tokens,omitempty"`

	ServiceTier   string               `json:"service_tier,omitempty"`
	CacheCreation *CacheCreationDetail `json:"cache_creation,omitempty"`
}

// CacheCreationDetail holds ephemeral cache token counts.
type CacheCreationDetail struct {
	Ephemeral5mInputTokens int `json:"ephemeral_5m_input_tokens,omitempty"`
	Ephemeral1hInputTokens int `json:"ephemeral_1h_input_tokens,omitempty"`
}

// CompactMetadata accompanies compact summary entries.
type CompactMetadata struct {
	PreTokens int    `json:"preTokens,omitempty"`
	Trigger   string `json:"trigger,omitempty"`
}

// PersistedOutputPrefix begins the placeholder Claude Code inlines in place of
// a tool result it spilled to a sidecar file named by
// [ToolUseResult.PersistedOutputPath].
const PersistedOutputPrefix = "<persisted-output>"

// ToolUseResult holds the result of a tool invocation.
type ToolUseResult struct {
	Type    string          `json:"type,omitempty"`
	Content json.RawMessage `json:"content,omitempty"`

	// Text holds the result when Claude Code writes toolUseResult as a bare
	// string rather than an object, which it does for tool errors and user
	// rejections ("User rejected tool use").
	Text string `json:"-"`
	// Raw retains tool-specific objects that do not fit the common fields.
	Raw  json.RawMessage `json:"-"`
	form byte            // '"' for a bare string, '[' for a content-block array

	Stdout   string      `json:"stdout,omitempty"`
	Stderr   string      `json:"stderr,omitempty"`
	Status   string      `json:"status,omitempty"`
	Success  bool        `json:"success,omitempty"`
	FilePath string      `json:"filePath,omitempty"`
	File     *FileResult `json:"file,omitempty"`
	Error    string      `json:"error,omitempty"`

	// PersistedOutputPath names the sidecar file Claude Code writes when a
	// tool result is too large to inline. The transcript then carries only a
	// short preview, so a reader that trusts the inline text sees a fraction
	// of the output; PersistedOutputSize is the sidecar's size in bytes.
	PersistedOutputPath string `json:"persistedOutputPath,omitempty"`
	PersistedOutputSize int    `json:"persistedOutputSize,omitempty"`

	// Edit fields.
	OldString string `json:"oldString,omitempty"`
	NewString string `json:"newString,omitempty"`

	// Search fields.
	NumMatches int      `json:"numMatches,omitempty"`
	NumFiles   int      `json:"numFiles,omitempty"`
	Filenames  []string `json:"filenames,omitzero"`

	// AskUserQuestion fields: the questions asked and the user's answers,
	// keyed by question text.
	Questions              []AskedQuestion   `json:"questions,omitzero"`
	Answers                map[string]string `json:"answers,omitzero"`
	Annotations            json.RawMessage   `json:"annotations,omitempty"`
	Response               json.RawMessage   `json:"response,omitempty"`
	AFKTimeoutMs           *int              `json:"afkTimeoutMs,omitempty"`
	Plan                   json.RawMessage   `json:"plan,omitempty"`
	AwaitingLeaderApproval bool              `json:"awaitingLeaderApproval,omitempty"`

	// Task fields.
	Task   *TaskResult   `json:"task,omitempty"`
	Tasks  []TaskSummary `json:"tasks,omitzero"`
	TaskID string        `json:"taskId,omitempty"`

	// Workflow fields returned by Claude Code's Workflow tool.
	RunID         string `json:"runId,omitempty"`
	Summary       string `json:"summary,omitempty"`
	TranscriptDir string `json:"transcriptDir,omitempty"`
	ScriptPath    string `json:"scriptPath,omitempty"`

	// Artifact fields returned by Claude Code's Artifact tool. URL is the
	// published claude.ai artifact link, Path the local source file, and
	// Title the artifact's title.
	URL   string `json:"url,omitempty"`
	Path  string `json:"path,omitempty"`
	Title string `json:"title,omitempty"`

	// Usage for subagent results.
	Usage             *Usage  `json:"usage,omitempty"`
	DurationMs        float64 `json:"durationMs,omitempty"`
	TotalDurationMs   float64 `json:"totalDurationMs,omitempty"`
	TotalTokens       int     `json:"totalTokens,omitempty"`
	TotalToolUseCount int     `json:"totalToolUseCount,omitempty"`
}

// UnmarshalJSON accepts every shape Claude Code writes for toolUseResult: an
// object, a bare string, or a content-block array. A strict object decode
// fails on the latter two, discarding the entry that carries them.
func (t *ToolUseResult) UnmarshalJSON(data []byte) error {
	*t = ToolUseResult{}
	trimmed := bytes.TrimLeft(data, " \t\r\n")
	if len(trimmed) == 0 {
		return nil
	}
	switch trimmed[0] {
	case '"':
		t.form = '"'
		return json.Unmarshal(trimmed, &t.Text)
	case '[':
		t.form = '['
		t.Content = append(t.Content[:0], trimmed...)
		return nil
	}
	type alias ToolUseResult
	var v alias
	if err := json.Unmarshal(trimmed, &v); err != nil {
		// Tool-specific objects can reuse a common key with a different
		// type (for example, an artifact's "type" can be an object).
		// Keep the fields that decoded and the complete original result.
		if _, ok := err.(*json.UnmarshalTypeError); !ok || trimmed[0] != '{' {
			return err
		}
		v.Raw = bytes.Clone(trimmed)
	}
	*t = ToolUseResult(v)
	return nil
}

// MarshalJSON preserves the form of the tool result on disk.
func (t ToolUseResult) MarshalJSON() ([]byte, error) {
	switch {
	case len(t.Raw) != 0:
		return t.Raw, nil
	case t.form == '"' || t.Text != "":
		return json.Marshal(t.Text)
	case t.form == '[':
		return t.Content, nil
	}
	type result ToolUseResult
	return json.Marshal(result(t))
}

// Output returns the text output recorded in t: the bare-string result, the
// command output, the file contents read, or the file names matched. It
// returns "" for results that record no text, such as edits.
func (t *ToolUseResult) Output() string {
	switch {
	case t.Text != "":
		return t.Text
	case t.Stdout != "" || t.Stderr != "":
		return strings.TrimRight(strings.Join([]string{t.Stdout, t.Stderr}, "\n"), "\n")
	case t.File != nil && t.File.Content != "":
		return t.File.Content
	case len(t.Filenames) > 0:
		return strings.Join(t.Filenames, "\n")
	}
	return t.Error
}

// FileResult holds file read results.
type FileResult struct {
	FilePath   string `json:"filePath,omitempty"`
	Content    string `json:"content,omitempty"`
	NumLines   int    `json:"numLines,omitempty"`
	StartLine  int    `json:"startLine,omitempty"`
	TotalLines int    `json:"totalLines,omitempty"`
}

// AskedQuestion is one question from an AskUserQuestion invocation,
// preserving the order questions were asked in.
type AskedQuestion struct {
	Question string          `json:"question,omitempty"`
	Header   string          `json:"header,omitempty"`
	Options  json.RawMessage `json:"options,omitempty"`
}

// TaskResult holds task tool results.
type TaskResult struct {
	ID          string `json:"id,omitempty"`
	TaskID      string `json:"task_id,omitempty"`
	TaskType    string `json:"task_type,omitempty"`
	Subject     string `json:"subject,omitempty"`
	Description string `json:"description,omitempty"`
	Status      string `json:"status,omitempty"`
	Output      string `json:"output,omitempty"`
	ExitCode    *int   `json:"exitCode,omitempty"`
}

// TaskSummary is a brief task entry from TaskList results.
type TaskSummary struct {
	ID        string   `json:"id,omitempty"`
	Subject   string   `json:"subject,omitempty"`
	Status    string   `json:"status,omitempty"`
	BlockedBy []string `json:"blockedBy,omitzero"`
}

// RateLimits is a Codex rate-limit sample. Either window may be absent.
type RateLimits struct {
	Primary   *RateLimit `json:"primary,omitempty"`
	Secondary *RateLimit `json:"secondary,omitempty"`
}

// RateLimit describes one provider window. ResetsAt is Unix seconds.
type RateLimit struct {
	UsedPercent   float64 `json:"used_percent"`
	WindowMinutes int     `json:"window_minutes"`
	ResetsAt      int64   `json:"resets_at"`
}
