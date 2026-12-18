// Cccapture queues local session capture notifications and reports the active
// capture policy.
//
//	cccapture hook claude-code|codex EVENT
//	cccapture status [-json] [-cwd DIR] [-session ID]
//
// Hook accepts a Claude Code or Codex lifecycle hook object on standard input.
// It queues only the agent, event, session_id, transcript_path, cwd, and UTC
// timestamp. It never opens the transcript. A missing transcript path, for
// example on an ephemeral Codex session, leaves the queue untouched.
//
// Hook exits successfully and silently. It allows 750 ms for reading up to
// 1 MiB, checking policy and publishing the record. On failure it uses the
// remainder of a 1.5 second total budget to append a fixed diagnostic to
// hook.log.
//
// Status prints the decision and the deciding rule. With -json it writes one
// JSON object, for example {"capture":false,"reason":"global"}. It reads an
// optional status-line JSON object with session_id and cwd (or
// workspace.current_dir). With no input it uses the working directory.
// Explicit flags override input fields.
//
// Both commands use the same configuration. A missing or unknown working
// directory disables capture. The remaining rules apply in this order:
//
//  1. capture.enabled=false in the project's .claude/config, or a matching
//     capture.exclude in any ccconfig scope, disables capture. Each scope
//     can exclude one directory and its descendants. Relative exclusions
//     start in the directory containing that scope's .claude directory.
//  2. A session toggle applies to its native session ID.
//  3. The longest matching directory toggle applies.
//  4. The global capture.enabled setting applies. It defaults to false.
//
// Both agents read global settings from the config file in CLAUDE_HOME,
// normally ~/.claude. Only an explicit global or personal session/directory
// setting can opt in. For example, this command opts in globally:
//
//	ccconfig capture.enabled true
//
// Capture files live under cc/capture in the operating system's user config
// directory. State.SetSession and State.SetPath in package cccapture update
// state.json. Each completed spool/*.jsonl file holds one notification.
package main
