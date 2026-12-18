// Command cass indexes and searches AI coding-agent session history.
//
// CASS (Coding Agent Session Search) aggregates sessions from Claude Code,
// Codex, Cursor, and other agents into a unified SQLite FTS5 index, then
// exposes search, resumption, and graph views over the resulting corpus.
//
// # Usage
//
//	cass <command> [args]
//
// # Commands
//
//	detect     Detect installed AI coding agents.
//	index      Index sessions from detected agents.
//	search     Search indexed sessions.
//	show       Read a range of numbered session entries.
//	resume     Search and resume a session interactively.
//	goals      List goal-mode objectives.
//	decisions  List questions, plan decisions and goal completion gates.
//	memory     List project memory documents, read counts and staleness.
//	friction   Report tool outcomes and session friction rates.
//	skills     Look up which sessions used a skill.
//	links      Show inter-session communication graph.
//	map        Show iTerm2 <-> Claude session ID mappings.
//	stats      Show index statistics.
//	subagents  List Task subagent runs.
//	workflows  List native workflow runs.
//	requests   Show indexed API request breakdown.
//	trajectory Show or diff exactly what an API call was given.
//	mcp        Serve read-only session tools over stdio.
//	web        Start the web UI server.
//
// The web server listens on 127.0.0.1:8080 by default.
// Use cass web -addr :8080 to listen on all interfaces.
//
// # Common flags
//
//	-db path    Path to the SQLite index (default ~/.cache/cass/index.db).
//	--api-request-dir  Directory of API request export files to ingest.
//	-json       Emit machine-readable JSON instead of text.
//	-v          Verbose logging.
//
// # Index redaction
//
// By default cass redacts session text and rewrites the home directory before
// writing its search index. The cc session-entry cache uses the same setting.
// Set CC_INDEX_REDACT=false to store text without redaction. After enabling
// redaction on an existing index, run cass index --force to index the
// available source sessions again. Agent transcript files retain their
// original contents.
//
// # Search flags
//
// These apply to both search and resume:
//
//	-snippet N  Tokens of surrounding text in each match snippet, 0 to 64
//	            (default 40). FTS5 documents 64 tokens as the maximum and
//	            returns one snippet per row, so that is the ceiling. 0
//	            omits the snippet line.
//	-render     Open the top hit's transcript in the pager, positioned at
//	            the first match of the query.
//
// # Examples
//
// Detect agents and index their sessions:
//
//	cass detect
//	cass index
//	cass index ~/.codex/sessions/2026/05/03/session.jsonl
//
// Index a local seshi store by path. Set SESHI_STORE__URL to its file:// URL
// to include it in automatic detection.
//
//	cass index /path/to/seshi-store
//
// To index GenAI spans, point CASS_OTLP_DIR at the directory where the
// OpenTelemetry Collector file exporter writes uncompressed JSON traces.
// The default is ~/.cass/otlp. Keep rotated files for conversations that
// may receive late spans. Sessions appear ten minutes after their last span.
// cass indexes usage and tool counts even when content capture is disabled.
//
//	CASS_OTLP_DIR=/path/to/trace-spool cass index
//
// Search the index, optionally filtered by workspace or git worktree:
//
//	cass search "retry policy"
//	cass search --git-common-dir /path/to/repo "retry policy"
//	cass search -snippet 64 "retry policy"
//	cass search -render "retry policy"
//
// Read entry 20 and the two entries on either side. Entry numbers start at zero.
//
//	cass show SESSION_ID -around 20 -context 2
//
// List structured decisions in an exact Git common directory, newest first.
// The time window includes -since and excludes -until. A date means midnight
// UTC. Each NDJSON object includes the arguments for a cass show command.
// Opening the source requires the original transcript at its indexed path.
// The decisions MCP tool returns the same session ID and, when available,
// the sidechain and entry UUID for read_session.
//
//	cass decisions -repo /path/to/repo/.git -since 30d
//	cass decisions -session SESSION_ID -format ndjson
//	cass show SESSION_ID -entry ENTRY_UUID
//
// List indexed project memory files or search their metadata and Markdown text.
// The memory table reports both the number of Read tool calls and the number
// of distinct sessions that issued them. The project read rate is the fraction
// of indexed project sessions that issued a Read for a memory file in their own
// project. A modified file changed after its last recorded read. An unread
// file has no recorded reads. Use the global -json flag to emit one JSON
// object per matching memory file.
//
//	cass memory
//	cass memory -project ENCODED_PROJECT -format ndjson
//	cass search -kind memory "retry policy"
//
// Register cass with a local MCP client. Each tool call reads a private
// snapshot of the index. When the source database or its journal changes,
// the next tool call refreshes the snapshot. The source files stay read-only.
//
//	claude mcp add cass -- cass mcp
//
// Report token utilization across every indexed harness:
//
//	cass usage weekday
//	cass usage repos -n 8
//	cass usage calendar -since 52w
//	cass usage daily -bucket week -cumulative -by agent
//	cass usage sessions -since 1w -n 10
//	cass usage -unit usd -since 30d
//	cass usage -by skill
//	cass usage sessions -by workflow
//	cass usage -check stats-cache
//
// # Usage
//
// The usage command reports one row per model request, with the four token
// counts normalized to the Anthropic convention so that harnesses which
// report cached tokens inside their input count are comparable with those
// which report them separately. Views:
//
//	weekday    Mean, median and active days per weekday over whole weeks.
//	heatmap    Weekday by local hour.
//	calendar   Week columns by weekday rows, as /stats and /usage daily draw.
//	repos      By repository, with the unattributed rows as a visible bucket.
//	providers  By harness and vendor.
//	models     Share and four-way split per model.
//	daily      A bar per day or week, optionally cumulative or split.
//	sessions   Each session's share of the window, largest first.
//
// Common flags: -since (Nw, Nd, or 0 for all time), -until, -unit
// (total, context, output, input, cost), -agent, -repo, -model, -tz,
// -no-sidechain, -n, -week-start, -session, and -format json.
//
// Use -unit usd to price the requests in the window, or -by goal, workflow,
// or skill to break down the same USD total. Each dollar figure is the API
// list-price equivalent of the priced tokens. Counts alongside it identify
// uncovered tokens and requests. Each request uses its indexed timestamp,
// which falls back to the session start when available. Requests with an
// unknown model or a date outside the catalog contribute only to the unpriced
// counts. A cache write of unknown duration can leave a request partly priced.
// The cost unit still uses relative weights.
//
// A goal or workflow row names its parent session and objective or run ID.
// Skill rows use skill names without plugin prefixes, counting selected and
// loaded skills. A session with multiple links appears once under their
// combined names. Sessions without a link appear under unlinked. The report
// lists every group and the total for the window.
//
// The sessions view divides by the whole window, so -session narrows which
// rows print without changing the denominator: it answers what fraction of
// the week's tokens one session accounted for.
//
// Rows appear only for sessions indexed since the usage table was added;
// cass has no backfill, so run cass index --force once and the command
// warns while the index predates the table.
//
// # Friction
//
// Friction rows show detector counts for each harness and sidechain status.
// By default cass reports each session separately. Use -by tool, harness,
// repo, or day to group sessions together. Day boundaries are UTC.
//
//	cass friction -by tool
//	cass friction -by session -format ndjson
//	cass friction -validate /path/to/labels.jsonl
//	cass index -friction
//
// Each row gives its numerator, denominator, and rate per 100. A zero
// denominator leaves the rate undefined. Outcome rates divide by tool calls,
// retries and recoveries by failed calls, interrupts and heuristic user
// corrections by user turns, and compactions and API errors by model
// requests. The tool view reports signals attributable to a tool call.
// The breakdown field counts the recorded causes within a signal.
// Correction detection is experimental. Validation reports precision and
// recall per harness and signal using independent hand labels.
//
// Friction data is collected during ordinary indexing. To fill in sessions
// indexed with an older cass or apply a revised detector, run cass index
// -friction. For a source indexed under a relative path, run the refresh
// from the directory used to index it. Reports cover sessions with an
// indexed friction measurement.
// The -format json and -format ndjson flags both write one JSON
// object per line.
//
// # Skills
//
// The skills command answers which sessions, in any harness, used a skill.
// With no argument it lists skills by the number of sessions that used them;
// with a skill it lists those sessions, most recent first, and how each one
// used it:
//
//	cass skills
//	cass skills go-team-codebase-review
//	cass skills -agent codex -since 168h 'go-team-*'
//	cass skills -summary -pwd
//	cass search -skill nlm "notebook"
//
// A skill matches by name without regard to case or plugin prefix, so
// deep-research matches anthropic-skills:deep-research. It may be a glob,
// and an argument containing a slash matches the skill's path instead.
//
// A session uses a skill when it selects it (a Skill tool call, a slash
// command, a Codex $skill mention, Pi's /skill:name, OpenCode's skill tool,
// Gemini's activate_skill) or loads its SKILL.md. Skills that were only
// listed as available, or only appeared in context, are kinds available and
// expanded; -kind all includes them.
//
// Skill signals are re-extracted when a session is indexed. To apply a newer
// extractor to sessions that have not changed, without rebuilding the
// index, run:
//
//	cass index -skills
//
// # Trajectories
//
// The trajectory command answers what each captured API call was given,
// including after compaction or an edit. It splits every request into
// items (system blocks, tool definitions, message content blocks such as
// tool_use and tool_result), stores each distinct item once, and records per
// call the ordered list of items it was given and the list it produced:
//
//	cass trajectory import ~/Desktop/Session.proxymansessionv2
//	cass trajectory list <session>
//	cass trajectory show <session> 12
//	cass trajectory show -body <session> 12
//	cass trajectory diff <session> 11 12
//	cass trajectory search 'compaction summary'
//	cass index -session-dir <dir> -trajectories
//
// Calls are numbered from 1 in time order, as list prints them. show -body
// rebuilds the request body from its items, in the canonical JSON form the
// [github.com/tmc/cc/cass/trajectory] package describes. diff lists the
// input items of the first call missing from the second, and the reverse.
// Items are redacted like the rest of the index; HTTP headers are not stored.
//
// List subagent runs for a session:
//
//	cass subagents --by-agent-type
//
// See the [github.com/tmc/cc/cass] package for the underlying library and
// data model.
package main
