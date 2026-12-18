// Command ccfmt formats coding-agent session transcripts.
//
// ccfmt reads session paths or a transcript on standard input. The
// default format is a terminal transcript. JSONL retains metadata, tool
// results, and usage for re-reading with cccat or cc.ReadAll. JSON and
// JSONL exports can include raw content and are intended for local use.
//
// # Usage
//
//	ccfmt [flags] [session.jsonl | SESSION_ID ...]
//
// With no positional arguments, ccfmt reads from stdin. An argument that is
// not an existing file is treated as a session ID (or ID prefix) and resolved
// against the harness session stores. Reading views include child sessions.
// JSON and JSONL export a single session unless -subagents is set.
//
// Use -format native to restore the original records of one unfiltered
// transcript. Use cccat -keep-native when exporting saved Claude Code,
// Codex, Gemini CLI and Antigravity logs. The default JSONL output
// retains the records for pi sessions and --mode json, Claude Code and
// Gemini CLI stream-json, codex exec --json and OpenCode session exports
// and run events. It ignores changes to fields outside the original data.
// For OpenCode, -format opencode accepts just those exports and events.
// Select a session in a database with opencode.db#ses_ID.
//
// Avoid filters and -subagents when reconstructing a native export.
//
// # Flags
//
//	-format FMT          Output format: transcript (default), text (raw), markdown/md,
//	                     json, jsonl, native, opencode, turns. The transcript format
//	                     reproduces the recording harness's own TUI (glyphs, folded tool
//	                     results, color) and ignores the document flags below.
//	                     The turns format is the same view as JSON: one object
//	                     per prompt with its ordered steps (text, thinking, tool
//	                     calls with clipped output, ...), for front ends that
//	                     draw their own transcript.
//	-width N             Wrap width for -format transcript (0 uses $COLUMNS,
//	                     else 100).
//	-title TITLE         Optional document title (markdown only).
//	-meta                Keep preamble and metadata in human-readable output.
//	-subagents           Merge child transcripts into JSON or JSONL output.
//	-keep-native         Retain native records with -format jsonl. Requires a
//	                     single file and unfiltered output.
//	-timestamps          Include per-entry timestamps in the output.
//	-cleanup PRESET      Apply a preset that adjusts -tools/-tool-results/-max-bytes:
//	                     none (default), publish, digest.
//	-tools MODE          Tool-call rendering: full (default), summary, omit.
//	-tool-results MODE   Tool-result rendering: full (default), summary, omit.
//	-commentary          Include commentary-phase assistant messages (default true).
//	-max-bytes N         Truncate any text or tool-result block past N bytes
//	                     (default 4000; 0 disables truncation).
//	-inline-images       Inline message images as base64 data URLs (default true).
//	-redact              Redact obvious secrets (e.g. Stripe test keys, default true).
//	-redact-images       Pass image bytes through the image redactor (default no-op).
//	-since DUR           How far back to search when resolving a session ID
//	                     (default 30d).
//
// # Examples
//
// Keep and restore a saved Codex rollout.
//
//	cccat -keep-native rollout.jsonl | ccfmt -format native > restored.jsonl
//
// Restore a pi session from normalized entries.
//
//	cccat session.jsonl | ccfmt -format native > restored.jsonl
//
// Restore an OpenCode export after a JSONL round trip.
//
//	cccat session.json | ccfmt -format opencode > restored.json
//
// Render a session as a publishable markdown post:
//
//	ccfmt -format markdown -cleanup publish session.jsonl > session.md
//
// Pipe filtered JSONL through another tool:
//
//	ccfmt -format jsonl session.jsonl | cccat -role assistant
//
// Get a terminal-friendly transcript with timestamps (the default format):
//
//	ccfmt -timestamps session.jsonl
//
// Reproduce the harness's own TUI rendering (what ccrender shows):
//
//	ccfmt -format transcript session.jsonl | less -R
//
// Render a session by ID instead of path:
//
//	ccfmt -format text c82a34fb
package main
