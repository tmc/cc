package antigravityread

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

// SessionDir returns the conversation directory for a transcript or brain directory.
func SessionDir(path string) string {
	if dir := ChunkDir(path); dir != "" {
		return filepath.Dir(filepath.Dir(filepath.Dir(filepath.Dir(dir))))
	}
	if filepath.Base(filepath.Dir(path)) == "logs" && filepath.Base(filepath.Dir(filepath.Dir(path))) == ".system_generated" {
		return filepath.Dir(filepath.Dir(filepath.Dir(path)))
	}
	return filepath.Clean(path)
}

// SubagentFiles returns the available direct child transcripts of dir.
// A new worker may have a roster entry before its descriptor is written.
// Other subagents have a descriptor but no swarm.
func SubagentFiles(ctx context.Context, dir string) ([]string, error) {
	ids := make(map[string]bool)
	members := make(map[string]SwarmMember)
	if err := readRoster(dir, members); err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("read roster: %w", err)
	}
	for id, m := range members {
		if m.Role != "coordinator" {
			ids[id] = true
		}
	}
	sub := filepath.Join(dir, ".system_generated", "subagents")
	files, err := os.ReadDir(sub)
	if err != nil && !os.IsNotExist(err) {
		return nil, fmt.Errorf("read subagents: %w", err)
	}
	for _, f := range files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if f.IsDir() || !strings.HasSuffix(f.Name(), ".json") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(sub, f.Name()))
		if err != nil {
			return nil, err
		}
		var child struct {
			ConversationID string `json:"conversationId"`
		}
		if err := json.Unmarshal(data, &child); err != nil {
			return nil, fmt.Errorf("read subagent %s: %w", f.Name(), err)
		}
		if child.ConversationID != "" {
			ids[child.ConversationID] = true
		}
	}
	var paths []string
	for id := range ids {
		if id == "." || id == ".." || id == filepath.Base(dir) || filepath.Base(id) != id {
			continue
		}
		if path, _ := TranscriptFile(filepath.Join(filepath.Dir(dir), id)); path != "" {
			paths = append(paths, path)
		}
	}
	sort.Strings(paths)
	return paths, nil
}

// A SwarmMember identifies a conversation's place in an Antigravity swarm.
type SwarmMember struct {
	SwarmID string // coordinator conversation ID
	Title   string
	Name    string            // member name on the swarm board
	Role    string            // "coordinator", "worker", or "subagent"
	Members []string          // every member name in the roster, sorted
	Names   map[string]string // conversation ID to member name, shared by this roster

	coordinatorDir string
	subagentType   string
	forks          func() map[string]fork
	workspaceMode  string // "inherit" or "share"
}

// CoordinatorDir returns the brain directory containing this member's roster.
func (m SwarmMember) CoordinatorDir() string { return m.coordinatorDir }

// SwarmMembership finds the swarm that owns the conversation in sessionDir
// (a brain/<conversation-id> directory) belongs to, by looking it up in
// the rosters (.system_generated/swarm/members.json) that coordinators
// keep in their brain directories.
func SwarmMembership(sessionDir string) (SwarmMember, bool) {
	brainRoot := filepath.Dir(sessionDir)
	conv := filepath.Base(sessionDir)
	m, ok := loadRosterIndex(brainRoot, conv)[conv]
	return m, ok
}

type rosterIndex struct {
	mod     time.Time
	byConv  map[string]SwarmMember
	partial bool
}

var rosterIndexes struct {
	sync.Mutex
	m map[string]*rosterIndex
}

// loadRosterIndex returns a roster index covering conv in brainRoot.
// A member joins a swarm in a new conversation directory, which changes
// the brain root's modification time, so the index is rebuilt then.
func loadRosterIndex(brainRoot, conv string) map[string]SwarmMember {
	fi, err := os.Stat(brainRoot)
	if err != nil {
		return nil
	}
	rosterIndexes.Lock()
	defer rosterIndexes.Unlock()
	if idx := rosterIndexes.m[brainRoot]; idx != nil && idx.mod.Equal(fi.ModTime()) {
		if _, ok := idx.byConv[conv]; ok || !idx.partial {
			return idx.byConv
		}
	}
	byConv := make(map[string]SwarmMember)
	// A coordinator's own roster already covers every member of this
	// swarm. Looking up one board should not scan thousands of sessions.
	readRoster(filepath.Join(brainRoot, conv), byConv)
	_, partial := byConv[conv]
	if !partial {
		files, _ := filepath.Glob(filepath.Join(brainRoot, "*", ".system_generated", "swarm", "members.json"))
		for _, file := range files {
			readRoster(filepath.Dir(filepath.Dir(filepath.Dir(file))), byConv)
		}
	}
	if rosterIndexes.m == nil {
		rosterIndexes.m = make(map[string]*rosterIndex)
	}
	rosterIndexes.m[brainRoot] = &rosterIndex{mod: fi.ModTime(), byConv: byConv, partial: partial}
	return byConv
}

func readRoster(coordinatorDir string, byConv map[string]SwarmMember) error {
	swarmDir := filepath.Join(coordinatorDir, ".system_generated", "swarm")
	data, err := os.ReadFile(filepath.Join(swarmDir, "members.json"))
	if err != nil {
		return err
	}
	var roster struct {
		Title   string `json:"title"`
		Members map[string]struct {
			ConversationID string `json:"conversation_id"`
			Role           string `json:"role"`
			WorkspaceMode  string `json:"workspace_mode"`
		} `json:"members"`
	}
	if err := json.Unmarshal(data, &roster); err != nil {
		return err
	}
	id := filepath.Base(coordinatorDir)
	if data, err := os.ReadFile(filepath.Join(swarmDir, "swarm.json")); err == nil {
		var meta struct {
			SwarmID string `json:"swarm_id"`
		}
		if json.Unmarshal(data, &meta) == nil && meta.SwarmID != "" {
			id = meta.SwarmID
		}
	}
	names := make([]string, 0, len(roster.Members))
	byID := make(map[string]string)
	for name, m := range roster.Members {
		names = append(names, name)
		if m.ConversationID != "" {
			byID[m.ConversationID] = name
		}
	}
	sort.Strings(names)
	forks := sync.OnceValue(func() map[string]fork { return readForks(coordinatorDir, byID) })
	for name, m := range roster.Members {
		if m.ConversationID == "" {
			continue
		}
		byConv[m.ConversationID] = SwarmMember{
			SwarmID:        id,
			Title:          roster.Title,
			Name:           name,
			Role:           m.Role,
			Members:        names,
			Names:          byID,
			forks:          forks,
			coordinatorDir: coordinatorDir,
			workspaceMode:  m.WorkspaceMode,
		}
	}
	// A coordinator can also invoke one-off agents. They can exchange
	// messages but have no board name or position in the roster.
	dir := filepath.Join(coordinatorDir, ".system_generated", "subagents")
	files, _ := os.ReadDir(dir)
	for _, f := range files {
		conv, ok := strings.CutSuffix(f.Name(), ".json")
		if !ok || f.IsDir() || conv == "" || byID[conv] != "" {
			continue
		}
		var d struct {
			ConversationID     string
			SubagentDescriptor struct{ Role, TypeName string }
		}
		data, err := os.ReadFile(filepath.Join(dir, f.Name()))
		if err != nil || json.Unmarshal(data, &d) != nil || d.ConversationID != conv {
			continue
		}
		if _, exists := byConv[conv]; exists {
			continue
		}
		name := d.SubagentDescriptor.Role
		if name == "" {
			name = conv
		}
		byConv[conv] = SwarmMember{SwarmID: id, Title: roster.Title, Name: name, Role: "subagent", Members: names, Names: byID, coordinatorDir: coordinatorDir, forks: forks, subagentType: d.SubagentDescriptor.TypeName}
	}
	return nil
}
