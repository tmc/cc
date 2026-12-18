// Package collector provides session log collectors for various AI coding agents.
//
// Each collector implements [cass.Collector] and handles discovering and
// parsing session logs from a specific agent.
//
// # Collectors
//
//   - [ClaudeCode]: ~/.claude/projects/ JSONL session files
//   - [Codex]: ~/.codex/sessions/ JSONL session files
//   - [GeminiCLI]: ~/.gemini/tmp/<project>/chats/ chat snapshots and JSONL journals
//   - [Cursor]: Cursor IDE workspace storage
//   - [OpenClaw]: ~/.openclaw/agents/<agent>/sessions/ JSONL files
//   - [OpenCode]: opencode.db and the storage tree under ~/.local/share/opencode
//   - [Antigravity]: ~/.gemini/antigravity/ and ~/.gemini/antigravity-cli/
//     session data; swarm coordinators and members are indexed as agent-team
//     leads and members, with the swarm ID as the team name
//   - [Pi]: ~/.pi/agent/sessions/ JSONL session files
//   - [Seshi]: normalized sessions in a local seshi store
//   - [NAC]: ~/.config/nac/store.db SQLite session snapshots
//
// # Derived-data helpers
//
// Scanners walk on-disk state outside the per-session JSONL stream:
//
//   - [ScanAgentDefs]: ~/.claude/agents/**/*.md agent definitions
//   - [ScanJobs]: ~/.claude/jobs/<shortId>/state.json job records
//   - [ScanTeamConfigs]: ~/.claude/teams/<name>/config.json team rosters and
//     Antigravity swarm rosters
//
// Extractors derive structured records from a session's parsed entries:
//
//   - [ExtractClaudeGoals]: goal-mode objectives
//   - [ExtractLinks]: inter-session message/observation links
//   - [ExtractTeamLinks]: team-membership links
//   - [ExtractArtifacts]: claude.ai artifact/session/design links
//   - [ExtractSkills]: skill invocations
//   - [ExtractStats]: per-session aggregate statistics
package collector
