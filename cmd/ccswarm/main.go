package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"
	"unicode"

	"github.com/tmc/cc"
	"github.com/tmc/cc/ccswarm"
	"github.com/tmc/cc/ccusage"
	"github.com/tmc/cc/internal/antigravityread"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	if err := run(ctx, os.Args[1:], ccswarm.Options{}, os.Stdout, os.Stderr); err != nil {
		var exitErr *exitError
		if errors.As(err, &exitErr) {
			if exitErr.msg != "" {
				fmt.Fprintf(os.Stderr, "ccswarm: %s\n", exitErr.msg)
			}
			os.Exit(exitErr.code)
		}
		fmt.Fprintf(os.Stderr, "ccswarm: %v\n", err)
		os.Exit(1)
	}
}

type exitError struct {
	code int
	msg  string
}

func (e *exitError) Error() string { return e.msg }

func run(ctx context.Context, args []string, baseOpts ccswarm.Options, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		printUsage(stderr)
		return &exitError{code: 2}
	}
	sub := args[0]
	rest := args[1:]
	switch sub {
	case "-h", "-help", "--help", "help":
		printUsage(stdout)
		return nil
	case "list", "ls":
		return cmdList(ctx, rest, baseOpts, stdout, stderr)
	case "show":
		return cmdShow(ctx, rest, baseOpts, stdout, stderr)
	case "models":
		return cmdModels(ctx, rest, baseOpts, stdout, stderr)
	case "board", "feed":
		return cmdBoard(ctx, rest, baseOpts, stdout, stderr)
	case "messages", "inbox":
		return cmdMessages(ctx, rest, baseOpts, stdout, stderr)
	case "activity":
		return cmdActivity(ctx, rest, baseOpts, stdout, stderr)
	case "work":
		return cmdWork(ctx, rest, baseOpts, stdout, stderr)
	case "search":
		return cmdSearch(ctx, rest, baseOpts, stdout, stderr)
	case "dot":
		return cmdDot(ctx, rest, baseOpts, stdout, stderr)
	default:
		printUsage(stderr)
		return &exitError{code: 2, msg: fmt.Sprintf("unknown subcommand %q", sub)}
	}
}

func printUsage(w io.Writer) {
	fmt.Fprintln(w, `usage: ccswarm <subcommand> [flags]

subcommands:
  list [-since 7d] [-backend all|antigravity|claude] [-dir DIR] [-json]
  show <swarm> [-json]      JSON includes board activity and member inboxes
  models <swarm> [-member NAME] [-json]   responses, model changes and errors
  board <swarm> [-since N] [-mentions NAME] [-agent NAME] [-trace] [-follow] [-json]   (alias: feed)
  messages <swarm> [-member NAME] [-kind KIND] [-full] [-json]   (alias: inbox)
  activity <swarm> [-member NAME] [-json]   board, status, plan and direct sends
  work <swarm> [-json]
  search <query> [-since 7d] [-backend all|antigravity|claude] [-dir DIR] [-json]
  dot <swarm> [-json]`)
}

// parseInterspersed parses flags even when positional arguments appear before
// or between flags (e.g. "ccswarm show my-swarm -json").
func parseInterspersed(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for len(args) > 0 {
		if args[0] == "--" {
			pos = append(pos, args[1:]...)
			break
		}
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		rest := fs.Args()
		if len(rest) == 0 {
			break
		}
		pos = append(pos, rest[0])
		args = rest[1:]
	}
	return pos, nil
}

func parseBackend(s string) (string, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "all":
		return "", nil
	case "antigravity", "claude":
		return strings.ToLower(strings.TrimSpace(s)), nil
	default:
		return "", fmt.Errorf("invalid backend %q (want all, antigravity, or claude)", s)
	}
}

func parseSince(s string, now time.Time) (time.Time, error) {
	s = strings.TrimSpace(strings.ToLower(s))
	if s == "" || s == "0" || s == "all" {
		return time.Time{}, nil
	}
	if strings.HasSuffix(s, "d") {
		n, err := strconv.ParseFloat(strings.TrimSuffix(s, "d"), 64)
		if err != nil || n < 0 {
			return time.Time{}, fmt.Errorf("invalid duration %q", s)
		}
		if n == 0 {
			return time.Time{}, nil
		}
		return now.Add(-time.Duration(n * float64(24*time.Hour))), nil
	}
	if strings.HasSuffix(s, "w") {
		n, err := strconv.ParseFloat(strings.TrimSuffix(s, "w"), 64)
		if err != nil || n < 0 {
			return time.Time{}, fmt.Errorf("invalid duration %q", s)
		}
		if n == 0 {
			return time.Time{}, nil
		}
		return now.Add(-time.Duration(n * float64(7*24*time.Hour))), nil
	}
	d, err := time.ParseDuration(s)
	if err != nil || d < 0 {
		return time.Time{}, fmt.Errorf("invalid duration %q", s)
	}
	if d == 0 {
		return time.Time{}, nil
	}
	return now.Add(-d), nil
}

func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func cmdList(ctx context.Context, args []string, baseOpts ccswarm.Options, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("list", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		sinceStr = fs.String("since", "7d", "only include swarms active within this duration (0 or all for everything)")
		backend  = fs.String("backend", "all", "backend filter: all, antigravity, or claude")
		dir      = fs.String("dir", "", "explicit swarm, brain, or team directory")
		asJSON   = fs.Bool("json", false, "output JSON")
	)
	if _, err := parseInterspersed(fs, args); err != nil {
		return &exitError{code: 2}
	}

	b, err := parseBackend(*backend)
	if err != nil {
		return &exitError{code: 2, msg: err.Error()}
	}
	since, err := parseSince(*sinceStr, time.Now())
	if err != nil {
		return &exitError{code: 2, msg: err.Error()}
	}

	opts := baseOpts
	opts.Backend = b
	opts.Since = since
	if *dir != "" {
		opts.Dir = *dir
	}

	swarms, err := ccswarm.Discover(ctx, opts)
	if err != nil {
		return err
	}
	if swarms == nil {
		swarms = []ccswarm.Swarm{}
	}
	if *asJSON {
		return writeJSON(stdout, swarms)
	}
	if len(swarms) == 0 {
		fmt.Fprintln(stdout, "no swarms found")
		return nil
	}

	tw := tabwriter.NewWriter(stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tBACKEND\tMEMBERS\tMSGS\tUPDATED\tTITLE")
	now := time.Now()
	for _, s := range swarms {
		title := s.Title
		if title == "" && s.Workspace != "" {
			title = filepath.Base(s.Workspace)
		}
		if title == "" {
			title = "-"
		}
		t := s.UpdatedAt
		if t.IsZero() {
			t = s.CreatedAt
		}
		fmt.Fprintf(tw, "%s\t%s\t%d\t%d\t%s\t%s\n",
			s.ID, s.Backend, len(s.Members), len(s.Messages), formatAge(now, t), title)
	}
	return tw.Flush()
}

func cmdShow(ctx context.Context, args []string, baseOpts ccswarm.Options, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("show", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "output JSON")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return &exitError{code: 2}
	}
	if len(pos) != 1 {
		return &exitError{code: 2, msg: "usage: ccswarm show <swarm> [-json]"}
	}

	baseOpts.Models = true
	baseOpts.Activity = *asJSON
	baseOpts.Inbox = *asJSON
	s, err := ccswarm.Read(ctx, pos[0], baseOpts)
	if err != nil {
		return err
	}
	if *asJSON {
		return writeJSON(stdout, s)
	}

	fmt.Fprintf(stdout, "Swarm:       %s\n", s.ID)
	if s.Title != "" {
		fmt.Fprintf(stdout, "Title:       %s\n", s.Title)
	}
	fmt.Fprintf(stdout, "Backend:     %s\n", s.Backend)
	if s.Workspace != "" {
		fmt.Fprintf(stdout, "Workspace:   %s\n", s.Workspace)
	}
	if s.CoordinatorID != "" {
		fmt.Fprintf(stdout, "Coordinator: %s\n", s.CoordinatorID)
	}
	if !s.CreatedAt.IsZero() {
		fmt.Fprintf(stdout, "Created:     %s\n", s.CreatedAt.Local().Format(time.RFC3339))
	}
	if !s.UpdatedAt.IsZero() {
		fmt.Fprintf(stdout, "Updated:     %s\n", s.UpdatedAt.Local().Format(time.RFC3339))
	}
	if s.Goal != "" {
		fmt.Fprintf(stdout, "Goal:        %s\n", s.Goal)
	}

	if s.Backend == "antigravity" {
		fmt.Fprintf(stdout, "Board:       %d posts, head #%d\n", len(s.Messages), s.BoardHead)
	}
	fmt.Fprintf(stdout, "\nMembers (%d):\n", len(s.Members))
	if len(s.Members) > 0 {
		tw := tabwriter.NewWriter(stdout, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "  NAME\tROLE\tSTATE\tROSTER\tRESPONSES\tREAD/POST\tWAKE")
		for _, m := range s.Members {
			state := m.State
			if m.Killed {
				state = "killed"
			} else if state == "" {
				state = "-"
			}
			if (m.Liveness == "killed") != (state == "killed") && m.Liveness != "" {
				// The runtime's subagent state disagrees with the roster,
				// e.g. a RUNNING member whose conversation was killed.
				state += "/" + m.Liveness
			}
			model := m.AppliedModel
			if model == "" {
				model = m.Model
			}
			if model == "" {
				model = "-"
			}
			role := m.Role
			if role == "" {
				role = "-"
			}
			wake := m.WakeMode
			if wake == "mentions" || wake == "anything" || wake == "all" {
				wake += fmt.Sprintf(" after #%d", m.WaitSince)
			}
			fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\t%s\t%d/%d\t%s\n",
				m.Name, role, state, model, responseModels(m.ModelRuns, m.TraceError), m.LastReadSeq, m.LastPostSeq, wake)
		}
		if err := tw.Flush(); err != nil {
			return err
		}
	}

	if len(s.Subagents) > 0 {
		fmt.Fprintf(stdout, "\nSubagents (%d)\n", len(s.Subagents))
		for _, m := range s.Subagents {
			fmt.Fprintf(stdout, "  %s (%s) %s %s\n", m.Name, m.SubagentType, m.ConversationID, responseModels(m.ModelRuns, m.TraceError))
		}
	}
	if len(s.Threads) > 0 {
		fmt.Fprintf(stdout, "\nThreads (%d):\n", len(s.Threads))
		for _, t := range s.Threads {
			label := t.Title
			if t.ID != "" && t.ID != t.Title {
				label = t.ID + ": " + t.Title
			}
			if t.Status != "" {
				label += " [" + t.Status + "]"
			}
			fmt.Fprintf(stdout, "  %s\n", label)
			if t.Goal != "" {
				fmt.Fprintf(stdout, "    goal: %s\n", t.Goal)
			}
			if len(t.Members) > 0 {
				fmt.Fprintf(stdout, "    members: %s\n", strings.Join(t.Members, ", "))
			}
		}
	}

	if len(s.Tasks) > 0 {
		fmt.Fprintf(stdout, "\nTasks (%d):\n", len(s.Tasks))
		tw := tabwriter.NewWriter(stdout, 0, 2, 2, ' ', 0)
		fmt.Fprintln(tw, "  ID\tSTATUS\tOWNER\tSUBJECT")
		for _, t := range s.Tasks {
			owner := t.Owner
			if owner == "" {
				owner = "-"
			}
			fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\n", t.ID, t.Status, owner, t.Subject)
		}
		if err := tw.Flush(); err != nil {
			return err
		}
	}

	fmt.Fprintf(stdout, "\nMessages: %d\n", len(s.Messages))
	return nil
}

func cmdBoard(ctx context.Context, args []string, baseOpts ccswarm.Options, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("board", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		trace    = fs.Bool("trace", false, "match posts to transcript steps and response models")
		since    = fs.Int("since", 0, "show messages with seq > N")
		mentions = fs.String("mentions", "", "only posts mentioning this member or @all")
		agent    = fs.String("agent", "", "only posts by this member")
		follow   = fs.Bool("follow", false, "follow board for new messages")
		asJSON   = fs.Bool("json", false, "output JSON (NDJSON when -follow is set)")
	)
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return &exitError{code: 2}
	}
	if len(pos) != 1 {
		return &exitError{code: 2, msg: "usage: ccswarm board <swarm> [-since N] [-mentions NAME] [-agent NAME] [-trace] [-follow] [-json]"}
	}
	target := pos[0]

	opts := baseOpts
	opts.Activity = *trace
	s, err := ccswarm.Read(ctx, target, opts)
	if err != nil {
		return err
	}

	lastSeq := *since
	want := strings.TrimPrefix(*mentions, "@")
	enc := json.NewEncoder(stdout)
	ticker := time.NewTicker(500 * time.Millisecond)
	defer ticker.Stop()
	if s.Directory != "" {
		target = s.Directory
	}
	for {
		selected := make([]ccswarm.Message, 0)
		for _, m := range s.Messages {
			if m.Seq <= lastSeq {
				continue
			}
			lastSeq = m.Seq
			if *agent != "" && m.Agent != *agent {
				continue
			}
			if want != "" && m.To != want && !slices.Contains(m.Mentions, want) && !slices.Contains(m.Mentions, "all") {
				continue
			}
			switch {
			case !*asJSON:
				printBoardMessage(stdout, m)
			case *follow:
				if err := enc.Encode(m); err != nil {
					return err
				}
			default:
				selected = append(selected, m)
			}
		}
		if !*follow {
			if *asJSON {
				return writeJSON(stdout, selected)
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
		next, err := ccswarm.Read(ctx, target, baseOpts)
		if err == nil && *trace && next.Backend == "antigravity" {
			// Do not replay every member transcript on an idle board.
			if next.BoardHead <= lastSeq {
				continue
			}
			next, err = ccswarm.Read(ctx, target, opts)
		}
		if err == nil {
			s = next
		}
	}
}

func printBoardMessage(w io.Writer, m ccswarm.Message) {
	ts := "-"
	if !m.Time.IsZero() {
		ts = m.Time.Local().Format("15:04:05")
	}
	meta := ""
	if m.Kind != "" {
		meta += " [" + m.Kind + "]"
	}
	if m.Step != nil {
		meta += fmt.Sprintf(" [step %d", *m.Step)
		if m.Model != "" {
			meta += " " + m.Model
		}
		if m.MatchedBy == "text" {
			meta += ", text match, no acknowledgment"
		}
		meta += "]"
	}
	if m.To != "" {
		meta += " -> " + m.To
	}
	fmt.Fprintf(w, "#%d %s %s%s: %s\n", m.Seq, ts, m.Agent, meta, strings.TrimSpace(m.Text))
}

type workReport struct {
	SwarmID string       `json:"swarm_id"`
	Title   string       `json:"title,omitempty"`
	Backend string       `json:"backend"`
	Members []memberWork `json:"members"`
	Totals  workTotals   `json:"totals"`
}

type memberWork struct {
	SubagentType   string             `json:"subagent_type,omitempty"`
	ConversationID string             `json:"conversation_id,omitempty"`
	ForkedFromID   string             `json:"forked_from_id,omitempty"`
	InheritedSteps int                `json:"inherited_steps,omitempty"`
	Name           string             `json:"name"`
	Role           string             `json:"role,omitempty"`
	SessionPath    string             `json:"session_path,omitempty"`
	ModelRuns      []ccusage.ModelRun `json:"model_runs,omitempty"`
	Requests       int                `json:"requests"`
	Input          int                `json:"input_tokens"`
	CacheRead      int                `json:"cache_read_tokens"`
	CacheCreate    int                `json:"cache_create_tokens"`
	Output         int                `json:"output_tokens"`
	TotalTokens    int                `json:"total_tokens"`
	ToolCalls      int                `json:"tool_calls"`
	Tools          map[string]int     `json:"tools,omitempty"`
	FilesWritten   []string           `json:"files_written,omitempty"`
	Error          string             `json:"error,omitempty"`
}

type workTotals struct {
	Requests    int `json:"requests"`
	Input       int `json:"input_tokens"`
	CacheRead   int `json:"cache_read_tokens"`
	CacheCreate int `json:"cache_create_tokens"`
	Output      int `json:"output_tokens"`
	TotalTokens int `json:"total_tokens"`
	ToolCalls   int `json:"tool_calls"`
	Files       int `json:"files_written"`
}

func cmdWork(ctx context.Context, args []string, baseOpts ccswarm.Options, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("work", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "output JSON")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return &exitError{code: 2}
	}
	if len(pos) != 1 {
		return &exitError{code: 2, msg: "usage: ccswarm work <swarm> [-json]"}
	}

	s, err := ccswarm.Read(ctx, pos[0], baseOpts)
	if err != nil {
		return err
	}

	rep := workReport{
		SwarmID: s.ID,
		Title:   s.Title,
		Backend: s.Backend,
		Members: make([]memberWork, 0, len(s.Members)),
	}
	uniqueFiles := make(map[string]bool)

	for m := range s.Participants() {
		mw := memberWork{
			SubagentType: m.SubagentType, ConversationID: m.ConversationID,
			Name:        m.Name,
			Role:        m.Role,
			SessionPath: m.SessionPath,
		}
		if m.TraceError != "" {
			mw.Error = m.TraceError
		} else if m.SessionPath == "" {
			mw.Error = "no transcript"
		} else {
			entries, err := cc.ReadFile(ctx, antigravityread.SessionDir(m.SessionPath))
			if err != nil {
				mw.Error = err.Error()
			} else {
				agent := cc.Harness(m.SessionPath)
				if agent == "unknown" || agent == "" {
					agent = s.Backend
				}
				if s.Backend == "antigravity" && len(entries) > 0 {
					n := len(entries)
					mw.ForkedFromID = strings.TrimPrefix(entries[0].ForkedFromID, "ag-")
					entries = cc.OwnEntries(entries)
					mw.InheritedSteps = n - len(entries)
				}
				mw.ModelRuns = ccusage.ModelRuns(agent, entries)
				for _, r := range mw.ModelRuns {
					mw.Requests += r.Requests
					mw.Input += r.Input
					mw.CacheRead += r.CacheRead
					mw.CacheCreate += r.CacheCreate
					mw.Output += r.Output
					mw.TotalTokens += r.TotalTokens
				}
				mw.Tools, mw.ToolCalls, mw.FilesWritten = analyzeEntries(entries)
			}
		}
		rep.Members = append(rep.Members, mw)
		rep.Totals.Requests += mw.Requests
		rep.Totals.Input += mw.Input
		rep.Totals.CacheRead += mw.CacheRead
		rep.Totals.CacheCreate += mw.CacheCreate
		rep.Totals.Output += mw.Output
		rep.Totals.TotalTokens += mw.TotalTokens
		rep.Totals.ToolCalls += mw.ToolCalls
		for _, f := range mw.FilesWritten {
			uniqueFiles[f] = true
		}
	}
	rep.Totals.Files = len(uniqueFiles)

	if *asJSON {
		return writeJSON(stdout, rep)
	}

	fmt.Fprintf(stdout, "Swarm: %s", rep.SwarmID)
	if rep.Title != "" {
		fmt.Fprintf(stdout, " (%s)", rep.Title)
	}
	fmt.Fprintln(stdout)

	tw := tabwriter.NewWriter(stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(tw, "MEMBER\tREQS\tINPUT\tCACHE_READ\tCACHE_NEW\tOUTPUT\tTOTAL\tTOOLS\tFILES\tRESPONSES")
	for _, mw := range rep.Members {
		fmt.Fprintf(tw, "%s\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%s\n",
			mw.Name, mw.Requests, mw.Input, mw.CacheRead, mw.CacheCreate,
			mw.Output, mw.TotalTokens, mw.ToolCalls, len(mw.FilesWritten), responseModels(mw.ModelRuns, mw.Error))
	}
	fmt.Fprintf(tw, "TOTAL\t%d\t%d\t%d\t%d\t%d\t%d\t%d\t%d\n",
		rep.Totals.Requests, rep.Totals.Input, rep.Totals.CacheRead, rep.Totals.CacheCreate,
		rep.Totals.Output, rep.Totals.TotalTokens, rep.Totals.ToolCalls, rep.Totals.Files)
	if err := tw.Flush(); err != nil {
		return err
	}

	for _, mw := range rep.Members {
		if mw.Error != "" {
			fmt.Fprintf(stdout, "\n%s: error reading %s: %v\n", mw.Name, mw.SessionPath, mw.Error)
		}
		if len(mw.FilesWritten) > 0 {
			fmt.Fprintf(stdout, "\n%s wrote (%d):\n", mw.Name, len(mw.FilesWritten))
			for _, f := range mw.FilesWritten {
				fmt.Fprintf(stdout, "  %s\n", f)
			}
		}
	}
	return nil
}

var writeToolNames = map[string]bool{
	"Write":                      true,
	"Edit":                       true,
	"MultiEdit":                  true,
	"NotebookEdit":               true,
	"write_to_file":              true,
	"write_file":                 true,
	"edit_file":                  true,
	"replace_file_content":       true,
	"multi_replace_file_content": true,
}

func analyzeEntries(entries []cc.Entry) (tools map[string]int, totalCalls int, files []string) {
	tools = make(map[string]int)
	seen := make(map[string]bool)
	addFile := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" || seen[p] {
			return
		}
		seen[p] = true
		files = append(files, p)
	}

	for _, e := range entries {
		if e.Message == nil || e.Type == "api-request-blob" {
			continue
		}
		for _, tu := range e.Message.ToolUses() {
			totalCalls++
			if tu.Name != "" {
				tools[tu.Name]++
			}
			if tu.Name == "apply_patch" {
				for _, p := range cc.ApplyPatchPaths(tu.PatchText()) {
					addFile(p)
				}
				continue
			}
			if writeToolNames[tu.Name] {
				if p := tu.InputPath(); p != "" {
					addFile(p)
				}
			}
		}
	}
	if len(tools) == 0 {
		tools = nil
	}
	return tools, totalCalls, files
}

type searchHit struct {
	SwarmID   string            `json:"swarm_id"`
	Title     string            `json:"title,omitempty"`
	Backend   string            `json:"backend"`
	Workspace string            `json:"workspace,omitempty"`
	UpdatedAt time.Time         `json:"updated_at,omitempty"`
	Matches   []ccswarm.Message `json:"matches,omitempty"`
}

func cmdSearch(ctx context.Context, args []string, baseOpts ccswarm.Options, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("search", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var (
		sinceStr = fs.String("since", "7d", "only search swarms active within this duration (0 or all for everything)")
		backend  = fs.String("backend", "all", "backend filter: all, antigravity, or claude")
		dir      = fs.String("dir", "", "explicit swarm, brain, or team directory")
		asJSON   = fs.Bool("json", false, "output JSON")
	)
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return &exitError{code: 2}
	}
	if len(pos) == 0 {
		return &exitError{code: 2, msg: "usage: ccswarm search <query> [-since 7d] [-backend all|antigravity|claude] [-dir DIR] [-json]"}
	}
	query := strings.Join(pos, " ")
	qLower := strings.ToLower(query)

	b, err := parseBackend(*backend)
	if err != nil {
		return &exitError{code: 2, msg: err.Error()}
	}
	since, err := parseSince(*sinceStr, time.Now())
	if err != nil {
		return &exitError{code: 2, msg: err.Error()}
	}

	opts := baseOpts
	opts.Backend = b
	opts.Since = since
	if *dir != "" {
		opts.Dir = *dir
	}

	swarms, err := ccswarm.Discover(ctx, opts)
	if err != nil {
		return err
	}

	hits := make([]searchHit, 0)
	for _, s := range swarms {
		metaMatch := containsFold(s.ID, qLower) ||
			containsFold(s.Title, qLower) ||
			containsFold(s.Workspace, qLower)
		if !metaMatch {
			for m := range s.Participants() {
				if containsFold(m.Name, qLower) || containsFold(m.Role, qLower) || containsFold(m.Model, qLower) {
					metaMatch = true
					break
				}
			}
		}
		if !metaMatch {
			for _, t := range s.Tasks {
				if containsFold(t.Subject, qLower) || containsFold(t.Description, qLower) {
					metaMatch = true
					break
				}
			}
		}
		var msgMatches []ccswarm.Message
		for _, msg := range s.Messages {
			if containsFold(msg.Agent, qLower) || containsFold(msg.Text, qLower) {
				msgMatches = append(msgMatches, msg)
			}
		}
		if metaMatch || len(msgMatches) > 0 {
			hits = append(hits, searchHit{
				SwarmID:   s.ID,
				Title:     s.Title,
				Backend:   s.Backend,
				Workspace: s.Workspace,
				UpdatedAt: s.UpdatedAt,
				Matches:   msgMatches,
			})
		}
	}

	if *asJSON {
		return writeJSON(stdout, hits)
	}
	if len(hits) == 0 {
		fmt.Fprintln(stdout, "no matches")
		return nil
	}
	for _, h := range hits {
		label := h.SwarmID
		if h.Title != "" {
			label += " (" + h.Title + ")"
		}
		fmt.Fprintf(stdout, "%s [%s] %d message match(es)\n", label, h.Backend, len(h.Matches))
		for _, m := range h.Matches {
			snippet := strings.ReplaceAll(strings.TrimSpace(m.Text), "\n", " ")
			if len(snippet) > 120 {
				snippet = snippet[:117] + "..."
			}
			fmt.Fprintf(stdout, "  #%d %s: %s\n", m.Seq, m.Agent, snippet)
		}
	}
	return nil
}

func containsFold(s, lowerSub string) bool {
	return strings.Contains(strings.ToLower(s), lowerSub)
}

type dotEdge struct {
	From  string `json:"from"`
	To    string `json:"to"`
	Kind  string `json:"kind"`
	Count int    `json:"count"`
}

type dotReport struct {
	SwarmID string    `json:"swarm_id"`
	Title   string    `json:"title,omitempty"`
	Nodes   []string  `json:"nodes"`
	Edges   []dotEdge `json:"edges"`
	Dot     string    `json:"dot"`
}

func cmdDot(ctx context.Context, args []string, baseOpts ccswarm.Options, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("dot", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "output JSON")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return &exitError{code: 2}
	}
	if len(pos) != 1 {
		return &exitError{code: 2, msg: "usage: ccswarm dot <swarm> [-json]"}
	}

	baseOpts.Inbox = true
	s, err := ccswarm.Read(ctx, pos[0], baseOpts)
	if err != nil {
		return err
	}

	rep := buildDot(s)
	if *asJSON {
		return writeJSON(stdout, rep)
	}
	_, err = io.WriteString(stdout, rep.Dot)
	return err
}

func buildDot(s *ccswarm.Swarm) dotReport {
	nodeSet := make(map[string]ccswarm.Member)
	var nodeOrder []string
	addNode := func(name string, m ccswarm.Member) {
		if name == "" {
			return
		}
		if _, ok := nodeSet[name]; !ok {
			nodeOrder = append(nodeOrder, name)
		}
		nodeSet[name] = m
	}

	coordName := ""
	for m := range s.Participants() {
		addNode(m.Name, *m)
		if m.Role == "coordinator" && coordName == "" {
			coordName = m.Name
		}
	}
	if coordName == "" && s.CoordinatorID != "" {
		coordName = s.CoordinatorID
		if _, ok := nodeSet[coordName]; !ok {
			addNode(coordName, ccswarm.Member{Name: coordName, Role: "coordinator"})
		}
	}
	if coordName == "" {
		for _, m := range s.Messages {
			if m.Agent == "coordinator" {
				coordName = "coordinator"
				addNode(coordName, ccswarm.Member{Name: coordName, Role: "coordinator"})
				break
			}
		}
	}

	type edgeKey struct{ from, to, kind string }
	edgeCounts := make(map[edgeKey]int)

	if coordName != "" {
		for _, m := range s.Subagents {
			edgeCounts[edgeKey{coordName, m.Name, "subagent"}]++
		}
		for _, m := range s.Members {
			if m.Name != coordName {
				edgeCounts[edgeKey{coordName, m.Name, "member"}]++
			}
		}
	}

	for _, msg := range s.Messages {
		if msg.Agent != "" {
			if _, ok := nodeSet[msg.Agent]; !ok {
				addNode(msg.Agent, ccswarm.Member{Name: msg.Agent})
			}
		}
		if msg.To != "" {
			if _, ok := nodeSet[msg.To]; !ok {
				addNode(msg.To, ccswarm.Member{Name: msg.To})
			}
			if msg.Agent != "" && msg.To != msg.Agent {
				edgeCounts[edgeKey{msg.Agent, msg.To, "message"}]++
			}
		}
		targets := msg.Mentions
		if s.Backend != "antigravity" {
			targets = extractMentions(msg.Text, nodeSet)
		}
		for _, target := range targets {
			if _, ok := nodeSet[target]; !ok {
				continue
			}
			if msg.Agent != "" && target != msg.Agent {
				edgeCounts[edgeKey{msg.Agent, target, "mention"}]++
			}
		}
	}

	// An inbox copy is the evidence for a direct delivery. Board
	// notifications and assignment copies are already represented above.
	for _, d := range s.Inbox {
		if d.Kind != "direct" || d.Undelivered || d.From == d.To {
			continue
		}
		if _, ok := nodeSet[d.From]; !ok {
			continue
		}
		if _, ok := nodeSet[d.To]; ok {
			edgeCounts[edgeKey{d.From, d.To, "direct"}]++
		}
	}
	sort.Strings(nodeOrder)
	var edges []dotEdge
	for k, c := range edgeCounts {
		edges = append(edges, dotEdge{From: k.from, To: k.to, Kind: k.kind, Count: c})
	}
	sort.Slice(edges, func(i, j int) bool {
		if edges[i].From != edges[j].From {
			return edges[i].From < edges[j].From
		}
		if edges[i].To != edges[j].To {
			return edges[i].To < edges[j].To
		}
		return edges[i].Kind < edges[j].Kind
	})

	var b strings.Builder
	graphName := s.Title
	if graphName == "" {
		graphName = s.ID
	}
	fmt.Fprintf(&b, "digraph %q {\n", graphName)
	b.WriteString("  rankdir=LR;\n")
	for _, name := range nodeOrder {
		m := nodeSet[name]
		var attrs []string
		if name == coordName || m.Role == "coordinator" {
			attrs = append(attrs, "shape=doubleoctagon", "style=bold")
		} else {
			attrs = append(attrs, "shape=box")
		}
		if m.Killed {
			attrs = append(attrs, "style=dashed")
		}
		fmt.Fprintf(&b, "  %q [%s];\n", name, strings.Join(attrs, " "))
	}
	for _, e := range edges {
		switch e.Kind {
		case "member":
			fmt.Fprintf(&b, "  %q -> %q [style=dashed];\n", e.From, e.To)
		case "message":
			fmt.Fprintf(&b, "  %q -> %q [label=%q];\n", e.From, e.To, fmt.Sprintf("msg x%d", e.Count))
		case "direct":
			fmt.Fprintf(&b, "  %q -> %q [label=%q];\n", e.From, e.To, fmt.Sprintf("direct x%d", e.Count))
		default:
			fmt.Fprintf(&b, "  %q -> %q [label=%q];\n", e.From, e.To, fmt.Sprintf("@ x%d", e.Count))
		}
	}
	b.WriteString("}\n")

	return dotReport{
		SwarmID: s.ID,
		Title:   s.Title,
		Nodes:   nodeOrder,
		Edges:   edges,
		Dot:     b.String(),
	}
}

func extractMentions(text string, known map[string]ccswarm.Member) []string {
	var out []string
	seen := make(map[string]bool)
	for i := 0; i < len(text); i++ {
		if text[i] != '@' {
			continue
		}
		if i > 0 {
			r := rune(text[i-1])
			if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '_' {
				continue
			}
		}
		j := i + 1
		for j < len(text) {
			c := text[j]
			if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '-' || c == '_' {
				j++
			} else {
				break
			}
		}
		name := text[i+1 : j]
		if name == "" || seen[name] {
			continue
		}
		if _, ok := known[name]; ok {
			seen[name] = true
			out = append(out, name)
		}
	}
	return out
}

func formatAge(now, t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	d := now.Sub(t)
	if d < 0 {
		d = 0
	}
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	default:
		return fmt.Sprintf("%dd", int(d.Hours()/24))
	}
}
