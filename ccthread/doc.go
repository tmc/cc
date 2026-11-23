// Package ccthread converts coding-agent sessions to and from a shared thread:
// an append-only sequence of rows that several people, each running their own
// agent, contribute to and read from.
//
// The package does no networking. A transport, such as an iroh-docs document,
// stores rows under [Row.Key] and worktree files under the paths of a
// [Snapshot]; this package defines what those are and how they map onto
// harness transcripts and git checkouts.
//
// [Rows] turns entries read by the cc package into rows, applying a [Policy]
// that drops thinking, truncates tool output, and redacts secrets. [WriteClaude]
// does the reverse for Claude Code: it writes a transcript that claude
// --resume loads, so a joiner's own session starts with the thread as real
// conversation history. [Format] renders rows for injection into a running
// session's context, fenced and attributed so the model treats them as data.
//
// [TakeSnapshot] records a checkout's uncommitted and unpushed changes relative
// to a base commit its peers can fetch, and [Snapshot.Apply] reproduces them in
// another checkout of that base.
//
// Typical use on the sharing side:
//
//	entries, err := cc.ReadFile(ctx, transcript)
//	rows := ccthread.Rows(entries, ccthread.Policy{Author: id, Name: "ada"})
//	snap, err := ccthread.TakeSnapshot(ctx, dir)
//
// And on the joining side:
//
//	err := snap.Apply(ctx, worktree)
//	err = ccthread.WriteClaude(f, rows, ccthread.ClaudeTranscript{SessionID: id, CWD: worktree})
package ccthread
