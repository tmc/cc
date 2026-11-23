# Portable agent integration

Status: proposed; planning only. Date: 2026-10-10.

## Outcome

Provide the coding workflow that iTerm2's native Claude integration enables—agent status, related coding/diff/review sessions, shared findings, and optional review handoffs—across agents and terminal backends.

The portable contract is the workflow. Native toolbars, peer switching, status dots, and Clippings are optional presentations. A Ghostty workspace can use tabs/splits and a CLI view without reproducing iTerm2's UI. A workspace can put a Claude coder in Ghostty and a Codex reviewer in tmux.

First deliver status plus manual review handoff for Claude Code and Codex. Add workspace creation and explicitly enabled automation after identity and delivery contracts pass. No implementation, hook installation, global binary replacement, or delegation is authorized by this document.

## Evidence and existing work

The plan was grounded in these local snapshots; recheck revisions before implementing:

| Project | Baseline | Relevant pieces |
|---|---|---|
| cc | `d35d227d71be32968876d31d566c3a096cf19b5d` | Transcript readers, harness discovery, cchooks diagnostics, cass/it2bind, Claude team commands |
| it2 main | `32e17fd7729f6e1d12bd8cbb1d21bf36bd8d9a2f` | Client, agent hook installer/logger, pane-to-conversation bindings, guarded send-text |
| it2 multi-terminal branch | `48375bc2cc7ee8577c42f870ee10675603553769` | `feature/multi-terminal-backend`; terminal/backend.go, Ghostty and kitty adapters |
| Native iTerm2 | `f5147e4aa9e17c015d7cd6d26022e962a8c6c486` | Swift cc-status, Workgroups, Clippings, status-driven review handoffs |

### Native API alignment handoff

Codex D738 completed the local it2 alignment on 2026-10-10. Its report and capability matrix were read, and the changed command files were confirmed present; this planning turn did not independently rerun its tests. The changes remain unstaged and the global CLI has not been replaced.

Implemented: session set/get status, background-count reads, top-level set-status, add/archive Clippings, server-side delta/turn/precondition/expiration options, local tmux addressing, and protocol-gated Session Notes. D738 reports full tests, vet, focused race tests, command-hierarchy regeneration comparison, and the standalone documentation checker passed. Lint remains unqualified because its analyzer crashed; make check-docs stopped at the expected uncommitted hierarchy diff.

D738's disposable iTerm2 3.7.4 / protocol 1.18 session accepted basic status/count and Clippings operations and was closed. Newer status signatures and status reads were rejected without mutation fallback; Session Notes require protocol 1.20. Newer atomic/expiration behavior, tmux control-mode lookup, Clippings UI/Workgroup routing, and Session Notes remain live qualification gates. These results provide the iTerm2 API foundation for slices 2 and 6; they do not complete portable endpoints, agent-state reduction, or protected cross-backend handoff.

Receipts retained at `/Users/tmc/tmp/it2/20261010-native-api-alignment/codex/report.md` and `capability-matrix.md` in that directory. Reconcile this local change set before implementing the portable work.

The inspected multi-terminal branch has a broad Backend interface and a Ghostty adapter that uses process enumeration and parent PID as a session ID. Its comments predate current automation support. Those IDs cannot establish a target surface for safe delivery.

Ghostty documents a macOS AppleScript API introduced in 1.3.0, covering terminal identifiers, enumeration, creation, focus, and input. The installed app here is 1.2.1; reading its scripting dictionary with sdef failed. Treat the newer adapter as a version-gated implementation/qualification target. The inspected documentation does not establish composer inspection, atomic conditional input, or an agent acceptance receipt. [Ghostty AppleScript](https://ghostty.org/docs/features/applescript).

kitty provides a remote-control protocol; probe enabled operations and permissions per instance rather than equating an installed executable with availability. [kitty remote control](https://sw.kovidgoyal.net/kitty/remote-control/).

Current cc readers identify more harnesses than its live integration supports. Transcript parsing for a harness is not evidence of its hook, control, or resume support. In particular, the existing ccagent/ccinbox/ccspawn commands implement Claude team workflows; preserve those interfaces instead of silently redefining them as universal live integration.

Source starting points:

- cc: [harness.go](../harness.go), [cchooks](../cchooks/doc.go), [pane bindings](../cass/it2bind/it2bind.go), [ccagent](../cmd/ccagent/main.go), [ccinbox](../cmd/ccinbox/main.go).
- it2: `internal/agenthooks`, `internal/agentbind`, `internal/destination`, `internal/cmd/session/session_send_text.go`, and the branch's `internal/terminal`.
- iTerm2: `cc-status/Sources/cc-status`, `sources/Workgroups/WorkgroupPresets.swift`, `iTermWorkgroupPeerPort.swift`, `sources/ClaudeCode/Orchestration/WorkgroupIntrospection.swift`, and `code-review-system-prompt.txt`.
- Existing integration repository: `resume-iterm-sessions` joins transcript evidence to terminal locations and supplies swarm views/actions. Reuse its evidence and action contracts; do not create a competing identity resolver in each command.

## Ownership and dependencies

| Owner | Responsibility | Boundary |
|---|---|---|
| cc | Agent adapters, operational status, conversation/run identity, finding artifacts, review policy | Does not implement terminal vendor transports |
| it2 | Backend discovery, scoped endpoint identity, layout/focus/read/input operations, terminal-side delivery evidence | Does not infer success from an agent's screen or maintain the canonical review queue |
| cc workspace coordinator | Join a conversation/run to a terminal endpoint; launch and coordinate a portable workflow | Uses versioned it2 JSON commands; no imports of it2 internal packages |
| cass / swarm tools | History, search, graph and dashboard projections | Consume the same bindings/status/receipts; no independent mutable workflow truth |
| Native terminal UI | Optional projection of status, workspace roles, and findings | UI failure does not lose the operational record |

Do not introduce a cc↔it2 Go module dependency cycle. Start with a versioned subprocess JSON contract. The cc caller sets an explicit it2 executable path; it2's advertised application/backend identity distinguishes our CLI from iTerm2's different bundled program of the same name.

Keep interfaces narrow: capability lookup, endpoint enumeration, launch, input delivery, screen observation, and presentation are separate operations. Configuration editing is not a requirement for a backend that only lists or sends. Pass context/deadlines to external calls.

The new portable coordinator belongs to cc-workspace. Existing swarm execution paths remain intact; subsequent convergence must reuse the same journal/receipts rather than add a second executor for a workspace. Extract shared implementation only when both callers have a concrete need.

## Identity and capabilities

Keep these identities distinct:

| Identity | Meaning |
|---|---|
| Agent conversation | Harness + origin host/store + native conversation ID; durable across resumes |
| Agent run | One process incarnation participating in that conversation; new ID on restart/resume |
| Turn / task | Agent-native ID when supplied; otherwise an explicitly local correlation, with weaker ordering guarantees |
| Terminal endpoint | Backend + host + instance/server + native surface/pane ID |
| Binding | Conversation/run → endpoint, with a generation and evidence of ownership |
| Workspace / role | Workflow identity and coder/reviewer/diff relationship; independent of layout |
| Review / delivery | One review of one change snapshot; one attempted handoff of its findings |

Include a server/incarnation identity for numeric kitty/tmux IDs and backend instance identity for GUI endpoints. A PID is evidence about a process, not a substitute for a surface ID. Boot identity is metadata where native sessions survive a restart; explicit incarnation and binding generations determine freshness.

Terminal emulators and multiplexers are different layers. For Ghostty containing tmux, tmux owns the pane input target and Ghostty owns outer window presentation. Resolve the inner pane first; never use the outer terminal's inherited ID as fallback. Remote endpoints include the connection origin so identical socket paths/PIDs on two hosts cannot collide.

Managed launch creates a random binding token and generation before spawning. Hooks register the actual native conversation ID against that run. An inherited token alone does not let a subagent replace its parent's binding. Resuming elsewhere opens a new run/binding and retires the old one. For pre-existing sessions, explicit attach verifies endpoint and agent evidence; ambiguous matches remain unresolved.

it2 reports operation-level capability results: supported, unsupported, unavailable, or unknown, plus backend/version, permission/configuration requirements, and checked time. Required capabilities include list, create, split, focus, close-owned, input-text, submit-key, read-screen, inspect-composer, conditional-input, observe-lifecycle, and native status/findings presentation. Native shape compatibility is separate from operational availability.

Do not claim transactionality when a backend only offers multiple AppleScript/remote-control calls. Disable automatic delivery when the available identity/readiness checks cannot protect the whole mutation, unless an agent control API can supply a stronger path.

## Agent input and status model

Add a small operational event record alongside vendor transcripts. It is not a replacement transcript format and does not change the export-first policy in [TRACE_INTEROP.md](TRACE_INTEROP.md). Vendor transcripts and hook payloads remain authoritative source evidence; normalized facts preserve a raw-source locator.

Record schema version, event ID, producer sequence, observed/received time, harness/version, conversation/run, binding generation, native turn/task IDs, event kind, optional detail, and source evidence. Never require agents to rewrite their transcript format.

Hooks should perform bounded local persistence, not fork it2 for every tool call. Start with unique event files written atomically into a private spool; a foreground watcher/coordinator reduces them and produces snapshots. Replay works without a daemon. Any future persistent service is an optional, explicit installation.

Deduplicate by event ID. Do not invent cross-producer ordering from arrival time. Task IDs and run/turn boundaries govern reduction; where an adapter cannot supply adequate ordering, expose uncertainty and disable dependent automation. Concurrent hook invocations must not lose events. Partial writes/crashes must not publish partial events. Bound payload sizes and handle spool-full failures through agent-specific hook semantics without blocking ordinary agent work unnecessarily.

Model separate dimensions:

- Foreground activity: working, waiting, idle, unknown.
- Turn outcome: done, error, cancelled, or no outcome yet; preserve until seen or superseded.
- Background work: a task set/count with known/unknown completeness.
- Lifecycle: live, ended, or unknown.
- Evidence: reported/derived/observed, source/version, and freshness.
- Delivery readiness: independently verified, blocked, or unknown.

`idle` never means successful. Turn completion never implies that all background tasks finished. Unknown task coverage blocks automatic completion. A quiet transcript or process absence must not be promoted into a successful result. No-event timeouts may expire live evidence to unknown; they do not prove a long-running task stopped.

Use Claude and Codex adapters first, with separate versioned event tables. Current local Codex source lists Interrupt and SubagentStart/SubagentStop, while the current it2 installer table is smaller; sharing JSON field names does not establish identical events or semantics. Validate hook trust/enabling as well as installation. Claude's missing interrupt hook needs a separately measured observation or control signal; do not assume every backend can observe iTerm2's terminal progress expiry.

For other harnesses, publish independent capabilities for transcript read, lifecycle events, questions/permissions, background tasks, resume, and accepted-message acknowledgements. Add Pi/Gemini/OpenCode adapters only after checking their real contracts. Hooks are preferred; a native control API is stronger where available. Transcript tailing is advisory. Screen inference is explicit and visibly weaker.

## Proposed commands

These are proposed command contracts, not currently runnable examples:

| Command | Role |
|---|---|
| cchook | Receive native hook input; install/uninstall owned hook entries with dry-run and backups; diagnose runtime registration |
| ccstatus | List/read/watch operational status by conversation/workspace; output JSON or text; optionally project to a terminal |
| ccworkspace | Plan/create/attach/show/watch/close related roles; own bindings, workflow policy, and recovery journal |
| ccreview | Request reviews, add/list findings, describe reviewed snapshot, and archive review rounds |
| ccsend | Deliver an artifact/message to an explicitly identified conversation; return staged delivery evidence |

Keep cchooks and its library read-only for configuration diagnostics; the singular cchook command owns installation/runtime entry. Reuse cchandoff for constructing context and ccdiff for agent change evidence. Keep git diffs as the workspace view of repository changes.

Initially implement internal packages such as agentstatus, agentbind, reviewstore, and workspace only where a slice needs them. Public APIs come with runnable examples. Register new commands with cctl. Preserve current ccagent/ccspawn/ccinbox behavior; universal launch/control is not Claude's teammate protocol.

Use stdin/file inputs and JSON stdout for artifacts; diagnostics go to stderr. Resolve binaries once, preserve argv boundaries, and avoid interpolating prompts, paths, or credentials into shell source. Native review-prompt projection uses an explicit executable path rather than an unqualified it2.

## Workspace and findings

A workspace declares a repository/worktree, named coder and reviewer roles, agent commands, endpoint placement, diff command, and policy. Roles can occupy different backends. On iTerm2, use native Workgroups when available and qualified; otherwise use ordinary sessions. On Ghostty/kitty/tmux, use supported tabs/splits or CLI navigation.

Creation is journaled in stages. Record every created endpoint and ownership token. Partial failures retain the original coder and close only new, owned endpoints that can be verified. Never tear down unrelated tabs. Restart recovery inspects bindings and existing endpoints before recreating roles.

A review round names an immutable change snapshot: repo/worktree identity, HEAD/base, staged and unstaged diff hashes, and content hashes for included untracked files. Store the actual review input needed for reproduction. Findings name review ID, finding ID, author conversation/run, target workspace, file/line when relevant, title, detail, severity, and lifecycle.

For the first iteration, create the snapshot artifact and stop its review run if the live working tree changes unexpectedly; do not imply a reviewer of a moving directory reviewed an immutable snapshot. A later qualified isolated review checkout may improve concurrency. Keep generated/binary/secret inclusion rules explicit, and report exclusions without claiming complete review coverage.

The cc store owns review history and pending handoffs. iTerm2 Clippings can mirror it; other terminals use CLI/TUI views. Multiple reviewers retain independent finding/review IDs. A shared Clippings list is not enough evidence of which review produced a finding. Native findings without provenance require explicit import/association, not automatic attribution.

## Delivery protocol

Track separate stages: prepared, queued, transport-accepted, submitted, agent-accepted, and acknowledged/processed. Store unavailable stages as unknown. A successful AppleScript call or send-key operation establishes only its own stage. Acceptance does not establish that a finding was fixed.

Every action records artifact hash, delivery ID, intended conversation/run, endpoint/binding generation, policy, and receipt evidence. Re-resolve and verify immediately before mutation. Verify composer readiness independently from idle status; waiting prompts, partial user input, and uncertain identity defer automatic delivery.

Prefer agent-native structured input with a request ID and acceptance response. Terminal input is a fallback: identity/readiness checks, content transfer, completion boundary, and Enter are separate operations. Use backend-supported serialization or a measured acknowledgement; never copy a fixed sleep as a universal paste completion guarantee.

Persist the pending handoff if the coder is busy. Retry only after a relevant readiness event and only when non-delivery is known. If a crash/timeout leaves delivery ambiguous, reconcile via receipt/conversation evidence or require manual resolution; do not retype speculatively. Exactly-once terminal delivery cannot be promised without an acknowledgement/deduplication path. Agent control endpoints may implement idempotency; terminal adapters must state their weaker guarantee.

Do not archive findings merely because input was queued. Archive each round separately; record sent/accepted findings according to their actual receipt stage, preserving unresolved ones. Preserve the original artifact even after successful handoff.

## Optional automation

Manual handoff is the initial default. Later policies can request review after a completed coder turn and send findings after a completed reviewer turn. Policies are explicit per workspace and require adequate capabilities on both agent and terminal paths.

Gate automated review on known background completion, a successful or explicitly selected outcome, a new change snapshot, one unambiguous reviewer target, and a recorded pending action. Error/cancelled/unknown outcomes do not trigger success policy by being mapped to idle.

Gate automatic findings delivery on current review provenance, current binding, verified recipient readiness, no duplicate accepted delivery, and unchanged applicable snapshot or explicit stale-review handling. Missing receipt capability can limit the policy to prepare-only/manual submission.

Use a configurable round limit, time/cost budget where measurable, repeated-finding/change detection, and stop/HOLD on stale snapshots, delivery ambiguity, permission waits, or unknown task coverage. An empty shared list is not a loop termination proof. No auto-approval of agent permissions is part of this integration.

## Implementation slices and gates

| Slice | Scope and owner | Acceptance |
|---|---|---|
| 0. Contracts | cc plan + it2 backend owners | Pin source/app versions; agree JSON capability/identity/receipt contracts; identify active branch/worktree; fixtures establish existing gaps |
| 1. Portable endpoints | it2 | Namespaced instance/surface identity; capability probe; real Ghostty 1.3+ enumeration/create/focus; installed 1.2.1 reports unsupported; no PID-as-surface fallback |
| 2. Hook status | cc + it2 compatibility entry | Claude/Codex events replay to correct state; spool survives concurrent writers/crash; cchook install is idempotent and preserves unrelated hooks; old binding cannot overwrite new run |
| 3. Manual review | cc | One Claude coder/Codex reviewer run produces versioned findings; ccstatus watch and ccreview list work with native UI disabled; snapshot drift is detected |
| 4. Protected handoff | cc + it2 | Manual ccsend checks identity/readiness; wrong pane, changed generation, partial composer and busy coder defer; uncertain delivery is retained; receipt stages match evidence |
| 5. Portable workspace | cc + it2 | Create coder/diff/reviewer on iTerm2 and Ghostty or tmux; mix backends; rollback closes only owned endpoints; restart resumes records without duplicate launch |
| 6. Native presentations | cc + it2 | iTerm2 status/Clippings reflect cc state; unavailable UI doesn't fail recording; terminal-native updates cannot corrupt canonical findings |
| 7. Bounded automation | cc | Busy review handoff queues; readiness resumes once; duplicate hooks don't create duplicate reviews; error/unknown outcomes don't fake success; limits stop repeated cycles |
| 8. More agents/backends | Respective adapter owners | Each added adapter passes independently named event/identity/receipt contracts and real backend qualification; partial support is exposed |

Slices 2–4 can be developed against replay and a fake transport before newer Ghostty is installed. Slice 1 is required before claiming native Ghostty parity. The first portable proof must include one workflow on a non-iTerm backend; changing an iTerm UI flag is not that proof.

Minimum qualification matrix: Claude and Codex on iTerm2; both on Ghostty 1.3+ macOS; both inside tmux hosted by at least one terminal; mixed-terminal coder/reviewer. kitty follows once its existing branch is reconciled and permissions tested. Unknown/unavailable backends have negative tests. No cross-platform/Linux Ghostty claim follows from macOS AppleScript tests.

Use rsc.io/script for CLI contracts, replay fixtures for agent semantics, transport fakes for failure boundaries, and disposable owned sessions for live tests. High-value negatives: stale pane restored as shell; duplicate conversation held by two panes; tmux reattach/move; agent resume to a new surface; out-of-order task completions; missing interrupt; background task survives main Stop; malformed settings; untrusted hooks; large multiline paste; timeout after submission; restart during queued handoff; changing repository during review. Tests must fail against the old behavior where practical.

## Migration and coordination

- Do not merge the entire old multi-terminal branch blindly. Import/refactor selected backend work against current main and the native-API alignment changes assigned to Codex D738.
- D738's status/Clippings commands provide terminal API compatibility, not the portable operational store. Share the native API contract; keep this plan's agent semantics in cc.
- Keep legacy `_it2`/`claude-code-events.ndjson` readers as documented input adapters until existing producers/users migrate. Introduce a neutral binding envelope; don't force Ghostty IDs through UUID-only directory discovery. Assign one owned writer/installer, preventing duplicate hooks and reducers.
- Bind new managed launches through explicit registration; old files are historical evidence until revalidated. Repair never guesses a live terminal from a stale GUID or title/CWD match.
- Refactor shared hook-config parsing/installation only after respecting cchooks' read-only API. Install/uninstall tracks exact owned entries, preserves symlinks/modes and user edits, uses backups, and refuses malformed config.
- Use private state directories (0700) and event/artifact files (0600). Avoid retaining sensitive hook/tool bodies by default; keep source locators and needed normalized facts. Opt-in raw retention has bounded size/retention. Remote transport and authentication are a later explicit slice, not an implicit localhost service exposed to the network.
- Preserve unrelated work; implement in task-owned worktrees. Planning stops here: no new commands, runtime scaffolding, commits, or live changes in this turn.

## Decisions before implementation

1. Confirm whether `feature/multi-terminal-backend` is the active work or an older reference; locate any newer Ghostty implementation.
2. Review the proposed command names and ownership split. Recommendation: the five small commands above, with cctl aliases and existing tools unchanged.
3. Confirm first workflow priority. Recommendation used in this draft: status plus manual review handoff; bounded automation later.
4. Obtain a Ghostty 1.3+ test lane without replacing the user's active installation. Decide whether tmux provides the initial portable layout while that lane is unavailable.
5. Choose one place for shared binding/delivery contracts used by cc-workspace and swarm; the first implementation must resolve this before either grows another resolver.

Completion means a demonstrated cross-agent, non-iTerm workflow with exact identity, honest status, durable review artifacts, and qualified delivery stages. Visual similarity or passing source tests alone does not establish that outcome.
