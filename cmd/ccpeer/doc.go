// Command ccpeer lists Claude Code sessions and exchanges cross-session
// peer messages with test inboxes.
//
// # Usage
//
//	ccpeer list [-dir DIR] [-json] [-group]
//	ccpeer send -dir DIR -socket-dir SOCKDIR -to TARGET [flags] [MESSAGE]
//	ccpeer watch -dir DIR -socket-dir SOCKDIR [-name NAME] [-n N]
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
// # Flags for send
//
//	-from ADDR      Reply address to claim, uds:<socket path>.
//	-name NAME      Sender name to claim.
//	-session ID     Sender session id to claim.
//	-mode MODE      Permission mode to claim: bypass or prompting.
package main
