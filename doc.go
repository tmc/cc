// Package cc reads Claude Code, Codex, Gemini CLI, OpenCode, pi,
// Antigravity, and NAC sessions.
//
// [ReadFile] selects the native reader and resolves related files.
// [ReadAll] accepts Gemini CLI snapshots and journals, OpenCode exports,
// and JSONL, including normalized [Entry] values written with
// [encoding/json.Encoder]. [Summarize] reports the latest observed
// response model and the sequence of models that answered.
//
// [ReadFileWithNative] preserves the original records of one saved log
// for [WriteNative]. This is optional for pi sessions, OpenCode exports,
// and supported JSON command streams, which retain their records by default.
//
// Open an OpenCode database with [ReadFile]. Append #ses_ID to its path
// to read one session. A bare database path returns all sessions.
//
// Use [ReadFileWithSubagents] to merge child conversations in time order.
// [OwnEntries] excludes recorded copies of parent history from a fork.
//
//	entries, err := cc.ReadFile(ctx, path)
//	if err != nil {
//		log.Fatal(err)
//	}
//	fmt.Println(cc.Summarize(path, entries).FirstPrompt)
//
// # Streaming
//
// [Reader] checks its context during [Reader.Next]. It reads JSONL
// incrementally with a line limit of [MaxLineSize]. OpenCode exports,
// Gemini CLI snapshots and journals, Claude Code stream-json, and codex
// exec --json require the whole document. A later
// Codex usage record can update a previously returned message. Use
// [ReadAll] before re-encoding a complete transcript.
//
// # Related packages
//
// Concerns beyond session reading live in sibling packages:
//
//   - [github.com/tmc/cc/ccusage] groups requests and response models
//   - [github.com/tmc/cc/ccswarm] reads rosters, boards, and inboxes
//   - [github.com/tmc/cc/ccpaths] resolves agent homes and paths
//   - [github.com/tmc/cc/ccgit]: git worktree context resolution
//   - [github.com/tmc/cc/ccfs]: atomic-write and flock helpers
//   - [github.com/tmc/cc/ccteamcfg]: team configuration storage
//   - [github.com/tmc/cc/ccinboxstore]: per-agent inbox message files
//   - [github.com/tmc/cc/cctaskstore]: the team task store
//   - [github.com/tmc/cc/ccjobstore]: background job state and timelines
//   - [github.com/tmc/cc/ccagentdef]: user-defined agent templates
//
// The cmd directory holds the command-line tools built on these packages,
// including mksid (session IDs), cmsg (message formatting), and creplay
// (session replay).
package cc
