package antigravityread

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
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

// rosterFullRescanTTL bounds how often a brain directory mtime change triggers
// a full scan of previously-seen non-coordinator directories. Within this
// window, refreshes only inspect newly added directories and known coordinators.
var rosterFullRescanTTL = 5 * time.Minute

type rosterEntry struct {
	membersMod    time.Time
	membersSize   int64
	swarmMod      time.Time
	swarmSize     int64
	subagentsMod  time.Time
	rosterMembers map[string]SwarmMember
	subagents     map[string]SwarmMember
}

type rosterSnapshot struct {
	brainMod time.Time
	full     bool
	byConv   map[string]SwarmMember
}

type brainRosterCache struct {
	brainRoot string
	snap      atomic.Pointer[rosterSnapshot]

	refreshMu    sync.Mutex
	hasFull      bool
	lastFullScan time.Time
	knownDirs    map[string]struct{}
	coordinators map[string]*rosterEntry
}

var rosterCaches struct {
	mu sync.Mutex
	m  map[string]*brainRosterCache
}

func getBrainRosterCache(brainRoot string) *brainRosterCache {
	key := filepath.Clean(brainRoot)
	rosterCaches.mu.Lock()
	defer rosterCaches.mu.Unlock()
	if rosterCaches.m == nil {
		rosterCaches.m = make(map[string]*brainRosterCache)
	}
	c := rosterCaches.m[key]
	if c == nil {
		c = &brainRosterCache{
			brainRoot:    key,
			knownDirs:    make(map[string]struct{}),
			coordinators: make(map[string]*rosterEntry),
		}
		rosterCaches.m[key] = c
	}
	return c
}

// loadRosterIndex returns a roster index covering conv in brainRoot.
// A member joins a swarm in a new conversation directory, which changes
// the brain root's modification time, so the index is refreshed incrementally.
func loadRosterIndex(brainRoot, conv string) map[string]SwarmMember {
	fi, err := os.Stat(brainRoot)
	if err != nil {
		return nil
	}
	brainMod := fi.ModTime()
	c := getBrainRosterCache(brainRoot)

	if snap := c.snap.Load(); snap != nil && snap.brainMod.Equal(brainMod) {
		if _, ok := snap.byConv[conv]; ok || snap.full {
			return snap.byConv
		}
	}

	c.refreshMu.Lock()
	defer c.refreshMu.Unlock()

	if snap := c.snap.Load(); snap != nil && snap.brainMod.Equal(brainMod) {
		if _, ok := snap.byConv[conv]; ok || snap.full {
			return snap.byConv
		}
	}

	// A coordinator's own roster already covers every member of this
	// swarm. Looking up one board before a full scan should not scan
	// thousands of sessions.
	if !c.hasFull {
		if entry := checkCoordinator(c.brainRoot, conv, c.coordinators[conv]); entry != nil {
			c.coordinators[conv] = entry
			byConv := buildRosterMap(c.coordinators)
			if _, ok := byConv[conv]; ok {
				c.snap.Store(&rosterSnapshot{brainMod: brainMod, full: false, byConv: byConv})
				return byConv
			}
		}
	}

	names, err := readDirNames(c.brainRoot)
	if err != nil {
		return nil
	}

	now := time.Now()
	if !c.hasFull || now.Sub(c.lastFullScan) >= rosterFullRescanTTL {
		c.coordinators = scanCoordinators(c.brainRoot, names, c.coordinators)
		known := make(map[string]struct{}, len(names))
		for _, name := range names {
			known[name] = struct{}{}
		}
		c.knownDirs = known
		c.hasFull = true
		c.lastFullScan = now
	} else {
		present := make(map[string]struct{}, len(names))
		var toCheck []string
		checked := make(map[string]struct{})
		addCheck := func(name string) {
			if _, ok := checked[name]; !ok {
				checked[name] = struct{}{}
				toCheck = append(toCheck, name)
			}
		}
		for _, name := range names {
			present[name] = struct{}{}
			if _, seen := c.knownDirs[name]; !seen {
				c.knownDirs[name] = struct{}{}
				addCheck(name)
			}
		}
		for name := range c.knownDirs {
			if _, ok := present[name]; !ok {
				delete(c.knownDirs, name)
			}
		}
		for name := range c.coordinators {
			if _, ok := present[name]; !ok {
				delete(c.coordinators, name)
				continue
			}
			addCheck(name)
		}
		if _, ok := present[conv]; ok {
			addCheck(conv)
		}
		updated := scanCoordinators(c.brainRoot, toCheck, c.coordinators)
		for _, name := range toCheck {
			if entry := updated[name]; entry != nil {
				c.coordinators[name] = entry
			} else {
				delete(c.coordinators, name)
			}
		}
	}

	byConv := buildRosterMap(c.coordinators)
	c.snap.Store(&rosterSnapshot{brainMod: brainMod, full: true, byConv: byConv})
	return byConv
}

func readDirNames(dir string) ([]string, error) {
	f, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return f.Readdirnames(-1)
}

func scanCoordinators(brainRoot string, names []string, existing map[string]*rosterEntry) map[string]*rosterEntry {
	out := make(map[string]*rosterEntry)
	if len(names) == 0 {
		return out
	}
	if len(names) <= 64 {
		for _, name := range names {
			if entry := checkCoordinator(brainRoot, name, existing[name]); entry != nil {
				out[name] = entry
			}
		}
		return out
	}

	results := make([]*rosterEntry, len(names))
	workers := min(runtime.GOMAXPROCS(0), 8)
	if workers < 1 {
		workers = 1
	}
	var next atomic.Int64
	var wg sync.WaitGroup
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			for {
				i := int(next.Add(1) - 1)
				if i >= len(names) {
					return
				}
				name := names[i]
				results[i] = checkCoordinator(brainRoot, name, existing[name])
			}
		}()
	}
	wg.Wait()
	for i, entry := range results {
		if entry != nil {
			out[names[i]] = entry
		}
	}
	return out
}

func checkCoordinator(brainRoot, name string, prev *rosterEntry) *rosterEntry {
	coordDir := filepath.Join(brainRoot, name)
	swarmDir := filepath.Join(coordDir, ".system_generated", "swarm")
	mfi, err := os.Stat(filepath.Join(swarmDir, "members.json"))
	if err != nil {
		return nil
	}
	var swarmMod time.Time
	var swarmSize int64
	if sfi, err := os.Stat(filepath.Join(swarmDir, "swarm.json")); err == nil {
		swarmMod = sfi.ModTime()
		swarmSize = sfi.Size()
	}
	var subMod time.Time
	if dfi, err := os.Stat(filepath.Join(coordDir, ".system_generated", "subagents")); err == nil {
		subMod = dfi.ModTime()
	}
	if prev != nil &&
		prev.membersMod.Equal(mfi.ModTime()) && prev.membersSize == mfi.Size() &&
		prev.swarmMod.Equal(swarmMod) && prev.swarmSize == swarmSize &&
		prev.subagentsMod.Equal(subMod) {
		return prev
	}
	rosterMembers, subagents, err := readRosterSplit(coordDir)
	if err != nil {
		return nil
	}
	return &rosterEntry{
		membersMod:    mfi.ModTime(),
		membersSize:   mfi.Size(),
		swarmMod:      swarmMod,
		swarmSize:     swarmSize,
		subagentsMod:  subMod,
		rosterMembers: rosterMembers,
		subagents:     subagents,
	}
}

func buildRosterMap(coordinators map[string]*rosterEntry) map[string]SwarmMember {
	byConv := make(map[string]SwarmMember)
	if len(coordinators) == 0 {
		return byConv
	}
	dirs := make([]string, 0, len(coordinators))
	for dir := range coordinators {
		dirs = append(dirs, dir)
	}
	sort.Strings(dirs)
	for _, dir := range dirs {
		entry := coordinators[dir]
		for id, m := range entry.rosterMembers {
			byConv[id] = m
		}
		for id, m := range entry.subagents {
			if _, exists := byConv[id]; !exists {
				byConv[id] = m
			}
		}
	}
	return byConv
}

func readRoster(coordinatorDir string, byConv map[string]SwarmMember) error {
	rosterMembers, subagents, err := readRosterSplit(coordinatorDir)
	if err != nil {
		return err
	}
	for id, m := range rosterMembers {
		byConv[id] = m
	}
	for id, m := range subagents {
		if _, exists := byConv[id]; !exists {
			byConv[id] = m
		}
	}
	return nil
}

func readRosterSplit(coordinatorDir string) (rosterMembers, subagents map[string]SwarmMember, err error) {
	swarmDir := filepath.Join(coordinatorDir, ".system_generated", "swarm")
	data, err := os.ReadFile(filepath.Join(swarmDir, "members.json"))
	if err != nil {
		return nil, nil, err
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
		return nil, nil, err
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
	rosterMembers = make(map[string]SwarmMember, len(roster.Members))
	for name, m := range roster.Members {
		if m.ConversationID == "" {
			continue
		}
		rosterMembers[m.ConversationID] = SwarmMember{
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
		if _, exists := rosterMembers[conv]; exists {
			continue
		}
		if subagents == nil {
			subagents = make(map[string]SwarmMember)
		}
		if _, exists := subagents[conv]; exists {
			continue
		}
		name := d.SubagentDescriptor.Role
		if name == "" {
			name = conv
		}
		subagents[conv] = SwarmMember{SwarmID: id, Title: roster.Title, Name: name, Role: "subagent", Members: names, Names: byID, coordinatorDir: coordinatorDir, forks: forks, subagentType: d.SubagentDescriptor.TypeName}
	}
	return rosterMembers, subagents, nil
}
