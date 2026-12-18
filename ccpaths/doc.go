// Package ccpaths resolves the Claude, Gemini, Codex, Grok, opencode, and pi home
// directories and encodes or decodes Claude Code's project-directory path
// format.
//
// # Home directories
//
// [ClaudeHome], [GeminiHome], [CodexHome], [OpenCodeHome], and [PiHome] honor
// the CLAUDE_HOME, GEMINI_HOME, CODEX_HOME, OPENCODE_HOME, and
// PI_CODING_AGENT_DIR environment variables, falling back to ~/.claude,
// ~/.gemini, ~/.codex, ~/.grok, ~/.local/share/opencode, and ~/.pi/agent
// respectively.
//
// # Path encoding
//
// Claude Code names a project's session directory by replacing "/" and "." with
// "-". [EncodePath] applies that encoding; [DecodeSegments] recovers the
// original path by probing the filesystem:
//
//	enc := ccpaths.EncodePath("/Volumes/tmc/go/src/github.com/tmc/cc")
//	// -Volumes-tmc-go-src-github-com-tmc-cc
//
// [ShortPath] abbreviates the home directory to "~", and [ParseDuration] extends
// time.ParseDuration with "d" (day) and "w" (week) suffixes.
//
// PI_CODING_AGENT_SESSION_DIR sets a single directory for pi sessions
// from all working directories. It takes precedence over the usual
// sessions tree under [PiHome].
package ccpaths
