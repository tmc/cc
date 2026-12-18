// Command ccswarm inspects Antigravity swarms and Claude Code teams.
//
// The target may be an ID, title substring, directory, or Antigravity
// transcript path. Each command supports -json. Use show -json to include
// the roster, plan, posts, inboxes, activity, and model events together.
//
// # Usage
//
//	ccswarm list [-since 7d] [-backend all|antigravity|claude] [-dir DIR] [-json]
//	ccswarm show <swarm> [-json]
//	ccswarm models <swarm> [-member NAME] [-json]
//	ccswarm work <swarm> [-json]
//	ccswarm board <swarm> [-since N] [-agent NAME] [-mentions NAME] [-trace] [-follow] [-json]
//	ccswarm messages <swarm> [-member NAME] [-kind KIND] [-full] [-json]
//	ccswarm activity <swarm> [-member NAME] [-json]
//	ccswarm search <query> [-since 7d] [-backend all|antigravity|claude] [-dir DIR] [-json]
//	ccswarm dot <swarm> [-json]
//
// # Model changes
//
// Use models to see which model answered after a request, acknowledgment,
// or notice. A switch may fail before any response. Use work to see token
// usage by model, tool counts, and files written. Missing transcripts are
// reported per member. Both commands include subagents invoked outside
// the roster. The combined show view lists them under subagents.
//
// Use models -member with a name or conversation ID to follow one worker.
// The step owner identifies the transcript containing each event. The
// caller and the member receiving a model change have separate counters.
//
// # Coordination
//
// Board (alias feed) prints posts in sequence. With -trace it matches
// acknowledged posts and assignment briefs to the author's response.
// With -follow -json it writes one JSON object per line.
//
// Messages (alias inbox) prints deliveries. The direct kind includes the
// sending step, result, and receipt when available. Other kinds include
// brief, notification, task, worker_error, restart, system, invocation,
// and step. A delivery with multiple possible receipts has candidate_steps
// in JSON and no recipient_step.
//
// Activity shows Antigravity reads, waits, reminders, status snapshots,
// plan changes, member operations, posts, and direct sends. A read can
// return zero posts even when the head is nonzero.
//
// # Examples
//
//	ccswarm list -since 7d
//	ccswarm models my-swarm -member monitor
//	ccswarm board my-swarm -since 10 -trace -follow
//	ccswarm messages my-swarm -kind direct -json
//	ccswarm activity my-swarm -member monitor
//	ccswarm work my-swarm -json
//	ccswarm dot my-swarm | dot -Tsvg > swarm.svg
package main
