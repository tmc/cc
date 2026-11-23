// Package ccdurable keeps a coding-agent conversation in a durable,
// append-only commit log, so a supervisor that crashes mid-run can reopen
// the log and continue.
//
// The model follows pi-durable (github.com/earendil-works/pi,
// packages/durable): a conversation is a transcript of immutable entries
// plus small documents, and every change is one atomic commit stored
// before anyone sees it.
//
//   - A [Log] is the commit log: one JSONL line per commit, torn tails
//     discarded on [Open].
//   - A [Conversation] applies inbox rules to a Log. A [Submission] is a
//     [Write] (display-only, appended at once), a [FollowUp] (starts the
//     next run), a [Steer] (joins the current run after its tool round), or
//     a [Reset] (a new context seeded with a handoff note). Submission IDs
//     make resubmission idempotent.
//   - A [Watch] follows a Log with a bounded window, reporting skipped
//     entries as a [Gap]; a [Transcript] merges views, tracks gaps, and
//     gives the cursor to resume from.
//   - [ParseClaudeLine] and [ClaudeInput] translate Claude Code's
//     stream-json output and input.
//
// The package does not run a harness or talk to the network. A supervisor
// drives a harness process, feeding its output to [Conversation.Record]
// and [Conversation.Answer] and writing each [Delivery] to its input.
//
// The built-in documents are [DocLive] ([Live]), [DocInbox] ([Inbox]),
// [DocSubmissions] (a map of [SubmissionState]), and [DocUsage] ([Usage]).
package ccdurable
