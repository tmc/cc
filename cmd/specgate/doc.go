// Specgate sends a spec to a reviewer with no memory of how it was written
// and fails until every blocker the reviewer raises is resolved.
//
// The author of a spec (the elephant) has the context that wrote it and
// tends to agree with it. Specgate hands the spec alone to a fresh process
// (the goldfish): a new reviewer command, run in an empty directory, with
// the spec and a fixed prompt on standard input and nothing else. Code is
// written only after the gate passes.
//
// Usage:
//
//	specgate -reviewer 'codex exec' spec.md
//	specgate -reviewer 'claude -p' spec.md
//	specgate -reviewer script:review.json spec.md
//
// The -reviewer flag is required; there is no default model. A value of
// the form script:FILE replays FILE as the reviewer's output, for tests and
// for reviews obtained some other way. Any other value is split on spaces
// and run as a command.
//
// The reviewer must print one JSON object:
//
//	{
//	  "spec_sha256": "<the hash given in the prompt, copied verbatim>",
//	  "blockers": [
//	    {"id": "B1", "severity": "blocker", "location": "§2",
//	     "claim": "...", "required_change": "..."}
//	  ],
//	  "complete": true
//	}
//
// Severity is blocker, major or minor. Supply a single JSON object with a
// blockers array. A single fenced JSON block may be surrounded by prose.
//
// Resolutions live beside the spec in SPEC.specgate.json:
//
//	{"spec_sha256": "...", "resolutions": {"B1": "out of scope: ..."}}
//
// A blocker is resolved when that file has a non-empty resolution for its
// id and the file's spec_sha256 is the hash of the spec as it is now. An
// edit to the spec therefore unresolves everything until the author
// records the resolutions again against the new text, and the review that
// is gated on is always a review of the current text.
//
// Specgate fails closed. It exits 2, not 0, when the reviewer exits
// nonzero, prints nothing, prints something that does not parse, omits
// "complete": true (a cut-off answer), echoes a different spec hash, or
// returns a blocker with no id or an unknown severity.
//
// Exit status: 0 when no blocker at or above -fail-on severity is
// unresolved, 1 when one is, 2 on any error.
//
// Flags:
//
//	-reviewer CMD   reviewer command, or script:FILE (required)
//	-fail-on SEV    lowest severity that blocks: blocker (default), major, minor
//	-timeout D      reviewer time limit (default 10m)
//	-json           print the parsed review as JSON
package main
