package resumetui

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
)

type inputMode int

const (
	modeSearch inputMode = iota
	modeNav
)

type inlinePrompt int

const (
	promptNone inlinePrompt = iota
	promptRunningGuard
	promptMissingDir
)

const (
	discoveryBatchSize     = 50
	discoveryBatchInterval = 30 * time.Millisecond
	previewDebounceDelay   = 50 * time.Millisecond
	deepSearchDebounce     = 150 * time.Millisecond
	runningRefreshInterval = 5 * time.Second
	toastDuration          = 3 * time.Second
	previewCacheCapacity   = 32
)

// Internal Bubble Tea message types.
type (
	discoveryBatchMsg struct {
		gen      int
		sessions []Session
	}
	discoveryDoneMsg struct {
		gen int
		err error
	}
	enrichDoneMsg struct {
		path    string
		session Session
		err     error
	}
	previewDebounceMsg struct {
		seq int
	}
	previewLoadedMsg struct {
		seq  int
		key  previewCacheKey
		data PreviewData
		err  error
	}
	deepDebounceMsg struct {
		seq int
	}
	deepSearchDoneMsg struct {
		seq  int
		hits []DeepSearchHit
		err  error
	}
	sparklineDoneMsg struct {
		query string
		path  string
		spark string
	}
	runningLoadedMsg struct {
		running map[string]RunningInfo
	}
	runningTickMsg struct{}
	toastClearMsg  struct {
		seq int
	}
)

// Model implements tea.Model for the ccresume -i interactive session picker.
type Model struct {
	ctx     context.Context
	backend Backend
	cfg     Config

	// Dimensions & layout
	width  int
	height int

	// UI state
	mode               inputMode
	query              string
	previewLines       []string
	previewScroll      int
	previewHeight      int
	previewTab         PreviewTab
	showPreviewCompact bool
	showHelp           bool

	// Inline confirmation prompt (running guard / missing dir)
	prompt           inlinePrompt
	promptActionKind ActionKind
	promptSession    Session
	promptPaneID     string
	promptPID        int

	// Toast
	toastText string
	toastSeq  int

	// Filter, grouping & sort state
	allRepos          bool
	currentBranchOnly bool
	since             time.Duration
	discoveredSince   time.Duration
	harness           string
	runningOnly       bool
	includeSubagents  bool
	namedOnly         bool
	needsYouOnly      bool
	grepMode          bool
	viewMode          ViewMode
	sortMode          SortMode
	sortExplicit      bool
	parsedQuery       ParsedQuery
	normalizedQuery   NormalizedQuery
	collapsed         map[string]bool

	// Session storage & list view state
	sessions        []Session
	sessionIndex    map[string]int // FullPath -> index in sessions
	sessionKeyIndex map[string]int // (harness, normalized ID) -> index in sessions
	rows            []ListRow
	cursor          int
	listOffset      int
	running         map[string]RunningInfo

	// Discovery streaming
	discoverGen    int
	discoverCancel context.CancelFunc
	discoverCh     <-chan discoveryBatchMsg
	discovering    bool
	discoverStart  time.Time
	discoverDur    time.Duration

	// Tier-1 enrichment
	enrichInFlight map[string]bool
	enrichActive   int
	maxEnrich      int

	// Tier-2 preview
	previewSeq     int
	previewCancel  context.CancelFunc
	previewCache   *previewCache
	preview        *PreviewData
	previewLoading bool
	previewErr     string
	fileCursor     int

	// Tier-2 deep search & visible sparklines
	deepSeq     int
	deepCancel  context.CancelFunc
	deepHits    map[string]DeepSearchHit
	deepPending bool
	sparklines  map[string]string
	sparkFlight map[string]bool

	// Styling
	noColor bool
	styles  tuiStyles

	// Result returned after tea.Program.Run exits
	action Action
	done   bool
}

// Run launches the interactive TUI on stderr using an alternate screen buffer
// and returns the chosen Action once Bubble Tea has restored the terminal.
func Run(ctx context.Context, backend Backend, cfg Config) (Action, error) {
	m := NewModel(ctx, backend, cfg)
	defer m.Close()

	prog := tea.NewProgram(
		m,
		tea.WithAltScreen(),
		tea.WithOutput(os.Stderr),
		tea.WithContext(ctx),
	)
	final, err := prog.Run()
	if err != nil {
		return Action{}, err
	}
	if fm, ok := final.(*Model); ok {
		return fm.Action(), nil
	}
	return Action{}, nil
}

// NewModel constructs a Model ready for Bubble Tea or direct unit testing.
func NewModel(ctx context.Context, backend Backend, cfg Config) *Model {
	if ctx == nil {
		ctx = context.Background()
	}
	initialQuery := buildInitialQuery(cfg)

	since := cfg.Since
	if since == 0 && cfg.InitialQuery == "" && cfg.Wrote == "" && cfg.Has == "" && cfg.Cmd == "" && cfg.Result == "" {
		since = 7 * 24 * time.Hour
	}

	sortMode := cfg.Sort
	if !cfg.SortExplicit {
		if strings.TrimSpace(initialQuery) != "" {
			sortMode = SortRelevance
		} else {
			sortMode = SortRecency
		}
	}

	noColor := cfg.NoColor || os.Getenv("NO_COLOR") != ""
	maxEnrich := runtime.GOMAXPROCS(0)
	if maxEnrich > 4 {
		maxEnrich = 4
	}
	if maxEnrich < 1 {
		maxEnrich = 1
	}

	allRepos := cfg.CurrentDir == "" && cfg.CurrentGitCommon == ""
	if cfg.Dir != "" {
		allRepos = true
	}

	m := &Model{
		ctx:              ctx,
		backend:          backend,
		cfg:              cfg,
		width:            120,
		height:           40,
		mode:             modeSearch,
		query:            initialQuery,
		previewHeight:    20,
		previewTab:       TabConversation,
		allRepos:         allRepos,
		since:            since,
		discoveredSince:  since,
		harness:          cfg.Harness,
		includeSubagents: cfg.IncludeSubagents,
		sortMode:         sortMode,
		sortExplicit:     cfg.SortExplicit,
		collapsed:        make(map[string]bool),
		sessionIndex:     make(map[string]int),
		sessionKeyIndex:  make(map[string]int),
		running:          make(map[string]RunningInfo),
		enrichInFlight:   make(map[string]bool),
		maxEnrich:        maxEnrich,
		previewCache:     newPreviewCache(previewCacheCapacity),
		sparklines:       make(map[string]string),
		sparkFlight:      make(map[string]bool),
		noColor:          noColor,
		styles:           newStyles(noColor),
	}
	m.updateQueryState(initialQuery)
	return m
}

func buildInitialQuery(cfg Config) string {
	var parts []string
	if q := strings.TrimSpace(cfg.InitialQuery); q != "" {
		parts = append(parts, q)
	}
	if cfg.Wrote != "" {
		parts = append(parts, "wrote:"+quoteIfSpace(cfg.Wrote))
	}
	if cfg.Has != "" {
		parts = append(parts, "has:"+quoteIfSpace(cfg.Has))
	}
	if cfg.Cmd != "" {
		parts = append(parts, "cmd:"+quoteIfSpace(cfg.Cmd))
	}
	if cfg.Result != "" {
		parts = append(parts, "res:"+quoteIfSpace(cfg.Result))
	}
	return strings.Join(parts, " ")
}

func quoteIfSpace(s string) string {
	if strings.ContainsAny(s, " \t") {
		return `"` + s + `"`
	}
	return s
}

// Close cancels any in-flight background discovery, preview, or deep search work.
func (m *Model) Close() {
	if m.discoverCancel != nil {
		m.discoverCancel()
		m.discoverCancel = nil
	}
	if m.previewCancel != nil {
		m.previewCancel()
		m.previewCancel = nil
	}
	if m.deepCancel != nil {
		m.deepCancel()
		m.deepCancel = nil
	}
}

// Action returns the action selected by the user when the TUI exited.
func (m *Model) Action() Action {
	return m.action
}

// Init starts Tier-0 streaming discovery, initial running-process scan, and
// periodic 5-second running-process refresh.
func (m *Model) Init() tea.Cmd {
	var cmds []tea.Cmd
	cmds = append(cmds, m.startDiscovery())
	cmds = append(cmds, m.scheduleRunningTick())
	if m.needsDeepSearch() {
		cmds = append(cmds, m.scheduleDeepSearch())
	}
	return tea.Batch(cmds...)
}

// Update handles Bubble Tea messages and key events.
func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = msg.Width
		m.height = msg.Height
		m.syncViewportSize()
		m.ensureCursorVisible()
		return m, m.scheduleEnrich()

	case discoveryBatchMsg:
		if msg.gen != m.discoverGen {
			return m, nil
		}
		firstBatch := len(m.sessions) == 0 && len(msg.sessions) > 0
		m.ingestSessions(msg.sessions)
		m.rebuildRows()
		var cmds []tea.Cmd
		cmds = append(cmds, m.waitDiscoveryBatch(msg.gen, m.discoverCh))
		cmds = append(cmds, m.scheduleEnrich())
		if firstBatch {
			cmds = append(cmds, m.runRunningScan())
			cmds = append(cmds, m.schedulePreview())
		}
		return m, tea.Batch(cmds...)

	case discoveryDoneMsg:
		if msg.gen != m.discoverGen {
			return m, nil
		}
		m.discovering = false
		m.discoverDur = time.Since(m.discoverStart)
		m.rebuildRows()
		var cmds []tea.Cmd
		cmds = append(cmds, m.runRunningScan())
		cmds = append(cmds, m.scheduleEnrich())
		cmds = append(cmds, m.schedulePreview())
		if msg.err != nil && m.ctx.Err() == nil {
			cmds = append(cmds, m.setToast("discover: "+msg.err.Error()))
		}
		return m, tea.Batch(cmds...)

	case enrichDoneMsg:
		delete(m.enrichInFlight, msg.path)
		if m.enrichActive > 0 {
			m.enrichActive--
		}
		if msg.err == nil {
			if idx, ok := m.sessionIndex[msg.path]; ok {
				msg.session.Enriched = true
				m.sessions[idx] = msg.session
				m.rebuildRows()
				if sel := m.selectedSession(); sel != nil && sel.FullPath == msg.path {
					return m, tea.Batch(m.scheduleEnrich(), m.schedulePreview())
				}
			}
		}
		return m, m.scheduleEnrich()

	case previewDebounceMsg:
		if msg.seq != m.previewSeq {
			return m, nil
		}
		return m, m.startPreviewLoad(msg.seq)

	case previewLoadedMsg:
		if msg.seq != m.previewSeq {
			return m, nil
		}
		m.previewLoading = false
		if msg.err != nil {
			m.previewErr = msg.err.Error()
			m.preview = nil
			m.setPreviewContent("Preview error: " + msg.err.Error())
			return m, nil
		}
		m.previewErr = ""
		m.previewCache.put(msg.key, msg.data)
		m.applyPreview(msg.data)
		return m, nil

	case deepDebounceMsg:
		if msg.seq != m.deepSeq {
			return m, nil
		}
		return m, m.startDeepSearch(msg.seq)

	case deepSearchDoneMsg:
		if msg.seq != m.deepSeq {
			return m, nil
		}
		m.deepPending = false
		if msg.err != nil {
			return m, m.setToast("search: " + msg.err.Error())
		}
		hits := make(map[string]DeepSearchHit, len(msg.hits))
		for _, h := range msg.hits {
			hits[h.FullPath] = h
			if h.Sparkline != "" {
				m.sparklines[h.FullPath] = h.Sparkline
			}
		}
		m.deepHits = hits
		m.rebuildRows()
		return m, tea.Batch(m.schedulePreview(), m.scheduleVisibleSparklines())

	case sparklineDoneMsg:
		delete(m.sparkFlight, msg.path)
		if msg.query == m.contentSearchQuery() && msg.spark != "" {
			m.sparklines[msg.path] = msg.spark
			m.rebuildRows()
		}
		return m, nil

	case runningLoadedMsg:
		if msg.running != nil {
			m.running = msg.running
			if m.runningOnly || m.parsedQuery.RunningOnly {
				m.rebuildRows()
			}
		}
		return m, nil

	case runningTickMsg:
		return m, tea.Batch(m.runRunningScan(), m.scheduleRunningTick())

	case toastClearMsg:
		if msg.seq == m.toastSeq {
			m.toastText = ""
		}
		return m, nil

	case tea.KeyMsg:
		return m.handleKey(msg)
	}

	return m, nil
}

func (m *Model) handleKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	k := msg.String()

	// Ctrl-C always quits immediately from any state.
	if k == "ctrl+c" {
		m.action = Action{Kind: ActionNone}
		m.done = true
		return m, tea.Quit
	}

	// Handle active inline confirmation prompt first.
	if m.prompt != promptNone {
		return m.handlePromptKey(k)
	}

	// Handle help overlay.
	if m.showHelp {
		switch k {
		case "esc", "?", "f1", "q":
			m.showHelp = false
		}
		return m, nil
	}

	// Global keys active in BOTH Search and Nav modes.
	switch k {
	case "f1":
		m.showHelp = true
		return m, nil
	case "up", "ctrl+k":
		m.moveCursor(-1)
		return m, tea.Batch(m.schedulePreview(), m.scheduleEnrich(), m.scheduleVisibleSparklines())
	case "down", "ctrl+n", "ctrl+j":
		m.moveCursor(1)
		return m, tea.Batch(m.schedulePreview(), m.scheduleEnrich(), m.scheduleVisibleSparklines())
	case "ctrl+p":
		return m.triggerPrint()
	case "enter":
		return m.triggerEnter()
	case "ctrl+f":
		return m.triggerFork()
	case "ctrl+y":
		return m.triggerCopy()
	case "ctrl+t":
		return m.triggerSplit()
	case "ctrl+e":
		return m.triggerOpen()
	case "tab":
		m.cyclePreviewTab(1)
		return m, m.schedulePreviewImmediate()
	case "shift+tab":
		m.cyclePreviewTab(-1)
		return m, m.schedulePreviewImmediate()
	case "ctrl+d", "pgdown":
		m.scrollPreview(max(1, m.previewHeight/2))
		return m, nil
	case "ctrl+u", "pgup":
		m.scrollPreview(-max(1, m.previewHeight/2))
		return m, nil
	case "ctrl+a":
		m.allRepos = !m.allRepos
		m.rebuildRows()
		return m, tea.Batch(m.schedulePreview(), m.scheduleEnrich())
	case "ctrl+b":
		if m.cfg.CurrentBranch == "" {
			return m, m.setToast("branch: not in a git repository")
		}
		m.currentBranchOnly = !m.currentBranchOnly
		m.rebuildRows()
		return m, m.schedulePreview()
	case "ctrl+w":
		return m.cycleSince()
	case "ctrl+h":
		m.cycleHarness()
		m.rebuildRows()
		return m, tea.Batch(m.schedulePreview(), m.scheduleEnrich())
	case "ctrl+l":
		m.runningOnly = !m.runningOnly
		m.rebuildRows()
		return m, m.schedulePreview()
	case "ctrl+s":
		m.includeSubagents = !m.includeSubagents
		var cmds []tea.Cmd
		if m.includeSubagents {
			cmds = append(cmds, m.startDiscovery())
		}
		m.rebuildRows()
		cmds = append(cmds, m.schedulePreview())
		return m, tea.Batch(cmds...)
	case "ctrl+g":
		m.grepMode = !m.grepMode
		if !m.grepMode && !m.parsedQuery.HasDeepOperators() {
			m.deepHits = nil
			m.deepPending = false
			m.rebuildRows()
			return m, m.schedulePreview()
		}
		m.rebuildRows()
		return m, m.scheduleDeepSearch()
	case "ctrl+v":
		m.cycleViewMode()
		m.rebuildRows()
		return m, m.schedulePreview()
	case "ctrl+o":
		m.cycleSortMode()
		m.rebuildRows()
		return m, m.schedulePreview()
	case "ctrl+r":
		return m.triggerRefresh()
	}

	// Mode-specific keys.
	if m.mode == modeSearch {
		return m.handleSearchKey(msg)
	}
	return m.handleNavKey(k)
}

func (m *Model) handleSearchKey(msg tea.KeyMsg) (tea.Model, tea.Cmd) {
	k := msg.String()
	switch k {
	case "esc":
		m.mode = modeNav
		return m, nil
	case " ":
		// In compact mode when query is empty, Space toggles preview; otherwise type space.
		if m.layoutMode() == layoutCompact && m.query == "" {
			m.showPreviewCompact = !m.showPreviewCompact
			m.syncViewportSize()
			return m, m.schedulePreview()
		}
		m.query += " "
		return m, m.onQueryChanged(m.query)
	case "backspace":
		if len(m.query) > 0 {
			r := []rune(m.query)
			m.query = string(r[:len(r)-1])
			return m, m.onQueryChanged(m.query)
		}
		return m, nil
	}

	if msg.Type == tea.KeyRunes && len(msg.Runes) > 0 {
		m.query += string(msg.Runes)
		return m, m.onQueryChanged(m.query)
	}
	return m, nil
}

func (m *Model) handleNavKey(k string) (tea.Model, tea.Cmd) {
	switch k {
	case "q", "esc":
		if m.layoutMode() == layoutCompact && m.showPreviewCompact {
			m.showPreviewCompact = false
			return m, nil
		}
		m.action = Action{Kind: ActionNone}
		m.done = true
		return m, tea.Quit
	case "/", "i":
		m.mode = modeSearch
		return m, nil
	case "backspace":
		m.mode = modeSearch
		if len(m.query) > 0 {
			r := []rune(m.query)
			m.query = string(r[:len(r)-1])
			return m, m.onQueryChanged(m.query)
		}
		return m, nil
	case "?":
		m.showHelp = true
		return m, nil
	case "j":
		m.moveCursor(1)
		return m, tea.Batch(m.schedulePreview(), m.scheduleEnrich(), m.scheduleVisibleSparklines())
	case "k":
		m.moveCursor(-1)
		return m, tea.Batch(m.schedulePreview(), m.scheduleEnrich(), m.scheduleVisibleSparklines())
	case "G":
		if len(m.rows) > 0 {
			m.cursor = len(m.rows) - 1
			m.ensureCursorVisible()
		}
		return m, tea.Batch(m.schedulePreview(), m.scheduleEnrich())
	case "J":
		m.scrollPreview(3)
		return m, nil
	case "K":
		m.scrollPreview(-3)
		return m, nil
	case "f":
		return m.triggerFork()
	case "y":
		return m.triggerCopy()
	case "p":
		return m.triggerPrint()
	case "t":
		return m.triggerSplit()
	case "o":
		return m.triggerOpen()
	case "1":
		m.previewTab = TabConversation
		return m, m.schedulePreviewImmediate()
	case "2":
		m.previewTab = TabFiles
		return m, m.schedulePreviewImmediate()
	case "3":
		m.previewTab = TabContext
		return m, m.schedulePreviewImmediate()
	case " ", "v":
		if m.toggleRowCollapse() {
			return m, nil
		}
		if m.layoutMode() == layoutCompact {
			m.showPreviewCompact = !m.showPreviewCompact
			m.syncViewportSize()
			return m, m.schedulePreview()
		}
		return m, nil
	case "left", "h":
		if m.setRowCollapsed(true) {
			return m, nil
		}
		return m, nil
	case "right", "l":
		if m.setRowCollapsed(false) {
			return m, nil
		}
		return m, nil
	case "g":
		m.cycleViewMode()
		m.rebuildRows()
		return m, m.schedulePreview()
	case "a":
		m.allRepos = !m.allRepos
		m.rebuildRows()
		return m, tea.Batch(m.schedulePreview(), m.scheduleEnrich())
	case "b":
		if m.cfg.CurrentBranch == "" {
			return m, m.setToast("branch: not in a git repository")
		}
		m.currentBranchOnly = !m.currentBranchOnly
		m.rebuildRows()
		return m, m.schedulePreview()
	case "s":
		m.includeSubagents = !m.includeSubagents
		var cmds []tea.Cmd
		if m.includeSubagents {
			cmds = append(cmds, m.startDiscovery())
		}
		m.rebuildRows()
		cmds = append(cmds, m.schedulePreview())
		return m, tea.Batch(cmds...)
	case "R":
		return m.triggerRefresh()
	case "[":
		if m.previewTab == TabFiles && m.preview != nil && len(m.preview.Files) > 0 && m.fileCursor > 0 {
			m.fileCursor--
			m.renderFilesViewport()
		}
		return m, nil
	case "]":
		if m.previewTab == TabFiles && m.preview != nil && m.fileCursor+1 < len(m.preview.Files) {
			m.fileCursor++
			m.renderFilesViewport()
		}
		return m, nil
	}
	return m, nil
}

func (m *Model) handlePromptKey(k string) (tea.Model, tea.Cmd) {
	switch m.prompt {
	case promptRunningGuard:
		switch k {
		case "j":
			if m.promptPaneID != "" {
				m.action = Action{
					Kind:    ActionJumpPane,
					Session: m.promptSession,
					PaneID:  m.promptPaneID,
				}
				m.prompt = promptNone
				m.done = true
				return m, tea.Quit
			}
			return m, m.setToast("jump: no iTerm2 pane bound to this session")
		case "r", "enter":
			s := m.promptSession
			m.prompt = promptNone
			return m.finishLaunch(ActionResume, s, false)
		case "esc", "n", "q":
			m.prompt = promptNone
			return m, nil
		}
	case promptMissingDir:
		switch k {
		case "y", "Y":
			s := m.promptSession
			kind := m.promptActionKind
			m.prompt = promptNone
			return m.finishLaunch(kind, s, true)
		case "n", "N", "esc", "enter", "q":
			m.prompt = promptNone
			return m, nil
		}
	}
	return m, nil
}

func (m *Model) triggerEnter() (tea.Model, tea.Cmd) {
	if len(m.rows) == 0 || m.cursor < 0 || m.cursor >= len(m.rows) {
		return m, nil
	}
	row := m.rows[m.cursor]
	if row.IsGroupHeader {
		m.toggleRowCollapse()
		return m, nil
	}
	s := *row.Session
	if m.cfg.PrintOnly {
		return m.triggerPrint()
	}
	caps := HarnessCapabilities(s.Harness)
	if !caps.CanResume {
		return m, m.setToast(fmt.Sprintf("resume: not supported by %s — press y to copy cmd", s.Harness))
	}
	if info, ok := m.running[s.FullPath]; ok && len(info.PIDs) > 0 {
		m.prompt = promptRunningGuard
		m.promptActionKind = ActionResume
		m.promptSession = s
		m.promptPaneID = info.PaneID
		m.promptPID = info.PIDs[0]
		return m, nil
	}
	return m.checkMissingAndLaunch(ActionResume, s)
}

func (m *Model) triggerFork() (tea.Model, tea.Cmd) {
	s := m.selectedSession()
	if s == nil {
		return m, nil
	}
	caps := HarnessCapabilities(s.Harness)
	if !caps.CanFork {
		return m, m.setToast(fmt.Sprintf("fork: not supported by %s — press y to copy resume cmd", s.Harness))
	}
	return m.checkMissingAndLaunch(ActionFork, *s)
}

func (m *Model) checkMissingAndLaunch(kind ActionKind, s Session) (tea.Model, tea.Cmd) {
	missing := s.TargetMissing
	if !missing && m.preview != nil && m.preview.SessionPath == s.FullPath {
		missing = m.preview.TargetMissing
	}
	if missing {
		m.prompt = promptMissingDir
		m.promptActionKind = kind
		m.promptSession = s
		return m, nil
	}
	return m.finishLaunch(kind, s, false)
}

func (m *Model) finishLaunch(kind ActionKind, s Session, useCurrentDir bool) (tea.Model, tea.Cmd) {
	resumeCmd, forkCmd := m.resolveCommands(s)
	cmd := resumeCmd
	if kind == ActionFork && forkCmd != "" {
		cmd = forkCmd
	}
	target := s.ProjectPath
	if m.preview != nil && m.preview.SessionPath == s.FullPath && m.preview.TargetDir != "" {
		target = m.preview.TargetDir
	}
	if useCurrentDir {
		target = "."
	}
	m.action = Action{
		Kind:          kind,
		Session:       s,
		Command:       cmd,
		TargetDir:     target,
		UseCurrentDir: useCurrentDir,
	}
	m.done = true
	return m, tea.Quit
}

func (m *Model) triggerCopy() (tea.Model, tea.Cmd) {
	s := m.selectedSession()
	if s == nil {
		return m, nil
	}
	resumeCmd, _ := m.resolveCommands(*s)
	if resumeCmd == "" {
		return m, m.setToast("copy: no resume command available")
	}
	if m.backend != nil {
		if err := m.backend.CopyToClipboard(resumeCmd); err != nil {
			return m, m.setToast("copy failed: " + err.Error())
		}
	}
	return m, m.setToast("Copied: " + truncateRunes(resumeCmd, 60))
}

func (m *Model) triggerPrint() (tea.Model, tea.Cmd) {
	s := m.selectedSession()
	if s == nil {
		return m, nil
	}
	resumeCmd, _ := m.resolveCommands(*s)
	m.action = Action{
		Kind:      ActionPrint,
		Session:   *s,
		Command:   resumeCmd,
		TargetDir: s.ProjectPath,
	}
	m.done = true
	return m, tea.Quit
}

func (m *Model) triggerSplit() (tea.Model, tea.Cmd) {
	s := m.selectedSession()
	if s == nil {
		return m, nil
	}
	if !m.cfg.CanSplit {
		return m, m.setToast("split: requires iTerm2 ($ITERM_SESSION_ID) or tmux ($TMUX)")
	}
	resumeCmd, _ := m.resolveCommands(*s)
	m.action = Action{
		Kind:      ActionSplit,
		Session:   *s,
		Command:   resumeCmd,
		TargetDir: s.ProjectPath,
	}
	m.done = true
	return m, tea.Quit
}

func (m *Model) triggerOpen() (tea.Model, tea.Cmd) {
	s := m.selectedSession()
	if s == nil {
		return m, nil
	}
	openPath := s.FullPath
	if m.preview != nil && m.preview.SessionPath == s.FullPath {
		if m.previewTab == TabFiles && len(m.preview.Files) > 0 {
			idx := m.fileCursor
			if idx < 0 || idx >= len(m.preview.Files) {
				idx = 0
			}
			openPath = m.preview.Files[idx].Path
		} else if m.preview.TranscriptPath != "" {
			openPath = m.preview.TranscriptPath
		}
	}
	if openPath == "" {
		return m, m.setToast("open: no transcript or artifact path available")
	}
	m.action = Action{
		Kind:     ActionOpen,
		Session:  *s,
		OpenPath: openPath,
	}
	m.done = true
	return m, tea.Quit
}

func (m *Model) triggerRefresh() (tea.Model, tea.Cmd) {
	m.previewCache.clear()
	m.preview = nil
	m.enrichInFlight = make(map[string]bool)
	m.enrichActive = 0
	return m, tea.Batch(m.startDiscovery(), m.runRunningScan(), m.setToast("Refreshing sessions..."))
}

func (m *Model) resolveCommands(s Session) (string, string) {
	if s.ResumeCommand != "" {
		return s.ResumeCommand, s.ForkCommand
	}
	if m.preview != nil && m.preview.SessionPath == s.FullPath && m.preview.ResumeCommand != "" {
		return m.preview.ResumeCommand, m.preview.ForkCommand
	}
	if m.backend != nil {
		return m.backend.RenderCommand(s)
	}
	return "", ""
}

func (m *Model) onQueryChanged(raw string) tea.Cmd {
	prevSince := m.filterState().EffectiveSince()
	m.updateQueryState(raw)
	if !m.sortExplicit {
		if strings.TrimSpace(m.parsedQuery.FreeText) != "" || m.parsedQuery.HasDeepOperators() {
			m.sortMode = SortRelevance
		} else {
			m.sortMode = SortRecency
		}
	}

	var cmds []tea.Cmd
	newSince := m.filterState().EffectiveSince()
	if sinceWider(newSince, m.discoveredSince) {
		cmds = append(cmds, m.startDiscovery())
	} else if newSince != prevSince {
		m.rebuildRows()
	}

	if m.needsDeepSearch() {
		cmds = append(cmds, m.scheduleDeepSearch())
	} else {
		if m.deepCancel != nil {
			m.deepCancel()
			m.deepCancel = nil
		}
		m.deepHits = nil
		m.deepPending = false
	}

	m.rebuildRows()
	cmds = append(cmds, m.schedulePreview(), m.scheduleEnrich())
	return tea.Batch(cmds...)
}

func (m *Model) updateQueryState(raw string) {
	m.parsedQuery = ParseQuery(raw)
	if m.backend != nil && m.parsedQuery.FreeText != "" {
		m.normalizedQuery = m.backend.NormalizeQuery(m.parsedQuery.FreeText)
	} else {
		m.normalizedQuery = NormalizedQuery{Query: m.parsedQuery.FreeText}
	}
}

func (m *Model) needsDeepSearch() bool {
	if m.parsedQuery.HasDeepOperators() {
		return true
	}
	return m.grepMode && strings.TrimSpace(m.contentSearchQuery()) != ""
}

func (m *Model) contentSearchQuery() string {
	if m.normalizedQuery.Query != "" {
		return m.normalizedQuery.Query
	}
	return m.parsedQuery.FreeText
}

func (m *Model) filterState() FilterState {
	return FilterState{
		Query:             m.parsedQuery,
		Normalized:        m.normalizedQuery,
		AllRepos:          m.allRepos,
		CurrentDir:        m.cfg.CurrentDir,
		CurrentGitCommon:  m.cfg.CurrentGitCommon,
		CurrentBranchOnly: m.currentBranchOnly,
		CurrentBranch:     m.cfg.CurrentBranch,
		ExplicitDir:       m.cfg.Dir,
		Since:             m.since,
		Harness:           m.harness,
		RunningOnly:       m.runningOnly,
		IncludeSubagents:  m.includeSubagents,
		NamedOnly:         m.namedOnly,
		NeedsYouOnly:      m.needsYouOnly,
		GrepActive:        m.grepMode,
		DeepHits:          m.deepHits,
		DeepPending:       m.deepPending,
		Running:           m.running,
		Sparklines:        m.sparklines,
	}
}

func sessionDedupKey(s Session) string {
	if s.ID == "" {
		return ""
	}
	h := strings.ToLower(strings.TrimSpace(s.Harness))
	id := strings.ToLower(strings.TrimSpace(s.ID))
	if h == "antigravity" {
		id = strings.TrimPrefix(id, "ag-")
	}
	return h + "\x00" + id
}

func (m *Model) ingestSessions(batch []Session) {
	for _, s := range batch {
		if s.FullPath == "" {
			continue
		}
		key := sessionDedupKey(s)
		if idx, ok := m.sessionIndex[s.FullPath]; ok {
			// Preserve already-enriched fields if stub arrives on refresh.
			if m.sessions[idx].Enriched && !s.Enriched && m.sessions[idx].Modified.Equal(s.Modified) {
				continue
			}
			m.sessions[idx] = s
			if key != "" {
				m.sessionKeyIndex[key] = idx
			}
			continue
		}
		if key != "" {
			if idx, ok := m.sessionKeyIndex[key]; ok {
				cur := m.sessions[idx]
				// Prefer the fresher, more enriched, or better-populated entry.
				replace := false
				if s.Modified.After(cur.Modified) {
					replace = true
				} else if s.Modified.Equal(cur.Modified) {
					if s.Enriched && !cur.Enriched {
						replace = true
					} else if cur.ProjectPath == "" && s.ProjectPath != "" {
						replace = true
					} else if cur.Title == "" && s.Title != "" {
						replace = true
					}
				}
				if replace {
					delete(m.sessionIndex, cur.FullPath)
					m.sessions[idx] = s
					m.sessionIndex[s.FullPath] = idx
				}
				continue
			}
		}
		idx := len(m.sessions)
		m.sessionIndex[s.FullPath] = idx
		if key != "" {
			m.sessionKeyIndex[key] = idx
		}
		m.sessions = append(m.sessions, s)
	}
}

func (m *Model) rebuildRows() {
	var selectedPath string
	if sel := m.selectedSession(); sel != nil {
		selectedPath = sel.FullPath
	}

	m.rows = BuildRows(m.sessions, m.filterState(), m.viewMode, m.sortMode, m.collapsed)

	if len(m.rows) == 0 {
		m.cursor = 0
		m.listOffset = 0
		return
	}

	// Preserve selection across rebuilds if possible.
	if selectedPath != "" {
		for i, r := range m.rows {
			if r.Session != nil && r.Session.FullPath == selectedPath {
				m.cursor = i
				m.ensureCursorVisible()
				return
			}
		}
	}
	if m.cursor >= len(m.rows) {
		m.cursor = len(m.rows) - 1
	}
	if m.cursor < 0 {
		m.cursor = 0
	}
	m.ensureCursorVisible()
}

func (m *Model) selectedSession() *Session {
	if m.cursor < 0 || m.cursor >= len(m.rows) {
		return nil
	}
	return m.rows[m.cursor].Session
}

func (m *Model) moveCursor(delta int) {
	if len(m.rows) == 0 {
		m.cursor = 0
		return
	}
	m.cursor += delta
	if m.cursor < 0 {
		m.cursor = 0
	}
	if m.cursor >= len(m.rows) {
		m.cursor = len(m.rows) - 1
	}
	m.ensureCursorVisible()
}

func (m *Model) ensureCursorVisible() {
	vis := m.listVisibleHeight()
	if vis <= 0 {
		return
	}
	if m.cursor < m.listOffset {
		m.listOffset = m.cursor
	}
	if m.cursor >= m.listOffset+vis {
		m.listOffset = m.cursor - vis + 1
	}
	if m.listOffset < 0 {
		m.listOffset = 0
	}
}

func (m *Model) toggleRowCollapse() bool {
	if m.cursor < 0 || m.cursor >= len(m.rows) {
		return false
	}
	row := m.rows[m.cursor]
	if !row.IsGroupHeader && !row.HasChildren {
		return false
	}
	m.collapsed[row.GroupKey] = !m.collapsed[row.GroupKey]
	m.rebuildRows()
	return true
}

func (m *Model) setRowCollapsed(collapse bool) bool {
	if m.cursor < 0 || m.cursor >= len(m.rows) {
		return false
	}
	row := m.rows[m.cursor]
	if !row.IsGroupHeader && !row.HasChildren {
		return false
	}
	if m.collapsed[row.GroupKey] == collapse {
		return false
	}
	m.collapsed[row.GroupKey] = collapse
	m.rebuildRows()
	return true
}

func (m *Model) cycleSince() (tea.Model, tea.Cmd) {
	windows := []time.Duration{
		24 * time.Hour,
		7 * 24 * time.Hour,
		30 * 24 * time.Hour,
		0, // all history
	}
	next := windows[0]
	for i, w := range windows {
		if m.since == w {
			next = windows[(i+1)%len(windows)]
			break
		}
	}
	m.since = next
	var cmds []tea.Cmd
	if sinceWider(m.since, m.discoveredSince) {
		cmds = append(cmds, m.startDiscovery())
	}
	m.rebuildRows()
	cmds = append(cmds, m.schedulePreview())
	if m.needsDeepSearch() {
		cmds = append(cmds, m.scheduleDeepSearch())
	}
	return m, tea.Batch(cmds...)
}

func sinceWider(want, have time.Duration) bool {
	if have == 0 {
		return false
	}
	return want == 0 || want > have
}

func (m *Model) cycleHarness() {
	for i, h := range HarnessOrder {
		if strings.EqualFold(m.harness, h) {
			m.harness = HarnessOrder[(i+1)%len(HarnessOrder)]
			return
		}
	}
	m.harness = ""
}

func (m *Model) cycleViewMode() {
	m.viewMode = (m.viewMode + 1) % 3
}

func (m *Model) cycleSortMode() {
	m.sortExplicit = true
	m.sortMode = (m.sortMode + 1) % 3
}

func (m *Model) cyclePreviewTab(delta int) {
	n := int(m.previewTab) + delta
	if n < 0 {
		n = 2
	}
	m.previewTab = PreviewTab(n % 3)
	m.fileCursor = 0
}

func (m *Model) setToast(text string) tea.Cmd {
	m.toastSeq++
	seq := m.toastSeq
	m.toastText = text
	return tea.Tick(toastDuration, func(time.Time) tea.Msg {
		return toastClearMsg{seq: seq}
	})
}

// --- Background Commands (Tier 0, Tier 1, Tier 2) ---

func (m *Model) startDiscovery() tea.Cmd {
	if m.backend == nil {
		return nil
	}
	if m.discoverCancel != nil {
		m.discoverCancel()
	}
	m.discoverGen++
	gen := m.discoverGen
	dctx, cancel := context.WithCancel(m.ctx)
	m.discoverCancel = cancel
	m.discovering = true
	m.discoverStart = time.Now()

	effectiveSince := m.filterState().EffectiveSince()
	if sinceWider(effectiveSince, m.discoveredSince) || len(m.sessions) == 0 {
		m.discoveredSince = effectiveSince
	}
	opts := DiscoverOpts{
		Since:            m.discoveredSince,
		Harness:          "", // discover all harnesses once so Ctrl-H switching is instant
		IncludeSubagents: m.includeSubagents || m.viewMode == ViewTree,
	}

	batchCh := make(chan discoveryBatchMsg, 16)
	m.discoverCh = batchCh
	backend := m.backend

	go func() {
		defer close(batchCh)
		rawCh := make(chan Session, 128)
		errCh := make(chan error, 1)
		go func() {
			errCh <- backend.Discover(dctx, opts, rawCh)
			close(rawCh)
		}()

		var buf []Session
		ticker := time.NewTicker(discoveryBatchInterval)
		defer ticker.Stop()

		flush := func() {
			if len(buf) == 0 {
				return
			}
			out := make([]Session, len(buf))
			copy(out, buf)
			buf = buf[:0]
			select {
			case batchCh <- discoveryBatchMsg{gen: gen, sessions: out}:
			case <-dctx.Done():
			}
		}

		for {
			select {
			case <-dctx.Done():
				return
			case s, ok := <-rawCh:
				if !ok {
					flush()
					_ = <-errCh
					return
				}
				buf = append(buf, s)
				if len(buf) >= discoveryBatchSize {
					flush()
				}
			case <-ticker.C:
				flush()
			}
		}
	}()

	return m.waitDiscoveryBatch(gen, batchCh)
}

func (m *Model) waitDiscoveryBatch(gen int, ch <-chan discoveryBatchMsg) tea.Cmd {
	return func() tea.Msg {
		batch, ok := <-ch
		if !ok {
			return discoveryDoneMsg{gen: gen}
		}
		return batch
	}
}

func (m *Model) scheduleEnrich() tea.Cmd {
	if m.backend == nil || len(m.rows) == 0 || m.enrichActive >= m.maxEnrich {
		return nil
	}
	vis := m.listVisibleHeight()
	if vis <= 0 {
		vis = 20
	}
	end := m.listOffset + vis + 5
	if end > len(m.rows) {
		end = len(m.rows)
	}
	start := m.listOffset
	if start < 0 {
		start = 0
	}

	var cmds []tea.Cmd
	tryEnqueue := func(s *Session) {
		if s == nil || s.Enriched || m.enrichInFlight[s.FullPath] || m.enrichActive >= m.maxEnrich {
			return
		}
		m.enrichInFlight[s.FullPath] = true
		m.enrichActive++
		copyS := *s
		backend := m.backend
		ctx := m.ctx
		cmds = append(cmds, func() tea.Msg {
			enriched, err := backend.Enrich(ctx, copyS)
			return enrichDoneMsg{path: copyS.FullPath, session: enriched, err: err}
		})
	}

	// Prioritize visible viewport rows first.
	for i := start; i < end && m.enrichActive < m.maxEnrich; i++ {
		tryEnqueue(m.rows[i].Session)
	}
	// Then enrich top rows if slots remain.
	for i := 0; i < start && i < 20 && m.enrichActive < m.maxEnrich; i++ {
		tryEnqueue(m.rows[i].Session)
	}
	return tea.Batch(cmds...)
}

func (m *Model) schedulePreview() tea.Cmd {
	return m.schedulePreviewWithDelay(previewDebounceDelay)
}

func (m *Model) schedulePreviewImmediate() tea.Cmd {
	return m.schedulePreviewWithDelay(0)
}

func (m *Model) schedulePreviewWithDelay(delay time.Duration) tea.Cmd {
	if m.backend == nil {
		return nil
	}
	s := m.selectedSession()
	if s == nil {
		m.preview = nil
		m.previewLoading = false
		m.setPreviewContent("")
		return nil
	}
	if m.layoutMode() == layoutCompact && !m.showPreviewCompact {
		return nil
	}

	query := ""
	if m.grepMode || m.parsedQuery.HasDeepOperators() {
		query = m.contentSearchQuery()
	}
	key := previewCacheKey{
		path:        s.FullPath,
		modUnixNano: s.Modified.UnixNano(),
		tab:         m.previewTab,
		query:       query,
	}
	if cached, ok := m.previewCache.get(key); ok {
		m.previewLoading = false
		m.previewErr = ""
		m.applyPreview(cached)
		return nil
	}

	m.previewSeq++
	seq := m.previewSeq
	if m.previewCancel != nil {
		m.previewCancel()
		m.previewCancel = nil
	}
	// Clear stale preview content from a different tab immediately on tab switch.
	if delay == 0 || (m.preview != nil && m.preview.Tab != m.previewTab) {
		m.preview = nil
		m.setPreviewContent("")
	}
	m.previewLoading = true
	if delay <= 0 {
		return m.startPreviewLoad(seq)
	}
	return tea.Tick(delay, func(time.Time) tea.Msg {
		return previewDebounceMsg{seq: seq}
	})
}

func (m *Model) startPreviewLoad(seq int) tea.Cmd {
	s := m.selectedSession()
	if s == nil || m.backend == nil {
		return nil
	}
	if m.previewCancel != nil {
		m.previewCancel()
	}
	pctx, cancel := context.WithCancel(m.ctx)
	m.previewCancel = cancel

	copyS := *s
	tab := m.previewTab
	query := ""
	if m.grepMode || m.parsedQuery.HasDeepOperators() {
		query = m.contentSearchQuery()
	}
	key := previewCacheKey{
		path:        copyS.FullPath,
		modUnixNano: copyS.Modified.UnixNano(),
		tab:         tab,
		query:       query,
	}
	backend := m.backend
	return func() tea.Msg {
		data, err := backend.Preview(pctx, copyS, tab, query)
		if pctx.Err() != nil {
			return nil
		}
		return previewLoadedMsg{seq: seq, key: key, data: data, err: err}
	}
}

func (m *Model) applyPreview(d PreviewData) {
	m.preview = &d
	m.fileCursor = 0
	if idx, ok := m.sessionIndex[d.SessionPath]; ok {
		if d.ResumeCommand != "" {
			m.sessions[idx].ResumeCommand = d.ResumeCommand
		}
		if d.ForkCommand != "" {
			m.sessions[idx].ForkCommand = d.ForkCommand
		}
		if d.TargetMissing {
			m.sessions[idx].TargetMissing = true
		}
	}
	if d.Tab == TabFiles && len(d.Files) > 0 {
		m.renderFilesViewport()
	} else {
		m.setPreviewContent(d.Body)
	}
}

func (m *Model) setPreviewContent(body string) {
	if body == "" {
		m.previewLines = nil
	} else {
		m.previewLines = strings.Split(body, "\n")
	}
	m.previewScroll = 0
}

func (m *Model) scrollPreview(delta int) {
	if len(m.previewLines) == 0 {
		m.previewScroll = 0
		return
	}
	m.previewScroll += delta
	maxScroll := len(m.previewLines) - max(1, m.previewHeight)
	if maxScroll < 0 {
		maxScroll = 0
	}
	if m.previewScroll < 0 {
		m.previewScroll = 0
	}
	if m.previewScroll > maxScroll {
		m.previewScroll = maxScroll
	}
}

func (m *Model) renderFilesViewport() {
	if m.preview == nil {
		return
	}
	var b strings.Builder
	for i, f := range m.preview.Files {
		prefix := "  "
		if i == m.fileCursor {
			prefix = "▶ "
		}
		kind := f.Kind
		if kind != "" {
			kind = "[" + kind + "] "
		}
		b.WriteString(prefix + kind + f.Label + "\n")
	}
	m.setPreviewContent(b.String())
}

func (m *Model) scheduleDeepSearch() tea.Cmd {
	if m.backend == nil {
		return nil
	}
	m.deepSeq++
	seq := m.deepSeq
	if m.deepCancel != nil {
		m.deepCancel()
		m.deepCancel = nil
	}
	m.deepPending = true
	return tea.Tick(deepSearchDebounce, func(time.Time) tea.Msg {
		return deepDebounceMsg{seq: seq}
	})
}

func (m *Model) startDeepSearch(seq int) tea.Cmd {
	if m.backend == nil {
		return nil
	}
	if m.deepCancel != nil {
		m.deepCancel()
	}
	sctx, cancel := context.WithCancel(m.ctx)
	m.deepCancel = cancel

	fs := m.filterState()
	opts := DeepSearchOpts{
		Query:            m.contentSearchQuery(),
		Has:              m.parsedQuery.Has,
		Cmd:              m.parsedQuery.Cmd,
		Result:           m.parsedQuery.Result,
		Wrote:            m.parsedQuery.Wrote,
		Since:            fs.EffectiveSince(),
		Harness:          fs.EffectiveHarness(),
		Dir:              m.parsedQuery.Dir,
		IncludeSubagents: fs.EffectiveSubagents(),
	}
	if opts.Dir == "" {
		opts.Dir = m.cfg.Dir
	}
	backend := m.backend
	return func() tea.Msg {
		hits, err := backend.DeepSearch(sctx, opts)
		if sctx.Err() != nil {
			return nil
		}
		return deepSearchDoneMsg{seq: seq, hits: hits, err: err}
	}
}

func (m *Model) scheduleVisibleSparklines() tea.Cmd {
	if m.backend == nil || (!m.grepMode && !m.parsedQuery.HasDeepOperators()) {
		return nil
	}
	query := m.contentSearchQuery()
	if query == "" {
		return nil
	}
	vis := m.listVisibleHeight()
	end := m.listOffset + vis
	if end > len(m.rows) {
		end = len(m.rows)
	}
	var cmds []tea.Cmd
	for i := m.listOffset; i < end && i >= 0; i++ {
		s := m.rows[i].Session
		if s == nil || m.sparklines[s.FullPath] != "" || m.sparkFlight[s.FullPath] {
			continue
		}
		m.sparkFlight[s.FullPath] = true
		copyS := *s
		backend := m.backend
		ctx := m.ctx
		cmds = append(cmds, func() tea.Msg {
			sp := backend.Sparkline(ctx, copyS, query)
			return sparklineDoneMsg{query: query, path: copyS.FullPath, spark: sp}
		})
	}
	return tea.Batch(cmds...)
}

func (m *Model) runRunningScan() tea.Cmd {
	if m.backend == nil || len(m.sessions) == 0 {
		return nil
	}
	snapshot := make([]Session, len(m.sessions))
	copy(snapshot, m.sessions)
	backend := m.backend
	ctx := m.ctx
	return func() tea.Msg {
		return runningLoadedMsg{running: backend.Running(ctx, snapshot)}
	}
}

func (m *Model) scheduleRunningTick() tea.Cmd {
	return tea.Tick(runningRefreshInterval, func(time.Time) tea.Msg {
		return runningTickMsg{}
	})
}
