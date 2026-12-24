// Ccobserve runs observation hooks from Claude Code and Codex session logs.
//
//	ccobserve [-interval duration] [-event name] [-hook executable] [-timeout 30s]
//	          [-harness claude|codex] [-dir dir] [-list | -pick | -session id]
//	          [-checkpoint dir | -replay] [file.jsonl | directory ...]
//
//	ccobserve -html file [-repo dir] (-pick | -session id | file.jsonl)
//
//	ccobserve daemon print|install [flags] [paths...]
//	ccobserve daemon status|start|stop|uninstall
//
// By default ccobserve watches the Claude projects and Codex sessions directories
// found at startup. It scans directories recursively for regular .jsonl files.
// Existing complete records supply context only. New files start at byte zero.
// Use -replay to deliver existing events once and exit, preferably with an
// explicit file. Replay also runs any hooks you specify.
//
// Use -harness and -dir to follow a harness or working directory, including
// future sessions. Both filters apply to hooks, output and checkpoints.
// -list displays up to -n recent files (default 20), newest modification
// first. -pick accepts one or more row numbers separated by commas.
// -session accepts a unique ID prefix and can be repeated. Use -session
// latest to select the most recently modified matching file once.
// Selection uses the initial directory. Live filtering uses the recorded
// directory at each event. Daemon install saves selected files as absolute
// paths, so the picker never runs at login.
//
// On macOS, FSEvents wakes the observer for individual files. A full rescan
// once a minute catches missed changes. Without FSEvents, ccobserve polls
// every three seconds. Set -interval to override the full rescan period.
//
// Without hooks or checkpoints, ccobserve prints one JSON object per event.
// Treat this stream as private. It can include prompts, tool inputs, results
// and assistant replies. The event names are SessionStart (first session ID),
// UserPromptSubmit (human text), PostToolUse and PostToolUseFailure (matched
// call and result), and Stop (Claude end_turn or turn_duration, Codex
// final_answer). These are inferences from recorded messages. Missing records,
// older formats and unmarked endings can leave gaps.
//
// Each -hook runs a trusted executable in the observer's working directory
// with one JSON object on stdin. Use a wrapper for arguments. Commands run
// serially with the observer's permissions. Their stdout is discarded, stderr
// is inherited and failures are logged without retries. Nothing is sent back
// to the agent. Ccobserve never loads or installs harness hook configuration.
//
// With -checkpoint, a live Stop whose recorded cwd identifies dir
// runs git-checkpoint create --note in that directory. The description is
// JSON identifying the session and transcript. end_offset is the byte count
// through the event's newline. prompt_end_offset marks the most recent
// classified prompt when available. The fields describe a position in an
// append-only log. The checkpoint captures the worktree at processing time,
// which may include concurrent edits. The -event filter applies only to
// ordinary hooks and printed events.
//
// # HTML reports
//
// The -html flag writes one session to a new file, or to stdout for -.
// It never runs hooks. Treat the report as private. It includes tool
// inputs and outputs. With -repo, ccobserve joins Git notes on checkpoint
// commits to Stop records by transcript position. The first comparison
// uses the captured index as its base. Later ones compare consecutive
// matched workspace trees. A missing checkpoint leaves a gap.
//
// # macOS LaunchAgent
//
// Daemon print writes a launchd property list to stdout. Install writes it
// under ~/Library/LaunchAgents and starts it in the current GUI login.
// Both require at least one -hook or -checkpoint. Install from a stable
// binary path. The job uses the installation working directory, the absolute
// directories in PATH, and the resolved hooks and session roots. It does
// not source shell startup files. Keep these paths available across logins.
//
// Status reports the loaded job and log path. Stop unloads the job until
// start or the next login. Uninstall unloads it and removes the plist,
// leaving logs and checkpoints intact. Uninstall before changing options.
// Daemon run is the foreground entry point used by the LaunchAgent.
//
// Positions are in memory. Restarting skips events written while offline.
// Detected truncations and replacements reset the baseline with a warning.
// A file copied into a watched directory looks new.
package main
