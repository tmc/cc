// Package ccswarm discovers and reads multi-agent swarms across harnesses.
//
// It unifies Antigravity native swarms (stored under
// ~/.gemini/antigravity-cli/brain/<id>/.system_generated/swarm and
// ~/.gemini/antigravity/brain/<id>/.system_generated/swarm) and Claude Code
// teamwork teams (stored under ~/.claude/teams/<name> and
// ~/.claude/tasks/<name>) into a single read-only [Swarm] model.
//
// An Antigravity swarm lives in its coordinator's brain directory. It has
// swarm.json, members.json (the roster), board.jsonl (the message board)
// and plan.json (the coordinator's goal, per-member tasks and threads),
// plus one subagents/<conversation-id>.json per member recording its
// runtime state and workspace. Plan tasks are reported as [Swarm.Tasks]
// owned by the member they name. Other descriptors can identify agents
// launched by invoke_subagent outside the roster. [Swarm.Participants]
// iterates over both groups.
//
// Use [Read] with [Options.Models] to follow each member's model changes.
// [ModelEvent] distinguishes a request, acknowledgment, notice, error, and
// observed response. A roster can still show a model a worker has left.
//
// [Options.Inbox] includes deliveries and read state. [Options.Activity]
package ccswarm
