package main

import (
	"encoding/json"
	"fmt"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

// An AgentPane is an iTerm2 session running a coding agent, as reported by
// it2 session list.
type AgentPane struct {
	ID           string `json:"id"`
	Harness      string `json:"harness"`
	State        string `json:"agent_state"`
	Name         string `json:"name"`
	CWD          string `json:"cwd"`
	Conversation string `json:"conversation,omitempty"` // agent session UUID, from the hook binding or the -r argument in the title
}

func (p AgentPane) Short() string {
	if len(p.ID) > 8 {
		return p.ID[:8]
	}
	return p.ID
}

var uuidRE = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}`)

// readIt2 runs it2 session list --format json. It only lists sessions.
func readIt2() ([]byte, error) {
	out, err := exec.Command("it2", "session", "list", "--format", "json").Output()
	if err != nil {
		return nil, fmt.Errorf("it2 session list: %w", err)
	}
	return out, nil
}

// parseIt2 decodes it2 session list JSON and returns the agent panes and
// the total number of panes.
func parseIt2(data []byte) ([]AgentPane, int, error) {
	var sessions []struct {
		SessionID        string `json:"SessionID"`
		SessionName      string `json:"SessionName"`
		WorkingDirectory string `json:"WorkingDirectory"`
		Harness          string `json:"harness"`
		AgentState       string `json:"agent_state"`
		IsAgent          bool   `json:"is_agent"`
		ConversationID   string `json:"conversation_id"`
	}
	if err := json.Unmarshal(data, &sessions); err != nil {
		return nil, 0, fmt.Errorf("decode it2 session list: %w", err)
	}
	var panes []AgentPane
	for _, s := range sessions {
		if !s.IsAgent {
			continue
		}
		p := AgentPane{
			ID:           strings.ToUpper(s.SessionID),
			Harness:      s.Harness,
			State:        s.AgentState,
			Name:         s.SessionName,
			CWD:          s.WorkingDirectory,
			Conversation: strings.ToLower(s.ConversationID),
		}
		if p.Conversation == "" {
			p.Conversation = uuidRE.FindString(s.SessionName)
		}
		panes = append(panes, p)
	}
	return panes, len(sessions), nil
}

// transcriptIDs maps the session UUID in each transcript file name to the
// file. Claude Code names transcripts <uuid>.jsonl; Codex embeds the UUID at
// the end of rollout-<time>-<uuid>.jsonl.
func transcriptIDs(files []string) map[string]string {
	m := make(map[string]string)
	for _, f := range files {
		ids := uuidRE.FindAllString(strings.ToLower(filepath.Base(f)), -1)
		if len(ids) > 0 {
			m[ids[len(ids)-1]] = f
		}
	}
	return m
}

// Live is the evidence that an agent is on a lane.
type Live struct {
	Kind string `json:"kind"`           // "pane", "conversation", "transcript" or "cwd"
	Ref  string `json:"ref"`            // pane short ID or transcript path
	Note string `json:"note,omitempty"` // qualifier, such as the pane's harness and state
}

func (l *Live) String() string {
	if l == nil {
		return "-"
	}
	s := l.Kind + ":" + l.Ref
	if l.Note != "" {
		s += " " + l.Note
	}
	return s
}

// liveness holds the live-session sources for one run.
type liveness struct {
	known       bool // it2 was read
	panes       []AgentPane
	byID        map[string]*AgentPane
	byConv      map[string]*AgentPane
	transcripts map[string]string // recently written transcripts by session UUID
	used        map[string]bool   // pane IDs matched to a lane
}

func newLiveness(panes []AgentPane, known bool, transcripts map[string]string) *liveness {
	l := &liveness{
		known:       known,
		panes:       panes,
		byID:        make(map[string]*AgentPane),
		byConv:      make(map[string]*AgentPane),
		transcripts: transcripts,
		used:        make(map[string]bool),
	}
	for i := range panes {
		p := &panes[i]
		l.byID[p.ID] = p
		if p.Conversation != "" {
			l.byConv[p.Conversation] = p
		}
	}
	return l
}

// find returns the evidence that the session in note, or an agent in
// worktree, is live. A pane match is pane-level: teammates share their
// lead's pane, so a live pane does not prove the noted agent still runs.
func (l *liveness) find(note *Note, worktree string) *Live {
	if note != nil {
		if p := l.byID[note.ITerm]; note.ITerm != "" && p != nil {
			l.used[p.ID] = true
			return &Live{Kind: "pane", Ref: p.Short(), Note: p.Harness + "/" + p.State}
		}
		if p := l.byConv[note.Session]; note.Session != "" && p != nil {
			l.used[p.ID] = true
			return &Live{Kind: "conversation", Ref: p.Short(), Note: p.Harness + "/" + p.State}
		}
		if f, ok := l.transcripts[note.Session]; note.Session != "" && ok {
			return &Live{Kind: "transcript", Ref: f}
		}
	}
	if worktree == "" {
		return nil
	}
	var live *Live
	for i := range l.panes {
		p := &l.panes[i]
		if p.CWD != worktree && !strings.HasPrefix(p.CWD, worktree+"/") {
			continue
		}
		l.used[p.ID] = true
		if live == nil {
			live = &Live{Kind: "cwd", Ref: p.Short(), Note: p.Harness + "/" + p.State}
		}
	}
	return live
}

// unused returns the agent panes no lane matched.
func (l *liveness) unused() []AgentPane {
	var out []AgentPane
	for _, p := range l.panes {
		if !l.used[p.ID] {
			out = append(out, p)
		}
	}
	return out
}
