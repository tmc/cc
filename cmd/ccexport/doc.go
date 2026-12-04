// Command ccexport writes a coding-agent session as OpenTelemetry GenAI spans.
//
//	ccexport -o DIR [-content none|inline|linked] SESSION_FILE
//
// DIR must be a new directory in an existing parent. It contains spans.ndjson
// and, in linked mode, items.ndjson. The files become visible together.
// Each line of spans.ndjson contains an OTLP/JSON ResourceSpans object.
//
// The default content mode, none, writes metadata. Inline includes full GenAI
// messages on each call. Linked stores each request item once by hash, records
// each call's ordered references, and retains the complete normalized transcript
// (including metadata and abandoned branches) for import with cc.ReadFile. Both content modes can include sensitive data.
//
// Claude subagents in the session's sidecar directory are included. Codex child
// discovery uses the sessions directory containing the supplied rollout.
package main
