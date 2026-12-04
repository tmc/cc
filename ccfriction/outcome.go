package ccfriction

import (
	"strconv"
	"strings"

	"github.com/tmc/cc"
	"github.com/tmc/cc/internal/toolresult"
)

// outcome interprets a paired result. Never inspect a shell's stderr or
// successful command output for an error word.
func outcome(b cc.ContentBlock, detail *cc.ToolUseResult, tool string) (kind, source string, exit *int) {
	if detail != nil && detail.Task != nil {
		exit = detail.Task.ExitCode
	}
	// Native readers can preserve a verdict on the block itself. This is
	// important for multi-result entries, which share one toolUseResult.
	switch b.Status {
	case "cancelled", "interrupted":
		return "interrupted", "", exit
	case "denied":
		return "denied", "user", exit
	case "success":
		return "ok", "", exit
	case "error":
		return "failed", "", exit
	}
	if b.IsError && strings.EqualFold(tool, "bash") && exit == nil {
		exit = bashExit(b.Content)
	}
	var marker string
	if detail != nil {
		marker = detail.Text
	}
	if isInterrupted(marker) || b.IsError && isInterrupted(b.Content) {
		return "interrupted", "", exit
	}
	if source := denialSource(marker); source != "" {
		return "denied", source, exit
	}
	if b.IsError {
		if source := denialSource(b.Content); source != "" {
			return "denied", source, exit
		}
	}
	if toolresult.Detail(detail).Kind == "tool-error" || b.IsError || exit != nil && *exit != 0 {
		return "failed", "", exit
	}
	return "ok", "", exit
}

func isInterrupted(s string) bool {
	return strings.HasPrefix(s, "Interrupted") || strings.HasPrefix(s, "[Tool call interrupted") || strings.HasPrefix(s, "[Request interrupted by user")
}

func denialSource(s string) string {
	switch {
	case s == "User rejected tool use", strings.HasPrefix(s, "The tool use was rejected"), strings.HasPrefix(s, "The user doesn't want to proceed with this tool use"):
		return "user"
	case strings.HasPrefix(s, "PreToolUse:"), strings.HasPrefix(s, "Permission denied for") && strings.Contains(s[:min(len(s), 256)], "PreToolUse"):
		return "hook"
	case strings.HasPrefix(s, "Error: Blocked: sleep"), strings.HasPrefix(s, "<tool_use_error>Blocked: sleep"), strings.HasPrefix(s, "Permission for this command was denied by a built-in Claude Code safety check"), strings.HasPrefix(s, "Teammates cannot spawn other teammates"), strings.HasPrefix(s, "This agent is isolated in the worktree "):
		return "policy"
	case strings.HasPrefix(s, "Permission for this tool use was denied. The tool use was rejected"):
		return "unknown"
	}
	return ""
}

// bashExit reads the Claude Code nonzero-exit header (e.g. "Exit code 1").
func bashExit(s string) *int {
	first, _, _ := strings.Cut(s, "\n")
	raw, ok := strings.CutPrefix(first, "Exit code ")
	n, err := strconv.Atoi(strings.TrimSpace(raw))
	if !ok || err != nil {
		return nil
	}
	return &n
}
