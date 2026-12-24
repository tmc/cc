// Command ccmcp manages MCP server definitions across coding harnesses.
//
// Start at the nearest Git worktree root, or the current directory outside
// Git. Use -dir to select a directory explicitly. The project source is
// .mcp.json, which also serves as the Claude Code project configuration.
//
//	ccmcp add swiftpreview -- swiftpreview mcp
//	ccmcp add docs -url https://example.org/mcp -header X-Client=docs
//	ccmcp list -show-origin
//	ccmcp diff -harness codex,pi
//	ccmcp sync -harness codex,pi -write
//	ccmcp check -harness codex,pi
//	ccmcp get swiftpreview -json
//	ccmcp disable swiftpreview -harness codex
//	ccmcp enable swiftpreview -harness codex
//	ccmcp doctor
//	ccmcp probe swiftpreview -timeout 5s
//
// # Scope and ownership
//
// The -global flag selects user files and uses ~/.config/ccsync/mcp.json
// as the source. The catalog is a separate mcpServers document in
// ~/.config/ccmcp/catalog.json. XDG_CONFIG_HOME overrides ~/.config.
//
//	ccmcp catalog add preview -- swiftpreview mcp
//	ccmcp catalog list
//	ccmcp use preview
//	ccmcp use -global preview
//	ccmcp catalog remove preview
//
// Add and use write the source immediately. Remove edits just the source
// unless given explicit targets, as in “ccmcp remove preview -harness
// codex,pi”. No sync removes a target-only entry. Catalog imports to a
// project reject literal env and header values and suspected credentials.
// Keep secrets out of command arguments. Detection is heuristic.
//
// Sync without -write previews the same field changes as diff. Existing
// conflicts require -resolve NAME,... or -replace for the whole plan.
// Updates cover the command, arguments and environment for stdio servers,
// or the URL and headers for Streamable HTTP. References are copied literally.
// Harness-specific fields such as timeouts and tool policies stay local.
// The editor checks for stale input and replaces each file by rename.
// A failure during a multi-file write may leave earlier files updated.
// Inspect the remaining diff before retrying.
//
// # Files
//
//	Harness       Project                  User
//	claude        .mcp.json                ~/.claude.json
//	codex         .codex/config.toml       ~/.codex/config.toml
//	cursor        .cursor/mcp.json         ~/.cursor/mcp.json
//	gemini        .gemini/settings.json     ~/.gemini/settings.json
//	grok          .grok/config.toml         ~/.grok/config.toml
//	opencode      opencode.json            ~/.config/opencode/opencode.json
//	pi            .pi/mcp.json             ~/.pi/agent/mcp.json
//	nac           -                        ~/.config/nac/config.toml
//	agy           -                        ~/.gemini/config/mcp_config.json
//	antigravity   -                        ~/.gemini/antigravity/mcp_config.json
//
// The antigravity-cli name is an alias for agy.
// OpenCode uses mcp.servers in new files. Existing flat mcp maps and
// opencode.jsonc files retain their layout. TOML edits require ordinary
// server tables. Inline server definitions are read-only. Enable and
// disable edit native flags for Codex, Grok, Pi, OpenCode, NAC and both
// Antigravity targets. Other harnesses report an unsupported operation.
//
// # Inventory and adoption
//
// List combines project and user files. It prefers project definitions
// for the same harness and name. Use -all to include shadowed entries.
// Explain shows which file supplied each declaration. This precedence is
// a file comparison. A harness may also apply trust, plugins or policy.
//
//	ccmcp paths
//	ccmcp harnesses -verify codex
//	ccmcp list -all -show-origin
//	ccmcp explain preview
//	ccmcp duplicates
//	ccmcp conflicts -global
//	ccmcp import -global -from codex -catalog preview
//	ccmcp adopt preview -global -from codex -catalog -write
//
// Import takes zero or more names. Adopt takes one. Both preview by
// default. The destination is the selected scope's source unless -catalog
// is set. Transport fields are copied. Disabled entries are refused.
//
// # Profiles and targets
//
// Profiles in ~/.config/ccmcp/profiles.toml name catalog entries.
// Use expands one or more profiles and writes the source. Targets are
// persisted per worktree or user scope under ~/.config/ccmcp/targets.
// An explicit -harness on sync overrides the saved selection.
//
//	ccmcp profile create macos preview
//	ccmcp use @macos
//	ccmcp targets -harness codex,pi,gemini -exclude gemini -write
//	ccmcp plan
//	ccmcp apply ID
//	ccmcp history
//	ccmcp rollback ID
//	ccmcp prune
//
// Plan saves a reviewable sync. Apply checks the input hashes. Resume
// interrupted writes with the same apply or rollback command. Rollback
// rejects files changed after the operation. Prune previews removal of
// unchanged entries created by sync and since removed from the source.
// Use prune -write to apply it.
//
// The journal under ~/.local/state/ccmcp/transactions holds complete
// file images, including private settings and credentials. Files are
// mode 0600 and persist until removed. XDG_STATE_HOME overrides
// ~/.local/state. Snapshot records the selected files without syncing.
//
// # Diagnostics
//
// Doctor checks file consistency and executable lookup. Probe and bench
// start trusted servers or contact URLs. Harnesses -verify starts native
// CLIs with temporary homes and a local fixture. An unconfirmed result
// means native discovery could not be verified.
//
//	ccmcp probe preview -harness codex
//	ccmcp bench preview -n 3
//	ccmcp logs preview
//	ccmcp tools -duplicates
//	ccmcp tools preview -search render
//	ccmcp budget
//	ccmcp allow preview render -harness codex
//	ccmcp deny preview erase -harness gemini
//
// Probe -all checks enabled declarations in the chosen scope. Logs,
// tools, budget and overlay read the latest local probe records without
// connecting. Budget counts serialized input schemas using the Anthropic
// tokenizer. Harness context usage can differ. Allow and deny replace the
// corresponding tool list on Codex or Gemini immediately.
//
// # Session tools
//
//	ccspawn -team demo -agent builder -mcp-profile macos
//	ccsnapshot -mcp codex
//	ccobserve -replay session.jsonl | ccmcp observe
//	ccstats mcp -since 7d
//	ccmcp usage -since 30d
//	ccmcp unused -since 30d
//	ccmcp recommend -since 30d
//	ccmcp overlay -json
//
// Observe emits one JSON object per MCP result and omits payloads.
// Usage recognizes mcp__SERVER__TOOL calls in decoded sessions. Unused
// means no call was observed in that input. Recommendations are advisory.
//
// Reports accept -json. Get withholds argument, URL, header and
// environment values. Exit 1 indicates drift, a finding, unconfirmed
// verification or insufficient history. Errors exit 2. Success exits 0.
package main
