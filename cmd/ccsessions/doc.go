// Command ccsessions lists recent coding-agent sessions.
//
// ccsessions reads session files from the Claude Code, Gemini CLI, Codex CLI,
// OpenCode, pi, NAC, and Antigravity stores and prints one row per
// session with timestamp, ID, project, message counts, and (with -v) the
// first user prompt. Rows for agent-team sessions, including Antigravity
// swarm members, are marked agent:NAME for a member and team-lead for the
// lead or swarm coordinator.
//
// The grok filter recognizes paths under GROK_HOME/sessions. Discovery
// does not yet import native Grok update logs.
//
// # Usage
//
//	ccsessions [flags]
//
// # Flags
//
//	-since DUR     Only show sessions modified within DUR
//	               (default 16h; supports d, w, plus stdlib durations).
//	-project SUB   Only show sessions whose project path contains SUB.
//	-format FMT    Output format: text (default), json, jsonl.
//	-n N           Cap output to N sessions (default 50).
//	-v             Verbose: include the first user message.
//	-dir DIR       Only show sessions recorded in DIR.
//	-harness NAME  Only show sessions from NAME (for example, codex or nac).
//	-index         Read sessions-index.json instead of scanning every
//	               JSONL file. Faster but reports a smaller schema.
//	-waiting       Only show sessions blocked at an unanswered question
//	               dialog, listing each pending question. Antigravity persists
//	               pending dialogs. Claude Code needs a notification hook to
//	               append JSON records to ~/.cc/waiting.jsonl (or
//	               $CC_WAITING_FILE): {"session_id":"...","questions":[...],
//	               "waiting":true}. Append waiting:false after an answer.
//	               Without that hook, a live Claude dialog is not detectable
//	               from its session file or when no terminal is available.
//
// # Examples
//
// List sessions from the last day:
//
//	ccsessions -since 24h
//
// Filter by project substring and emit JSON:
//
//	ccsessions -project myrepo -format json
//
// Use the cached index for a fast listing:
//
//	ccsessions -index -n 200
package main
