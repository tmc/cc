// Command ccswarm inspects multi-agent swarms and teams across Antigravity and
// Claude Code backends.
//
// Swarms are discovered from Antigravity brain directories
// (~/.gemini/antigravity-cli/brain and ~/.gemini/antigravity/brain) and Claude
// Code team directories (~/.claude/teams and ~/.claude/tasks). Every
// subcommand supports -json for machine-readable output.
//
// # Usage
//
//	ccswarm list [-since 7d] [-backend all|antigravity|claude] [-dir DIR] [-json]
//	ccswarm show <swarm> [-json]
//	ccswarm board <swarm> [-since N] [-follow] [-json]
//	ccswarm feed <swarm> [-since N] [-follow] [-json]
//	ccswarm work <swarm> [-json]
//	ccswarm search <query> [-since 7d] [-backend all|antigravity|claude] [-dir DIR] [-json]
//	ccswarm dot <swarm> [-json]
//
// # Subcommands
//
//   - list: List discovered swarms, newest first.
//   - show: Display swarm metadata, goal, members, threads, tasks, and
//     message count. A member whose runtime state disagrees with the roster
//     is shown as STATE/liveness, for example RUNNING/killed.
//   - board (alias feed): Print board posts or inbox messages, optionally following new posts.
//   - work: Summarize per-member token usage, tool counts, and files written.
//   - search: Search swarm titles, workspaces, members, tasks, and messages.
//   - dot: Emit a Graphviz DOT graph of coordinator, members, and @mentions.
//
// # Examples
//
// List swarms active in the last 7 days:
//
//	ccswarm list
//
// Follow the board of a swarm starting from sequence 10:
//
//	ccswarm board my-swarm -since 10 -follow
//
// Inspect per-member token usage and written files as JSON:
//
//	ccswarm work my-swarm -json
//
// Render a swarm communication graph to SVG:
//
//	ccswarm dot my-swarm | dot -Tsvg > swarm.svg
package main
