package ccotel

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/tmc/cc"
	"github.com/tmc/cc/internal/otlpwire"
)

type agent struct {
	id, session, name, version    string
	parent, parentSession, toolID string
	depth                         int
	conflict                      bool
	entries                       []cc.Entry
	raw                           map[int]json.RawMessage
	root                          *otlpwire.Span
	tools                         map[string]string
}

func exportAgents(entries []cc.Entry, opts Options) ([]*agent, error) {
	root := &agent{name: opts.Harness}
	agents := []*agent{root}
	byID := make(map[string]*agent)
	get := func(id string) *agent {
		if a := byID[id]; a != nil {
			return a
		}
		a := &agent{id: id, name: "subagent"}
		byID[id] = a
		agents = append(agents, a)
		return a
	}
	// A standalone sidecar is itself the root of the export. Unattributed
	// metadata can belong to that actor only within the same session.
	var session string
	for _, e := range entries {
		if e.SessionID != "" {
			if session != "" && session != e.SessionID {
				root.id = ""
				break
			}
			session = e.SessionID
		}
		// Unattributed metadata (including request blobs) belongs to the
		// sole actor when all conversation entries name a sidechain.
		if e.AgentID == "" && e.Type != "user" && e.Type != "assistant" {
			continue
		}
		if !e.IsSidechain || e.AgentID == "" || (root.id != "" && root.id != e.AgentID) {
			root.id = ""
			break
		}
		root.id = e.AgentID
	}
	for i, e := range entries {
		a := root
		if e.IsSidechain && e.AgentID != "" && e.AgentID != root.id {
			a = get(e.AgentID)
		}
		if raw := opts.RawRequests[i]; raw != nil {
			if a.raw == nil {
				a.raw = make(map[int]json.RawMessage)
			}
			a.raw[len(a.entries)] = raw
		}
		a.entries = append(a.entries, e)
	}
	seen := make(map[string]bool)
	for _, child := range opts.Subagents {
		if child.AgentID == "" {
			return nil, errors.New("subagent has no agent id")
		}
		if child.AgentID == root.id || seen[child.AgentID] {
			return nil, fmt.Errorf("duplicate subagent %q", child.AgentID)
		}
		seen[child.AgentID] = true
		a := get(child.AgentID)
		if len(child.Entries) != 0 {
			if len(a.entries) != 0 {
				return nil, fmt.Errorf("duplicate entries for agent %q", child.AgentID)
			}
			a.entries = child.Entries
			a.raw = opts.RawSubagentRequests[child.AgentID]
		}
		a.parent, a.parentSession, a.depth = child.Meta.ParentAgentID, child.ParentSessionID, child.Meta.SpawnDepth
		a.toolID = child.Meta.ToolUseID
		// Subagents may have obtained ToolUseID from a notification in an
		// ordinary user message. Verify those against harness events below.
		if child.Notification == nil || child.Notification.ToolUseID != child.ToolUseID {
			if a.toolID != "" && child.ToolUseID != "" && a.toolID != child.ToolUseID {
				a.conflict = true
			} else if child.ToolUseID != "" {
				a.toolID = child.ToolUseID
			}
		}
		if child.Meta.AgentType != "" {
			a.name = child.Meta.AgentType
		}
	}
	for _, a := range agents {
		for _, e := range a.entries {
			if e.SessionID != "" {
				if a.session != "" && e.SessionID != a.session {
					return nil, errors.New("entries contain multiple session ids for one agent")
				}
				a.session = e.SessionID
			}
			if e.ParentThreadID != "" {
				if a.parentSession != "" && a.parentSession != e.ParentThreadID {
					a.conflict = true
				}
				a.parentSession = e.ParentThreadID
			}
			if a.version == "" {
				a.version = e.Version
			}
		}
		if a.session == "" {
			a.session = root.session
		}
		if a.session == "" {
			return nil, errors.New("session has no id")
		}
	}
	slices.SortFunc(agents[1:], func(a, b *agent) int { return cmp.Compare(a.id, b.id) })
	return agents, nil
}

// spawn identifies a tool invocation in the parent transcript. A tool-use ID
// alone is insufficient: different agents can use the same ID.
type spawn struct {
	parent *agent
	toolID string
}

func joinAgents(agents []*agent) {
	if len(agents) == 1 {
		return
	}
	root := agents[0]
	byID := make(map[string]*agent)
	for _, a := range agents {
		byID[a.id] = a
	}

	// A Task notification or a successful spawn_agent result names both sides
	// of the join. Conflicting evidence leaves the tool link unresolved.
	reported := make(map[*agent]spawn)
	for _, parent := range agents {
		parent.spawns(func(childID, toolID string) {
			child := byID[childID]
			if child == nil || child == root || parent.tools[toolID] == "" {
				return
			}
			link := spawn{parent, toolID}
			if prev, ok := reported[child]; ok && prev != link {
				child.conflict = true
			}
			reported[child] = link
		})
	}

	parents := make(map[*agent]spawn)
	claimed := make(map[spawn]*agent)
	for _, child := range agents[1:] {
		link := reported[child]
		parent := link.parent
		if child.parent != "" {
			metaParent := byID[child.parent]
			shortParent := byID[strings.TrimPrefix(child.parent, "agent-")]
			if metaParent == nil {
				metaParent = shortParent
			} else if shortParent != nil && shortParent != metaParent {
				child.conflict = true
			}
			if metaParent == nil && (child.depth == 1 || strings.TrimPrefix(child.parent, "agent-") == "root") {
				metaParent = root
			}
			if metaParent == nil || (parent != nil && parent != metaParent) {
				child.conflict = true
			}
			parent = metaParent
		}
		if parent == nil {
			parent = root
		}
		if (child.parentSession != "" && child.parentSession != parent.session) ||
			(child.depth == 1 && parent != root) || (child.depth > 1 && parent == root) ||
			(parent.depth > 0 && child.depth > 0 && child.depth != parent.depth+1) {
			child.conflict = true
		}
		if child.toolID != "" {
			if link.toolID != "" && link.toolID != child.toolID {
				child.conflict = true
			}
			link.toolID = child.toolID
		}
		link.parent = parent
		if !child.conflict && link.toolID != "" && parent.tools[link.toolID] != "" {
			if prev := claimed[link]; prev != nil {
				child.conflict, prev.conflict = true, true
			}
			claimed[link] = child
		}
		parents[child] = link
	}

	for _, child := range agents[1:] {
		link := parents[child]
		// Parent metadata can be cyclic. Contain unjoined agents in the
		// session without introducing a cycle into the trace or span links.
		seen := make(map[*agent]bool)
		for a := child; a != root; a = parents[a].parent {
			if a.conflict || seen[a] {
				if a == child {
					link = spawn{parent: root}
				}
				break
			}
			seen[a] = true
		}
		parent := link.parent.root
		target := parent.SpanID
		if tool := link.parent.tools[link.toolID]; tool != "" {
			target = tool
			child.root.Links = append(child.root.Links, otlpwire.Link{TraceID: parent.TraceID, SpanID: tool})
		}
		if child.root.TraceID == parent.TraceID {
			child.root.ParentSpanID = target
		}
	}
}

// spawns finds producer-assigned child IDs in active harness records. Neither
// prompt text nor the relative order of concurrent tool calls identifies an agent.
func (a *agent) spawns(yield func(childID, toolID string)) {
	active := activeEntries(a.entries)
	codexSpawns := make(map[string]bool)
	for i, e := range a.entries {
		if !active[i] {
			continue
		}
		var text string
		switch {
		case e.Type == "queue-operation" && (e.Operation == "enqueue" || e.Operation == ""):
			text = e.Content
		case e.Type == "user" && e.IsMeta && e.Message != nil:
			text = e.Message.TextContent()
		case e.Type == "assistant" && e.Message != nil:
			for _, call := range e.Message.ToolUses() {
				if call.Name == "spawn_agent" {
					codexSpawns[call.ID] = true
				}
			}
		}
		if note, ok := cc.ParseTaskNotification(text); ok && note.TaskID != "" && note.ToolUseID != "" {
			yield(note.TaskID, note.ToolUseID)
		}
	}
	if len(codexSpawns) == 0 {
		return
	}
	for i, e := range a.entries {
		if !active[i] || e.Type != "user" || e.Message == nil {
			continue
		}
		for _, result := range e.Message.ToolResults() {
			if !codexSpawns[result.ToolUseID] || result.IsError {
				continue
			}
			var out struct {
				AgentID string `json:"agent_id"`
			}
			if json.Unmarshal([]byte(result.Content), &out) == nil && out.AgentID != "" {
				yield(out.AgentID, result.ToolUseID)
			}
		}
	}
}
