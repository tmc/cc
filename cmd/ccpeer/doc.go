// Command ccpeer lists Claude Code sessions and exchanges cross-session
// peer messages with test inboxes.
//
// # Usage
//
//	ccpeer list [-dir DIR] [-json] [-group]
//	ccpeer send -dir DIR -socket-dir SOCKDIR -to TARGET [flags] [MESSAGE]
//	ccpeer watch -dir DIR -socket-dir SOCKDIR [-name NAME] [-n N]
//	ccpeer mcp (-live | -dir DIR -socket-dir SOCKDIR) [-kind codex|agy] [-name NAME] [-codex-nudge]
//	ccpeer hook codex|agy
//
// List reads the session registry (default ~/.claude/sessions, or
// CC_SESSIONS_DIR) without changing it, and reports whether each
// session's process is still running. -group groups sessions by git
// repository, so worktrees of one repository appear together. -json prints
// one record per line.
//
// Watch registers a session of its own in DIR, listens on SOCKDIR/<pid>.sock,
// and prints each message it receives as a JSON line. The line marks the
// message as untrusted peer input: auth_role is the only verified field,
// and claimed_from, claimed_name and claimed_mode are what the sender said
// about itself. Watch removes its record and key file when it exits.
//
// Send delivers MESSAGE, or standard input, to the session TARGET (a pid,
// session name or session id) registered in DIR. It claims a permission
// mode only when -mode is given.
//
// Send and watch refuse the live registry and any socket directory that
// overlaps one Claude Code uses, and send refuses a target whose socket is
// outside SOCKDIR or belongs to a live session. They are for testing
// against sessions ccpeer itself runs; live use is not enabled.
//
// Mcp runs a stdio MCP server that joins the registry as a session of its
// own, so that an agent such as Codex can list sessions, send messages,
// and read its inbox. Received messages are kept in an on-disk mailbox and
// shown to the agent as untrusted peer input. Without -live it refuses the
// live registry, as send and watch do. See CODEX.md and AGY.md.
//
// Hook is an agent lifecycle hook. It prints a fixed reminder to call
// check_inbox when a bridge started by the same agent process has unread
// mail, and an empty JSON object otherwise. It never prints message text.
//
// # Flags for send
//
//	-from ADDR      Reply address to claim, uds:<socket path>.
//	-name NAME      Sender name to claim.
//	-session ID     Sender session id to claim.
//	-mode MODE      Permission mode to claim: bypass or prompting.
package main
