package collector

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/tmc/cc"
	"github.com/tmc/cc/cass"
	"github.com/tmc/cc/ccusage"
)

// agentFilePrefix is the leading filename component for subagent JSONLs.
const agentFilePrefix = "agent-"

// agentCompactPrefix marks compaction subagents that supplement the
// primary agent JSONL. They are emitted as SubagentRun records with
// IsCompaction set, but excluded from parent FTS merging and graph fan-out.
const agentCompactPrefix = "agent-acompact"

// extractSubagentRuns builds SubagentRun records for each agent-<id>.jsonl
// found under <sessionPath-without-suffix>/subagents/. It cross-references
// queue-operation entries from the parent session for authoritative
// timing/token data.
//
// parentEntries are expected to be the parent session's own entries (no
// merged subagent entries) so queue-operation pairing is unambiguous.
//
// Subagent JSONLs that lack a matching queue-operation notification still
// produce a SubagentRun with Status="unknown" and zero usage. Existence
// of the file is itself informative.
func extractSubagentRuns(ctx context.Context, sessionPath string, parentEntries []cc.Entry, parentSession cass.Session) []cass.SubagentRun {
	subagentDir := filepath.Join(strings.TrimSuffix(sessionPath, ".jsonl"), "subagents")
	infos, err := os.ReadDir(subagentDir)
	if err != nil {
		return nil
	}

	notes := indexTaskNotifications(parentEntries)
	taskToolUses := indexTaskToolUses(parentEntries)

	var runs []cass.SubagentRun
	for _, fi := range infos {
		name := fi.Name()
		if fi.IsDir() {
			continue
		}
		if !strings.HasSuffix(name, ".jsonl") {
			continue
		}
		if !strings.HasPrefix(name, agentFilePrefix) {
			continue
		}
		isCompaction := strings.HasPrefix(name, agentCompactPrefix)
		agentID := strings.TrimSuffix(strings.TrimPrefix(name, agentFilePrefix), ".jsonl")
		if agentID == "" {
			continue
		}
		runPath := filepath.Join(subagentDir, name)
		entries, err := cc.ReadFile(ctx, runPath)
		if err != nil {
			continue
		}

		run := cass.SubagentRun{
			AgentID:         agentID,
			ParentSessionID: parentSession.ID,
			ParentClaudeSID: claudeSessionID(entries),
			Workspace:       parentSession.Workspace,
			GitCommonDir:    parentSession.GitCommonDir,
			SourcePath:      runPath,
			EntryCount:      len(entries),
			Status:          "unknown",
			IsCompaction:    isCompaction,
		}
		populateRunFromEntries(&run, entries)

		metaPath := filepath.Join(subagentDir, agentFilePrefix+agentID+".meta.json")
		if meta, err := cc.ReadSubagentMeta(metaPath); err == nil {
			run.AgentType = meta.AgentType
			run.Description = meta.Description
			run.ToolUseID = meta.ToolUseID
			if _, statErr := os.Stat(metaPath); statErr == nil {
				run.MetaPath = metaPath
			}
		}

		if note, ok := notes[agentID]; ok {
			run.EnqueuedAt = note.enqueuedAt
			run.DequeuedAt = note.dequeuedAt
			if id := note.notification.ToolUseID; id != "" {
				run.ToolUseID = id
			}
			run.OutputFile = note.notification.OutputFile
			run.WorktreePath = note.notification.WorktreePath
			run.WorktreeBranch = note.notification.WorktreeBranch
			run.TotalTokens = note.notification.TotalTokens
			run.ToolUses = note.notification.ToolUses
			run.DurationMs = note.notification.DurationMs
			if s := note.notification.Status; s != "" {
				run.Status = s
			}
		}
		if task := taskToolUses[run.ToolUseID]; task.model != "" || task.agentType != "" {
			applyTaskToolUse(&run, task)
		}

		runs = append(runs, run)
	}

	sort.Slice(runs, func(i, j int) bool {
		return runs[i].StartedAt.Before(runs[j].StartedAt)
	})
	return runs
}

// An observed response takes precedence over a requested model at spawn.
func populateRunFromEntries(run *cass.SubagentRun, entries []cc.Entry) {
	sum := cc.Summarize(run.SourcePath, entries)
	run.StartedAt = sum.FirstTime
	run.EndedAt = sum.LastTime
	if sum.Model != "" {
		run.Model = sum.Model
		run.ModelHistory = sum.ModelHistory
	}
	if len(entries) > 0 && (entries[0].Source == "antigravity" || entries[0].Source == "gemini") {
		run.ToolUses = sum.ToolUses
		for _, r := range ccusage.FromEntries(entries[0].Source, entries) {
			run.TotalTokens += r.Total()
		}
	}
}

// claudeSessionID returns the parent's Claude sessionId from the first
// entry that carries one. Subagent entries always carry the parent's
// sessionId per DATAMODEL §V3.
func claudeSessionID(entries []cc.Entry) string {
	for _, e := range entries {
		if e.SessionID != "" {
			return e.SessionID
		}
	}
	return ""
}

// taskNotificationRecord pairs a parsed notification with the timestamps
// of its enqueue and the next-following dequeue/remove operation.
type taskNotificationRecord struct {
	notification cc.TaskNotification
	enqueuedAt   time.Time
	dequeuedAt   time.Time
}

// indexTaskNotifications walks the parent's queue-operation events,
// pairs each enqueue carrying a <task-notification> with the next
// following queue-operation timestamp, and returns the records keyed
// by task-id (== agentId).
//
// Pairing rule: dequeue/remove consume one pending notification, and
// popAll consumes every pending notification at that timestamp. Concurrent
// notifications are paired in FIFO order.
//
// Non-notification enqueues (free-text human input) are skipped at the
// ParseTaskNotification step, so they neither create nor consume queue
// records.
func indexTaskNotifications(entries []cc.Entry) map[string]taskNotificationRecord {
	out := make(map[string]taskNotificationRecord)

	type pending struct {
		taskID string
	}
	var queue []pending
	consumeOne := func(ts time.Time) {
		if len(queue) == 0 {
			return
		}
		head := queue[0]
		queue = queue[1:]
		rec := out[head.taskID]
		rec.dequeuedAt = ts
		out[head.taskID] = rec
	}

	for _, e := range entries {
		if e.Type != "queue-operation" {
			continue
		}

		switch e.Operation {
		case "enqueue", "":
			notif, ok := cc.ParseTaskNotification(e.Content)
			if ok && notif.TaskID != "" {
				rec := taskNotificationRecord{
					notification: notif,
					enqueuedAt:   e.Timestamp,
				}
				out[notif.TaskID] = rec
				queue = append(queue, pending{taskID: notif.TaskID})
			}
			if e.Operation != "" {
				continue
			}
			// Legacy entries without an operation field used the next
			// queue-operation as the consume signal.
			if ok {
				continue
			}
			consumeOne(e.Timestamp)
		case "dequeue", "remove":
			consumeOne(e.Timestamp)
		case "popAll":
			for len(queue) > 0 {
				consumeOne(e.Timestamp)
			}
		}
	}
	return out
}

// taskToolUseRecord holds the Task tool input fields cass needs when the
// child JSONL or meta sidecar omits them.
type taskToolUseRecord struct {
	agentType string
	model     string
}

// indexTaskToolUses returns Task tool_use inputs keyed by their tool_use id.
// Queue-operation notifications carry that id, making the join authoritative.
func indexTaskToolUses(entries []cc.Entry) map[string]taskToolUseRecord {
	out := make(map[string]taskToolUseRecord)
	for _, e := range entries {
		if e.Message == nil {
			continue
		}
		for _, b := range e.Message.ToolUses() {
			if (b.Name != "Task" && b.Name != "Agent") || b.ID == "" || len(b.Input) == 0 {
				continue
			}
			var in struct {
				SubagentType string `json:"subagent_type"`
				AgentType    string `json:"agent_type"`
				Model        string `json:"model"`
			}
			if err := json.Unmarshal(b.Input, &in); err != nil {
				continue
			}
			agentType := strings.TrimSpace(in.SubagentType)
			if agentType == "" {
				agentType = strings.TrimSpace(in.AgentType)
			}
			model := strings.TrimSpace(in.Model)
			if agentType == "" && model == "" {
				continue
			}
			out[b.ID] = taskToolUseRecord{
				agentType: agentType,
				model:     model,
			}
		}
	}
	return out
}

// applyTaskToolUse fills only fields not already observed from the subagent
// JSONL or meta sidecar.
func applyTaskToolUse(run *cass.SubagentRun, task taskToolUseRecord) {
	if run.AgentType == "" {
		run.AgentType = task.agentType
	}
	if run.Model == "" {
		run.Model = task.model
	}
}
