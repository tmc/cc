package resumetui

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

type fakeBackend struct {
	mu           sync.Mutex
	sessions     []Session
	running      map[string]RunningInfo
	previews     map[PreviewTab]PreviewData
	deepHits     []DeepSearchHit
	copied       []string
	discoverCall int
	deepCalls    int
}

func (f *fakeBackend) Discover(ctx context.Context, opts DiscoverOpts, out chan<- Session) error {
	f.mu.Lock()
	f.discoverCall++
	list := make([]Session, len(f.sessions))
	copy(list, f.sessions)
	f.mu.Unlock()
	for _, s := range list {
		if opts.Since > 0 && !s.Modified.IsZero() && time.Since(s.Modified) > opts.Since {
			continue
		}
		select {
		case out <- s:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

func (f *fakeBackend) Enrich(ctx context.Context, s Session) (Session, error) {
	s.Enriched = true
	if s.ResumeCommand == "" {
		s.ResumeCommand, s.ForkCommand = f.RenderCommand(s)
	}
	return s, nil
}

func (f *fakeBackend) Preview(ctx context.Context, s Session, tab PreviewTab, contentQuery string) (PreviewData, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if d, ok := f.previews[tab]; ok {
		d.SessionPath = s.FullPath
		d.Tab = tab
		return d, nil
	}
	rc, fc := f.RenderCommand(s)
	return PreviewData{
		Tab:            tab,
		SessionPath:    s.FullPath,
		Body:           "preview:" + s.ID + ":" + tab.String(),
		ResumeCommand:  rc,
		ForkCommand:    fc,
		TargetDir:      s.ProjectPath,
		TargetMissing:  s.TargetMissing,
		TranscriptPath: s.FullPath,
	}, nil
}

func (f *fakeBackend) DeepSearch(ctx context.Context, opts DeepSearchOpts) ([]DeepSearchHit, error) {
	f.mu.Lock()
	f.deepCalls++
	hits := make([]DeepSearchHit, len(f.deepHits))
	copy(hits, f.deepHits)
	f.mu.Unlock()
	return hits, nil
}

func (f *fakeBackend) Sparkline(ctx context.Context, s Session, query string) string {
	return "▁▂▅█"
}

func (f *fakeBackend) Running(ctx context.Context, sessions []Session) map[string]RunningInfo {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make(map[string]RunningInfo, len(f.running))
	for k, v := range f.running {
		out[k] = v
	}
	return out
}

func (f *fakeBackend) NormalizeQuery(raw string) NormalizedQuery {
	return NormalizedQuery{Query: raw}
}

func (f *fakeBackend) CopyToClipboard(text string) error {
	f.mu.Lock()
	f.copied = append(f.copied, text)
	f.mu.Unlock()
	return nil
}

func (f *fakeBackend) RenderCommand(s Session) (string, string) {
	switch s.Harness {
	case "claude":
		return "cd " + s.ProjectPath + "; claude -r " + s.ID, "cd " + s.ProjectPath + "; claude -r " + s.ID + " --fork-session"
	case "codex":
		return "cd " + s.ProjectPath + "; codex resume " + s.ID, "cd " + s.ProjectPath + "; codex fork " + s.ID
	case "pi":
		return "cd " + s.ProjectPath + "; pi --session " + s.FullPath, "cd " + s.ProjectPath + "; pi --fork " + s.FullPath
	case "opencode":
		return "cd " + s.ProjectPath + "; opencode --session " + s.ID, "cd " + s.ProjectPath + "; opencode run -s " + s.ID + " --fork"
	case "antigravity":
		return "cd " + s.ProjectPath + " && agy --conversation " + s.ID, ""
	default:
		return "cd " + s.ProjectPath + "; " + s.Harness + " -r " + s.ID, ""
	}
}

func keyRune(r rune) tea.KeyMsg {
	return tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune{r}}
}

func keyType(t tea.KeyType) tea.KeyMsg {
	return tea.KeyMsg{Type: t}
}

func seedModel(t *testing.T, fb *fakeBackend, cfg Config) *Model {
	t.Helper()
	m := NewModel(context.Background(), fb, cfg)
	t.Cleanup(m.Close)
	m.Update(discoveryBatchMsg{gen: m.discoverGen, sessions: fb.sessions})
	m.Update(discoveryDoneMsg{gen: m.discoverGen})
	if len(fb.running) > 0 {
		m.Update(runningLoadedMsg{running: fb.running})
	}
	return m
}

func TestModelActionsAndCapabilityDegradation(t *testing.T) {
	now := time.Now()
	fb := &fakeBackend{
		sessions: []Session{
			{ID: "cc-1", FullPath: "/p/cc1", Harness: "claude", Summary: "Claude task", ProjectPath: "/repo/cc", Modified: now.Add(-2 * time.Minute)},
			{ID: "ag-1", FullPath: "/p/ag1", Harness: "antigravity", Summary: "Agy task", ProjectPath: "/repo/cc", Modified: now.Add(-5 * time.Minute)},
			{ID: "pi-1", FullPath: "/p/pi1", Harness: "pi", Summary: "Pi task", ProjectPath: "/repo/cc", Modified: now.Add(-10 * time.Minute)},
		},
	}

	// Fork supported on Claude.
	m := seedModel(t, fb, Config{CurrentDir: "/repo/cc", NoColor: true})
	m.Update(keyType(tea.KeyCtrlF))
	if !m.done || m.Action().Kind != ActionFork || m.Action().Session.ID != "cc-1" {
		t.Fatalf("Ctrl-F on claude = %+v (done=%v), want ActionFork cc-1", m.Action(), m.done)
	}

	// Fork unsupported on Antigravity -> toast, does NOT exit.
	m = seedModel(t, fb, Config{CurrentDir: "/repo/cc", NoColor: true})
	m.Update(keyType(tea.KeyDown)) // select ag-1
	m.Update(keyType(tea.KeyCtrlF))
	if m.done {
		t.Fatalf("Ctrl-F on antigravity should not exit")
	}
	if m.toastText == "" {
		t.Fatalf("expected degradation toast for antigravity fork")
	}

	// Fork supported on Pi.
	m.Update(keyType(tea.KeyDown)) // select pi-1
	m.Update(keyType(tea.KeyCtrlF))
	if !m.done || m.Action().Kind != ActionFork || m.Action().Session.ID != "pi-1" {
		t.Fatalf("Ctrl-F on pi = %+v, want ActionFork pi-1", m.Action())
	}

	// Copy (Ctrl-Y) copies command and shows toast without exiting.
	m = seedModel(t, fb, Config{CurrentDir: "/repo/cc", NoColor: true})
	m.Update(keyType(tea.KeyCtrlY))
	if m.done || len(fb.copied) != 1 {
		t.Fatalf("Ctrl-Y done=%v copied=%v, want done=false len=1", m.done, fb.copied)
	}

	// Print (Ctrl-P) exits with ActionPrint.
	m.Update(keyType(tea.KeyCtrlP))
	if !m.done || m.Action().Kind != ActionPrint {
		t.Fatalf("Ctrl-P action = %+v, want ActionPrint", m.Action())
	}

	// Split when CanSplit=false shows toast and does not exit.
	m = seedModel(t, fb, Config{CurrentDir: "/repo/cc", CanSplit: false, NoColor: true})
	m.Update(keyType(tea.KeyCtrlT))
	if m.done || m.toastText == "" {
		t.Fatalf("Ctrl-T with CanSplit=false should toast without exiting")
	}

	// Split when CanSplit=true exits with ActionSplit.
	m = seedModel(t, fb, Config{CurrentDir: "/repo/cc", CanSplit: true, SplitKind: "iterm2", NoColor: true})
	m.Update(keyType(tea.KeyCtrlT))
	if !m.done || m.Action().Kind != ActionSplit {
		t.Fatalf("Ctrl-T with CanSplit=true action = %+v, want ActionSplit", m.Action())
	}
}

func TestModelRunningGuardAndMissingDirGuard(t *testing.T) {
	now := time.Now()
	fb := &fakeBackend{
		sessions: []Session{
			{ID: "cc-run", FullPath: "/p/run", Harness: "claude", Summary: "Live session", ProjectPath: "/repo/cc", Modified: now.Add(-1 * time.Minute)},
			{ID: "cc-miss", FullPath: "/p/miss", Harness: "claude", Summary: "Gone dir", ProjectPath: "/deleted/dir", TargetMissing: true, Modified: now.Add(-5 * time.Minute)},
		},
		running: map[string]RunningInfo{
			"/p/run": {PIDs: []int{41203}, PaneID: "A5B2B529"},
		},
	}

	// Running guard -> 'j' jumps to pane.
	m := seedModel(t, fb, Config{CurrentDir: "/repo/cc", NoColor: true})
	m.Update(keyType(tea.KeyEnter))
	if m.prompt != promptRunningGuard || m.done {
		t.Fatalf("expected promptRunningGuard, got prompt=%v done=%v", m.prompt, m.done)
	}
	m.Update(keyRune('j'))
	if !m.done || m.Action().Kind != ActionJumpPane || m.Action().PaneID != "A5B2B529" {
		t.Fatalf("running guard 'j' = %+v, want ActionJumpPane A5B2B529", m.Action())
	}

	// Running guard -> 'r' resumes anyway.
	m = seedModel(t, fb, Config{CurrentDir: "/repo/cc", NoColor: true})
	m.Update(keyType(tea.KeyEnter))
	m.Update(keyRune('r'))
	if !m.done || m.Action().Kind != ActionResume {
		t.Fatalf("running guard 'r' = %+v, want ActionResume", m.Action())
	}

	// Missing directory guard -> 'y' resumes in "."
	m = seedModel(t, fb, Config{NoColor: true})
	m.allRepos = true
	m.rebuildRows()
	m.Update(keyType(tea.KeyDown)) // select cc-miss
	m.Update(keyType(tea.KeyEnter))
	if m.prompt != promptMissingDir || m.done {
		t.Fatalf("expected promptMissingDir, got prompt=%v done=%v", m.prompt, m.done)
	}
	m.Update(keyRune('y'))
	if !m.done || m.Action().Kind != ActionResume || !m.Action().UseCurrentDir || m.Action().TargetDir != "." {
		t.Fatalf("missing dir 'y' = %+v, want ActionResume UseCurrentDir=true", m.Action())
	}
}

func TestModelNavModeAndNoMutatingV1Keys(t *testing.T) {
	now := time.Now()
	fb := &fakeBackend{
		sessions: []Session{
			{ID: "s1", FullPath: "/p/s1", Harness: "claude", Summary: "One", ProjectPath: "/repo/cc", Modified: now.Add(-1 * time.Minute)},
			{ID: "s2", FullPath: "/p/s2", Harness: "claude", Summary: "Two", ProjectPath: "/repo/cc", Modified: now.Add(-2 * time.Minute)},
		},
	}
	m := seedModel(t, fb, Config{CurrentDir: "/repo/cc", NoColor: true})
	if m.mode != modeSearch {
		t.Fatalf("initial mode = %v, want modeSearch", m.mode)
	}

	// Esc switches to Nav mode.
	m.Update(keyType(tea.KeyEsc))
	if m.mode != modeNav {
		t.Fatalf("mode after Esc = %v, want modeNav", m.mode)
	}

	// 'j' moves down, 'k' moves up.
	m.Update(keyRune('j'))
	if m.cursor != 1 {
		t.Fatalf("cursor after j = %d, want 1", m.cursor)
	}
	m.Update(keyRune('k'))
	if m.cursor != 0 {
		t.Fatalf("cursor after k = %d, want 0", m.cursor)
	}

	// 'r' (rename) and 'd' (delete) are intentionally NOT wired in v1.
	m.Update(keyRune('r'))
	m.Update(keyRune('d'))
	if m.done || m.prompt != promptNone {
		t.Fatalf("v1 must not trigger rename/delete; done=%v prompt=%v", m.done, m.prompt)
	}

	// '?' toggles help overlay, Esc closes it.
	m.Update(keyRune('?'))
	if !m.showHelp {
		t.Fatalf("expected showHelp=true")
	}
	m.Update(keyType(tea.KeyEsc))
	if m.showHelp {
		t.Fatalf("expected showHelp=false after Esc")
	}

	// 'q' quits cleanly with ActionNone.
	m.Update(keyRune('q'))
	if !m.done || m.Action().Kind != ActionNone {
		t.Fatalf("q action = %+v (done=%v), want ActionNone", m.Action(), m.done)
	}
}

func TestModelStreamingBatchIngestion(t *testing.T) {
	now := time.Now()
	var many []Session
	for i := 0; i < 120; i++ {
		many = append(many, Session{
			ID:          fmt.Sprintf("s-%03d", i),
			FullPath:    "/p/" + time.Duration(i).String(),
			Harness:     "claude",
			Summary:     "Session",
			ProjectPath: "/repo/cc",
			Modified:    now.Add(-time.Duration(i) * time.Minute),
		})
	}
	fb := &fakeBackend{sessions: many}
	m := NewModel(context.Background(), fb, Config{CurrentDir: "/repo/cc", NoColor: true})
	defer m.Close()

	cmd := m.startDiscovery()
	if cmd == nil {
		t.Fatal("startDiscovery returned nil cmd")
	}
	batches := 0
	for {
		msg := cmd()
		_, next := m.Update(msg)
		if _, ok := msg.(discoveryBatchMsg); ok {
			batches++
			// Pull next batch directly from channel via waitDiscoveryBatch.
			cmd = m.waitDiscoveryBatch(m.discoverGen, m.discoverCh)
			continue
		}
		if _, ok := msg.(discoveryDoneMsg); ok {
			_ = next
			break
		}
		break
	}
	if batches < 2 {
		t.Errorf("expected multiple streaming batches for 120 sessions, got %d", batches)
	}
	if len(m.sessions) != 120 {
		t.Errorf("ingested %d sessions, want 120", len(m.sessions))
	}
}

func TestModelDeduplicatesByHarnessAndSessionID(t *testing.T) {
	now := time.Now()
	older := Session{
		ID:          "ag-uuid-1234",
		FullPath:    "/home/.gemini/antigravity/brain/uuid-1234",
		Harness:     "antigravity",
		Title:       "Old title",
		ProjectPath: "/repo/cc",
		Modified:    now.Add(-5 * time.Minute),
	}
	newer := Session{
		ID:          "uuid-1234",
		FullPath:    "/home/.gemini/antigravity-cli/brain/uuid-1234",
		Harness:     "antigravity",
		Title:       "Fresh title",
		ProjectPath: "/repo/cc",
		Modified:    now.Add(-1 * time.Minute),
	}
	fb := &fakeBackend{sessions: []Session{older, newer}}
	m := seedModel(t, fb, Config{CurrentDir: "/repo/cc", NoColor: true})
	if len(m.sessions) != 1 {
		t.Fatalf("got %d sessions, want 1 deduplicated session", len(m.sessions))
	}
	if m.sessions[0].Title != "Fresh title" {
		t.Errorf("kept title %q, want %q", m.sessions[0].Title, "Fresh title")
	}
}

func TestModelFilesNoDuplicateBodyAndImmediateTabSwitch(t *testing.T) {
	now := time.Now()
	fb := &fakeBackend{
		sessions: []Session{
			{ID: "cc-1", FullPath: "/p/cc1", Harness: "claude", Summary: "Task", ProjectPath: "/repo/cc", Modified: now.Add(-time.Minute)},
		},
		previews: map[PreviewTab]PreviewData{
			TabFiles: {
				Tab:   TabFiles,
				Body:  "DUPLICATE_BODY_SHOULD_NOT_SHOW",
				Files: []FileItem{{Label: "main.go", Path: "/repo/cc/main.go", Kind: "wrote"}},
			},
			TabContext: {
				Tab:  TabContext,
				Body: "CONTEXT_BODY_OK",
			},
		},
	}
	m := seedModel(t, fb, Config{CurrentDir: "/repo/cc", NoColor: true})

	// Switch to TabFiles via Tab -> immediate load (returns previewLoadedMsg, not debounce).
	_, cmd := m.Update(keyType(tea.KeyTab))
	if m.previewTab != TabFiles {
		t.Fatalf("previewTab = %v, want TabFiles", m.previewTab)
	}
	if cmd == nil {
		t.Fatal("expected immediate preview cmd on Tab")
	}
	msg := cmd()
	if _, ok := msg.(previewLoadedMsg); !ok {
		t.Fatalf("Tab returned %T, want immediate previewLoadedMsg", msg)
	}
	m.Update(msg)
	joined := strings.Join(m.previewLines, "\n")
	if strings.Contains(joined, "DUPLICATE_BODY_SHOULD_NOT_SHOW") {
		t.Errorf("TabFiles duplicated PreviewData.Body:\n%s", joined)
	}
	if !strings.Contains(joined, "main.go") {
		t.Errorf("TabFiles missing FileItem label:\n%s", joined)
	}

	// Switch to TabContext -> stale TabFiles preview must be cleared immediately before load finishes.
	_, cmd2 := m.Update(keyType(tea.KeyTab))
	if m.previewTab != TabContext {
		t.Fatalf("previewTab = %v, want TabContext", m.previewTab)
	}
	if m.preview != nil {
		t.Errorf("stale preview was not cleared on Tab switch")
	}
	if cmd2 == nil {
		t.Fatal("expected immediate preview cmd for TabContext")
	}
	m.Update(cmd2())
	if !strings.Contains(strings.Join(m.previewLines, "\n"), "CONTEXT_BODY_OK") {
		t.Errorf("TabContext did not load expected body: %v", m.previewLines)
	}
}
