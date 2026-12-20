package antigravityread

import (
	"bufio"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// A historySnapshot maps conversation IDs to the workspace the Antigravity CLI
// recorded in history.jsonl when the user typed into them.
type historySnapshot struct {
	mod    time.Time
	size   int64
	byConv map[string]string
}

type historyCache struct {
	snap      atomic.Pointer[historySnapshot]
	refreshMu sync.Mutex
}

var historyCaches struct {
	mu sync.Mutex
	m  map[string]*historyCache
}

func getHistoryCache(path string) *historyCache {
	key := filepath.Clean(path)
	historyCaches.mu.Lock()
	defer historyCaches.mu.Unlock()
	if historyCaches.m == nil {
		historyCaches.m = make(map[string]*historyCache)
	}
	c := historyCaches.m[key]
	if c == nil {
		c = &historyCache{}
		historyCaches.m[key] = c
	}
	return c
}

// recordedWorkspace returns the workspace Antigravity recorded outside the
// brain directory for the conversation in sessionDir (brain/<id>): the CLI
// history for conversations the user typed into, or the coordinator's
// subagents/<id>.json for swarm members. Members whose workspace_mode is
// inherit share the coordinator's workspace, so each side can stand in for
// the other when its own record is missing.
func recordedWorkspace(sessionDir string) string {
	brainRoot := filepath.Dir(sessionDir)
	if filepath.Base(brainRoot) != "brain" {
		return ""
	}
	history := filepath.Join(filepath.Dir(brainRoot), "history.jsonl")
	conv := filepath.Base(sessionDir)
	if ws := historyWorkspace(history, conv); ws != "" {
		return ws
	}
	idx := loadRosterIndex(brainRoot, conv)
	m, ok := idx[conv]
	if !ok {
		return ""
	}
	subagents := filepath.Join(m.coordinatorDir, ".system_generated", "subagents")
	if m.Role != "coordinator" {
		if ws := subagentWorkspace(filepath.Join(subagents, conv+".json")); ws != "" || m.workspaceMode != "inherit" {
			return ws
		}
		if ws := historyWorkspace(history, filepath.Base(m.coordinatorDir)); ws != "" {
			return ws
		}
	}
	for member := range m.Names {
		mm, ok := idx[member]
		if !ok || mm.coordinatorDir != m.coordinatorDir || mm.Role == "coordinator" || mm.workspaceMode != "inherit" {
			continue
		}
		if ws := subagentWorkspace(filepath.Join(subagents, member+".json")); ws != "" {
			return ws
		}
	}
	return ""
}

func historyWorkspace(path, conv string) string {
	fi, err := os.Stat(path)
	if err != nil {
		return ""
	}
	c := getHistoryCache(path)
	if snap := c.snap.Load(); snap != nil && snap.mod.Equal(fi.ModTime()) && snap.size == fi.Size() {
		return snap.byConv[conv]
	}
	c.refreshMu.Lock()
	defer c.refreshMu.Unlock()
	if snap := c.snap.Load(); snap != nil && snap.mod.Equal(fi.ModTime()) && snap.size == fi.Size() {
		return snap.byConv[conv]
	}
	snap := &historySnapshot{
		mod:    fi.ModTime(),
		size:   fi.Size(),
		byConv: readHistoryWorkspaces(path),
	}
	c.snap.Store(snap)
	return snap.byConv[conv]
}

// readHistoryWorkspaces returns the first workspace each conversation was
// used in.
func readHistoryWorkspaces(path string) map[string]string {
	byConv := make(map[string]string)
	f, err := os.Open(path)
	if err != nil {
		return byConv
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		var h struct {
			ConversationID string `json:"conversationId"`
			Workspace      string `json:"workspace"`
		}
		if json.Unmarshal(sc.Bytes(), &h) != nil || h.ConversationID == "" || h.Workspace == "" {
			continue
		}
		if _, ok := byConv[h.ConversationID]; !ok {
			byConv[h.ConversationID] = h.Workspace
		}
	}
	return byConv
}

func subagentWorkspace(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	var sub struct {
		WorkspaceURIs []string `json:"workspaceUris"`
	}
	if json.Unmarshal(data, &sub) != nil {
		return ""
	}
	for _, u := range sub.WorkspaceURIs {
		if p, ok := strings.CutPrefix(u, "file://"); ok {
			if unescaped, err := url.PathUnescape(p); err == nil {
				p = unescaped
			}
			return p
		}
	}
	return ""
}
