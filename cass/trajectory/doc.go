// Package trajectory splits Anthropic Messages API calls into
// content-addressed items, so a store can keep each distinct item once and
// record, per call, the ordered list of items the call was given and the list
// it produced.
//
// An item is one system block, one tool definition, one message content
// block (text, tool_use, tool_result, ...), or a fallback for anything else.
// A call's input also includes one "other" item holding the request's
// remaining top-level fields (model, max_tokens, metadata, ...), so the
// request body can be rebuilt from its items alone.
//
// Each list entry is a [Ref]: the item's hash plus where the item sat in the
// body (its JSON path), the message role, and any cache_control marker.
// Claude Code moves cache_control between blocks from call to call; keeping
// it on the reference rather than in the item lets an unchanged block keep
// its hash.
//
// # Canonical form
//
// An item's bytes are canonical JSON: object keys sorted, no insignificant
// whitespace, number literals copied verbatim (no float conversion), and
// strings re-encoded by encoding/json without HTML escaping. That encoding
// replaces invalid UTF-8 with U+FFFD and escapes U+2028 and U+2029, and a
// duplicated object key keeps its last value. The hash is the lowercase hex
// SHA-256 of the canonical bytes. [Rebuild] returns the canonical form of
// the original body: a request that was already canonical is rebuilt byte
// for byte.
//
// A store may redact item bytes before hashing them; the hash then
// identifies the stored (redacted) bytes.
package trajectory
