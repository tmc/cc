package resumetui

import "strings"

// ActionKind describes what the caller should do after the TUI exits.
type ActionKind int

const (
	ActionNone ActionKind = iota
	ActionResume
	ActionFork
	ActionPrint
	ActionSplit
	ActionOpen
	ActionJumpPane
)

// Action is returned by Run after Bubble Tea restores the terminal.
type Action struct {
	Kind          ActionKind
	Session       Session
	Command       string // Rendered resume or fork command
	TargetDir     string // Working directory to chdir into
	OpenPath      string // Transcript, file, artifact path, or URL for ActionOpen
	PaneID        string // iTerm2 pane ID for ActionJumpPane
	UseCurrentDir bool   // True if user confirmed falling back to "." when TargetDir is missing
}

// Capabilities describes the v1 non-destructive actions supported by a harness.
type Capabilities struct {
	Badge     string
	CanResume bool
	CanFork   bool
	HasTree   bool
}

// HarnessCapabilities returns the static v1 capability descriptor for a harness.
func HarnessCapabilities(harness string) Capabilities {
	switch strings.ToLower(strings.TrimSpace(harness)) {
	case "claude":
		return Capabilities{Badge: "cc", CanResume: true, CanFork: true, HasTree: true}
	case "codex":
		return Capabilities{Badge: "cx", CanResume: true, CanFork: true, HasTree: true}
	case "antigravity":
		return Capabilities{Badge: "ag", CanResume: true, CanFork: false, HasTree: true}
	case "opencode":
		return Capabilities{Badge: "oc", CanResume: true, CanFork: true, HasTree: true}
	case "pi":
		return Capabilities{Badge: "pi", CanResume: true, CanFork: true, HasTree: false}
	case "gemini":
		return Capabilities{Badge: "gm", CanResume: true, CanFork: false, HasTree: true}
	case "nac":
		return Capabilities{Badge: "nc", CanResume: true, CanFork: false, HasTree: false}
	case "grok":
		return Capabilities{Badge: "gk", CanResume: false, CanFork: false, HasTree: false}
	default:
		return Capabilities{Badge: "??", CanResume: true, CanFork: false, HasTree: false}
	}
}

// HarnessOrder is the fixed cycle order for Ctrl-H harness filtering.
var HarnessOrder = []string{
	"",
	"claude",
	"codex",
	"antigravity",
	"opencode",
	"pi",
	"gemini",
	"nac",
	"grok",
}

// HarnessBadge returns the fixed 2-character badge for a harness.
func HarnessBadge(harness string) string {
	return HarnessCapabilities(harness).Badge
}
