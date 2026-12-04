// Package ccotel exports a coding-agent session as OpenTelemetry GenAI spans.
//
// [ExportFile] reads a transcript and its native request records. [Export]
// accepts entries already in memory. Both write one OTLP/JSON ResourceSpans
// object per line, with one span per object. The default [None] mode
// exports metadata. [Inline]
// includes structured GenAI messages. [Linked] writes the input and output
// message hashes on each chat span and writes the referenced items once to
// a second NDJSON stream. That stream also retains each normalized transcript
// entry, including metadata and abandoned branches. ReadLinked opens the
// streams for [Archive.Rebuild].
//
// In linked mode cc.input.items describes the entire request in wire order,
// including repeated items. cc.output.items describes the response. Bodies
// shared across calls occupy space once. The hash lists themselves grow with
// the number of message references. cc.input.source distinguishes a captured
// request reconstructed from native request records from a transcript-based
// approximation. [Archive.InputSource] exposes this distinction to readers.
// Active transcript messages that never reached a call also appear in the
// item dictionary. Timings are reconstructed from transcript timestamps.
//
// # Item format
//
// Each NDJSON row has hash, role, type, and content fields. The hash is
// lowercase SHA-256 hex over the UTF-8 JSON object {role,type,content}, with
// those keys in that order and no whitespace or final newline. Within
// content, object keys sort by UTF-8 bytes, arrays retain order, and JSON
// number spellings are preserved. Strings use encoding/json escaping
// (including HTML escapes) without Unicode normalization. Duplicate object
// keys, invalid UTF-8 and unpaired surrogate escapes are errors.
//
// For a tool_call or tool_result item, content is the complete provider
// block. For a message item, content contains the original message fields
// except role. An array-valued content field wraps each literal block in
// {"value":block} and each tool block in {"item":hash}. Scalar content and
// other fields are unchanged. The wrappers make literal reference-shaped
// input unambiguous. Rebuild restores JSON values and array order. Object
// key order and inter-token whitespace are canonicalized.
//
// An entry item has role "cc" and type "entry". Its content has two strings:
// "json", the normalized cc.Entry including the spelling of its raw fields,
// and "harness", the source of its token counts. Some content appears in both an entry and a provider request item.
// On resources marked cc.entry.version=1, each conversation's invoke_agent
// span carries cc.entry.items, the item hashes in original transcript order.
// Across multiple conversations, cc.entry.export names the principal session
// and cc.entry.order holds each row's position across the whole export.
// Readers predating entry items cannot open these larger dictionaries.
// Earlier archives retain request items but lack the original entry sequence.
//
// Trace IDs are the first 16 bytes of SHA-256(session ID). Span IDs are the
// first eight bytes of SHA-256 over the compact Go JSON string array
// [session ID, agent ID, entry ID, span kind]. A missing entry UUID uses
// its per-agent position. Repeated span identities add their zero-based
// occurrence as a fifth string starting with "1".
package ccotel
