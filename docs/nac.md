# NAC session support

cc reads NAC SQLite stores without migrating their schema or changing stored
conversations. The reader uses a read transaction and selects one session by
its ID. The default home follows `NAC_HOME`, `XDG_CONFIG_HOME/nac`, then
`~/.config/nac`. Discovery also checks `.nac/store.db` in the current working
directory. `CC_NAC_STORE` selects one custom database instead of those defaults;
use it for NAC's `--store-path` or `[storage].store_path` configurations.
cc does not parse NAC's TOML configuration.

## Locators and commands

A locator has the form `/absolute/store.db#nac:SESSION_ID`. The suffix uses
URL query escaping, so an opaque ID such as `a/b` becomes `a%2Fb`. The store
path remains a filesystem path. Quote the entire locator in shell commands.

`ReadFile`, `SummarizeFile`, `ResolveSessionFile`, `FindSessionFiles`,
`AllIndexEntries`, and the transcript commands accept or return these locators.
`ccsessions`, `ccdistill`, and `ccresume` accept `-harness nac`.
`ccresume`, `ccbrowse`, and `cass` produce `nac resume ID --store-path STORE`,
retaining the actual database path even when it differs from the stored row's
`store_path`. `ccloc -nac -home` and `-root` return the NAC home directory.
NAC has no per-project session directory.

The cass collector indexes conversations, tool results, and retained worker
episodes for search. Its `Store` field overrides default discovery. The live
index watcher accepts database and WAL changes. Its parse cache reads fresh
snapshots, and cc's summary cache includes the WAL file in its validity stamp.
Discovery includes activity in episodes, worksets, and items even when the
session row's update timestamp is unchanged. A database watcher event rereads
the selected store so changes to retained history and plans are indexed.

## Normalization

| NAC data | cc representation |
| --- | --- |
| Session ID, cwd, created/updated time | Session metadata and summary |
| System message | System entry marked as metadata |
| User or assistant content | Text content block |
| Assistant reasoning | Thinking block; structured details in `ThinkingMetadata` |
| Function call with JSON string arguments | Tool-use block with decoded JSON input |
| Tool message | User entry containing a linked tool-result block |
| Per-response token usage | Usage on final assistants with no tool calls |
| Worker episode | Sidechain `nac_episode` progress entry from `ReadSubagents` |
| Workset and item | `nac_workset` / `nac_workset_item` system entries with retained data |
| Backend, reasoning setting, sandbox, host, response durations | Session metadata `Data` |

NAC already separates uncached input and cached input. The reader preserves
those counts and does not subtract cache tokens again. Usage vectors align
with assistant messages whose tool calls are absent or empty, rather than
with intermediate assistant tool calls. Absent usage remains absent.

NAC records session timestamps but no message timestamps. Message entries
keep zero timestamps and remain in their persisted order. The reader emits
separate session creation/update entries. It does not assign invented times
or request IDs to messages. Time-based request usage reports therefore lack
per-request timing for NAC.
When related retained history or plan data is newer, a `store_updated` entry
records that activity time separately from the session row's update time.

`Tail.Poll` returns replacement snapshots. Byte-offset reads return a full
snapshot at offset zero; nonzero offsets return `ErrTailInvalid`. The built-in
ccrender viewport refreshes the whole snapshot. The cass session SSE endpoint
emits initial `entry` events and, with `follow=true`, a `replace` event holding
the entire normalized entry array when the persisted snapshot changes.
Clients consuming that event must replace their transcript.

## Persistence limits

Persisted tool messages contain only a call ID and content. The reader does
not infer `is_error` from that content. API failures and cancellations may
leave only the user's message in SQLite. Their live event envelopes contain
the failure information, but are not stored as conversation messages.

Worker episodes retain final summaries, not full worker conversations or
tool traces. cc exposes those summaries as sidechains without manufacturing
tool calls. Worksets describe durable plans; their presence does not prove
that their items ran. SQLite conversation support does not ingest NAC web
replay envelopes or SSE captures. NAC's event sequence IDs restart with the
server process and are not durable session cursors.

The reader does not export API key environment names or extra HTTP headers.
Remote host and sandbox metadata are retained, but local fixtures do not
qualify remote execution, containers, OAuth, MCP, or hosted model behavior.

## Evidence

The synthetic fixture covers eight persisted NAC session shapes, including
resumed conversations, tool calls, absent threads, errors, cancellation,
worksets, and live streams. It excludes authentication settings.

Reader tests reconstruct SQLite stores from that fixture and cover content,
tool linkage, usage, discovery, legacy columns, corruption, cancellation,
WAL updates, and replacement tailing. Integration tests cover cass indexing,
search, web paging, SSE replacement, and WAL reindexing. Workset tests cover
retained plan/item data and exclusion of authentication metadata.
