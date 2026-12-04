package ccstore

import "encoding/json"

// Marker identifies the layout of a store in seshi.json.
type Marker struct {
	Schema        string  `json:"schema"`
	TraceSchema   string  `json:"trace_schema"`
	DeploymentID  string  `json:"deployment_id"`
	Org           string  `json:"org,omitempty"`
	CreatedAt     string  `json:"created_at"`
	CreatedBy     string  `json:"created_by"`
	Mode          string  `json:"mode,omitempty"`
	MinVersion    string  `json:"min_version,omitempty"`
	ModeChangedAt string  `json:"mode_changed_at,omitempty"`
	ModeChangedBy *string `json:"mode_changed_by,omitempty"`
}

// Metadata is a session's mutable metadata.json pointer.
type Metadata struct {
	Schema          string            `json:"schema"`
	Owner           string            `json:"owner"`
	ArchiveID       string            `json:"archive_id"`
	SessionID       string            `json:"session_id"`
	Format          string            `json:"format"`
	Source          *string           `json:"source,omitempty"`
	Project         *string           `json:"project,omitempty"`
	Branch          *string           `json:"branch,omitempty"`
	Repo            *string           `json:"repo,omitempty"`
	AgentVersion    *string           `json:"agent_version,omitempty"`
	Models          []string          `json:"models,omitzero"`
	Labels          map[string]string `json:"labels,omitzero"`
	ParentSessionID *string           `json:"parent_session_id,omitempty"`
	Status          string            `json:"status"`
	Head            string            `json:"head,omitempty"`
	Traces          []TraceRef        `json:"traces"`
	Normalized      *NormalizedState  `json:"normalized,omitempty"`
	DroppedPrefix   *DroppedPrefix    `json:"dropped_prefix,omitempty"`
	WithheldCalls   map[string]string `json:"withheld_calls,omitzero"`
	Applied         []AppliedEnvelope `json:"applied,omitzero"`
	Writer          Writer            `json:"writer"`
	OwnerBasis      string            `json:"owner_basis"`
	Visibility      string            `json:"visibility"`
	Claims          *Claims           `json:"claims,omitempty"`
	Redaction       *RedactionSummary `json:"redaction,omitempty"`
	Provenance      *Provenance       `json:"provenance,omitempty"`
	OriginAgent     *string           `json:"origin_agent,omitempty"`
	NativeSessionID *string           `json:"native_session_id,omitempty"`
	Normalizer      *Normalizer       `json:"normalizer,omitempty"`
	RetractHash     string            `json:"retract_hash,omitempty"`
	ActiveAt        string            `json:"active_at,omitempty"`
	CreatedAt       string            `json:"created_at"`
	UpdatedAt       string            `json:"updated_at"`
}

// TraceRef names one immutable trace in Metadata.Traces.
type TraceRef struct {
	ContentHash  string        `json:"content_hash"`
	CreatedAt    string        `json:"created_at"`
	Records      int           `json:"records"`
	Continuation *Continuation `json:"continuation,omitempty"`
	RuleSet      string        `json:"rule_set,omitempty"`
}

// Continuation identifies the prefix of a session preceding a trace.
type Continuation struct {
	FromRecord   int    `json:"from_record"`
	PrefixSHA256 string `json:"prefix_sha256"`
}

// DroppedPrefix describes the start of a log omitted by model review.
type DroppedPrefix struct {
	Bytes        int64  `json:"bytes"`
	Records      int    `json:"records"`
	PrefixSHA256 string `json:"prefix_sha256"`
}

// NormalizedState describes the processed portion of an append-only log.
type NormalizedState struct {
	Bytes        int64  `json:"bytes"`
	Records      int    `json:"records"`
	PrefixSHA256 string `json:"prefix_sha256"`
	HashState    string `json:"hash_state"`
}

// AppliedEnvelope records the outcome of processing an envelope.
type AppliedEnvelope struct {
	IdempotencyKey string `json:"idempotency_key"`
	At             string `json:"at"`
	Status         string `json:"status"`
	ContentHash    string `json:"content_hash,omitempty"`
	Records        *int   `json:"records,omitempty"`
	Events         *int   `json:"events,omitempty"`
	RecordsTotal   int    `json:"records_total"`
	PrefixSHA256   string `json:"prefix_sha256"`
	BytesTotal     int64  `json:"bytes_total"`
}

// Caller identifies the principal that submitted an envelope.
type Caller struct {
	Kind         string `json:"kind"`
	Principal    string `json:"principal"`
	CredentialID string `json:"credential_id,omitempty"`
}

// Writer identifies the caller and the source of a write.
type Writer struct {
	Caller
	SourceID string `json:"source_id"`
}

// Claims holds identity information asserted by the data source.
type Claims struct {
	Email      *string           `json:"email,omitempty"`
	Name       *string           `json:"name,omitempty"`
	Username   *string           `json:"username,omitempty"`
	GitEmail   *string           `json:"git_email,omitempty"`
	GitName    *string           `json:"git_name,omitempty"`
	AccountIDs map[string]string `json:"account_ids,omitzero"`
}

// SourceLocation locates an input in its source.
type SourceLocation struct {
	ObjectKey *string `json:"object_key,omitempty"`
	ETag      *string `json:"etag,omitempty"`
	Cursor    *string `json:"cursor,omitempty"`
}

// Provenance describes where a stored object came from.
type Provenance struct {
	Source   string          `json:"source"`
	SourceID string          `json:"source_id"`
	Format   string          `json:"format,omitempty"`
	Location *SourceLocation `json:"location,omitempty"`
}

// Normalizer identifies the code that translated a session into records.
type Normalizer struct {
	Name          string `json:"name"`
	Version       string `json:"version"`
	FormatVersion string `json:"format_version,omitempty"`
}

// RedactionSummary counts matches by rule ID.
type RedactionSummary struct {
	RuleSet string         `json:"rule_set"`
	Counts  map[string]int `json:"counts"`
}

// Trace is an immutable normalized session trace. Records are the original
// trajectory-v1 JSON objects. Metadata is open to source-specific fields.
type Trace struct {
	Schema      string                     `json:"schema"`
	ContentHash string                     `json:"content_hash"`
	Source      string                     `json:"source"`
	Format      string                     `json:"format"`
	Project     *string                    `json:"project,omitempty"`
	Branch      *string                    `json:"branch,omitempty"`
	SessionID   *string                    `json:"session_id"`
	StartedAt   *string                    `json:"started_at"`
	EndedAt     *string                    `json:"ended_at"`
	Records     []json.RawMessage          `json:"records"`
	Events      []Event                    `json:"events"`
	Metadata    map[string]json.RawMessage `json:"metadata"`
	LLMCalls    []LLMCall                  `json:"llm_calls,omitzero"`
	Provenance  *Provenance                `json:"provenance,omitempty"`
}

// Event is the searchable rendering of part of a trajectory record.
type Event struct {
	Index      int             `json:"index"`
	Role       string          `json:"role"`
	Text       string          `json:"text"`
	Timestamp  *string         `json:"timestamp"`
	ToolName   *string         `json:"tool_name,omitempty"`
	ToolCallID *string         `json:"tool_call_id,omitempty"`
	OK         *bool           `json:"ok,omitempty"`
	Size       *ToolResultSize `json:"size,omitempty"`
}

// ToolResultSize gives the size of a tool result before truncation.
type ToolResultSize struct {
	Chars int  `json:"chars"`
	Bytes *int `json:"bytes,omitempty"`
}

// LLMCall records a single request to a model.
type LLMCall struct {
	ID         string                     `json:"id"`
	Model      *string                    `json:"model,omitempty"`
	Provider   *string                    `json:"provider,omitempty"`
	StartedAt  *string                    `json:"started_at,omitempty"`
	EndedAt    *string                    `json:"ended_at,omitempty"`
	DurationMS *float64                   `json:"duration_ms,omitempty"`
	Usage      *TokenUsage                `json:"usage,omitempty"`
	StopReason *string                    `json:"stop_reason,omitempty"`
	RequestID  *string                    `json:"request_id,omitempty"`
	Parameters map[string]json.RawMessage `json:"parameters,omitzero"`
	Error      *string                    `json:"error,omitempty"`
	Input      [][2]int                   `json:"input,omitzero"`
}

// TokenUsage reports provider token counts. A nil count was not reported.
type TokenUsage struct {
	InputTokens              *int `json:"input_tokens,omitempty"`
	OutputTokens             *int `json:"output_tokens,omitempty"`
	CacheReadInputTokens     *int `json:"cache_read_input_tokens,omitempty"`
	CacheCreationInputTokens *int `json:"cache_creation_input_tokens,omitempty"`
	ReasoningTokens          *int `json:"reasoning_tokens,omitempty"`
	TotalTokens              *int `json:"total_tokens,omitempty"`
}

// Change is an entry in an owner's append-only change feed.
type Change struct {
	Schema       string        `json:"schema"`
	Kind         string        `json:"kind"`
	At           string        `json:"at"`
	Owner        string        `json:"owner"`
	ArchiveID    string        `json:"archive_id"`
	SessionID    string        `json:"session_id"`
	Format       string        `json:"format"`
	ContentHash  *string       `json:"content_hash"`
	Continuation *Continuation `json:"continuation,omitempty"`
	Replace      bool          `json:"replace,omitempty"`
	Writer       Writer        `json:"writer"`
	OwnerBasis   string        `json:"owner_basis,omitempty"`
	Reason       string        `json:"reason,omitempty"`
	Visibility   string        `json:"visibility,omitempty"`
}

// Envelope carries a native log or span batch to a seshi pipeline.
// Payload is the log or spans object selected by its kind field.
type Envelope struct {
	Schema          string            `json:"schema"`
	Source          string            `json:"source"`
	SourceID        string            `json:"source_id"`
	Format          string            `json:"format"`
	SessionKey      string            `json:"session_key"`
	Payload         json.RawMessage   `json:"payload"`
	Caller          Caller            `json:"caller"`
	Claims          *Claims           `json:"claims,omitempty"`
	Owner           string            `json:"owner"`
	OwnerBasis      string            `json:"owner_basis"`
	IdempotencyKey  string            `json:"idempotency_key"`
	Provenance      *SourceLocation   `json:"provenance,omitempty"`
	ReceivedAt      string            `json:"received_at"`
	Visibility      string            `json:"visibility,omitempty"`
	Replace         *bool             `json:"replace,omitempty"`
	Rebuild         *bool             `json:"rebuild,omitempty"`
	Shipped         *ShippedPrefix    `json:"shipped,omitempty"`
	Project         *string           `json:"project,omitempty"`
	Branch          *string           `json:"branch,omitempty"`
	Repo            *string           `json:"repo,omitempty"`
	Commit          *string           `json:"commit,omitempty"`
	PathInRepo      *string           `json:"path_in_repo,omitempty"`
	Client          *string           `json:"client,omitempty"`
	HarnessVersion  *string           `json:"harness_version,omitempty"`
	Model           *string           `json:"model,omitempty"`
	Labels          map[string]string `json:"labels,omitzero"`
	ParentSessionID *string           `json:"parent_session_id,omitempty"`
	ForkOf          *string           `json:"fork_of,omitempty"`
	RetractHash     string            `json:"retract_hash,omitempty"`
}

// ShippedPrefix describes records previously accepted from an uploader.
type ShippedPrefix struct {
	Records      int    `json:"records"`
	PrefixSHA256 string `json:"prefix_sha256"`
}
