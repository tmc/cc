# cc

[![Go Reference](https://pkg.go.dev/badge/github.com/tmc/cc.svg)](https://pkg.go.dev/github.com/tmc/cc)

Use `cc` to read, search, and replay coding-agent sessions. The Go library
and command-line tools read Claude Code, Codex, Gemini CLI, OpenCode, pi,
and Antigravity CLI and desktop sessions.

## Quickstart

The core tools compose in a Unix pipeline.

```sh
# Create a session, format a message, replay it later.
export SID=$(mksid)
echo "user input" | cmsg | tee session-$SID.ndjson
creplay $SID
```

## Install

```
go install github.com/tmc/cc/cmd/...@latest
```

This installs every binary in `cmd/`. To install just one, use its package path.

```
go install github.com/tmc/cc/cmd/ccfmt@latest
```

## Observe sessions without installing hooks

Run `ccobserve` alongside Claude Code or Codex. Try a local replay first.

```sh
go run ./cmd/ccobserve -replay testdata/sample-session.jsonl
go run ./cmd/ccobserve -event PostToolUse -hook ./my-observer
```

Choose sessions by number or ID. The menu shows timestamps, harnesses,
session IDs and directories. Enter several row numbers with commas.

```sh
ccobserve -list -n 10
ccobserve -pick
ccobserve -harness codex -dir .
ccobserve -session latest -dir .
ccobserve -session ID_PREFIX -replay
```

Use `-dir .` alone to include new sessions in this directory. The picker and
`-session` pin specific files. Repeat `-session` for multiple IDs. For a
login job, `ccobserve daemon install -pick -checkpoint "$PWD"` saves your
choices at installation.

Each observer gets one hook object on stdin. Output cannot affect the
agent. Only use trusted executables. They can read private session data and
have your permissions. See [ccobserve](cmd/ccobserve/doc.go) for event
coverage and replay behavior.

With `git-checkpoint` on PATH, capture the current workspace and index at
observed turn endings for one working directory. This writes local Git
objects, including eligible untracked files. The recorded `cwd` must identify the
configured directory. A symlink to that directory also matches.

```sh
go run ./cmd/ccobserve -checkpoint "$PWD"
```

Read the trajectory pointer from the printed checkpoint ref using the
default notes namespace. Substitute the actual ID below.

```sh
git notes --ref=checkpoints show refs/checkpoints/ID | jq '.description | fromjson'
```

The note records the transcript path, session ID and byte offsets without
embedding prompt or reply text. The snapshot reflects the files when the
watcher processed the event. Replay cannot reconstruct historical files.

### Review a session with Git diffs

Choose a transcript and save a standalone, private HTML report. The report
contains prompts, replies, tool inputs and outputs, and matching diffs.

```sh
ccobserve -pick -repo "$PWD" -html history.html
```

Select a turn to inspect its tool calls and changes. Choose **All changes**
to compare checkpoint diffs side by side on a wide screen. Append
`#changes` to the report URL to open that view directly. The first matched
checkpoint compares its captured index to its workspace. Later comparisons
use the previous matched workspace. They can include concurrent edits.
Missing checkpoints are marked explicitly. The report never uses current
files to reconstruct an earlier change.

Use `-session ID_PREFIX` instead of `-pick` for a known session. Omit
`-repo` for the timeline alone. Use a new output path for each report.

### Run ccobserve at login on macOS

Install the tools at stable paths on your PATH. From this checkout with
`git-checkpoint` alongside it, preview the job before enabling it.

```sh
go install ./cmd/ccobserve
(cd ../git-checkpoint && go install .)
ccobserve daemon print -checkpoint "$PWD"
ccobserve daemon install -checkpoint "$PWD"
ccobserve daemon status
```

For a hook alone, use `ccobserve daemon install -event Stop -hook /path/to/observer`.
You can combine hooks and checkpoints. The per-user LaunchAgent starts
immediately and at login. It uses the install directory as its working
directory and saves absolute PATH entries, hook paths and session roots.
Only the hooks you select run. Check `~/Library/Logs/com.tmc.ccobserve.log`
for readiness, failures and checkpoint IDs. Hook stderr also goes there.

```sh
ccobserve daemon stop       # unload until start or next login
ccobserve daemon start
ccobserve daemon uninstall  # remove the job, retain logs and checkpoints
```

The watcher uses macOS FSEvents and rescans every minute for missed changes.
Each start skips existing complete records, including anything written
while stopped. To change options, uninstall and install again.

## Round-trip a trace

Use `cccat` or `ccfmt -format jsonl` to export one normalized `cc.Entry` per
line. Both commands finish reading the session before writing entries so
that a late usage record can complete an earlier response. Pass a file
path to include information stored in adjacent files. Use `-subagents` with
`ccfmt` to merge related workers into an export.

```sh
ccfmt -format jsonl "$trace" > entries.jsonl
cccat < entries.jsonl > again.jsonl
cmp entries.jsonl again.jsonl
```

This pipeline preserves normalized entries. The original files may
contain extra records, prompts, tool inputs and outputs, and message
bodies. Treat all exports as private.

From a checkout, check the round trip and inspect a swarm with the
included example.

```sh
go install ./cmd/... ./internal/cmd/ccroundtrip
lead=testdata/antigravity-switch/brain/lead
ccroundtrip -native -strict -swarm "$lead"
ccswarm models "$lead" -member monitor
ccswarm board "$lead" -trace -since 1
ccswarm messages "$lead" -member audit -json
ccswarm activity "$lead" -member monitor
```

`ccroundtrip` also accepts individual session paths and directories.
`-strict` fails on incomplete tool references, malformed rows, missing
step outputs, and conflicting Antigravity companions. An active session
can have calls awaiting results. `-json` gives counts for each file and
sets `native_verified` when the restored records also passed a second
read. Use `-native` to require this check for every input.

### Restoring native records

For a saved session, use `cccat -keep-native` or
`ccfmt -format jsonl -keep-native` with one file. This keeps original
JSON records alongside the normalized entries, including folded
Codex counters, superseded Gemini messages and compact Antigravity fields.
Use `ccfmt -format native` on the unfiltered entries to restore the records.

```sh
ccroundtrip -native -strict -json "$trace"
cccat -keep-native "$trace" > saved.jsonl
ccfmt -format native saved.jsonl > restored.jsonl
```

Restoration replays `nativeRecords` or `data` in order. It ignores edits
to the normalized fields. JSON whitespace and escaping may change.
A Gemini snapshot or OpenCode session export produces one JSON document.
A journal or event stream produces JSONL. Keep the sidecars and related
files. For an Antigravity directory, `-keep-native` selects the primary
log. Pass an explicit log path to save its particular encoding.

The default JSONL output already retains the original records for pi
sessions, OpenCode session exports and the following command outputs.

| Harness | Command options |
|---|---|
| Claude Code | `-p --verbose --output-format stream-json` |
| Codex | `exec --json` |
| Gemini CLI | `--output-format stream-json` |
| OpenCode | `run --format json` |
| pi | `--mode json` |

Codex and Gemini CLI can report usage only for a whole turn. In that case
`ccstats -format json` marks the model run `aggregate` and leaves its
request count at zero. Use the saved session for individual requests.

### OpenCode

Read a session export, a legacy `storage/session` file, or an OpenCode
database. Set `id` to the full session ID, including `ses_`, to select one
session. Database reads include committed changes in the write-ahead log
and leave the source read-only.

```sh
ccsessions -harness opencode -since 7d
db="${OPENCODE_HOME:-${XDG_DATA_HOME:-$HOME/.local/share}/opencode}/opencode.db"
ccroundtrip -strict "$db#$id"
cccat "$db#$id" | ccfmt -format opencode > restored.json
```

You can also start with `opencode session export "$id"` (OpenCode 2)
or `opencode export "$id"` (OpenCode 1). The `opencode` and `native`
formats reconstruct one session from the records in an unfiltered JSONL
export. Keep that JSON for fork metadata. OpenCode 2.5.1 rewrites the
update time and omits the fork on import. A fork's copied prefix stays
in the transcript and is excluded from usage. A child session has its
own usage.

`opencode run --format json` emits a stream of events. The same pipeline
restores the events. A run stream can omit the user prompt and model.

### Gemini CLI and pi

For Gemini CLI, use a saved chat snapshot or a JSONL journal. The reader
applies updates, patches, and rewinds before reporting messages and usage.
Pass the parent chat file to `ccfmt -subagents` to include nested agents.
`ccimport` writes a journal by default. Use `-out chat.json` for a snapshot.

For pi, read the session JSONL or the output of `pi --mode json`.
The normalized entries retain native records in `data`, including model
changes, parent IDs, and branch summaries. The model history follows the
responses even when a resume omits a model change record.

### Antigravity and Claude Code teams

Session indexing and `ccresume` search the standard Antigravity desktop
and CLI stores. To include other profiles, list their absolute data
directories (the parents of `brain`) in `ANTIGRAVITY_HOMES`. Separate
paths with `:` on Unix or `;` on Windows.

```sh
export ANTIGRAVITY_HOMES="$HOME/work/.gemini/antigravity-cli:$HOME/lab/.gemini/antigravity"
```

This expands discovery only. It leaves the active account unchanged.

For Antigravity, open a conversation directory to include steps saved
only in the compact log. The reader adds them when the full log has a
single ordered match and marks them `compact_only`. Open a transcript
file for just its rows. Opening a numbered chunk reads the complete
sequence in order. `ccroundtrip` compares available chunks byte for
byte with each aggregate file.

A roster records assignments. `ccswarm models` shows requests,
acknowledgments, worker notices, errors, and actual responses separately.
Use `-member` with a name or conversation ID to follow a worker. The step
owner identifies the transcript to open. A coordinator's request and the
worker's first response use independent step numbers.
`ccswarm work -json` groups consecutive responses by model, including
returns to an earlier model. A metered checkpoint without a model stays
unattributed.

`ccswarm board` reads saved posts. `-trace` links a post or assignment
brief to its author's response and tool result. If the result is missing,
a unique author and text match is marked `matched_by: text`. It leaves
the result step and acknowledgment unset.
`ccswarm activity` shows the head and sequences returned by each read.
An empty result can have a nonzero head. `ccswarm messages` shows inbox
deliveries, including direct messages, task updates, board notifications,
subagent prompts, and worker errors. A delivery can point to the sender's
tool result. The sending call and recipient's step are recorded separately.
Ambiguous receipts list `candidate_steps` and leave `recipient_step` unset.

`ccswarm show -json` lists roster members and additional agents invoked by
the coordinator separately. Use `ccswarm messages "$lead" -kind invocation`
to follow prompts to these agents. Claude Code teams use their saved team
roster, task files, and member inboxes.

## Session IDs

`mksid` generates timestamp-sortable UUIDs that embed a hash of the
current git repo. IDs sort chronologically by creation time, and the
embedded repo hash correlates sessions back to a working tree without
extra lookups. Use them as filenames, log keys, or correlation IDs
across `cc` tools.

## NAC sessions

NAC conversations are stored as SQLite snapshots. cc reads the default
`NAC_HOME/store.db`, `XDG_CONFIG_HOME/nac/store.db`, or
`~/.config/nac/store.db`, and the current project's `.nac/store.db`.
For a custom store, including a path configured in NAC's `config.toml`, set
`CC_NAC_STORE` explicitly:

```sh
export CC_NAC_STORE=/path/to/store.db
ccsessions -harness nac -since 7d
ccresume -harness nac SESSION_ID
ccrender SESSION_ID
cccat -text "$CC_NAC_STORE#nac:SESSION_ID"
cass index
```

`STORE#nac:SESSION_ID` identifies one database row. Quote the locator in the
shell; URL escape IDs containing reserved characters. These locators work
with the transcript commands and are returned by discovery and `ccresume
-paths`. They are read through cc tools rather than filesystem utilities.

See [NAC format and coverage](docs/nac.md) for storage details and limits.

## Library

The `cc` package gives you an [`Entry`](https://pkg.go.dev/github.com/tmc/cc#Entry)
stream over a session JSONL plus helpers for summarization and git
worktree resolution:

```go
entries, err := cc.ReadFile(ctx, "session.jsonl")
if err != nil {
    log.Fatal(err)
}

s := cc.Summarize("session.jsonl", entries)
fmt.Println(s.SessionID, s.ModelHistory, s.DistinctCWDs)
```

See the [pkg.go.dev reference](https://pkg.go.dev/github.com/tmc/cc) for
the full API.

## Subpackages

- [`cc`](https://pkg.go.dev/github.com/tmc/cc) — core types and reader
  for native and normalized sessions.
- [`ccusage`](https://pkg.go.dev/github.com/tmc/cc/ccusage) groups metered
  requests and model runs.
- [`ccswarm`](https://pkg.go.dev/github.com/tmc/cc/ccswarm) reads
  Antigravity boards and Claude Code teams.
- [`cass`](https://pkg.go.dev/github.com/tmc/cc/cass) — Coding Agent
  Session Search: a SQLite FTS5 index over sessions from multiple
  agents, with collectors, store, and a service layer.

## Commands

### Session viewing and formatting

| Command | Description |
|---|---|
| [`ccsessions`](https://pkg.go.dev/github.com/tmc/cc/cmd/ccsessions) | List and summarize coding-agent sessions. |
| [`ccfmt`](https://pkg.go.dev/github.com/tmc/cc/cmd/ccfmt) | Format transcripts, export JSON or JSONL, or group work by turn. |
| [`creplay`](https://pkg.go.dev/github.com/tmc/cc/cmd/creplay) | Replay a coding-agent session in a terminal UI. |
| [`cccat`](https://pkg.go.dev/github.com/tmc/cc/cmd/cccat) | Filter and display coding-agent session entries. |
| [`cchistory`](https://pkg.go.dev/github.com/tmc/cc/cmd/cchistory) | Search through Claude Code session history. |
| [`cctime`](https://pkg.go.dev/github.com/tmc/cc/cmd/cctime) | Show a timeline of events in a coding-agent session. |

### Search, resume, indexing

| Command | Description |
|---|---|
| [`cass`](https://pkg.go.dev/github.com/tmc/cc/cmd/cass) | Index and search AI coding-agent session history (Claude Code, Codex, etc.). Covers `detect`, `index`, `search`, `resume`, `links`, `map`, `stats`, `subagents`, `workflows`, `requests`, and `web`. |
| [`cass web`](https://pkg.go.dev/github.com/tmc/cc/cmd/cass) | Start the web UI server for browsing indexed sessions. |
| [`cass goals`](https://pkg.go.dev/github.com/tmc/cc/cmd/cass) | List goal-mode objectives indexed from sessions. |
| [`cass skills`](https://pkg.go.dev/github.com/tmc/cc/cmd/cass) | Look up which sessions, in any harness, used a skill. |
| [`ccresume`](https://pkg.go.dev/github.com/tmc/cc/cmd/ccresume) | Find a recent coding-agent session and resume it. |
| [`ccstats`](https://pkg.go.dev/github.com/tmc/cc/cmd/ccstats) | Report token usage, tool counts, and timing for sessions, or run `ccstats characteristics` for cross-session usage characteristics. |
| [`cass requests`](https://pkg.go.dev/github.com/tmc/cc/cmd/cass) | Show indexed API request breakdowns and capture metadata. |
| [`ccloc`](https://pkg.go.dev/github.com/tmc/cc/cmd/ccloc) | Print the Claude Code agent cache location for a directory. |

### Inspection and analysis

| Command | Description |
|---|---|
| [`ccdiff`](https://pkg.go.dev/github.com/tmc/cc/cmd/ccdiff) | Show file changes made during coding-agent sessions. |
| [`ccfiles`](https://pkg.go.dev/github.com/tmc/cc/cmd/ccfiles) | Extract file operations from coding-agent sessions. |
| [`ccerr`](https://pkg.go.dev/github.com/tmc/cc/cmd/ccerr) | Find errors in coding-agent sessions. |
| [`cctool`](https://pkg.go.dev/github.com/tmc/cc/cmd/cctool) | Extract tool use details from coding-agent sessions. |

### Authoring and integration

| Command | Description |
|---|---|
| [`cmsg`](https://pkg.go.dev/github.com/tmc/cc/cmd/cmsg) | Format stdin as Claude messages in NDJSON format. |
| [`mksid`](https://pkg.go.dev/github.com/tmc/cc/cmd/mksid) | Generate timestamp-sorted session IDs with git repo context. |
| [`cchandoff`](https://pkg.go.dev/github.com/tmc/cc/cmd/cchandoff) | Build a cross-tool handoff prompt from a prior session. |
| [`ccimport`](https://pkg.go.dev/github.com/tmc/cc/cmd/ccimport) | Convert Claude Code session JSONL into Gemini CLI chat format. |
| [`ccmemory`](https://pkg.go.dev/github.com/tmc/cc/cmd/ccmemory) | List and read Claude Code auto-memory files. |
| [`specgate`](https://pkg.go.dev/github.com/tmc/cc/cmd/specgate) | Gate a spec on a fresh-context reviewer: fail until every blocker is resolved. |
| [`ccmcp`](https://pkg.go.dev/github.com/tmc/cc/cmd/ccmcp) | [Compare MCP configurations, manage profiles, review sync plans and inspect tool usage](cmd/ccmcp/doc.go). |
| [`ccsync`](https://pkg.go.dev/github.com/tmc/cc/cmd/ccsync) | Diff one source of AGENTS.md, skills and MCP servers against Claude, Codex and agy (dry run only). |
| [`ccconfig`](https://pkg.go.dev/github.com/tmc/cc/cmd/ccconfig) | Manage Claude Code configuration. |

### Multi-agent coordination

| Command | Description |
|---|---|
| [`ccswarm`](https://pkg.go.dev/github.com/tmc/cc/cmd/ccswarm) | Inspect swarms, model changes, board posts, and inbox deliveries. |
| [`ccteam`](https://pkg.go.dev/github.com/tmc/cc/cmd/ccteam) | Manage Claude Code agent teams. |
| [`ccagent`](https://pkg.go.dev/github.com/tmc/cc/cmd/ccagent) | Inspect agent status and coordinate agents. |
| [`ccspawn`](https://pkg.go.dev/github.com/tmc/cc/cmd/ccspawn) | Spawn Claude Code agent processes in teammate mode. |
| [`ccinbox`](https://pkg.go.dev/github.com/tmc/cc/cmd/ccinbox) | Read and write agent inbox messages. |
| [`cctask`](https://pkg.go.dev/github.com/tmc/cc/cmd/cctask) | Manage persistent tasks for agent teams. |
| [`ccapprove`](https://pkg.go.dev/github.com/tmc/cc/cmd/ccapprove) | Handle plan and permission approval workflows. |
| [`cclanes`](https://pkg.go.dev/github.com/tmc/cc/cmd/cclanes) | Show work lanes with their gate results and live agents, and flag unattended failing or paused gates. |

### Meta

| Command | Description |
|---|---|
| [`cctl`](https://pkg.go.dev/github.com/tmc/cc/cmd/cctl) | Unified control command dispatching to the others (`cctl cass` ≡ `cass`, `cctl m` ≡ `cmsg`, `cctl r` ≡ `creplay`, `cctl goals` ≡ `cass goals`, `cctl skills` ≡ `cass skills`, `cctl requests` ≡ `cass requests`, `cctl web` ≡ `cass web`, etc.). |

Run any binary with `-h` for full flag documentation, or read its
[godoc](https://pkg.go.dev/github.com/tmc/cc) page.

## Editor integration

A small Vim plugin under [`vim/`](vim/) provides syntax highlighting
and filetype detection for Claude Code session JSONL files.

## See also

- [`cass/DATAMODEL.md`](cass/DATAMODEL.md) — formal data model for the
  session index (node and edge types).
- [`docs/TRACE_INTEROP.md`](docs/TRACE_INTEROP.md) — trace interop
  notes for cross-agent session data.

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md).

## License

[MIT](LICENSE).
