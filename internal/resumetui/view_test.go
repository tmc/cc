package resumetui

import (
	"strings"
	"testing"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

func TestViewResponsiveBreakpointsAndNoColor(t *testing.T) {
	now := time.Now()
	fb := &fakeBackend{
		sessions: []Session{
			{ID: "cc-1", FullPath: "/p/cc1", Harness: "claude", Title: "OAuth PKCE", ProjectPath: "/repo/cc", GitBranch: "main", Modified: now.Add(-12 * time.Minute), MessageCount: 42, LineCount: 1200},
			{ID: "ag-1", FullPath: "/p/ag1", Harness: "antigravity", Summary: "Swarm UX", ProjectPath: "/repo/cc", GitBranch: "main", Modified: now.Add(-18 * time.Minute)},
		},
		running: map[string]RunningInfo{
			"/p/cc1": {PIDs: []int{41203}},
		},
	}

	m := seedModel(t, fb, Config{CurrentDir: "/repo/cc", NoColor: true})

	// Wide (120x40): side-by-side split contains '┬' and '┴', zero ANSI escapes under NoColor.
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 40})
	wide := m.View()
	if !strings.Contains(wide, "┬") || !strings.Contains(wide, "┴") {
		t.Errorf("wide layout missing side-by-side split borders:\n%s", wide)
	}
	if !strings.Contains(wide, "[1] Conversation") || !strings.Contains(wide, "●") {
		t.Errorf("wide layout missing preview tab or running indicator")
	}
	if strings.Contains(wide, "\x1b[") {
		t.Errorf("NoColor view must not emit ANSI escape codes")
	}

	// Tall-Narrow (85x36): stacked split (no '┬'), both Sessions and preview tabs visible.
	m.Update(tea.WindowSizeMsg{Width: 85, Height: 36})
	stacked := m.View()
	if strings.Contains(stacked, "┬") {
		t.Errorf("tall-narrow layout should stack vertically, not side-by-side")
	}
	if !strings.Contains(stacked, "Sessions") || !strings.Contains(stacked, "[1] Conversation") {
		t.Errorf("tall-narrow layout should show both list and preview")
	}

	// Compact (80x24): list only by default, Space toggles preview on.
	m.Update(tea.WindowSizeMsg{Width: 80, Height: 24})
	compactList := m.View()
	if strings.Contains(compactList, "[1] Conversation") {
		t.Errorf("compact layout should hide preview by default")
	}
	m.Update(keyRune(' '))
	compactPrev := m.View()
	if !strings.Contains(compactPrev, "[1] Conversation") {
		t.Errorf("compact layout should show preview after Space")
	}
}

func TestViewHelpOverlay(t *testing.T) {
	fb := &fakeBackend{}
	m := seedModel(t, fb, Config{NoColor: true})
	m.Update(tea.WindowSizeMsg{Width: 100, Height: 30})
	m.showHelp = true
	out := m.View()
	if !strings.Contains(out, "ccresume -i help") || !strings.Contains(out, "wrote:") {
		t.Errorf("help overlay missing expected content:\n%s", out)
	}
}
