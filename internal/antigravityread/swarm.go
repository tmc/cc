package antigravityread

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// A SwarmMember identifies a conversation's place in an Antigravity swarm.
type SwarmMember struct {
	SwarmID string // coordinator conversation ID
	Title   string
	Name    string   // member name on the swarm board
	Role    string   // "coordinator" or "worker"
	Members []string // every member name in the roster, sorted

	coordinatorDir string
	workspaceMode  string // "inherit" or "share"
}

// SwarmMembership reports the swarm that the conversation in sessionDir
// (a brain/<conversation-id> directory) belongs to, by looking it up in
// the rosters (.system_generated/swarm/members.json) that coordinators
// keep in their brain directories.
func SwarmMembership(sessionDir string) (SwarmMember, bool) {
	brainRoot := filepath.Dir(sessionDir)
	m, ok := loadRosterIndex(brainRoot)[filepath.Base(sessionDir)]
	return m, ok
}

type rosterIndex struct {
	mod    time.Time
	byConv map[string]SwarmMember
}

var rosterIndexes struct {
	sync.Mutex
	m map[string]*rosterIndex
}

// loadRosterIndex returns the conversation-to-member index for brainRoot.
// A member joins a swarm in a new conversation directory, which changes
// the brain root's modification time, so the index is rebuilt then.
func loadRosterIndex(brainRoot string) map[string]SwarmMember {
	fi, err := os.Stat(brainRoot)
	if err != nil {
		return nil
	}
	rosterIndexes.Lock()
	defer rosterIndexes.Unlock()
	if idx := rosterIndexes.m[brainRoot]; idx != nil && idx.mod.Equal(fi.ModTime()) {
		return idx.byConv
	}
	byConv := make(map[string]SwarmMember)
	files, _ := filepath.Glob(filepath.Join(brainRoot, "*", ".system_generated", "swarm", "members.json"))
	for _, file := range files {
		readRoster(filepath.Dir(filepath.Dir(filepath.Dir(file))), byConv)
	}
	if rosterIndexes.m == nil {
		rosterIndexes.m = make(map[string]*rosterIndex)
	}
	rosterIndexes.m[brainRoot] = &rosterIndex{mod: fi.ModTime(), byConv: byConv}
	return byConv
}

func readRoster(coordinatorDir string, byConv map[string]SwarmMember) {
	swarmDir := filepath.Join(coordinatorDir, ".system_generated", "swarm")
	data, err := os.ReadFile(filepath.Join(swarmDir, "members.json"))
	if err != nil {
		return
	}
	var roster struct {
		Title   string `json:"title"`
		Members map[string]struct {
			ConversationID string `json:"conversation_id"`
			Role           string `json:"role"`
			WorkspaceMode  string `json:"workspace_mode"`
		} `json:"members"`
	}
	if json.Unmarshal(data, &roster) != nil {
		return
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
	for name := range roster.Members {
		names = append(names, name)
	}
	sort.Strings(names)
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
			coordinatorDir: coordinatorDir,
			workspaceMode:  m.WorkspaceMode,
		}
	}
}
