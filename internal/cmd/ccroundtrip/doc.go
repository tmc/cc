// Command ccroundtrip checks that normalized transcripts survive a JSONL
// write and read. It accepts session files and directories.
//
//	ccroundtrip [-json] [-native] [-strict] [-swarm] path ...
//
// The check compares normalized entries, including message content,
// tool calls and results, request IDs, and usage. It counts incomplete
// tool references. For Antigravity it also compares step identities,
// models, and token counts to native rows and checks the compact and full
// transcripts against each other when both exist. If the logs also
// contain numbered chunks, it verifies their concatenation byte for
// byte against the corresponding transcript.
//
// When the original records are available, ccroundtrip reconstructs
// the native export, reads it back and compares the records. The JSON
// report sets native_verified on success and counts the JSON values
// in native_records. A session export counts as one document. This
// covers OpenCode and pi sessions, opencode run --format json,
// pi --mode json, Claude Code and Gemini CLI stream-json, and codex
// exec --json. Use opencode.db to check each session separately, or
// opencode.db#ses_ID to check one.
//
// Use -native to retain and verify the original records of saved Claude
// Code, Codex, Gemini CLI and Antigravity logs as well. A malformed row
// fails this check. The check covers one input log at a time. The
// original sidecars are still needed to reopen a restored log.
//
// Use -swarm to round-trip the combined roster, board, inboxes, activity,
// and model timeline as JSON and check every member transcript, including
// subagents invoked outside the roster. Missing transcripts fail the check.
//
// Use -strict to fail on malformed JSONL, unresolved output files,
// unmatched tool references, and divergent companions. A live session
// can have outstanding calls or an incomplete final row.
//
// Use -json to print an array of file reports. Check the process exit
// status as well as the reports. A failure in one file does not prevent
// reporting the remaining files.
package main
