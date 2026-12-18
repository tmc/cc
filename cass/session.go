package cass

import (
	"context"
	"time"

	"github.com/tmc/cc"
	"github.com/tmc/cc/ccfriction"
)

// Session is the normalized representation of a coding session from any agent.
type Session struct {
	// ID is the local index key. NativeID is the session identifier assigned
	// by the source harness. It is empty when the source supplies none.
	ID            string         `json:"id"`
	NativeID      string         `json:"native_id,omitempty"`
	Agent         string         `json:"agent"`
	Title         string         `json:"title"`
	Workspace     string         `json:"workspace"`
	GitCommonDir  string         `json:"git_common_dir,omitempty"`
	Branch        string         `json:"branch,omitempty"`
	SourcePath    string         `json:"source_path"`
	StartedAt     time.Time      `json:"started_at"`
	EndedAt       time.Time      `json:"ended_at"`
	Messages      []Message      `json:"messages"`
	Decisions     []Decision     `json:"decisions,omitempty"`
	MemoryProject string         `json:"memory_project,omitempty"` // Claude projects directory for this session's project.
	MemoryReads   []MemoryRead   `json:"memory_reads,omitempty"`
	Goals         []Goal         `json:"goals,omitempty"`
	Skills        []SkillUse     `json:"skills,omitempty"`
	Workflows     []WorkflowRun  `json:"workflows,omitempty"`
	Artifacts     []Artifact     `json:"artifacts,omitempty"`
	Stats         SessionStats   `json:"stats"`
	Metadata      map[string]any `json:"metadata,omitempty"`

	// Agent teams context (native Claude Code teams).
	TeamName   string `json:"team_name,omitempty"`
	AgentName  string `json:"agent_name,omitempty"`
	IsTeamLead bool   `json:"is_team_lead,omitempty"`

	// Subagents are Task tool invocations spawned by this session that
	// produced their own JSONL under <sessionId>/subagents/. Populated by
	// the collector; persisted by the store as a separate subagent_runs row
	// keyed on (session_id, agent_id).
	Subagents []SubagentRun `json:"subagents,omitempty"`

	// Usage is one entry per model request the session made, with token
	// counts normalized across harnesses. Populated by the collector,
	// attributed to a repository by the indexing service, and persisted as
	// usage_events rows keyed on session_id.
	Usage []UsageEvent `json:"usage,omitempty"`

	// Friction holds the measured events and denominators. A non-nil empty
	// slice records a measured session with no events.
	Friction []ccfriction.Event `json:"friction,omitempty"`
}

// Message is a single message within a session.
type Message struct {
	ID        string    `json:"id,omitempty"`
	Role      string    `json:"role"`
	Model     string    `json:"model,omitempty"` // recorded on this response, independent of the session default
	Content   string    `json:"content"`
	CreatedAt time.Time `json:"created_at"`
	Snippets  []Snippet `json:"snippets,omitempty"`
}

// Snippet is a code reference within a message.
type Snippet struct {
	FilePath  string `json:"file_path"`
	StartLine int    `json:"start_line,omitempty"`
	EndLine   int    `json:"end_line,omitempty"`
	Content   string `json:"content,omitempty"`
	Language  string `json:"language,omitempty"`
}

// DetectionResult reports whether an agent's data is present.
type DetectionResult struct {
	Agent string   `json:"agent"`
	Found bool     `json:"found"`
	Paths []string `json:"paths,omitempty"`
}

// ScanConfig controls how a collector scans for sessions.
type ScanConfig struct {
	Paths   []string  // Root paths to scan.
	Since   time.Time // Only include sessions modified after this time.
	Project string    // Filter to a specific project substring.

	// DeleteSession, when set, removes a previously indexed session when its
	// source explicitly retracts it. A missing or unreadable file is never a
	// retraction. The collector supplies the same ID and source path it indexed.
	DeleteSession func(id, sourcePath string) error

	// Parse, when non-nil, reads a session or subagent JSONL file in place of
	// cc.ReadFile. It lets a long-lived server inject an incremental,
	// cache-backed reader (skip-if-unchanged, tail-if-grown) while one-shot
	// scans leave it nil and read each file in full. It must return the same
	// entries cc.ReadFile would for the file at path.
	Parse func(ctx context.Context, path string) ([]cc.Entry, error)
}

// Collector discovers and parses session logs from an agent.
type Collector interface {
	// Name returns the agent slug (e.g. "claude-code").
	Name() string

	// Detect checks if the agent's data is present on the system.
	Detect(ctx context.Context) (*DetectionResult, error)

	// Scan walks root paths and sends found sessions to out.
	// It respects ScanConfig for incremental indexing.
	Scan(ctx context.Context, config ScanConfig, out chan<- Session) error
}

// SessionStats holds extracted metrics for a session.
type SessionStats struct {
	// Tool usage.
	ToolCalls     int            `json:"tool_calls"`
	ToolBreakdown map[string]int `json:"tool_breakdown,omitempty"` // Tool name -> count.

	// Token usage. OutputTokensSnapshot is the streaming-start value persisted in
	// JSONL (often 1); real output usage is typically 10-100x higher and only
	// available from SSE message_delta events. Hidden Haiku classifier calls
	// (~294 in + 21 out per user turn) are absent from JSONL entirely.
	InputTokens              int  `json:"input_tokens"`
	OutputTokensSnapshot     int  `json:"output_tokens"`
	OutputTokensEstimated    bool `json:"output_tokens_estimated,omitempty"` // True when output tokens estimated via BPE (JSONL lacks final counts).
	CacheReads               int  `json:"cache_reads"`
	CacheCreationInputTokens int  `json:"cache_creation_input_tokens"`

	// Code metrics.
	FilesRead    int `json:"files_read"`
	FilesWritten int `json:"files_written"`
	FilesEdited  int `json:"files_edited"`
	LinesWritten int `json:"lines_written"` // Approximate lines from Write/Edit.

	// Session metrics.
	Turns          int `json:"turns"`           // User message count.
	PlanModeTurns  int `json:"plan_mode_turns"` // User turns with permissionMode=plan.
	DurationSecs   int `json:"duration_secs"`
	SubagentSpawns int `json:"subagent_spawns"`
	Compactions    int `json:"compactions"` // Context compaction count.

	// Subagent mirroring. Claude Code writes parent progress entries with
	// data.type="agent_progress" for some child subagent entries. The nested
	// data.message.uuid is the child entry UUID; it can be joined exactly.
	SubagentEntries         int `json:"subagent_entries,omitempty"`          // Sidechain entries with UUIDs.
	SubagentMirroredEntries int `json:"subagent_mirrored_entries,omitempty"` // Unique sidechain UUIDs seen in agent_progress.
	AgentProgressEvents     int `json:"agent_progress_events,omitempty"`     // Parent progress events of type agent_progress.
	AgentProgressMirrors    int `json:"agent_progress_mirrors,omitempty"`    // agent_progress events joined to a sidechain UUID.
	AgentProgressUnmatched  int `json:"agent_progress_unmatched,omitempty"`  // agent_progress events without a known sidechain UUID.

	// it2 interactions.
	IT2Splits  int `json:"it2_splits"`
	IT2Sends   int `json:"it2_sends"`   // send-text + send-key.
	IT2Screens int `json:"it2_screens"` // get-screen.
	IT2Buffers int `json:"it2_buffers"` // get-buffer.
	IT2Badges  int `json:"it2_badges"`  // set-badge.
	IT2Watches int `json:"it2_watches"` // watch.

	// Team interactions (claude teams infrastructure).
	TeamInboxReads     int `json:"team_inbox_reads"`       // Inbox message reads.
	TeamInboxSends     int `json:"team_inbox_sends"`       // Inbox message sends.
	TeamTaskOps        int `json:"team_task_ops"`          // Task create/update/list.
	TeamSpawns         int `json:"team_spawns"`            // Agent spawns via ccspawn.
	TeamMembersSpawned int `json:"team_members_spawned"`   // Members spawned via Task with team_name.
	TeamMessagesRecvd  int `json:"team_messages_received"` // Incoming <teammate-message> count.

	// Native Claude Code workflows and task checklist tools.
	WorkflowRuns            int `json:"workflow_runs"`
	WorkflowAsyncRuns       int `json:"workflow_async_runs,omitempty"`
	WorkflowAgentRuns       int `json:"workflow_agent_runs,omitempty"`
	WorkflowKeywordRequests int `json:"workflow_keyword_requests,omitempty"`
	WorkflowTaskOps         int `json:"workflow_task_ops,omitempty"`
	TaskCreates             int `json:"task_creates,omitempty"`
	TaskUpdates             int `json:"task_updates,omitempty"`

	// Activity sparkline: message counts bucketed into time slots.
	// Encoded as a string of Unicode block chars (▁▂▃▄▅▆▇█).
	Sparkline string `json:"sparkline,omitempty"`
}

// DeleteFilter specifies which sessions to remove.
type DeleteFilter struct {
	IDs   []string // Delete specific session IDs.
	Agent string   // Delete all sessions from an agent.
}
