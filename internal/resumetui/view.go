package resumetui

import (
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
)

type layoutBreakpoint int

const (
	layoutWide layoutBreakpoint = iota
	layoutTallNarrow
	layoutCompact
)

func (m *Model) layoutMode() layoutBreakpoint {
	if m.width >= 100 {
		return layoutWide
	}
	if m.height >= 32 {
		return layoutTallNarrow
	}
	return layoutCompact
}

// Chrome heights:
// Top border (1) + query line (1) + chip line (1) + pane header (1) + bottom divider (1) + hint line (1) + bottom border (1) = 7 lines.
const baseChromeLines = 7

func (m *Model) listVisibleHeight() int {
	avail := m.height - baseChromeLines
	if avail < 3 {
		return 3
	}
	switch m.layoutMode() {
	case layoutTallNarrow:
		h := (avail * 55) / 100
		if h < 3 {
			h = 3
		}
		return h
	default:
		return avail
	}
}

func (m *Model) syncViewportSize() {
	avail := m.height - baseChromeLines
	if avail < 3 {
		avail = 3
	}
	switch m.layoutMode() {
	case layoutWide:
		vpH := avail - 3
		if vpH < 3 {
			vpH = 3
		}
		m.previewHeight = vpH
	case layoutTallNarrow:
		listH := m.listVisibleHeight()
		vpH := avail - listH - 4
		if vpH < 3 {
			vpH = 3
		}
		m.previewHeight = vpH
	default:
		vpH := avail - 3
		if vpH < 3 {
			vpH = 3
		}
		m.previewHeight = vpH
	}
}

func (m *Model) splitWidths() (leftW, rightW int) {
	inner := m.width - 3 // left border, middle border, right border
	if inner < 20 {
		inner = 20
	}
	leftW = (inner * 52) / 100
	rightW = inner - leftW
	return leftW, rightW
}

type tuiStyles struct {
	noColor      bool
	border       lipgloss.Style
	dim          lipgloss.Style
	bold         lipgloss.Style
	running      lipgloss.Style
	ageRecent    lipgloss.Style
	sparkline    lipgloss.Style
	activeTab    lipgloss.Style
	selectedRow  lipgloss.Style
	customTitle  lipgloss.Style
	chipActive   lipgloss.Style
	chipMuted    lipgloss.Style
	modeBadge    lipgloss.Style
	toast        lipgloss.Style
	groupHeader  lipgloss.Style
	needsYou     lipgloss.Style
}

func newStyles(noColor bool) tuiStyles {
	if noColor {
		plain := lipgloss.NewStyle()
		return tuiStyles{
			noColor:     true,
			border:      plain,
			dim:         plain,
			bold:        plain,
			running:     plain,
			ageRecent:   plain,
			sparkline:   plain,
			activeTab:   plain,
			selectedRow: plain,
			customTitle: plain,
			chipActive:  plain,
			chipMuted:   plain,
			modeBadge:   plain,
			toast:       plain,
			groupHeader: plain,
			needsYou:    plain,
		}
	}
	return tuiStyles{
		border:      lipgloss.NewStyle().Foreground(lipgloss.Color("8")),
		dim:         lipgloss.NewStyle().Faint(true),
		bold:        lipgloss.NewStyle().Bold(true),
		running:     lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("2")),
		ageRecent:   lipgloss.NewStyle().Foreground(lipgloss.Color("2")),
		sparkline:   lipgloss.NewStyle().Foreground(lipgloss.Color("6")),
		activeTab:   lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("6")),
		selectedRow: lipgloss.NewStyle().Reverse(true),
		customTitle: lipgloss.NewStyle().Bold(true),
		chipActive:  lipgloss.NewStyle().Foreground(lipgloss.Color("6")),
		chipMuted:   lipgloss.NewStyle().Faint(true),
		modeBadge:   lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("6")),
		toast:       lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("3")),
		groupHeader: lipgloss.NewStyle().Bold(true),
		needsYou:    lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("3")),
	}
}

// View renders the full terminal frame.
func (m *Model) View() string {
	w := m.width
	if w < 40 {
		w = 40
	}
	h := m.height
	if h < 12 {
		h = 12
	}
	if m.showHelp {
		return m.renderHelpOverlay(w, h)
	}

	innerW := w - 2
	var lines []string

	// Top border with title & live stats.
	lines = append(lines, m.renderTopBorder(w))

	// Query input line.
	lines = append(lines, m.boxRow(m.renderQueryLine(innerW), innerW))

	// Filter chips line.
	chipLine := "   " + m.renderChips()
	lines = append(lines, m.boxRow(chipLine, innerW))

	// Body (responsive breakpoint).
	switch m.layoutMode() {
	case layoutWide:
		lines = append(lines, m.renderWideBody(w)...)
	case layoutTallNarrow:
		lines = append(lines, m.renderStackedBody(w)...)
	default:
		lines = append(lines, m.renderCompactBody(w)...)
	}

	// Bottom divider + hint/toast/prompt bar + bottom border.
	lines = append(lines, m.renderBottomDivider(w))
	lines = append(lines, m.boxRow(" "+m.renderBottomBar(innerW-2), innerW))
	lines = append(lines, m.styles.border.Render("└"+strings.Repeat("─", innerW)+"┘"))

	return strings.Join(lines, "\n")
}

func (m *Model) renderTopBorder(w int) string {
	modeLabel := "[SEARCH]"
	if m.mode == modeNav {
		modeLabel = "[NAV]"
	}
	count := fmt.Sprintf("%d/%d", m.sessionRowCount(), len(m.sessions))
	sinceLbl := FormatSince(m.filterState().EffectiveSince())
	status := fmt.Sprintf(" %s %s · %s ", modeLabel, count, sinceLbl)
	if m.discovering {
		status += "· ↻ "
	} else if m.discoverDur > 0 {
		status += fmt.Sprintf("· %.1fs ", m.discoverDur.Seconds())
	}
	if m.deepPending {
		status += "· grep… "
	}

	left := "┌─ ccresume "
	right := status + "┐"
	fill := w - utf8.RuneCountInString(left) - utf8.RuneCountInString(right)
	if fill < 1 {
		fill = 1
	}
	return m.styles.border.Render(left+strings.Repeat("─", fill)) +
		m.styles.modeBadge.Render(status) +
		m.styles.border.Render("┐")
}

func (m *Model) sessionRowCount() int {
	n := 0
	for _, r := range m.rows {
		if r.Session != nil {
			n++
		}
	}
	return n
}

func (m *Model) renderChips() string {
	fs := m.filterState()
	var chips []string

	// Scope chip
	if fs.ExplicitDir != "" {
		chips = append(chips, m.styles.chipActive.Render("[dir:"+ShortRepoName(fs.ExplicitDir)+"]"))
	} else if m.allRepos {
		chips = append(chips, m.styles.chipActive.Render("[scope:all]"))
	} else {
		repo := ShortRepoName(m.cfg.CurrentDir)
		if repo == "" {
			repo = "repo"
		}
		chips = append(chips, m.styles.chipMuted.Render("[scope:"+repo+"]"))
	}

	// Branch chip
	if m.currentBranchOnly && m.cfg.CurrentBranch != "" {
		chips = append(chips, m.styles.chipActive.Render("[branch:"+m.cfg.CurrentBranch+"]"))
	} else if fs.Query.Branch != "" {
		chips = append(chips, m.styles.chipActive.Render("[branch:"+fs.Query.Branch+"]"))
	}

	// Since chip
	sinceStr := FormatSince(fs.EffectiveSince())
	if sinceStr != "7d" {
		chips = append(chips, m.styles.chipActive.Render("[since:"+sinceStr+"]"))
	} else {
		chips = append(chips, m.styles.chipMuted.Render("[since:7d]"))
	}

	// Harness chip
	if h := fs.EffectiveHarness(); h != "" {
		chips = append(chips, m.styles.chipActive.Render("[h:"+h+"]"))
	} else {
		chips = append(chips, m.styles.chipMuted.Render("[h:all]"))
	}

	// Running chip
	if fs.EffectiveRunningOnly() {
		chips = append(chips, m.styles.running.Render("[● running]"))
	}

	// Subagents chip
	if fs.EffectiveSubagents() {
		chips = append(chips, m.styles.chipActive.Render("[+sub]"))
	}

	// Deep grep / operators
	if m.grepMode {
		chips = append(chips, m.styles.chipActive.Render("[grep]"))
	}
	if fs.Query.Wrote != "" {
		chips = append(chips, m.styles.chipActive.Render("[wrote:"+fs.Query.Wrote+"]"))
	}
	if fs.Query.Has != "" {
		chips = append(chips, m.styles.chipActive.Render("[has:"+fs.Query.Has+"]"))
	}
	if fs.Query.Cmd != "" {
		chips = append(chips, m.styles.chipActive.Render("[cmd:"+fs.Query.Cmd+"]"))
	}
	if fs.Query.Result != "" {
		chips = append(chips, m.styles.chipActive.Render("[res:"+fs.Query.Result+"]"))
	}

	// View & Sort
	viewStyle := m.styles.chipMuted
	if m.viewMode != ViewFlat {
		viewStyle = m.styles.chipActive
	}
	chips = append(chips, viewStyle.Render("[view:"+m.viewMode.String()+"]"))

	sortStyle := m.styles.chipMuted
	if m.sortExplicit {
		sortStyle = m.styles.chipActive
	}
	chips = append(chips, sortStyle.Render("[sort:"+m.sortMode.String()+"]"))

	return strings.Join(chips, " ")
}

func (m *Model) renderWideBody(w int) []string {
	leftW, rightW := m.splitWidths()
	avail := m.listVisibleHeight()

	var lines []string
	// Pane header divider
	leftTitle := "── Sessions "
	leftFill := max(0, leftW-utf8.RuneCountInString(leftTitle))
	tabBar := m.renderPreviewTabHeader()
	rightFill := max(0, rightW-ansi.StringWidth(tabBar)-3)
	header := m.styles.border.Render("├"+leftTitle+strings.Repeat("─", leftFill)+"┬── ") +
		tabBar +
		m.styles.border.Render(strings.Repeat("─", rightFill)+"┤")
	lines = append(lines, header)

	listLines := m.renderListLines(leftW, avail)
	previewLines := m.renderPreviewLines(rightW, avail)

	for i := 0; i < avail; i++ {
		l := ""
		if i < len(listLines) {
			l = listLines[i]
		}
		r := ""
		if i < len(previewLines) {
			r = previewLines[i]
		}
		lines = append(lines,
			m.styles.border.Render("│")+
				padOrTruncateANSI(l, leftW)+
				m.styles.border.Render("│")+
				padOrTruncateANSI(r, rightW)+
				m.styles.border.Render("│"))
	}
	return lines
}

func (m *Model) renderStackedBody(w int) []string {
	innerW := w - 2
	listH := m.listVisibleHeight()
	avail := m.height - baseChromeLines
	prevH := avail - listH - 1
	if prevH < 3 {
		prevH = 3
	}

	var lines []string
	// List header
	lTitle := "── Sessions "
	lines = append(lines, m.styles.border.Render("├"+lTitle+strings.Repeat("─", max(0, innerW-utf8.RuneCountInString(lTitle)))+"┤"))
	for _, l := range m.renderListLines(innerW, listH) {
		lines = append(lines, m.boxRow(l, innerW))
	}

	// Preview header
	tabBar := m.renderPreviewTabHeader()
	pFill := max(0, innerW-ansi.StringWidth(tabBar)-3)
	lines = append(lines, m.styles.border.Render("├── ")+tabBar+m.styles.border.Render(" "+strings.Repeat("─", pFill)+"┤"))
	for _, r := range m.renderPreviewLines(innerW, prevH) {
		lines = append(lines, m.boxRow(r, innerW))
	}
	return lines
}

func (m *Model) renderCompactBody(w int) []string {
	innerW := w - 2
	avail := m.listVisibleHeight()
	var lines []string
	if m.showPreviewCompact {
		tabBar := m.renderPreviewTabHeader()
		pFill := max(0, innerW-ansi.StringWidth(tabBar)-3)
		lines = append(lines, m.styles.border.Render("├── ")+tabBar+m.styles.border.Render(" "+strings.Repeat("─", pFill)+"┤"))
		for _, r := range m.renderPreviewLines(innerW, avail) {
			lines = append(lines, m.boxRow(r, innerW))
		}
		return lines
	}
	lTitle := "── Sessions "
	lines = append(lines, m.styles.border.Render("├"+lTitle+strings.Repeat("─", max(0, innerW-utf8.RuneCountInString(lTitle)))+"┤"))
	for _, l := range m.renderListLines(innerW, avail) {
		lines = append(lines, m.boxRow(l, innerW))
	}
	return lines
}

func (m *Model) renderBottomDivider(w int) string {
	if m.layoutMode() == layoutWide {
		leftW, rightW := m.splitWidths()
		return m.styles.border.Render("├" + strings.Repeat("─", leftW) + "┴" + strings.Repeat("─", rightW) + "┤")
	}
	return m.styles.border.Render("├" + strings.Repeat("─", w-2) + "┤")
}

func (m *Model) renderListLines(width, height int) []string {
	out := make([]string, height)
	if len(m.rows) == 0 {
		if m.discovering {
			out[0] = m.styles.dim.Render("  Discovering sessions...")
			return out
		}
		out[0] = m.styles.dim.Render(m.emptyStateMessage())
		return out
	}

	now := time.Now()
	for i := 0; i < height; i++ {
		idx := m.listOffset + i
		if idx < 0 || idx >= len(m.rows) {
			continue
		}
		row := m.rows[idx]
		selected := idx == m.cursor
		if row.IsGroupHeader {
			out[i] = m.renderGroupHeaderRow(row, width, selected)
		} else {
			out[i] = m.renderSessionRow(row, width, selected, now)
		}
	}
	return out
}

func (m *Model) emptyStateMessage() string {
	repo := ShortRepoName(m.cfg.CurrentDir)
	sinceStr := FormatSince(m.filterState().EffectiveSince())
	if !m.allRepos && repo != "" {
		return fmt.Sprintf("  No sessions in %s (%s). Press ^A for all projects or ^W to widen window.", repo, sinceStr)
	}
	if sinceStr != "all" {
		return fmt.Sprintf("  No matching sessions (%s). Press ^W to widen window or ^G for deep grep.", sinceStr)
	}
	return "  No matching sessions."
}

func (m *Model) renderGroupHeaderRow(row ListRow, width int, selected bool) string {
	arrow := "▾"
	if row.Collapsed {
		arrow = "▸"
	}
	cursor := "  "
	if selected {
		cursor = "▶ "
	}
	text := fmt.Sprintf("%s%s %s (%d)", cursor, arrow, row.GroupLabel, row.GroupCount)
	text = padOrTruncatePlain(text, width)
	if selected {
		return m.styles.selectedRow.Render(text)
	}
	return m.styles.groupHeader.Render(text)
}

func (m *Model) renderSessionRow(row ListRow, width int, selected bool, now time.Time) string {
	s := row.Session
	cursor := "  "
	if selected {
		cursor = "▶ "
	}

	// Running / attention indicator (2 chars)
	runRaw := "  "
	runStyled := "  "
	if info, ok := m.running[s.FullPath]; ok && len(info.PIDs) > 0 {
		if len(info.PIDs) > 1 {
			runRaw = fmt.Sprintf("●%d", min(9, len(info.PIDs)))
		} else {
			runRaw = "● "
		}
		runStyled = m.styles.running.Render(runRaw)
	} else if s.NeedsYou {
		runRaw = "! "
		runStyled = m.styles.needsYou.Render(runRaw)
	}

	badge := HarnessBadge(s.Harness)

	// Right-aligned metadata: [repo@branch] [age] [sparkline?]
	ageStr, isRecent := formatCompactAge(now, s.Modified)
	agePadded := fmt.Sprintf("%4s", ageStr)
	ageStyled := agePadded
	if isRecent {
		ageStyled = m.styles.ageRecent.Render(agePadded)
	} else {
		ageStyled = m.styles.dim.Render(agePadded)
	}

	sparkPart := ""
	sparkW := 0
	if row.Sparkline != "" {
		sparkW = utf8.RuneCountInString(row.Sparkline) + 1
		sparkPart = " " + m.styles.sparkline.Render(row.Sparkline)
	}

	repoBranch := formatRepoBranch(s.ProjectPath, s.GitBranch)
	maxRepoW := 18
	if width < 60 {
		maxRepoW = 12
	}
	if utf8.RuneCountInString(repoBranch) > maxRepoW {
		repoBranch = truncateRunes(repoBranch, maxRepoW)
	}
	repoW := utf8.RuneCountInString(repoBranch)
	repoPart := ""
	if repoW > 0 {
		repoPart = " " + m.styles.dim.Render(repoBranch)
		repoW++
	}

	// Left fixed: cursor(2) + run(2) + badge(2) + space(2) = 8
	// Right fixed: space(1) + age(4) + sparkW + repoW + trailing space(1)
	leftFixed := 8
	rightFixed := 1 + 4 + sparkW + repoW + 1
	titleAvail := width - leftFixed - rightFixed
	if titleAvail < 8 {
		titleAvail = 8
	}

	label := sessionDisplayTitle(s)
	treePref := row.TreePrefix
	if row.Depth > 0 && treePref == "" {
		treePref = "  "
	}
	rawTitle := treePref + label
	truncTitle := padOrTruncatePlain(rawTitle, titleAvail)

	if selected {
		// Render selected row cleanly in reverse video without nested ANSI resets breaking highlight.
		plain := fmt.Sprintf("%s%s%s  %s%s %s%s ",
			cursor, runRaw, badge, truncTitle,
			func() string {
				if repoBranch == "" {
					return ""
				}
				return " " + repoBranch
			}(),
			agePadded,
			func() string {
				if row.Sparkline == "" {
					return ""
				}
				return " " + row.Sparkline
			}(),
		)
		return m.styles.selectedRow.Render(padOrTruncatePlain(plain, width))
	}

	titleStyled := truncTitle
	if strings.TrimSpace(s.Title) != "" {
		titleStyled = m.styles.customTitle.Render(truncTitle)
	}

	return fmt.Sprintf("%s%s%s  %s%s %s%s ",
		cursor, runStyled, badge, titleStyled, repoPart, ageStyled, sparkPart)
}

func sessionDisplayTitle(s *Session) string {
	if t := strings.TrimSpace(s.Title); t != "" {
		return `"` + singleLine(t) + `"`
	}
	if s.SwarmRole != "" && s.Summary != "" {
		return s.SwarmRole + ": " + singleLine(s.Summary)
	}
	if sum := strings.TrimSpace(s.Summary); sum != "" {
		return singleLine(sum)
	}
	if fp := strings.TrimSpace(s.FirstPrompt); fp != "" {
		return singleLine(fp)
	}
	if s.ID != "" {
		return s.ID
	}
	return ShortRepoName(s.FullPath)
}

func singleLine(s string) string {
	s = strings.ReplaceAll(s, "\r\n", " ")
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\t", " ")
	return strings.Join(strings.Fields(s), " ")
}

func formatRepoBranch(projectPath, branch string) string {
	repo := ShortRepoName(projectPath)
	if repo != "" && branch != "" {
		return repo + "@" + branch
	}
	if repo != "" {
		return repo
	}
	return branch
}

func formatCompactAge(now, mod time.Time) (string, bool) {
	if mod.IsZero() {
		return "-", false
	}
	d := now.Sub(mod)
	if d < 0 {
		d = 0
	}
	if d < time.Minute {
		return fmt.Sprintf("%ds", int(d.Seconds())), true
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm", int(d.Minutes())), true
	}
	if d < 24*time.Hour {
		return fmt.Sprintf("%dh", int(d.Hours())), false
	}
	days := int(d.Hours() / 24)
	if days < 14 {
		return fmt.Sprintf("%dd", days), false
	}
	return fmt.Sprintf("%dw", days/7), false
}

func (m *Model) renderPreviewTabHeader() string {
	filesLabel := "[2] Files"
	if m.preview != nil && m.preview.Tab == TabFiles && len(m.preview.Files) > 0 {
		filesLabel = fmt.Sprintf("[2] Files (%d)", len(m.preview.Files))
	}
	tabs := []struct {
		tab   PreviewTab
		label string
	}{
		{TabConversation, "[1] Conversation"},
		{TabFiles, filesLabel},
		{TabContext, "[3] Context"},
	}
	parts := make([]string, len(tabs))
	for i, t := range tabs {
		if t.tab == m.previewTab {
			parts[i] = m.styles.activeTab.Render(t.label)
		} else {
			parts[i] = m.styles.dim.Render(t.label)
		}
	}
	return strings.Join(parts, "  ") + " "
}

func (m *Model) renderPreviewLines(width, height int) []string {
	out := make([]string, height)
	s := m.selectedSession()
	if s == nil {
		out[0] = m.styles.dim.Render(" Select a session to preview")
		return out
	}

	// Header line 1: title + harness + age
	ageStr, _ := formatCompactAge(time.Now(), s.Modified)
	rightMeta := fmt.Sprintf("%s · %s ago", s.Harness, ageStr)
	titleW := width - utf8.RuneCountInString(rightMeta) - 3
	if titleW < 8 {
		titleW = 8
	}
	h1 := " " + m.styles.bold.Render(truncateRunes(sessionDisplayTitle(s), titleW)) + " " + m.styles.dim.Render(rightMeta)

	// Header line 2: stats + running + path
	var metaParts []string
	if s.MessageCount > 0 {
		metaParts = append(metaParts, fmt.Sprintf("%d×", s.MessageCount))
	}
	if s.LineCount > 0 {
		metaParts = append(metaParts, fmt.Sprintf("%dL", s.LineCount))
	}
	if info, ok := m.running[s.FullPath]; ok && len(info.PIDs) > 0 {
		metaParts = append(metaParts, m.styles.running.Render(fmt.Sprintf("● RUNNING (pid %d)", info.PIDs[0])))
	}
	if s.ProjectPath != "" {
		metaParts = append(metaParts, s.ProjectPath)
	}
	h2 := " " + m.styles.dim.Render(strings.Join(metaParts, " · "))

	out[0] = h1
	if height > 1 {
		out[1] = h2
	}
	if height > 2 {
		out[2] = m.styles.border.Render(strings.Repeat("─", width))
	}
	if height <= 3 {
		return out
	}

	if m.previewLoading && m.preview == nil {
		out[3] = m.styles.dim.Render(" loading...")
		return out
	}
	if m.previewErr != "" {
		out[3] = m.styles.dim.Render(" preview error: " + m.previewErr)
		return out
	}

	for i := 3; i < height; i++ {
		vi := m.previewScroll + (i - 3)
		if vi >= 0 && vi < len(m.previewLines) {
			out[i] = " " + m.previewLines[vi]
		}
	}
	return out
}

func (m *Model) renderQueryLine(innerW int) string {
	if m.query == "" {
		placeholder := "Search sessions (h:codex wrote:*.go is:running)..."
		if m.mode == modeSearch {
			return " > " + m.styles.dim.Render("▏"+placeholder)
		}
		return " > " + m.styles.dim.Render(placeholder)
	}
	cursor := ""
	if m.mode == modeSearch {
		cursor = "▏"
	}
	return " > " + truncateRunes(m.query, max(10, innerW-5)) + cursor
}

func (m *Model) renderBottomBar(maxW int) string {
	// 1. Active inline prompt takes priority.
	switch m.prompt {
	case promptRunningGuard:
		if m.promptPaneID != "" {
			return m.styles.toast.Render(fmt.Sprintf(
				"Session running (pid %d, pane %s) — [j]ump to pane  [r]esume anyway  [Esc] cancel",
				m.promptPID, m.promptPaneID,
			))
		}
		return m.styles.toast.Render(fmt.Sprintf(
			"Session running (pid %d) — [r]esume anyway  [Esc] cancel",
			m.promptPID,
		))
	case promptMissingDir:
		return m.styles.toast.Render("Directory missing — resume in current dir (.)? [y/N]")
	}

	// 2. Transient toast takes priority over hints.
	if m.toastText != "" {
		return m.styles.toast.Render(truncateRunes(m.toastText, maxW))
	}

	// 3. Dynamic capability-aware key hint bar.
	s := m.selectedSession()
	canResume := true
	canFork := true
	if s != nil {
		caps := HarnessCapabilities(s.Harness)
		canResume = caps.CanResume
		canFork = caps.CanFork
	}

	hint := func(label string, enabled bool) string {
		if !enabled {
			return m.styles.dim.Render(label)
		}
		return label
	}

	var parts []string
	if m.mode == modeSearch {
		parts = append(parts,
			hint("↵ resume", canResume),
			hint("^F fork", canFork),
			"^Y copy",
			"^P print",
			hint("^T split", m.cfg.CanSplit),
			"^A all",
			"^L running",
			"^G grep",
		)
		if m.layoutMode() == layoutCompact {
			parts = append(parts, "Space preview")
		} else {
			parts = append(parts, "Tab tab")
		}
		parts = append(parts, "Esc nav", "F1 help")
	} else {
		parts = append(parts,
			hint("↵ resume", canResume),
			hint("f fork", canFork),
			"y copy",
			"p print",
			hint("t split", m.cfg.CanSplit),
			"o open",
			"g view",
			"1-3 tab",
			"/ search",
			"? help",
			"q quit",
		)
	}
	return strings.Join(parts, "  ")
}

func (m *Model) renderHelpOverlay(w, h int) string {
	innerW := w - 2
	lines := []string{
		m.styles.border.Render("┌─ ccresume -i help " + strings.Repeat("─", max(0, innerW-19)) + "┐"),
		m.boxRow(" Navigation:   ↑/↓, ^N/^K/^J (Search)  ·  j/k, gg/G (Nav)  ·  ^D/^U scroll preview", innerW),
		m.boxRow(" Modes:        Esc → Nav mode  ·  / or i → Search mode  ·  q/Esc (Nav) or ^C quit", innerW),
		m.boxRow(" Actions:      Enter resume  ·  ^F/f fork  ·  ^Y/y copy  ·  ^P/p print & exit", innerW),
		m.boxRow("               ^T/t split (iTerm2/tmux)  ·  ^E/o open transcript or file/artifact", innerW),
		m.boxRow(" Scope/Filter: ^A repo↔all  ·  ^B branch  ·  ^W since (24h/7d/30d/all)  ·  ^H harness", innerW),
		m.boxRow("               ^L running only  ·  ^S subagents/swarms  ·  ^G deep content grep", innerW),
		m.boxRow(" Views/Tabs:   ^V/g view (flat/tree/repo)  ·  ^O sort (rec/rel/size)  ·  ^R/R refresh", innerW),
		m.boxRow("               Tab / Shift-Tab or 1/2/3 switch preview tabs  ·  Space preview/collapse", innerW),
		m.boxRow(" Inline query: h:codex  since:24h  branch:main  dir:cc  wrote:*.go  has:txt  cmd:txt", innerW),
		m.boxRow("               res:txt  is:running  is:sub  is:named  is:needs-you", innerW),
		m.boxRow("", innerW),
		m.boxRow(" Press Esc, ?, or F1 to close help.", innerW),
		m.styles.border.Render("└" + strings.Repeat("─", innerW) + "┘"),
	}
	return strings.Join(lines, "\n")
}

func (m *Model) boxRow(content string, innerW int) string {
	return m.styles.border.Render("│") + padOrTruncateANSI(content, innerW) + m.styles.border.Render("│")
}

func padOrTruncateANSI(s string, width int) string {
	if width <= 0 {
		return ""
	}
	w := ansi.StringWidth(s)
	if w > width {
		return ansi.Truncate(s, width, "…")
	}
	if w < width {
		return s + strings.Repeat(" ", width-w)
	}
	return s
}

func padOrTruncatePlain(s string, width int) string {
	if width <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) > width {
		if width == 1 {
			return "…"
		}
		return string(r[:width-1]) + "…"
	}
	if len(r) < width {
		return s + strings.Repeat(" ", width-len(r))
	}
	return s
}

func truncateRunes(s string, maxLen int) string {
	if maxLen <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= maxLen {
		return s
	}
	if maxLen == 1 {
		return "…"
	}
	return string(r[:maxLen-1]) + "…"
}
