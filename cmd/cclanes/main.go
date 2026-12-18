package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/tmc/cc"
	"github.com/tmc/cc/ccpaths"
)

type listFlag []string

func (l *listFlag) String() string     { return strings.Join(*l, ",") }
func (l *listFlag) Set(s string) error { *l = append(*l, s); return nil }

func main() {
	var repos, gates listFlag
	flag.Var(&repos, "repo", "git repository to read lanes from (repeatable; default current directory)")
	flag.Var(&gates, "gates", "directory holding lane gate logs (repeatable)")
	mainRef := flag.String("main", "main", "ref lanes are compared against")
	since := flag.String("since", "24h", "show lanes with a commit or gate write within duration")
	stale := flag.Duration("stale", 2*time.Hour, "flag a non-PASS gate whose log is unchanged for longer")
	running := flag.Duration("running", 10*time.Minute, "treat an unfinished stage written within duration as RUNNING")
	liveWindow := flag.Duration("live", 15*time.Minute, "treat a transcript written within duration as a live session")
	it2JSON := flag.String("it2-json", "", "read it2 session list JSON from `file` instead of running it2")
	noIt2 := flag.Bool("no-it2", false, "do not consult it2; liveness comes from transcripts only")
	jsonOut := flag.Bool("json", false, "print the report as JSON")
	flag.Usage = func() {
		fmt.Fprintf(os.Stderr, "usage: cclanes [flags]\n")
		flag.PrintDefaults()
	}
	flag.Parse()

	d, err := ccpaths.ParseDuration(*since)
	if err != nil {
		fatalf("invalid -since %q: %v", *since, err)
	}
	if len(repos) == 0 {
		repos = listFlag{"."}
	}
	cfg := config{
		repos:      repos,
		main:       *mainRef,
		gateRoots:  gates,
		now:        time.Now(),
		since:      d,
		stale:      *stale,
		running:    *running,
		notesDepth: 30,
		it2:        readIt2,
		transcripts: func() ([]string, error) {
			return cc.FindSessionFiles(context.Background(), *liveWindow, "")
		},
	}
	switch {
	case *noIt2:
		cfg.it2 = nil
	case *it2JSON != "":
		cfg.it2 = func() ([]byte, error) { return os.ReadFile(*it2JSON) }
	}
	if err := run(cfg, *jsonOut, os.Stdout); err != nil {
		fatalf("%v", err)
	}
}

func fatalf(format string, args ...any) {
	fmt.Fprintf(os.Stderr, "cclanes: "+format+"\n", args...)
	os.Exit(1)
}

func run(cfg config, jsonOut bool, w io.Writer) error {
	rep, err := buildReport(cfg)
	if err != nil {
		return err
	}
	if jsonOut {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		return enc.Encode(rep)
	}
	return printText(w, rep)
}

func printText(w io.Writer, rep *Report) error {
	now := rep.Generated
	c := rep.Counts
	fmt.Fprintf(w, "lanes: %d shown of %d found (%d branches, %d detached worktrees in %d repos) plus %d gate-only; active within %s; main %s\n\n",
		c.LanesShown-c.GateOnlyLanes, c.Branches+c.DetachedWorktrees, c.Branches, c.DetachedWorktrees, c.Repos, c.GateOnlyLanes, rep.Since, rep.Main)

	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	multi := c.Repos > 1
	fmt.Fprintln(tw, "LANE\tTIP\tSIG\tAGE\t+/-\tGATE\tRESULT\tGATED\tSESSION\tLIVE")
	for _, l := range rep.Lanes {
		name := l.Name()
		if multi && l.Repo != "" {
			name = l.Repo + ":" + name
		}
		gate, result, gated := "-", "-", "-"
		if g := l.Gate; g != nil {
			gate = g.Lane + "/" + g.Name
			if l.GateBehind > 0 {
				gate += fmt.Sprintf(" (tip+%d)", l.GateBehind)
			}
			result = g.Result
			gated = age(now, g.Modified)
		}
		ab := "-"
		if l.Tip != "" && l.Ahead >= 0 {
			ab = fmt.Sprintf("+%d/-%d", l.Ahead, l.Behind)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			name, short(l.Tip, 10), dash(l.Sig), age(now, l.TipTime), ab,
			gate, result, gated, noteString(l.Note), l.Live.String())
	}
	if err := tw.Flush(); err != nil {
		return err
	}

	fmt.Fprintf(w, "\nalerts: %d\n", len(rep.Alerts))
	tw = tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for _, a := range rep.Alerts {
		fmt.Fprintf(tw, "  %s\t%s\t%s\n", strings.ToUpper(a.Kind), a.Lane, a.Message)
	}
	if err := tw.Flush(); err != nil {
		return err
	}

	g := rep.Gates
	fmt.Fprintf(w, "\nparsed:\n")
	fmt.Fprintf(w, "  gate stage dirs: %d of %d parsed; percommit logs: %d of %d parsed; %d logs-* dirs not scanned\n",
		g.StageDirsParsed, g.StageDirs, g.PercommitParsed, g.Percommit, g.ArchivedDirs)
	fmt.Fprintf(w, "  gate stages: %d linked to a lane tip or branch of %d parsed; newest stage per lane dir in window: %d, unattributed %d\n",
		c.StagesLinked, c.Stages, c.LatestStages, c.LatestUnattributed)
	fmt.Fprintf(w, "  session notes: %d of %d shown lanes (%d on the tip itself)\n",
		c.LanesWithNote, c.LanesShown-c.GateOnlyLanes, c.NotesAtTip)
	fmt.Fprintf(w, "  live: %d of %d lanes; agent panes %d of %d panes, %d matched a lane; %d recent transcripts\n",
		c.LanesLive, c.LanesShown, c.AgentPanes, c.Panes, c.AgentPanesMatched, c.Transcripts)
	if c.It2Error != "" {
		fmt.Fprintf(w, "  it2: %s (liveness unknown)\n", c.It2Error)
	}
	if c.TranscriptError != "" {
		fmt.Fprintf(w, "  transcripts: %s\n", c.TranscriptError)
	}

	byReason := make(map[string][]string)
	for _, u := range g.Unparsed {
		byReason[u.Reason] = append(byReason[u.Reason], u.Path)
	}
	reasons := make([]string, 0, len(byReason))
	for r := range byReason {
		reasons = append(reasons, r)
	}
	sort.Strings(reasons)
	fmt.Fprintf(w, "\nunparsed: %d\n", len(g.Unparsed))
	for _, r := range reasons {
		paths := byReason[r]
		fmt.Fprintf(w, "  %s: %d\n", r, len(paths))
		for i, p := range paths {
			if i == 5 {
				fmt.Fprintf(w, "    ... %d more (see -json)\n", len(paths)-i)
				break
			}
			fmt.Fprintf(w, "    %s\n", p)
		}
	}
	return nil
}

func noteString(n *Note) string {
	if n == nil {
		return "-"
	}
	var s string
	switch {
	case n.Session != "":
		s = short(n.Session, 8)
	default:
		s = "pane:" + short(n.ITerm, 8)
	}
	if n.Model != "" {
		s += " " + n.Model
	}
	if !n.AtTip {
		s += " (@" + short(n.Commit, 7) + ")"
	}
	return s
}

func short(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return dash(s)
}

func dash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
