package antigravityread

import (
	"bufio"
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// A historyIndex maps conversation IDs to the workspace the Antigravity CLI
// recorded in history.jsonl when the user typed into them.
type historyIndex struct {
	mod    time.Time
	size   int64
	byConv map[string]string
}

var historyIndexes struct {
	sync.Mutex
	m map[string]*historyIndex
}

// recordedWorkspace returns the workspace Antigravity recorded outside the
// brain directory for the conversation in sessionDir (brain/<id>): the CLI
// history for conversations the user typed into, or the parent's
// subagents/<id>.json for swarm members and subagents.
func recordedWorkspace(sessionDir string) string {
	brainRoot := filepath.Dir(sessionDir)
	if filepath.Base(brainRoot) != "brain" {
		return ""
	}
	conv := filepath.Base(sessionDir)
	if ws := historyWorkspace(filepath.Join(filepath.Dir(brainRoot), "history.jsonl"), conv); ws != "" {
		return ws
	}
	for _, parent := range messageSenders(sessionDir) {
		if ws := subagentWorkspace(filepath.Join(brainRoot, parent, ".system_generated", "subagents", conv+".json")); ws != "" {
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
	historyIndexes.Lock()
	defer historyIndexes.Unlock()
	idx := historyIndexes.m[path]
	if idx == nil || !idx.mod.Equal(fi.ModTime()) || idx.size != fi.Size() {
		idx = &historyIndex{mod: fi.ModTime(), size: fi.Size(), byConv: readHistoryWorkspaces(path)}
		if historyIndexes.m == nil {
			historyIndexes.m = make(map[string]*historyIndex)
		}
		historyIndexes.m[path] = idx
	}
	return idx.byConv[conv]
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

// messageSenders returns the conversation IDs that delivered messages to
// the conversation in sessionDir. A swarm member's first message comes
// from its coordinator.
func messageSenders(sessionDir string) []string {
	files, _ := filepath.Glob(filepath.Join(sessionDir, ".system_generated", "messages", "*.json"))
	var senders []string
	seen := make(map[string]bool)
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			continue
		}
		var m struct {
			Sender string `json:"sender"`
		}
		if json.Unmarshal(data, &m) != nil || m.Sender == "" || m.Sender == "system" || seen[m.Sender] {
			continue
		}
		if strings.ContainsAny(m.Sender, `/\`) || m.Sender == "." || m.Sender == ".." {
			continue
		}
		seen[m.Sender] = true
		senders = append(senders, m.Sender)
	}
	return senders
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
