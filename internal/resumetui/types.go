package resumetui

import (
	"context"
	"time"
)

// SortMode controls the ordering of sessions in the list.
type SortMode int

const (
	SortRecency SortMode = iota
	SortRelevance
	SortSize
)

func (s SortMode) String() string {
	switch s {
	case SortRelevance:
		return "rel"
	case SortSize:
		return "size"
	default:
		return "rec"
	}
}

// ViewMode controls whether sessions are listed flat, as a swarm/subagent tree,
// or grouped by repository and branch.
type ViewMode int

const (
	ViewFlat ViewMode = iota
	ViewTree
	ViewRepoGroup
)

func (v ViewMode) String() string {
	switch v {
	case ViewTree:
		return "tree"
	case ViewRepoGroup:
		return "repo"
	default:
		return "flat"
	}
}

// PreviewTab identifies one of the preview pane tabs.
type PreviewTab int

const (
	TabConversation PreviewTab = iota
	TabFiles
	TabContext
)

func (t PreviewTab) String() string {
	switch t {
	case TabFiles:
		return "Files"
	case TabContext:
		return "Context"
	default:
		return "Conversation"
	}
}

// Session represents a single discoverable coding-agent session.
type Session struct {
	ID            string
	FullPath      string
	Harness       string // claude, codex, antigravity, opencode, gemini, pi, nac, grok
	Title         string // User-assigned custom title, if any
	Summary       string // Generated or extracted summary
	FirstPrompt   string // Opening user prompt excerpt
	ProjectPath   string // Resolved target working directory
	GitCommonDir  string // Git common directory (groups sibling worktrees)
	GitBranch     string
	Modified      time.Time
	SizeBytes     int64
	MessageCount  int
	LineCount     int
	IsSubagent    bool
	ParentID      string // Parent session or conversation ID
	SwarmRole     string // Swarm role (e.g. "coordinator", "ux-designer")
	NeedsYou      bool   // Attention indicator (e.g. Antigravity waiting on user)
	Enriched      bool   // True once Tier-1 enrichment has completed
	TargetMissing bool   // True if ProjectPath does not exist on disk
	ResumeCommand string // Rendered shell resume command
	ForkCommand   string // Rendered shell fork command, if supported
}

// RunningInfo describes live processes currently running a session.
type RunningInfo struct {
	PIDs   []int
	PaneID string // Bound iTerm2 pane SID, if any
}

// DiscoverOpts bounds Tier-0 session discovery.
type DiscoverOpts struct {
	Since            time.Duration // 0 means all history
	Harness          string        // "" means all harnesses
	IncludeSubagents bool
}

// DeepSearchOpts configures a Tier-2 content/operator search.
type DeepSearchOpts struct {
	Query            string
	Has              string
	Cmd              string
	Result           string
	Wrote            string
	Since            time.Duration // 0 means all history
	Harness          string
	Dir              string
	IncludeSubagents bool
}

// DeepSearchHit reports a session matched by DeepSearch.
type DeepSearchHit struct {
	FullPath    string
	Occurrences int
	Sparkline   string
}

// FileItem is an openable file, artifact, or frame-link URL shown in TabFiles.
type FileItem struct {
	Label string
	Path  string // Filesystem path or URL
	Kind  string // "wrote", "artifact", "frame-link"
}

// PreviewData holds the rendered content for a session preview tab.
type PreviewData struct {
	Tab            PreviewTab
	SessionPath    string
	Header         string
	Body           string
	Files          []FileItem
	ResumeCommand  string
	ForkCommand    string
	TargetDir      string
	TargetMissing  bool
	TranscriptPath string
	Sparkline      string
}

// NormalizedQuery holds the output of URL / it2 SID / collab-msg normalization.
type NormalizedQuery struct {
	Query          string
	IsIDResolution bool
}

// Backend supplies session discovery, enrichment, preview, and search data to
// the TUI. Implementations must be safe for concurrent use across goroutines.
type Backend interface {
	// Discover streams Tier-0 session stubs into out until complete or ctx is
	// canceled. Discover must not close out.
	Discover(ctx context.Context, opts DiscoverOpts, out chan<- Session) error

	// Enrich performs Tier-1 enrichment on a single session.
	Enrich(ctx context.Context, s Session) (Session, error)

	// Preview loads Tier-2 preview content for the given session and tab.
	// contentQuery is non-empty when deep content search is active.
	Preview(ctx context.Context, s Session, tab PreviewTab, contentQuery string) (PreviewData, error)

	// DeepSearch executes a cancelable content or operator search.
	DeepSearch(ctx context.Context, opts DeepSearchOpts) ([]DeepSearchHit, error)

	// Sparkline computes an occurrence sparkline for a visible session.
	Sparkline(ctx context.Context, s Session, query string) string

	// Running snapshots running processes once and returns RunningInfo keyed
	// by Session.FullPath.
	Running(ctx context.Context, sessions []Session) map[string]RunningInfo

	// NormalizeQuery rewrites claude.ai URLs, it2 log lines, collab-msg headers,
	// and iTerm2 pane IDs into bare identifiers.
	NormalizeQuery(raw string) NormalizedQuery

	// CopyToClipboard copies text to the system clipboard.
	CopyToClipboard(text string) error

	// RenderCommand returns the exact resume command and fork command (empty if
	// unsupported) for s.
	RenderCommand(s Session) (resumeCmd, forkCmd string)
}

// Config seeds the initial interactive TUI state from CLI flags and environment.
type Config struct {
	InitialQuery     string
	Since            time.Duration // Default 7d; 0 means all history
	Harness          string
	Dir              string // Explicit -dir filter
	CurrentDir       string // Current working directory
	CurrentGitCommon string // Resolved git common dir for CurrentDir
	CurrentBranch    string // Current git branch for CurrentDir
	IncludeSubagents bool
	Sort             SortMode
	SortExplicit     bool // True if -sort was explicitly set on CLI
	Has              string
	Cmd              string
	Result           string
	Wrote            string
	PrintOnly        bool   // -print-cmd: Enter prints command instead of exec
	NoColor          bool   // Disable ANSI color (also honors NO_COLOR)
	CanSplit         bool   // True when iTerm2 or tmux is detected
	SplitKind        string // "iterm2", "tmux", or ""
}
