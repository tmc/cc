package ccstore

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/tmc/cc"
)

// FromClaudeCode normalizes one whole Claude Code transcript in file order.
// It requires a user prompt and an assistant reply or tool call. Streamed
// blocks retain their order and refer to the same model call. In a parent
// transcript, embedded sidechains are skipped. An all-sidechain transcript
// describes the subagent itself.
//
// The trace contains text from the supplied entries, including tool arguments
// and excerpts from results. For sharing, redact the input before normalization
// so that result sizes, excerpts and the content hash describe the redacted text.
func FromClaudeCode(entries []cc.Entry) (Trace, error) {
	all := len(entries)
	entries = claudeConversation(entries)
	calls, known := claudeCalls(entries)
	body, model, err := claudeBody(entries, known)
	if err != nil {
		return Trace{}, err
	}
	tr := Trace{Schema: "seshi/trace/1", Format: "claude-code", LLMCalls: calls}
	meta, err := tr.claudeMetadata(entries, model, all-len(entries))
	if err != nil {
		return Trace{}, err
	}
	tr.Records = make([]json.RawMessage, 1, 1+len(body))
	tr.Records[0] = meta
	for _, r := range linkClaudeTools(body) {
		raw, err := json.Marshal(r)
		if err != nil {
			return Trace{}, fmt.Errorf("marshal %s record: %w", r.Role, err)
		}
		raw, err = cleanRecord(raw)
		if err != nil {
			return Trace{}, err
		}
		tr.Records = append(tr.Records, raw)
	}
	tr.Source, tr.Events, err = Events(tr.Records, nil)
	if err != nil {
		return Trace{}, err
	}
	tr.ContentHash = ContentHash(tr.Source, tr.Events, nil)
	// Every emitted timestamp is UTC with the same precision, so string order
	// is time order even when a queued input arrived late in the file.
	for _, e := range tr.Events {
		ts := e.Timestamp
		if ts == nil {
			continue
		}
		if tr.StartedAt == nil || *ts < *tr.StartedAt {
			tr.StartedAt = ts
		}
		if tr.EndedAt == nil || *ts > *tr.EndedAt {
			tr.EndedAt = ts
		}
	}
	return tr, nil
}

func claudeBody(entries []cc.Entry, known map[string]bool) ([]claudeRecord, string, error) {
	var body []claudeRecord
	models := make(map[string]int)
	for i := range entries {
		e := &entries[i]
		role, text := claudeQueuedInput(*e)
		if role == "" && (e.Type != "user" && e.Type != "assistant" || e.Message == nil) {
			continue
		}
		var timestamp string
		if !e.Timestamp.IsZero() {
			timestamp = e.Timestamp.UTC().Format("2006-01-02T15:04:05.000Z")
		}
		var records []claudeRecord
		if role != "" {
			if !claudeSkipText(role, text) {
				records = []claudeRecord{{Role: role, Content: &text, Timestamp: timestamp}}
			}
		} else {
			id := claudeCallID(*e)
			if !known[id] {
				id = ""
			}
			var err error
			records, err = claudeMessageRecords(*e, timestamp, id)
			if err != nil {
				return nil, "", fmt.Errorf("entry %d: %w", i, err)
			}
			if m := e.Message; e.Type == "assistant" && m.Model != "" && m.Model != "<synthetic>" && !e.IsAPIErrorMessage && len(records) > 0 {
				models[m.Model] += len(records)
			}
		}
		body = append(body, records...)
	}
	var model string
	for name, count := range models {
		if count > models[model] || count == models[model] && name < model {
			model = name
		}
	}
	return body, model, nil
}

// claudeMetadata installs the trace metadata and returns the corresponding
// meta record. The native session ID on a subagent row belongs to its parent.
func (tr *Trace) claudeMetadata(entries []cc.Entry, model string, skipped int) (json.RawMessage, error) {
	tr.Metadata = make(map[string]json.RawMessage)
	extra := claudeExtra{Schema: "cc/1", Usage: claudeUsageSummary(tr.LLMCalls)}
	extra.Stats.EmbeddedSidechainEntries = skipped
	var sessionID, agentID, version string
	var cwd, branch *cc.Entry
	var sidechain bool
	for i := range entries {
		e := &entries[i]
		version = cmp.Or(version, e.Version)
		if e.Type == "system" && e.Subtype == "compact_boundary" {
			extra.Stats.CompactBoundaries++
		}
		role, _ := claudeQueuedInput(*e)
		if role == "" && (e.Type != "user" && e.Type != "assistant" || e.Message == nil) {
			continue
		}
		if e.SessionID != "" && sessionID != "" && sessionID != e.SessionID {
			return nil, errors.New("transcript contains multiple session IDs")
		}
		sessionID = cmp.Or(sessionID, e.SessionID)
		if e.IsSidechain {
			sidechain = true
			if agentID != "" && e.AgentID != "" && agentID != e.AgentID {
				return nil, errors.New("subagent transcript contains multiple agent IDs")
			}
			agentID = cmp.Or(agentID, e.AgentID)
		}
		if e.CWD != "" && earlierClaudeEntry(e, cwd) {
			cwd = e
		}
		if e.GitBranch != "" && earlierClaudeEntry(e, branch) {
			branch = e
		}
		extra.TeamName = cmp.Or(extra.TeamName, e.TeamName)
		extra.AgentName = cmp.Or(extra.AgentName, e.AgentName)
		if e.IsAPIErrorMessage {
			extra.Stats.APIErrors++
		}
	}
	meta := map[string]string{"role": "meta", "source": tr.Format}
	add := func(key, value string) {
		if value = strings.ReplaceAll(value, "\x00", ""); value != "" {
			meta[key] = value
			tr.Metadata[key], _ = json.Marshal(value)
		}
	}
	add("model", model)
	add("agent_version", version)
	if cwd != nil {
		add("cwd", cwd.CWD)
	}
	if branch != nil {
		add("git_branch", branch.GitBranch)
		if s := meta["git_branch"]; s != "" {
			tr.Branch = &s
		}
	}

	sessionID = strings.ReplaceAll(sessionID, "\x00", "")
	if sidechain {
		if sessionID != "" {
			tr.Metadata["parent_session_id"], _ = json.Marshal(sessionID)
		}
		// The native sessionId in a subagent's rows identifies its parent.
		// Its own store key is the agent-<id> used by the capture hook.
		agentID = strings.ReplaceAll(agentID, "\x00", "")
		sessionID = ""
		if agentID != "" {
			sessionID = "agent-" + strings.TrimPrefix(agentID, "agent-")
			extra.AgentID = agentID
		}
	}
	if sessionID != "" {
		tr.SessionID = &sessionID
	}
	extra.TeamName = strings.ReplaceAll(extra.TeamName, "\x00", "")
	extra.AgentName = strings.ReplaceAll(extra.AgentName, "\x00", "")
	tr.Metadata["cc"], _ = json.Marshal(extra) // only strings and integer counts
	tr.Metadata["normalizer"], _ = json.Marshal(Normalizer{Name: "github.com/tmc/cc", Version: "1"})
	return json.Marshal(meta)
}

type claudeExtra struct {
	Schema    string      `json:"schema"`
	TeamName  string      `json:"team_name,omitempty"`
	AgentName string      `json:"agent_name,omitempty"`
	AgentID   string      `json:"agent_id,omitempty"`
	Usage     *TokenUsage `json:"usage,omitempty"`
	Stats     struct {
		APIErrors                int `json:"api_errors,omitempty"`
		CompactBoundaries        int `json:"compact_boundaries,omitempty"`
		EmbeddedSidechainEntries int `json:"embedded_sidechain_entries,omitempty"`
	} `json:"stats,omitzero"`
}

func earlierClaudeEntry(a, b *cc.Entry) bool {
	if b == nil {
		return true
	}
	if a.Timestamp.Equal(b.Timestamp) {
		return a.UUID < b.UUID
	}
	return !a.Timestamp.IsZero() && (b.Timestamp.IsZero() || a.Timestamp.Before(b.Timestamp))
}

// A mixed transcript represents its parent. Only copy the input slice when
// there actually are child rows to remove.
func claudeConversation(entries []cc.Entry) []cc.Entry {
	child := func(e cc.Entry) bool { return e.IsSidechain }
	if !slices.ContainsFunc(entries, child) {
		return entries
	}
	for _, e := range entries {
		if e.IsSidechain {
			continue
		}
		role, _ := claudeQueuedInput(e)
		if role != "" || (e.Type == "user" || e.Type == "assistant") && e.Message != nil {
			return slices.DeleteFunc(slices.Clone(entries), child)
		}
	}
	return entries
}
