// Command ccrender renders a single coding-agent session in the pager.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"time"

	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/tmc/cc"
	"github.com/tmc/cc/ccpaths"
	"github.com/tmc/cc/internal/antigravityread"
	"github.com/tmc/cc/internal/ccfmt"
	"github.com/tmc/cc/internal/nacread"
	"github.com/tmc/cc/internal/opencoderead"
	"github.com/tmc/cc/internal/sessionview"
	"github.com/tmc/cc/internal/transcript"
)

var (
	formatFlag = flag.String("format", "", "Delegate to ccfmt with this format instead of the TUI")
	followFlag = flag.Bool("follow", false, "Tail the session file for new entries (TUI only)")
	tuiFlag    = flag.Bool("tui", false, "Use the built-in viewport instead of the pager")
	tsFlag     = flag.Bool("timestamps", false, "Start with per-entry timestamps shown")
	expandFlag = flag.Bool("expand", false, "Start with folded output (tool results, Explored groups) expanded")
	maxFlag    = flag.Int("max", 2000, "Render at most the last N entries (0 = no limit)")
	sinceFlag  = flag.String("since", "30d", "How far back to search when resolving an ID")
	searchFlag = flag.String("search", "", "Open the pager at the first match of this pattern")
)

func main() {
	flag.Parse()
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "ccrender: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	if flag.NArg() != 1 {
		return fmt.Errorf("usage: ccrender [flags] SESSION_ID_OR_PATH")
	}
	file, err := resolve(flag.Arg(0))
	if err != nil {
		return err
	}

	// On a terminal the transcript goes through the pager, which already has
	// the navigation a reader wants (search, marks, line jumps). The viewport
	// owns what a pager cannot do: follow a live session. A piped stdout gets
	// the same text with no pager at all, so the two stay in lockstep.
	opts := sessionview.Options{
		Timestamps: *tsFlag,
		Expand:     *expandFlag,
		Max:        *maxFlag,
		Search:     *searchFlag,
	}
	format := *formatFlag
	if format == "" {
		if *followFlag || *tuiFlag {
			return runTUI(file)
		}
		return sessionview.Page(context.Background(), file, opts)
	}
	// Batch formats belong to ccfmt, which ccrender calls rather than runs:
	// the formatter is linked in already, and a subprocess would need ccfmt
	// on $PATH to do the same work.
	fmtOpts := ccfmt.Default()
	fmtOpts.Format = format
	fmtOpts.Timestamps = *tsFlag
	fmtOpts.Since = *sinceFlag
	f, err := ccfmt.New(fmtOpts)
	if err != nil {
		return err
	}
	return f.Format(os.Stdout, []string{file})
}

func runTUI(file string) error {
	m, err := newModel(file)
	if err != nil {
		return err
	}
	_, err = tea.NewProgram(m, tea.WithAltScreen()).Run()
	return err
}

// resolve maps arg to a session file: an existing path is used as-is, and
// anything else is treated as a session ID (or ID prefix) to look up, first
// in the fast index and then by scanning session filenames.
func resolve(arg string) (string, error) {
	since, err := ccpaths.ParseDuration(*sinceFlag)
	if err != nil {
		return "", fmt.Errorf("parse -since: %w", err)
	}
	return cc.ResolveSessionFile(context.Background(), arg, since)
}

// --- TUI ---

var (
	titleStyle = lipgloss.NewStyle().Bold(true)
	dimStyle   = lipgloss.NewStyle().Faint(true)
)

type model struct {
	file             string
	entries          []cc.Entry
	tail             *cc.Tail
	parent, children []cc.Entry
	files            []fileStamp
	viewport         viewport.Model
	timestamps       bool
	expand           bool
	follow           bool
	width            int
	height           int
	ready            bool
}

type tickMsg struct{}

func newModel(file string) (model, error) {
	m := model{
		file:       file,
		timestamps: *tsFlag,
		expand:     *expandFlag,
		follow:     *followFlag,
	}
	switch cc.Harness(file) {
	case "claude", "codex":
		tail, err := cc.NewTail(file)
		if err != nil {
			return model{}, err
		}
		m.tail = tail
		m.children, err = cc.ReadSubagents(context.Background(), file)
		if err != nil {
			return model{}, err
		}
	}
	_, err := m.refresh(context.Background())
	return m, err
}

type fileStamp struct {
	path string
	size int64
	mod  time.Time
}

// A worker can respond while the coordinator's transcript stays unchanged.
// Watch the files under logs rather than the conversation directory's size.
func sessionFiles(ctx context.Context, file string) ([]fileStamp, error) {
	var files []fileStamp
	add := func(path string) error {
		info, err := os.Stat(path)
		if err != nil {
			return err
		}
		files = append(files, fileStamp{path, info.Size(), info.ModTime()})
		return nil
	}
	db, _, ok := nacread.Split(file)
	if !ok {
		db, _, ok = opencoderead.DatabasePath(file)
	}
	if ok {
		if err := add(db); err != nil {
			return nil, err
		}
		// A commit can change only the write-ahead log.
		if err := add(db + "-wal"); err != nil && !os.IsNotExist(err) {
			return nil, err
		}
		return files, nil
	}
	if !antigravityread.IsSessionPath(file) {
		err := add(file)
		return files, err
	}
	dir := antigravityread.SessionDir(file)
	workers, err := antigravityread.SubagentFiles(ctx, dir)
	if err != nil {
		return nil, err
	}
	for _, path := range append(workers, file) {
		dir := antigravityread.SessionDir(path)
		if path == dir {
			path, _ = antigravityread.TranscriptFile(dir)
			if path == "" {
				path = dir
			}
		}
		if chunks := antigravityread.ChunkDir(path); chunks != "" {
			parts, err := os.ReadDir(chunks)
			if err != nil {
				return nil, err
			}
			for _, part := range parts {
				if err := add(filepath.Join(chunks, part.Name())); err != nil {
					return nil, err
				}
			}
			continue
		}
		if err := add(path); err != nil {
			return nil, err
		}
		if filepath.Base(path) == "transcript_full.jsonl" {
			if err := add(filepath.Join(filepath.Dir(path), "transcript.jsonl")); err != nil && !os.IsNotExist(err) {
				return nil, err
			}
		}
	}
	return files, nil
}

func (m *model) refresh(ctx context.Context) (bool, error) {
	if m.tail == nil {
		files, err := sessionFiles(ctx, m.file)
		if err != nil {
			return false, err
		}
		// An OpenCode JSON tree can rewrite a part without touching
		// its session file. SQLite changes are covered by sessionFiles.
		_, _, db := opencoderead.DatabasePath(m.file)
		if m.files != nil && slices.Equal(m.files, files) && (db || cc.Harness(m.file) != "opencode") {
			return false, nil
		}
		entries, err := cc.ReadFileWithSubagents(ctx, m.file)
		if err != nil {
			return false, err
		}
		m.entries, m.files = entries, files
		return true, nil
	}

	update, err := m.tail.Poll(ctx)
	if errors.Is(err, cc.ErrTailInvalid) {
		m.tail.Reset()
		update, err = m.tail.Poll(ctx)
	}
	if err != nil {
		return false, err
	}
	if !update.Replace && len(update.Revisions) == 0 && len(update.Entries) == 0 {
		return false, nil
	}
	// A revision's index is relative to the parent, before merging the
	// worker entries in timestamp order.
	if update.Replace {
		m.parent = nil
	}
	for _, r := range update.Revisions {
		m.parent[r.Index] = r.Entry
	}
	m.parent = append(m.parent, update.Entries...)
	m.entries = m.parent
	if len(m.children) != 0 {
		m.entries = slices.Concat(m.parent, m.children)
		sort.SliceStable(m.entries, func(i, j int) bool { return m.entries[i].Timestamp.Before(m.entries[j].Timestamp) })
	}
	return true, nil
}

func tick() tea.Cmd {
	return tea.Tick(500*time.Millisecond, func(time.Time) tea.Msg { return tickMsg{} })
}

func (m model) Init() tea.Cmd {
	if m.follow {
		return tick()
	}
	return nil
}

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		if !m.ready {
			m.viewport = viewport.New(msg.Width, msg.Height-2)
			m.viewport.SetContent(m.render())
			m.viewport.GotoBottom()
			m.ready = true
		} else {
			m.viewport.Width = msg.Width
			m.viewport.Height = msg.Height - 2
			m.viewport.SetContent(m.render())
		}
		return m, nil

	case tickMsg:
		if !m.follow {
			return m, nil
		}
		if changed, err := m.refresh(context.Background()); err == nil && changed {
			atBottom := m.viewport.AtBottom()
			m.viewport.SetContent(m.render())
			if atBottom {
				m.viewport.GotoBottom()
			}
		}
		return m, tick()

	case tea.KeyMsg:
		switch msg.String() {
		case "q", "esc", "ctrl+c":
			return m, tea.Quit
		case "g":
			m.viewport.GotoTop()
			return m, nil
		case "G":
			m.viewport.GotoBottom()
			return m, nil
		case "t":
			m.timestamps = !m.timestamps
			m.viewport.SetContent(m.render())
			return m, nil
		case "ctrl+o":
			// ctrl+o expands folded output, matching the native TUIs.
			m.expand = !m.expand
			atBottom := m.viewport.AtBottom()
			m.viewport.SetContent(m.render())
			if atBottom {
				m.viewport.GotoBottom()
			}
			return m, nil
		case "f":
			m.follow = !m.follow
			if m.follow {
				return m, tick()
			}
			return m, nil
		}
	}
	var cmd tea.Cmd
	m.viewport, cmd = m.viewport.Update(msg)
	return m, cmd
}

func (m model) render() string {
	entries := m.entries
	if *maxFlag > 0 && len(entries) > *maxFlag {
		entries = entries[len(entries)-*maxFlag:]
	}
	return transcript.Render(entries, transcript.Options{
		Timestamps: m.timestamps,
		Expand:     m.expand,
		Width:      m.width,
		Style:      transcript.StyleFor(cc.Harness(m.file)),
	})
}

func (m model) View() string {
	if !m.ready {
		return "loading…"
	}
	mode := ""
	if m.follow {
		mode = " · following"
	}
	header := titleStyle.Render(fmt.Sprintf("%s · %d entries%s", m.file, len(m.entries), mode))
	footer := dimStyle.Render("↑/↓ scroll · g/G top/bottom · ctrl+o expand · t timestamps · f follow · q quit")
	return fmt.Sprintf("%s\n%s\n%s", header, m.viewport.View(), footer)
}
