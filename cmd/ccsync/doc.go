// Ccsync shows what it would take to make Claude Code, Codex and
// Antigravity (agy) share one set of agent instructions, skills and MCP
// servers kept in a single source directory.
//
// Only the dry run exists. Ccsync reads the source and each harness's
// files and prints a unified diff of the changes a sync would make. It has
// no code path that writes, creates, renames or removes a file, and a test
// scans its source to keep it that way.
//
// Usage:
//
//	ccsync -dry-run [-src DIR] [-harness claude,codex,agy]
//
// Exit status is 0 when every target already matches, 1 when the diff is
// not empty, and 2 on error.
//
// # Source
//
// The source directory (default ~/.config/ccsync) holds:
//
//	AGENTS.md      instructions for every harness
//	skills/NAME/   one directory per skill, SKILL.md plus any files
//	mcp.json       {"mcpServers": {NAME: {command, args, env, type, url, headers}}}
//
// A missing part is not synced: with no mcp.json, no MCP config is diffed.
//
// # Targets
//
// Paths come from package ccpaths, so CLAUDE_HOME, CODEX_HOME, GEMINI_HOME
// and ANTIGRAVITY_HOME move them. "Seen" means the file or key was found on
// the author's machine on 2026-12-08; "unconfirmed" means the file exists
// but nothing here confirms the harness reads it.
//
//	claude  CLAUDE_HOME/CLAUDE.md                    seen
//	claude  CLAUDE_HOME/skills/NAME/                 seen
//	claude  ~/.claude.json, key mcpServers           seen
//	codex   CODEX_HOME/AGENTS.md                     seen
//	codex   CODEX_HOME/skills/NAME/                  seen
//	codex   CODEX_HOME/config.toml, [mcp_servers.*]  seen
//	agy     GEMINI_HOME/config/AGENTS.md             seen, unconfirmed
//	agy     GEMINI_HOME/config/mcp_config.json       seen, unconfirmed
//	agy     ANTIGRAVITY_HOME/mcp_config.json         seen (key mcpServers)
//
// No agy skills directory was found, so skills are not synced to agy.
// The agy JSON files are given the same server objects as Claude; how agy
// spells an HTTP server's URL is unconfirmed. Codex servers are rendered
// as [mcp_servers.NAME] tables with command, args and url, and env and
// headers as [mcp_servers.NAME.env] and [mcp_servers.NAME.http_headers].
//
// Instructions and skill files are compared whole. For ~/.claude.json and
// the JSON MCP files only the mcpServers value is compared; for
// config.toml only the [mcp_servers.*] tables are. Skills present in a
// target but not in the source are counted and left alone: ccsync manages
// the skills it owns, not every skill a harness has.
//
// # Secrets
//
// MCP config holds tokens. Before diffing, every value under an env,
// headers or http_headers key, and every value whose key names a token,
// secret, key, password or authorization, becomes "REDACTED" on both
// sides, and the whole diff then passes through package ccredact. A
// change to a secret value is therefore not shown.
//
// # Plan for a write mode
//
// Not built. A write mode would: render the same targets; refuse to run
// when a target changed since the dry run (compare a hash printed by the
// dry run); write each file to a temporary sibling and rename it into
// place; keep a backup of every file it replaces under
// ~/.config/ccsync/backup/DATE/; edit only the mcpServers key of
// ~/.claude.json and only the [mcp_servers.*] tables of config.toml,
// leaving the rest of each file byte for byte; and copy secrets from the
// source rather than from a redacted rendering.
package main
