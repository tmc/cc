package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/tmc/cc"
	"github.com/tmc/cc/cass/it2bind"
	"github.com/tmc/cc/ccgit"
	"github.com/tmc/cc/ccpaths"
	"github.com/tmc/cc/internal/antigravityread"
	"github.com/tmc/cc/internal/nacread"
	"github.com/tmc/cc/internal/opencoderead"
	"github.com/tmc/cc/internal/resumetui"
	"github.com/tmc/cc/internal/transcript"
)

const (
	// largeJSONLThreshold bounds when Tier-1 enrichment switches from
	// cc.SummarizeFileCached to a bounded Head+Tail peek so cold multi-hundred-MB
	// JSONL transcripts never stall the interactive picker.
	largeJSONLThreshold = 5 << 20 // 5 MB

	peekHeadBytes       = 32 << 10  // 32 KB
	peekTailBytes       = 64 << 10  // 64 KB
	previewTailBytes    = 256 << 10 // 256 KB
	previewMaxEntries   = 30
	filesScanTailBytes  = 2 << 20 // 2 MB bounded tail scan for huge files in TabFiles
)

type tuiBackend struct {
	sidSide string
}

// Discover streams Tier-0 session stubs concurrently across harnesses without
// blocking on full transcript parsing. Discover never closes out.
func (b *tuiBackend) Discover(ctx context.Context, opts resumetui.DiscoverOpts, out chan<- resumetui.Session) error {
	since := opts.Since
	if since <= 0 {
		since = allHistory
	}
	cutoff := time.Now().Add(-since)

	var seenMu sync.Mutex
	seenPath := make(map[string]bool, 512)
	seenKey := make(map[string]bool, 512)
	emit := func(s resumetui.Session) bool {
		if s.FullPath == "" {
			return true
		}
		key := ""
		if s.Harness != "" && s.ID != "" {
			key = s.Harness + "\x00" + s.ID
		}
		seenMu.Lock()
		if seenPath[s.FullPath] || (key != "" && seenKey[key]) {
			seenMu.Unlock()
			return true
		}
		seenPath[s.FullPath] = true
		if key != "" {
			seenKey[key] = true
		}
		seenMu.Unlock()
		select {
		case out <- s:
			return true
		case <-ctx.Done():
			return false
		}
	}

	want := func(h string) bool {
		return opts.Harness == "" || opts.Harness == h
	}

	var wg sync.WaitGroup
	launch := func(fn func()) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			fn()
		}()
	}

	if want("antigravity") {
		launch(func() { b.discoverAntigravity(ctx, cutoff, opts.IncludeSubagents, emit) })
	}
	if want("claude") || want("gemini") {
		launch(func() { b.discoverClaudeGemini(ctx, cutoff, opts.Harness, opts.IncludeSubagents, emit) })
	}
	if want("codex") {
		launch(func() { b.discoverCodex(ctx, cutoff, opts.IncludeSubagents, emit) })
	}
	if want("pi") {
		launch(func() { b.discoverPi(ctx, cutoff, emit) })
	}
	if want("opencode") {
		launch(func() { b.discoverOpenCode(ctx, cutoff, opts.IncludeSubagents, emit) })
	}
	if want("nac") {
		launch(func() { b.discoverNAC(ctx, cutoff, emit) })
	}

	wg.Wait()
	return ctx.Err()
}

func (b *tuiBackend) discoverAntigravity(ctx context.Context, cutoff time.Time, includeSubagents bool, emit func(resumetui.Session) bool) {
	for _, brain := range antigravityBrains() {
		if ctx.Err() != nil {
			return
		}
		root := filepath.Dir(brain)
		db, err := antigravityIndexDB(root)
		if err == nil {
			rows, qerr := db.QueryContext(ctx, `
				SELECT conversation_id,
				       COALESCE(title, ''),
				       COALESCE(workspace_uris, ''),
				       COALESCE(parent_conversation_id, ''),
				       COALESCE(nesting_depth, 0),
				       unixepoch(last_modified_time)
				FROM conversation_summaries
				WHERE unixepoch(last_modified_time) >= ?1
				ORDER BY last_modified_time DESC
			`, cutoff.Unix())
			if qerr == nil {
				for rows.Next() {
					if ctx.Err() != nil {
						rows.Close()
						return
					}
					var id, title, ws, parentID string
					var depth int
					var mod int64
					if rows.Scan(&id, &title, &ws, &parentID, &depth, &mod) != nil {
						continue
					}
					if len(id) != 36 || uuid.Validate(id) != nil {
						continue
					}
					isSub := parentID != "" || depth > 0
					if isSub && !includeSubagents {
						continue
					}
					fullPath := filepath.Join(brain, id)
					proj := preferredProjectPath(antigravityWorkspaceDir(root, ws))
					parent := ""
					if parentID != "" {
						parent = "ag-" + parentID
					}
					s := resumetui.Session{
						ID:          "ag-" + id,
						FullPath:    fullPath,
						Harness:     "antigravity",
						Title:       title,
						ProjectPath: proj,
						Modified:    time.Unix(mod, 0),
						IsSubagent:  isSub,
						ParentID:    parent,
					}
					s.ResumeCommand, s.ForkCommand = b.RenderCommand(s)
					if !emit(s) {
						rows.Close()
						return
					}
				}
				rows.Close()
				continue
			}
		}

		// Fallback if SQLite index is absent.
		for _, path := range antigravityRecentFiles(brain, cutoff) {
			if ctx.Err() != nil {
				return
			}
			cid := antigravityConversationIDFromPath(path)
			if cid == "" {
				continue
			}
			sessionDir := filepath.Join(brain, cid)
			info, err := os.Stat(path)
			if err != nil {
				continue
			}
			isSub := antigravityIsSubagent(sessionDir, cid)
			if isSub && !includeSubagents {
				continue
			}
			s := resumetui.Session{
				ID:         "ag-" + cid,
				FullPath:   sessionDir,
				Harness:    "antigravity",
				Modified:   info.ModTime(),
				SizeBytes:  info.Size(),
				IsSubagent: isSub,
			}
			s.ResumeCommand, s.ForkCommand = b.RenderCommand(s)
			if !emit(s) {
				return
			}
		}
	}
}

func (b *tuiBackend) discoverClaudeGemini(ctx context.Context, cutoff time.Time, harness string, includeSubagents bool, emit func(resumetui.Session) bool) {
	// Load sessions-index.json metadata once for instant prompts/branches.
	idxByPath := make(map[string]cc.IndexEntry)
	if files, err := cc.FindIndexFiles(); err == nil {
		for _, f := range files {
			if ctx.Err() != nil {
				return
			}
			idx, err := cc.ReadIndex(f)
			if err != nil {
				continue
			}
			for _, e := range idx.Entries {
				if e.FullPath != "" {
					idxByPath[e.FullPath] = e
				}
			}
		}
	}

	var roots []searchRoot
	if harness == "" || harness == "claude" {
		if ch, err := ccpaths.ClaudeHome(); err == nil {
			if d := filepath.Join(ch, "projects"); dirExists(d) {
				roots = append(roots, searchRoot{dir: d, kind: "claude"})
			}
		}
	}
	if harness == "" || harness == "gemini" {
		if gh, _ := ccpaths.GeminiHome(); gh != "" {
			if d := filepath.Join(gh, "projects"); dirExists(d) {
				roots = append(roots, searchRoot{dir: d, kind: "gemini"})
			}
			if d := filepath.Join(gh, "tmp"); dirExists(d) {
				roots = append(roots, searchRoot{dir: d, kind: "gemini-cli"})
			}
		}
	}

	opts := queryOpts{subagents: includeSubagents}
	minutes := sinceMinutes(time.Since(cutoff))
	for _, root := range roots {
		if ctx.Err() != nil {
			return
		}
		files, err := recentFilesWithOpts(root, minutes, opts)
		if err != nil {
			continue
		}
		for _, p := range files {
			if ctx.Err() != nil {
				return
			}
			if !isResumeSessionPath(p, root.kind) {
				continue
			}
			info, err := os.Stat(p)
			if err != nil || info.ModTime().Before(cutoff) {
				continue
			}

			var s resumetui.Session
			switch root.kind {
			case "claude", "gemini":
				rel, err := filepath.Rel(root.dir, p)
				if err != nil {
					continue
				}
				parts := strings.Split(rel, string(filepath.Separator))
				child := root.kind == "claude" && len(parts) == 4 && parts[2] == "subagents" && strings.HasPrefix(filepath.Base(p), "agent-")
				if len(parts) != 2 && !(includeSubagents && child) {
					continue
				}
				sid := sessionIDFromPath(p, root.kind)
				if !validSessionIDWithOpts(sid, opts) {
					continue
				}
				proj := preferredProjectPath(decodePath(parts[0]))
				s = resumetui.Session{
					ID:          sid,
					FullPath:    p,
					Harness:     root.kind,
					ProjectPath: proj,
					Modified:    info.ModTime(),
					SizeBytes:   info.Size(),
					IsSubagent:  child || strings.HasPrefix(sid, "agent-"),
				}
				if child {
					s.ParentID = parts[1]
				}
				if ie, ok := idxByPath[p]; ok {
					s.FirstPrompt = cleanPromptTitle(ie.FirstPrompt)
					s.Summary = ie.Summary
					s.GitBranch = ie.GitBranch
					s.MessageCount = ie.MessageCount
					if ie.IsSidechain {
						s.IsSubagent = true
					}
					if ie.ProjectPath != "" && dirExists(ie.ProjectPath) {
						s.ProjectPath = preferredProjectPath(ie.ProjectPath)
					}
				}
				if s.IsSubagent && !includeSubagents {
					continue
				}
			case "gemini-cli":
				s = resumetui.Session{
					ID:        strings.TrimSuffix(filepath.Base(p), ".json"),
					FullPath:  p,
					Harness:   "gemini",
					Modified:  info.ModTime(),
					SizeBytes: info.Size(),
				}
			}
			s.ResumeCommand, s.ForkCommand = b.RenderCommand(s)
			if !emit(s) {
				return
			}
		}
	}
}

func (b *tuiBackend) discoverCodex(ctx context.Context, cutoff time.Time, includeSubagents bool, emit func(resumetui.Session) bool) {
	xh, _ := ccpaths.CodexHome()
	if xh == "" {
		return
	}
	dir := filepath.Join(xh, "sessions")
	if !dirExists(dir) {
		return
	}
	root := searchRoot{dir: dir, kind: "codex"}
	files, err := recentFilesWithOpts(root, sinceMinutes(time.Since(cutoff)), queryOpts{subagents: includeSubagents})
	if err != nil {
		return
	}
	var wg sync.WaitGroup
	sem := make(chan struct{}, runtime.GOMAXPROCS(0))
	for _, p := range files {
		if ctx.Err() != nil {
			break
		}
		if !isResumeSessionPath(p, "codex") {
			continue
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(path string) {
			defer wg.Done()
			defer func() { <-sem }()
			if ctx.Err() != nil {
				return
			}
			info, err := os.Stat(path)
			if err != nil || info.ModTime().Before(cutoff) {
				return
			}
			h, ok := codexSessionHeader(path)
			if !ok || h.id == "" || (h.subagent && !includeSubagents) {
				return
			}
			s := resumetui.Session{
				ID:          h.id,
				FullPath:    path,
				Harness:     "codex",
				ProjectPath: preferredProjectPath(h.cwd),
				Modified:    info.ModTime(),
				SizeBytes:   info.Size(),
				IsSubagent:  h.subagent,
			}
			s.ResumeCommand, s.ForkCommand = b.RenderCommand(s)
			emit(s)
		}(p)
	}
	wg.Wait()
}

func (b *tuiBackend) discoverPi(ctx context.Context, cutoff time.Time, emit func(resumetui.Session) bool) {
	rootDir, err := ccpaths.SessionsRoot("pi")
	if err != nil || !dirExists(rootDir) {
		return
	}
	root := searchRoot{dir: rootDir, kind: "pi"}
	files, err := recentFilesWithOpts(root, sinceMinutes(time.Since(cutoff)), queryOpts{})
	if err != nil {
		return
	}
	for _, p := range files {
		if ctx.Err() != nil {
			return
		}
		if !isResumeSessionPath(p, "pi") {
			continue
		}
		info, err := os.Stat(p)
		if err != nil || info.ModTime().Before(cutoff) {
			continue
		}
		id, cwd, ok := piSessionHeader(p)
		if !ok || id == "" {
			continue
		}
		s := resumetui.Session{
			ID:          id,
			FullPath:    p,
			Harness:     "pi",
			ProjectPath: preferredProjectPath(cwd),
			Modified:    info.ModTime(),
			SizeBytes:   info.Size(),
		}
		s.ResumeCommand, s.ForkCommand = b.RenderCommand(s)
		if !emit(s) {
			return
		}
	}
}

func (b *tuiBackend) discoverOpenCode(ctx context.Context, cutoff time.Time, includeSubagents bool, emit func(resumetui.Session) bool) {
	home, err := ccpaths.OpenCodeHome()
	if err != nil || home == "" {
		return
	}
	sessions, err := opencoderead.Discover(ctx, home, cutoff)
	if err != nil {
		return
	}
	for _, oc := range sessions {
		if ctx.Err() != nil {
			return
		}
		isSub := oc.ParentID != ""
		if isSub && !includeSubagents {
			continue
		}
		mod := time.UnixMilli(oc.Time.Updated)
		if mod.Before(cutoff) {
			continue
		}
		s := resumetui.Session{
			ID:          oc.ID,
			FullPath:    oc.SourcePath,
			Harness:     "opencode",
			Title:       oc.Title,
			ProjectPath: preferredProjectPath(oc.Directory),
			Modified:    mod,
			IsSubagent:  isSub,
			ParentID:    oc.ParentID,
		}
		s.ResumeCommand, s.ForkCommand = b.RenderCommand(s)
		if !emit(s) {
			return
		}
	}
}

func (b *tuiBackend) discoverNAC(ctx context.Context, cutoff time.Time, emit func(resumetui.Session) bool) {
	var stores []string
	if store := os.Getenv("CC_NAC_STORE"); store != "" {
		if abs, err := filepath.Abs(store); err == nil {
			stores = append(stores, abs)
		}
	} else {
		if home, err := ccpaths.NACHome(); err == nil && home != "" {
			stores = append(stores, filepath.Join(home, "store.db"))
		}
		if cwd, err := os.Getwd(); err == nil {
			local := filepath.Join(cwd, ".nac", "store.db")
			if len(stores) == 0 || local != stores[0] {
				stores = append(stores, local)
			}
		}
	}
	for _, store := range stores {
		if ctx.Err() != nil {
			return
		}
		if _, err := os.Stat(store); err != nil {
			continue
		}
		sessions, err := nacread.List(ctx, store)
		if err != nil {
			continue
		}
		for _, ns := range sessions {
			if ctx.Err() != nil {
				return
			}
			mod := nacread.Time(ns.Updated)
			if mod.Before(cutoff) {
				continue
			}
			s := resumetui.Session{
				ID:          ns.ID,
				FullPath:    nacread.Path(store, ns.ID),
				Harness:     "nac",
				ProjectPath: preferredProjectPath(ns.CWD),
				Modified:    mod,
			}
			s.ResumeCommand, s.ForkCommand = b.RenderCommand(s)
			if !emit(s) {
				return
			}
		}
	}
}

// Enrich performs Tier-1 enrichment on a single session. Large cold JSONL files
// (>5 MB) use a bounded Head+Tail peek rather than a full transcript parse.
func (b *tuiBackend) Enrich(ctx context.Context, s resumetui.Session) (resumetui.Session, error) {
	if ctx.Err() != nil {
		return s, ctx.Err()
	}

	rawPath := rawSessionPath(s.FullPath)
	if s.SizeBytes == 0 && !hasSplitTranscript(s.FullPath) {
		if info, err := os.Stat(rawPath); err == nil && info.Mode().IsRegular() {
			s.SizeBytes = info.Size()
		}
	}

	if strings.HasSuffix(rawPath, ".jsonl") && !hasSplitTranscript(s.FullPath) && s.SizeBytes > largeJSONLThreshold {
		peek := peekJSONLHeadTail(rawPath)
		if s.Title == "" && peek.customTitle != "" {
			s.Title = peek.customTitle
		}
		if s.FirstPrompt == "" && peek.firstPrompt != "" {
			s.FirstPrompt = cleanPromptTitle(peek.firstPrompt)
		}
		if s.GitBranch == "" && peek.gitBranch != "" {
			s.GitBranch = peek.gitBranch
		}
		if s.ProjectPath == "" && peek.cwd != "" && !isAgentStoragePath(peek.cwd) {
			s.ProjectPath = preferredProjectPath(peek.cwd)
		}
		if peek.isSidechain {
			s.IsSubagent = true
		}
		if !peek.lastTime.IsZero() && peek.lastTime.After(s.Modified) {
			s.Modified = peek.lastTime
		}
	} else {
		if sum, err := cc.SummarizeFileCached(ctx, s.FullPath); err == nil {
			if s.ID == "" && sum.SessionID != "" {
				s.ID = sum.SessionID
			}
			if s.Title == "" && sum.CustomTitle != "" {
				s.Title = sum.CustomTitle
			}
			if s.FirstPrompt == "" && sum.FirstPrompt != "" {
				s.FirstPrompt = cleanPromptTitle(sum.FirstPrompt)
			}
			if s.GitBranch == "" && sum.GitBranch != "" {
				s.GitBranch = sum.GitBranch
			}
			if sum.UserMessages+sum.AsstMessages > 0 {
				s.MessageCount = sum.UserMessages + sum.AsstMessages
			}
			if sum.TotalLines > 0 {
				s.LineCount = sum.TotalLines
			}
			if !sum.LastTime.IsZero() && sum.LastTime.After(s.Modified) {
				s.Modified = sum.LastTime
			}
			if s.ProjectPath == "" || !dirExists(s.ProjectPath) {
				for i := len(sum.DistinctCWDs) - 1; i >= 0; i-- {
					if d := sum.DistinctCWDs[i]; dirExists(d) && !isAgentStoragePath(d) {
						s.ProjectPath = preferredProjectPath(d)
						break
					}
				}
				if (s.ProjectPath == "" || !dirExists(s.ProjectPath)) && sum.CWD != "" && !isAgentStoragePath(sum.CWD) {
					s.ProjectPath = preferredProjectPath(sum.CWD)
				}
			}
		}
	}

	if s.Harness == "antigravity" {
		if isAgentStoragePath(s.ProjectPath) {
			s.ProjectPath = ""
		}
		if s.ProjectPath == "" {
			if ws := antigravityWorkspace(s.FullPath, antigravityConversationID(indexEntryFromSession(s))); ws != "" {
				s.ProjectPath = preferredProjectPath(ws)
			}
		}
		if m, ok := antigravityread.SwarmMembership(antigravityread.SessionDir(s.FullPath)); ok {
			s.SwarmRole = m.Name
			if s.SwarmRole == "" {
				s.SwarmRole = m.Role
			}
			if m.Role != "" && m.Role != "coordinator" {
				s.IsSubagent = true
				if s.ParentID == "" && m.SwarmID != "" {
					s.ParentID = "ag-" + m.SwarmID
				}
			}
		}
	}

	if s.ProjectPath != "" {
		s.TargetMissing = !dirExists(s.ProjectPath)
		if !s.TargetMissing {
			if git, err := ccgit.ResolveGitContext(s.ProjectPath); err == nil {
				s.GitCommonDir = git.GitCommonDir
				if s.GitBranch == "" {
					s.GitBranch = git.Branch
				}
			}
		}
	}

	s.ResumeCommand, s.ForkCommand = b.RenderCommand(s)
	s.Enriched = true
	return s, nil
}

type jsonlPeek struct {
	cwd         string
	gitBranch   string
	firstPrompt string
	customTitle string
	isSidechain bool
	lastTime    time.Time
}

// peekJSONLHeadTail reads only the leading 32 KB and trailing 64 KB of a JSONL
// transcript to extract display metadata in O(1) time and memory.
func peekJSONLHeadTail(path string) jsonlPeek {
	f, err := os.Open(path)
	if err != nil {
		return jsonlPeek{}
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return jsonlPeek{}
	}

	var out jsonlPeek
	size := info.Size()

	// Head peek (first 32 KB)
	headLen := min(size, int64(peekHeadBytes))
	if headLen > 0 {
		buf := make([]byte, headLen)
		n, _ := f.ReadAt(buf, 0)
		for _, line := range bytes.Split(buf[:n], []byte{'\n'}) {
			if len(line) == 0 {
				continue
			}
			parsePeekLine(line, &out, true)
		}
	}

	// Tail peek (last 64 KB)
	tailOffset := max(int64(0), size-int64(peekTailBytes))
	tailLen := size - tailOffset
	if tailLen > 0 {
		buf := make([]byte, tailLen)
		n, _ := f.ReadAt(buf, tailOffset)
		data := buf[:n]
		if tailOffset > 0 {
			if nl := bytes.IndexByte(data, '\n'); nl >= 0 {
				data = data[nl+1:]
			}
		}
		for _, line := range bytes.Split(data, []byte{'\n'}) {
			if len(line) == 0 {
				continue
			}
			parsePeekLine(line, &out, false)
		}
	}
	return out
}

func parsePeekLine(line []byte, out *jsonlPeek, isHead bool) {
	if rawTS, ok := extractTimestamp(line); ok {
		if ts, err := time.Parse(time.RFC3339Nano, string(rawTS)); err == nil && ts.After(out.lastTime) {
			out.lastTime = ts
		}
	}
	var rec struct {
		Type        string          `json:"type"`
		CWD         string          `json:"cwd"`
		GitBranch   string          `json:"gitBranch"`
		IsSidechain *bool           `json:"isSidechain"`
		CustomTitle string          `json:"customTitle"`
		Title       string          `json:"title"`
		Message     json.RawMessage `json:"message"`
	}
	if json.Unmarshal(line, &rec) != nil {
		return
	}
	if rec.CWD != "" && (out.cwd == "" || !isHead) {
		out.cwd = rec.CWD
	}
	if rec.GitBranch != "" && (out.gitBranch == "" || !isHead) {
		out.gitBranch = rec.GitBranch
	}
	if rec.IsSidechain != nil && *rec.IsSidechain {
		out.isSidechain = true
	}
	if rec.Type == "custom-title" && rec.CustomTitle != "" {
		out.customTitle = rec.CustomTitle
	} else if rec.CustomTitle != "" {
		out.customTitle = rec.CustomTitle
	}
	if isHead && out.firstPrompt == "" && rec.Type == "user" && len(rec.Message) > 0 {
		out.firstPrompt = extractUserPromptText(rec.Message)
	}
}

func extractUserPromptText(raw json.RawMessage) string {
	var msg struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(raw, &msg) != nil || len(msg.Content) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(msg.Content, &s) == nil {
		return strings.TrimSpace(s)
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(msg.Content, &blocks) == nil {
		for _, blk := range blocks {
			if blk.Type == "text" && strings.TrimSpace(blk.Text) != "" {
				return strings.TrimSpace(blk.Text)
			}
		}
	}
	return ""
}

// cleanPromptTitle strips Antigravity <USER_REQUEST> and Claude slash-command
// XML wrappers for concise single-line display.
func cleanPromptTitle(s string) string {
	if _, rest, ok := strings.Cut(s, "<USER_REQUEST>"); ok {
		if inner, _, ok := strings.Cut(rest, "</USER_REQUEST>"); ok {
			s = strings.TrimSpace(inner)
		} else {
			s = strings.TrimSpace(rest)
		}
	} else if _, rest, ok := strings.Cut(s, "<command-name>"); ok {
		name, _, _ := strings.Cut(rest, "</command-name>")
		if _, rest, ok := strings.Cut(s, "<command-args>"); ok {
			if args, _, _ := strings.Cut(rest, "</command-args>"); strings.TrimSpace(args) != "" {
				name += " " + strings.TrimSpace(args)
			}
		}
		s = strings.TrimSpace(name)
	}
	return strings.Join(strings.Fields(s), " ")
}

// Preview loads Tier-2 preview content for the requested tab using bounded
// reads so multi-hundred-MB transcripts render instantaneously.
func (b *tuiBackend) Preview(ctx context.Context, s resumetui.Session, tab resumetui.PreviewTab, contentQuery string) (resumetui.PreviewData, error) {
	if ctx.Err() != nil {
		return resumetui.PreviewData{}, ctx.Err()
	}
	resumeCmd, forkCmd := b.RenderCommand(s)
	rawPath := rawSessionPath(s.FullPath)
	pd := resumetui.PreviewData{
		Tab:            tab,
		SessionPath:    s.FullPath,
		ResumeCommand:  resumeCmd,
		ForkCommand:    forkCmd,
		TargetDir:      s.ProjectPath,
		TargetMissing:  s.ProjectPath != "" && !dirExists(s.ProjectPath),
		TranscriptPath: rawPath,
	}

	title := s.Title
	if title == "" {
		title = s.FirstPrompt
	}
	if title == "" {
		title = s.ID
	}
	pd.Header = fmt.Sprintf("%s  (%s · %s)", title, s.Harness, relAge(s.Modified))

	switch tab {
	case resumetui.TabConversation:
		body, err := b.previewConversation(ctx, s, rawPath)
		if err != nil {
			return pd, err
		}
		pd.Body = body
		if contentQuery != "" {
			pd.Sparkline = b.Sparkline(ctx, s, contentQuery)
		}

	case resumetui.TabFiles:
		files := b.previewFiles(ctx, s, rawPath)
		pd.Files = files
		if len(files) == 0 {
			pd.Body = "No written files or artifacts recorded."
		}

	case resumetui.TabContext:
		pd.Body = b.previewContext(ctx, s, rawPath, resumeCmd, forkCmd, pd.TargetMissing)
	}

	return pd, nil
}

func (b *tuiBackend) previewConversation(ctx context.Context, s resumetui.Session, rawPath string) (string, error) {
	var sb strings.Builder
	if s.FirstPrompt != "" {
		sb.WriteString("FIRST PROMPT\n")
		sb.WriteString("> " + s.FirstPrompt + "\n\n")
	}

	var entries []cc.Entry
	var truncated bool
	if strings.HasSuffix(rawPath, ".jsonl") && !hasSplitTranscript(s.FullPath) {
		var err error
		entries, truncated, err = readJSONLTailEntries(ctx, rawPath, previewTailBytes, previewMaxEntries)
		if err != nil {
			return sb.String(), err
		}
	} else {
		all, err := cc.ReadFile(ctx, s.FullPath)
		if err != nil {
			return sb.String(), err
		}
		if len(all) > previewMaxEntries {
			truncated = true
			entries = all[len(all)-previewMaxEntries:]
		} else {
			entries = all
		}
	}

	if truncated {
		sb.WriteString("··· earlier turns omitted ···\n\n")
	}
	if len(entries) == 0 {
		if sb.Len() == 0 {
			return "(no transcript entries)", nil
		}
		return strings.TrimSpace(sb.String()), nil
	}

	rendered := transcript.Render(entries, transcript.Options{
		Width: 72,
		Style: transcript.StyleFor(s.Harness),
	})
	sb.WriteString(rendered)
	return strings.TrimRight(sb.String(), "\n"), nil
}

// readJSONLTailEntries seeks to the last maxBytes of a JSONL file (snapping to
// the next newline boundary) and decodes up to maxEntries trailing entries.
func readJSONLTailEntries(ctx context.Context, path string, maxBytes int64, maxEntries int) ([]cc.Entry, bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, false, err
	}
	size := info.Size()
	if size == 0 {
		return nil, false, nil
	}

	offset := max(int64(0), size-maxBytes)
	truncated := offset > 0
	if offset > 0 {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return nil, false, err
		}
	}
	br := bufio.NewReaderSize(f, 64*1024)
	if offset > 0 {
		// Discard the partial line at the seek boundary.
		_, _ = br.ReadBytes('\n')
	}

	reader := cc.NewReader(ctx, br)
	var entries []cc.Entry
	for reader.Next() {
		if ctx.Err() != nil {
			return nil, truncated, ctx.Err()
		}
		entries = append(entries, reader.Entry())
	}
	if len(entries) > maxEntries {
		truncated = true
		entries = entries[len(entries)-maxEntries:]
	}
	return entries, truncated, nil
}

func (b *tuiBackend) previewFiles(ctx context.Context, s resumetui.Session, rawPath string) []resumetui.FileItem {
	var items []resumetui.FileItem
	seen := make(map[string]bool)
	add := func(kind, path string) {
		path = strings.TrimSpace(path)
		if path == "" || seen[path] {
			return
		}
		seen[path] = true
		label := path
		if s.ProjectPath != "" && strings.HasPrefix(path, s.ProjectPath+string(filepath.Separator)) {
			label = strings.TrimPrefix(path, s.ProjectPath+string(filepath.Separator))
		}
		items = append(items, resumetui.FileItem{Label: label, Path: path, Kind: kind})
	}

	// Antigravity brain directory artifacts (*.md, etc.)
	if s.Harness == "antigravity" {
		dir := antigravityread.SessionDir(s.FullPath)
		if ents, err := os.ReadDir(dir); err == nil {
			for _, e := range ents {
				if e.IsDir() || strings.HasPrefix(e.Name(), ".") {
					continue
				}
				if strings.HasSuffix(e.Name(), ".md") || strings.HasSuffix(e.Name(), ".png") || strings.HasSuffix(e.Name(), ".json") {
					add("artifact", filepath.Join(dir, e.Name()))
				}
			}
		}
	}

	// Written files & frame-link URLs from transcript
	var entries []cc.Entry
	if strings.HasSuffix(rawPath, ".jsonl") && !hasSplitTranscript(s.FullPath) {
		if info, err := os.Stat(rawPath); err == nil && info.Size() > largeJSONLThreshold {
			entries, _, _ = readJSONLTailEntries(ctx, rawPath, filesScanTailBytes, 2000)
		} else {
			entries, _ = cc.ReadFile(ctx, s.FullPath)
		}
	} else {
		entries, _ = cc.ReadFile(ctx, s.FullPath)
	}
	for _, p := range filesWrittenBy(entries) {
		kind := "wrote"
		if strings.HasPrefix(p, "http://") || strings.HasPrefix(p, "https://") {
			kind = "frame-link"
		}
		add(kind, p)
	}
	return items
}

func (b *tuiBackend) previewContext(ctx context.Context, s resumetui.Session, rawPath, resumeCmd, forkCmd string, missing bool) string {
	var sb strings.Builder
	fmt.Fprintf(&sb, "Harness:    %s\n", s.Harness)
	fmt.Fprintf(&sb, "Session ID: %s\n", s.ID)
	if s.Title != "" {
		fmt.Fprintf(&sb, "Title:      %s\n", s.Title)
	}
	if !s.Modified.IsZero() {
		fmt.Fprintf(&sb, "Modified:   %s (%s ago)\n", s.Modified.Local().Format("2006-01-02 15:04:05"), relAge(s.Modified))
	}
	if s.MessageCount > 0 || s.LineCount > 0 {
		fmt.Fprintf(&sb, "Size:       %d msgs · %d lines · %s\n", s.MessageCount, s.LineCount, humanBytes(s.SizeBytes))
	} else if s.SizeBytes > 0 {
		fmt.Fprintf(&sb, "File size:  %s\n", humanBytes(s.SizeBytes))
	}

	cwd := s.ProjectPath
	if cwd == "" {
		cwd = "(unknown)"
	} else if missing {
		cwd = cwd + " [missing]"
	}
	fmt.Fprintf(&sb, "Directory:  %s\n", cwd)
	if s.GitBranch != "" {
		fmt.Fprintf(&sb, "Git branch: %s\n", s.GitBranch)
	}
	if s.GitCommonDir != "" {
		fmt.Fprintf(&sb, "Git repo:   %s\n", filepath.Dir(s.GitCommonDir))
	}

	if s.Harness == "antigravity" {
		if m, ok := antigravityread.SwarmMembership(antigravityread.SessionDir(s.FullPath)); ok {
			fmt.Fprintf(&sb, "Swarm:      %s (role: %s)\n", m.Title, m.Role)
			if len(m.Members) > 0 {
				fmt.Fprintf(&sb, "Roster:     %s\n", strings.Join(m.Members, ", "))
			}
		}
	}

	// Running state
	running := b.Running(ctx, []resumetui.Session{s})
	if ri, ok := running[s.FullPath]; ok && len(ri.PIDs) > 0 {
		pids := make([]string, len(ri.PIDs))
		for i, p := range ri.PIDs {
			pids[i] = fmt.Sprintf("%d", p)
		}
		line := "RUNNING (pid " + strings.Join(pids, ", ") + ")"
		if ri.PaneID != "" {
			line += " · pane " + ri.PaneID
		}
		fmt.Fprintf(&sb, "Process:    %s\n", line)
	}

	fmt.Fprintf(&sb, "\nResume:\n  %s\n", resumeCmd)
	if forkCmd != "" {
		fmt.Fprintf(&sb, "Fork:\n  %s\n", forkCmd)
	} else {
		sb.WriteString("Fork:\n  (unsupported by harness)\n")
	}
	fmt.Fprintf(&sb, "\nTranscript:\n  %s", rawPath)
	return sb.String()
}

func humanBytes(n int64) string {
	switch {
	case n < 1024:
		return fmt.Sprintf("%d B", n)
	case n < 1024*1024:
		return fmt.Sprintf("%.1f KB", float64(n)/1024)
	default:
		return fmt.Sprintf("%.1f MB", float64(n)/(1024*1024))
	}
}

// DeepSearch executes a cancelable content or structured operator search across
// recent transcripts and Antigravity's SQLite FTS5 index.
func (b *tuiBackend) DeepSearch(ctx context.Context, opts resumetui.DeepSearchOpts) ([]resumetui.DeepSearchHit, error) {
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	since := opts.Since
	if since <= 0 {
		since = allHistory
	}
	query := strings.TrimSpace(opts.Query)
	if query == "" {
		switch {
		case opts.Has != "":
			query = opts.Has
		case opts.Wrote != "":
			query = literalToken(opts.Wrote)
		case opts.Cmd != "":
			query = opts.Cmd
		case opts.Result != "":
			query = opts.Result
		}
	}
	if query == "" && opts.Wrote == "" {
		return nil, nil
	}

	roots, err := sessionRootsForHarness(opts.Harness)
	if err != nil {
		return nil, err
	}
	qOpts := queryOpts{subagents: opts.IncludeSubagents}
	minutes := sinceMinutes(since)

	var paths []string
	var pathsMu sync.Mutex
	var wg sync.WaitGroup
	for _, root := range roots {
		wg.Add(1)
		go func(r searchRoot) {
			defer wg.Done()
			if ctx.Err() != nil {
				return
			}
			list, err := recentFilesWithOpts(r, minutes, qOpts)
			if err != nil || len(list) == 0 {
				return
			}
			pathsMu.Lock()
			paths = append(paths, list...)
			pathsMu.Unlock()
		}(root)
	}
	wg.Wait()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}

	hitMap := make(map[string]int)

	// Cancelable batched ripgrep across candidate files.
	if query != "" && len(paths) > 0 {
		counts := rgCountMatchesContext(ctx, query, paths)
		for p, c := range counts {
			if c <= 0 {
				continue
			}
			sessionPath := p
			if isAntigravityResumePath(p) {
				if dir := antigravityread.SessionDir(p); dir != "" {
					sessionPath = dir
				}
			}
			if c > hitMap[sessionPath] {
				hitMap[sessionPath] = c
			}
		}
	}

	// Antigravity SQLite FTS5 index covers conversations without exported JSONL.
	if (opts.Harness == "" || opts.Harness == "antigravity") && query != "" && opts.Has == "" && opts.Cmd == "" && opts.Result == "" && opts.Wrote == "" {
		cutoff := time.Now().Add(-since)
		for _, brain := range antigravityBrains() {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			indexed, err := antigravityIndexMatches(brain, query, cutoff, false)
			if err != nil {
				continue
			}
			for _, e := range indexed {
				if hitMap[e.FullPath] == 0 {
					hitMap[e.FullPath] = 1
				}
			}
		}
	}

	// Apply structured filters (-wrote, -has, -cmd, -result) on matched candidates.
	var hits []resumetui.DeepSearchHit
	for path, count := range hitMap {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if opts.Has != "" {
			if ok, _ := fileContains(path, opts.Has); !ok {
				continue
			}
		}
		if opts.Cmd != "" || opts.Result != "" {
			if ok, _ := fileHasToolMatch(path, opts.Cmd, opts.Result); !ok {
				continue
			}
		}
		if opts.Wrote != "" {
			if !sessionWroteMatch(path, opts.Wrote) {
				continue
			}
		}
		hits = append(hits, resumetui.DeepSearchHit{
			FullPath:    path,
			Occurrences: count,
		})
	}
	sort.Slice(hits, func(i, j int) bool {
		if hits[i].Occurrences != hits[j].Occurrences {
			return hits[i].Occurrences > hits[j].Occurrences
		}
		return hits[i].FullPath < hits[j].FullPath
	})
	return hits, ctx.Err()
}

func rgCountMatchesContext(ctx context.Context, query string, paths []string) map[string]int {
	const batchSize = 200
	var batches [][]string
	for len(paths) > 0 {
		n := min(len(paths), batchSize)
		batches = append(batches, paths[:n])
		paths = paths[n:]
	}
	out := make(map[string]int)
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, runtime.GOMAXPROCS(0))
	for _, batch := range batches {
		if ctx.Err() != nil {
			break
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(b []string) {
			defer wg.Done()
			defer func() { <-sem }()
			if ctx.Err() != nil {
				return
			}
			args := make([]string, 0, 8+len(b))
			args = append(args, "--count-matches", "--with-filename", "-0", "-a", "-F", "-i", "--", query)
			args = append(args, b...)
			raw, err := exec.CommandContext(ctx, "rg", args...).Output()
			if err != nil {
				return
			}
			for _, line := range bytes.Split(raw, []byte{'\n'}) {
				nul := bytes.IndexByte(line, 0)
				if nul < 0 {
					continue
				}
				var c int
				if _, err := fmt.Sscanf(strings.TrimSpace(string(line[nul+1:])), "%d", &c); err == nil && c > 0 {
					mu.Lock()
					out[string(line[:nul])] += c
					mu.Unlock()
				}
			}
		}(batch)
	}
	wg.Wait()
	return out
}

// Sparkline computes a compact 8-bucket occurrence sparkline for a visible row.
func (b *tuiBackend) Sparkline(ctx context.Context, s resumetui.Session, query string) string {
	if ctx.Err() != nil || strings.TrimSpace(query) == "" {
		return ""
	}
	counts, _ := occurrenceBuckets(query, s.FullPath, 8)
	if len(counts) == 0 {
		return ""
	}
	return renderSpark(counts)
}

// Running snapshots the process table once and matches live PIDs plus iTerm2
// pane bindings for sessions.
func (b *tuiBackend) Running(ctx context.Context, sessions []resumetui.Session) map[string]resumetui.RunningInfo {
	if ctx.Err() != nil || len(sessions) == 0 {
		return nil
	}
	procs := scanProcesses()
	if len(procs) == 0 {
		return nil
	}

	paneBySession := loadIt2PaneBySession()
	out := make(map[string]resumetui.RunningInfo)
	for _, s := range sessions {
		bin, args := resumeInvocation(indexEntryFromSession(s))
		pids := runningPIDs(procs, bin, resumeToken(args))
		if len(pids) == 0 {
			continue
		}
		out[s.FullPath] = resumetui.RunningInfo{
			PIDs:   pids,
			PaneID: paneBySession[s.ID],
		}
	}
	return out
}

func loadIt2PaneBySession() map[string]string {
	root, ok := it2bind.DefaultRoot()
	if !ok {
		return nil
	}
	intervals, err := it2bind.Load(root)
	if err != nil || len(intervals) == 0 {
		return nil
	}
	latest := make(map[string]it2bind.Interval, len(intervals))
	for _, iv := range intervals {
		if iv.SessionID == "" || iv.It2SID == "" {
			continue
		}
		prev, exists := latest[iv.SessionID]
		if !exists || iv.Start > prev.Start {
			latest[iv.SessionID] = iv
		}
	}
	out := make(map[string]string, len(latest))
	for sid, iv := range latest {
		out[sid] = iv.It2SID
	}
	return out
}

// NormalizeQuery rewrites claude.ai URLs, it2 log lines, collab-msg headers,
// and iTerm2 pane IDs into bare identifiers without writing to stderr.
func (b *tuiBackend) NormalizeQuery(raw string) resumetui.NormalizedQuery {
	q := strings.TrimSpace(raw)
	if q == "" {
		return resumetui.NormalizedQuery{}
	}
	side := b.sidSide
	if side == "" {
		side = "src"
	}
	norm := normalizeClaudeURL(q)
	norm = extractIt2SID(norm, side)
	if root, ok := it2bind.DefaultRoot(); ok {
		norm = resolveIt2SIDInStore(norm, root, io.Discard)
	}
	return resumetui.NormalizedQuery{
		Query:          norm,
		IsIDResolution: norm != q,
	}
}

// CopyToClipboard copies text to the system clipboard.
func (b *tuiBackend) CopyToClipboard(text string) error {
	var cmd *exec.Cmd
	if _, err := exec.LookPath("pbcopy"); err == nil {
		cmd = exec.Command("pbcopy")
	} else if _, err := exec.LookPath("wl-copy"); err == nil {
		cmd = exec.Command("wl-copy")
	} else if _, err := exec.LookPath("xclip"); err == nil {
		cmd = exec.Command("xclip", "-selection", "clipboard")
	} else {
		return fmt.Errorf("no clipboard tool found (pbcopy/wl-copy/xclip)")
	}
	cmd.Stdin = strings.NewReader(text)
	return cmd.Run()
}

// RenderCommand returns the exact shell resume and fork commands for s.
func (b *tuiBackend) RenderCommand(s resumetui.Session) (resumeCmd, forkCmd string) {
	entry := indexEntryFromSession(s)
	target := s.ProjectPath
	if isAgentStoragePath(target) {
		target = ""
	}
	bin, args := resumeInvocation(entry)
	resumeCmd = renderResumeCommand(target, bin, args)
	if fbin, fargs, ok := forkInvocation(entry); ok {
		forkCmd = renderResumeCommand(target, fbin, fargs)
	}
	return resumeCmd, forkCmd
}
