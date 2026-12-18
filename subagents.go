package cc

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/tmc/cc/internal/antigravityread"
	"github.com/tmc/cc/internal/codexread"
	"github.com/tmc/cc/internal/geminiread"
	"github.com/tmc/cc/internal/opencoderead"
)

// Subagent links a parent's transcript to one direct child. Claude children
// share the parent's SessionID and use the filename's AgentID; Codex children
// have their own SessionID, used as AgentID. Antigravity, Gemini CLI, and
// OpenCode use the child session ID as AgentID. ToolUseID is empty when the
// harness provides no authoritative tool-call join. Entries are child entries
// tagged with AgentID and IsSidechain. Notification and Meta are Claude data.
type Subagent struct {
	ParentSessionID string
	AgentID         string
	SourcePath      string
	ToolUseID       string
	Entries         []Entry
	Notification    *TaskNotification
	Meta            SubagentMeta
	IsCompaction    bool
}

// Subagents reads direct child transcripts and their parent linkage. Claude
// children are found in <path-without-.jsonl>/subagents/agent-*.jsonl and
// <path-without-.jsonl>/subagents/workflows/wf_*/agent-*.jsonl; Codex
// children are found by ParentThreadID in the containing sessions tree.
// Antigravity children are found in the coordinator's roster and descriptors.
// Gemini CLI stores children in chats/<parent ID>. For OpenCode, select
// the parent session with opencode.db#ses_ID.
// Missing Claude subagent directories return no children. Read and metadata
// errors are returned instead of silently omitting children. A canceled context
// interrupts discovery. It does not resolve git metadata or use the cass index.
func Subagents(ctx context.Context, path string) ([]Subagent, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if antigravityread.IsSessionPath(path) {
		return antigravitySubagents(ctx, path, nil)
	}
	if opencoderead.IsSessionPath(path) {
		return openCodeSubagents(ctx, path)
	}
	parent, err := ReadFile(ctx, path)
	if err != nil {
		return nil, fmt.Errorf("read parent session: %w", err)
	}
	if geminiread.IsSessionPath(path) {
		return geminiSubagents(ctx, path, parent)
	}
	if len(parent) > 0 && parent[0].Type == "system" && parent[0].Subtype == "session_meta" {
		return codexSubagents(ctx, path, parent[0].SessionID)
	}
	return claudeSubagents(ctx, path, parent, true)
}

func openCodeSubagents(ctx context.Context, path string) ([]Subagent, error) {
	db, id, ok := opencoderead.DatabasePath(path)
	if !ok || id == "" {
		return nil, nil
	}
	sessions, err := opencoderead.DatabaseSessions(ctx, db)
	if err != nil {
		return nil, err
	}
	var children []Subagent
	for _, s := range sessions {
		if s.ParentID != id || s.ID == id {
			continue
		}
		source := db + "#" + s.ID
		entries, err := ReadFile(ctx, source)
		if err != nil {
			return nil, err
		}
		children = append(children, Subagent{ParentSessionID: id, AgentID: s.ID, SourcePath: source, Entries: entries})
	}
	return children, nil
}

func claudeSubagents(ctx context.Context, path string, parent []Entry, includeCompaction bool) ([]Subagent, error) {
	if !strings.HasSuffix(path, ".jsonl") {
		return nil, nil
	}
	dir := filepath.Join(strings.TrimSuffix(path, ".jsonl"), "subagents")
	sources, err := claudeSubagentFiles(dir)
	if err != nil {
		return nil, err
	}
	if len(sources) == 0 {
		return nil, nil
	}
	parentID := ""
	notes := make(map[string]TaskNotification)
	for _, e := range parent {
		if parentID == "" {
			parentID = e.SessionID
		}
		text := e.Content
		if e.Message != nil {
			text = e.Message.TextContent()
		}
		if note, ok := ParseTaskNotification(text); ok {
			notes[note.TaskID] = note
		}
	}
	var result []Subagent
	for _, source := range sources {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		name := filepath.Base(source)
		id := strings.TrimSuffix(strings.TrimPrefix(name, "agent-"), ".jsonl")
		if id == "" || !includeCompaction && strings.HasPrefix(id, "acompact") {
			continue
		}
		entries, err := ReadFile(ctx, source)
		if err != nil {
			return nil, fmt.Errorf("read subagent %q: %w", source, err)
		}
		meta, err := ReadSubagentMeta(strings.TrimSuffix(source, ".jsonl") + ".meta.json")
		if err != nil {
			return nil, err
		}
		child := Subagent{
			ParentSessionID: parentID,
			AgentID:         id,
			SourcePath:      source,
			ToolUseID:       meta.ToolUseID,
			Entries:         entries,
			Meta:            meta,
			IsCompaction:    strings.HasPrefix(id, "acompact"),
		}
		if note, ok := notes[id]; ok {
			child.Notification = &note
			if note.ToolUseID != "" {
				child.ToolUseID = note.ToolUseID
			}
		}
		tagSubagent(&child)
		result = append(result, child)
	}
	return result, nil
}

// Gemini stores a child journal under chats/<full parent ID> and
// records the child ID on the tool call that launched it.
func geminiSubagents(ctx context.Context, path string, parent []Entry) ([]Subagent, error) {
	if len(parent) == 0 || filepath.Base(filepath.Dir(path)) != "chats" {
		return nil, nil
	}
	id := parent[0].SessionID
	if id == "." || id == ".." || id == "" || filepath.Base(id) != id {
		return nil, nil
	}
	dir := filepath.Join(filepath.Dir(path), id)
	files, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	tools := make(map[string]string)
	for _, e := range parent {
		if e.Message == nil {
			continue
		}
		for _, use := range e.Message.ToolUses() {
			if use.AgentID != "" {
				tools[use.AgentID] = use.ID
			}
		}
	}
	var children []Subagent
	for _, f := range files {
		if !f.Type().IsRegular() || filepath.Ext(f.Name()) != ".jsonl" {
			continue
		}
		source := filepath.Join(dir, f.Name())
		entries, err := geminiread.ReadFile(ctx, source)
		if err != nil {
			return nil, fmt.Errorf("read gemini subagent %q: %w", source, err)
		}
		if len(entries) == 0 || !entries[0].IsSidechain {
			continue
		}
		childID := entries[0].SessionID
		children = append(children, Subagent{ParentSessionID: id, AgentID: childID, SourcePath: source, ToolUseID: tools[childID], Entries: entries})
	}
	return children, nil
}

func antigravitySubagents(ctx context.Context, path string, parent []Entry) ([]Subagent, error) {
	dir := antigravityread.SessionDir(path)
	paths, err := antigravityread.SubagentFiles(ctx, dir)
	if err != nil {
		return nil, err
	}
	if len(paths) == 0 {
		return nil, nil
	}
	if parent == nil {
		parent, err = antigravityread.ReadFile(ctx, dir)
		if err != nil {
			return nil, err
		}
	}
	calls := make(map[string]string)
	for _, e := range parent {
		if e.Message == nil || e.Inherited {
			continue
		}
		for _, b := range e.Message.ToolResults() {
			if b.AgentID != "" {
				calls[b.AgentID] = b.ToolUseID
			}
		}
	}
	parentID := "ag-" + strings.TrimPrefix(filepath.Base(dir), "ag-")
	var children []Subagent
	for _, source := range paths {
		entries, err := antigravityread.ReadFile(ctx, antigravityread.SessionDir(source))
		if err != nil {
			return nil, fmt.Errorf("read subagent %q: %w", source, err)
		}
		entries = OwnEntries(entries)
		for i := range entries {
			entries[i].ParentThreadID = parentID
		}
		child := Subagent{
			ParentSessionID: parentID,
			AgentID:         filepath.Base(antigravityread.SessionDir(source)),
			SourcePath:      source,
			Entries:         entries,
		}
		child.ToolUseID = calls[child.AgentID]
		tagSubagent(&child)
		children = append(children, child)
	}
	return children, nil
}

func claudeSubagentFiles(dir string) ([]string, error) {
	files, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read subagents: %w", err)
	}
	var sources []string
	appendAgentFiles := func(d string, entries []os.DirEntry) {
		for _, file := range entries {
			name := file.Name()
			if file.IsDir() || !strings.HasPrefix(name, "agent-") || !strings.HasSuffix(name, ".jsonl") {
				continue
			}
			sources = append(sources, filepath.Join(d, name))
		}
	}
	appendAgentFiles(dir, files)

	wfDir := filepath.Join(dir, "workflows")
	wfEntries, err := os.ReadDir(wfDir)
	if err != nil {
		if os.IsNotExist(err) {
			return sources, nil
		}
		return nil, fmt.Errorf("read workflow subagents: %w", err)
	}
	for _, wf := range wfEntries {
		if !wf.IsDir() || !strings.HasPrefix(wf.Name(), "wf_") {
			continue
		}
		runDir := filepath.Join(wfDir, wf.Name())
		runFiles, err := os.ReadDir(runDir)
		if err != nil {
			return nil, fmt.Errorf("read workflow subagents %q: %w", runDir, err)
		}
		appendAgentFiles(runDir, runFiles)
	}
	return sources, nil
}

func tagSubagent(child *Subagent) {
	for i := range child.Entries {
		child.Entries[i].AgentID = child.AgentID
		child.Entries[i].IsSidechain = true
		if child.Entries[i].AgentName == "" {
			child.Entries[i].AgentName = child.Meta.Name
		}
		if child.Entries[i].TeamName == "" {
			child.Entries[i].TeamName = child.Meta.TeamName
		}
	}
}

func codexHeader(path string) (Entry, error) {
	f, err := os.Open(path)
	if err != nil {
		return Entry{}, err
	}
	defer f.Close()
	return codexread.ReadHeader(f)
}

func codexSubagents(ctx context.Context, path, parentID string) ([]Subagent, error) {
	if parentID == "" {
		return nil, fmt.Errorf("codex parent session has no id")
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	root := filepath.Dir(abs)
	for filepath.Base(root) != "sessions" {
		next := filepath.Dir(root)
		if next == root {
			return nil, fmt.Errorf("codex session %q is outside a sessions tree", path)
		}
		root = next
	}
	var result []Subagent
	err = filepath.WalkDir(root, func(candidate string, d fs.DirEntry, walkErr error) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() || candidate == abs || !strings.HasSuffix(d.Name(), ".jsonl") {
			return nil
		}
		meta, err := codexHeader(candidate)
		if err != nil {
			return fmt.Errorf("read candidate %q: %w", candidate, err)
		}
		if meta.ParentThreadID != parentID || meta.SessionID == "" {
			return nil
		}
		entries, err := ReadFile(ctx, candidate)
		if err != nil {
			return fmt.Errorf("read subagent %q: %w", candidate, err)
		}
		entries = OwnEntries(entries)
		child := Subagent{ParentSessionID: parentID, AgentID: meta.SessionID, SourcePath: candidate, Entries: entries}
		tagSubagent(&child)
		result = append(result, child)
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("discover codex subagents: %w", err)
	}
	return result, nil
}
