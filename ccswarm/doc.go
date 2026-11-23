// Package ccswarm discovers and reads multi-agent swarms across harnesses.
//
// It unifies Antigravity native swarms (stored under
// ~/.gemini/antigravity-cli/brain/<id>/.system_generated/swarm and
// ~/.gemini/antigravity/brain/<id>/.system_generated/swarm) and Claude Code
// teamwork teams (stored under ~/.claude/teams/<name> and
// ~/.claude/tasks/<name>) into a single read-only [Swarm] model.
package ccswarm
