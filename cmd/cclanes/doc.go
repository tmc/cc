// Command cclanes prints a board of work lanes: each branch or worktree
// with its latest gate result and the agent session working on it, and
// alerts for lanes nobody is attending.
//
// A lane is a local branch, a detached worktree, or a gate run no branch
// could be found for. Lanes with a commit or gate write within -since are
// shown. For each, cclanes reports the tip, its signature status (git %G?),
// its age, commits ahead of and behind -main, the newest gate stage linked
// to it, the agent session named in its git notes, and whether that
// session is live.
//
// cclanes only reads. It runs git read commands and it2 session list, and
// makes no network requests.
//
// # Gate logs
//
// Under each -gates directory, cclanes reads two formats:
//
//   - Stage directories DIR/*/logs/STAGE/ holding a pin file
//     ("<sha> <tree> <sig>") and a summary file of "PASS name" and
//     "FAIL name" lines, "PAUSE ..." when the gate stopped at a disk floor,
//     and "HEAD MOVED during gate" when the worktree moved under it.
//   - Per-commit replay logs DIR/*/percommit*.out of "cN <sha> <subject>"
//     lines, per-step "... rc=N" lines, "PAUSE ...", "back at <sha>" and
//     "exit=N". The result comes from the rc= lines, not the exit= trailer.
//
// A stage is linked to the lanes whose tip is its commit. The newest stage
// of each lane directory, if it gated no tip, is linked to the closest
// branch whose history holds its commit and -main's does not, and shown as
// "(tip+N)". Results are:
//
//	PASS     every job passed and the summary has its completion line
//	FAIL     a job failed, or HEAD moved during the gate
//	PAUSED   the gate stopped itself, usually at a disk floor
//	RUNNING  unfinished, with a write within -running
//	PARTIAL  a summary that stopped before its completion line
//	STALE    a pin with no summary and no write within -running
//
// Directories and files in neither format are counted and listed as
// unparsed, not guessed at.
//
// # Sessions
//
// Notes from every refs/notes/* ref are read for the lane tip, or else for
// the newest of up to 30 commits the lane adds to -main. A note names an
// iTerm2 pane (the UUID after "wNtNpN:") and may name an agent session
// ("session=<uuid>"). The session is live when the pane is an agent pane in
// it2 session list, when the session UUID is the conversation of an agent
// pane, when its transcript was written within -live, or when an agent pane
// is working in the lane's worktree. A pane match is pane-level evidence:
// teammates share their lead's pane.
//
// # Alerts
//
//	unattended  a FAIL or PAUSED gate and no live session
//	unverified  a FAIL or PAUSED gate while it2 could not be read
//	stale       a gate not PASS or RUNNING whose log is older than -stale
//	no-lane     a live agent pane matched to no shown lane
//
// The report ends with denominators: lanes shown of found, gate logs
// parsed of found, lanes with a session note, and agent panes matched.
//
// # Usage
//
//	cclanes [flags]
//
// # Flags
//
//	-repo DIR      git repository to read (repeatable, default current directory)
//	-gates DIR     directory holding lane gate logs (repeatable, default none)
//	-main REF      ref lanes are compared against (default main)
//	-since DUR     show lanes active within DUR (default 24h)
//	-stale DUR     flag a non-PASS gate unchanged for longer (default 2h)
//	-running DUR   an unfinished stage written within DUR is RUNNING (default 10m)
//	-live DUR      a transcript written within DUR is a live session (default 15m)
//	-it2-json FILE read it2 session list JSON from FILE
//	-no-it2        do not run it2
//	-json          print the report as JSON
//
// # Examples
//
// Show the last day's lanes:
//
//	cclanes
//
// Emit the board for a dashboard:
//
//	cclanes -json -since 48h > lanes.json
package main
