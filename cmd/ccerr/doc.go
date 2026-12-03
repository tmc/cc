// Command ccerr finds errors in coding-agent sessions.
//
// It scans session JSONL for tool errors, failed Bash tool calls, API
// errors, user rejections, and interruptions, and prints one record per
// occurrence.
//
// # Usage
//
//	ccerr [flags] [file...]
//
// # Flags
//
//	-since DUR    Scan sessions modified within the last DUR (e.g. 16h).
//	-v            Show message summaries beyond the 120-byte limit of text output.
//	-c            Print counts by kind and the total.
//	-format FMT   Output format: text (default) or json.
//
// # Examples
//
//	ccerr session.jsonl
//	ccerr -since 16h -format json
package main
