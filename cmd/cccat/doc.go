// Command cccat filters and displays coding-agent session entries.
//
// It reads session paths or a transcript on standard input. The default output
// is normalized JSONL including control records. It reads each session
// before writing entries so later counters can complete earlier messages.
// Filter by type, role, tool name, or text.
//
// # Usage
//
//	cccat [flags] [file...]
//
// # Flags
//
//	-type TYPE      Filter by entry type (user, assistant, system, summary, progress).
//	-role ROLE      Filter by message role (user, assistant, developer).
//	-tool NAME      Keep only tool_use blocks for the named tool.
//	-keep-native    Include original records for ccfmt -format native. Use one file.
//	-text           Print only text content, not JSON.
//	-tool-names     Print only the tool names used.
//	-format FMT     Output format: json, jsonl, text (default: auto).
//	-grep STR       Keep entries containing STR.
//	-c              Print count of matching entries instead of the entries.
//
// # Examples
//
//	cccat -role user session.jsonl
//	cccat -role assistant -tool-names session.jsonl
//	cccat opencode.db#ses_ID
//	cccat -keep-native rollout.jsonl | ccfmt -format native > restored.jsonl
//	ccfmt -format jsonl session.jsonl | cccat -type user
package main
