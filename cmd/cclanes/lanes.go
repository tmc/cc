package main

import (
	"fmt"
	"path/filepath"
	"sort"
	"time"

	"golang.org/x/sync/errgroup"
)

// A Lane is a unit of work: a branch, a detached worktree, or a gate run
// that no branch could be found for.
type Lane struct {
	Repo     string    `json:"repo"`
	Branch   string    `json:"branch,omitempty"`
	Worktree string    `json:"worktree,omitempty"`
	Tip      string    `json:"tip,omitempty"`
	Sig      string    `json:"sig,omitempty"` // git %G? status of the tip
	TipTime  time.Time `json:"tip_time,omitzero"`
	Ahead    int       `json:"ahead"`
	Behind   int       `json:"behind"`
	Gate     *Stage    `json:"gate,omitempty"`
	// GateBehind is how many commits the tip is past the gated commit.
	GateBehind int   `json:"gate_behind"`
	Note       *Note `json:"note,omitempty"`
	Live       *Live `json:"live,omitempty"`
}

// Name returns the lane's display name.
func (l *Lane) Name() string {
	switch {
	case l.Branch != "":
		return l.Branch
	case l.Worktree != "":
		return "(detached) " + filepath.Base(l.Worktree)
	case l.Gate != nil:
		return "gate:" + l.Gate.Lane + "/" + l.Gate.Name
	}
	return "?"
}

func (l *Lane) activity() time.Time {
	t := l.TipTime
	if l.Gate != nil && l.Gate.Modified.After(t) {
		t = l.Gate.Modified
	}
	return t
}

// Alert kinds.
const (
	alertUnattended = "unattended" // failing or paused gate, no live session
	alertUnverified = "unverified" // failing or paused gate, liveness unknown
	alertStale      = "stale"      // gate not PASS and its log unchanged too long
	alertNoLane     = "no-lane"    // live agent pane matched to no lane
)

// An Alert is a lane or session that needs a person.
type Alert struct {
	Kind    string `json:"kind"`
	Lane    string `json:"lane"`
	Message string `json:"message"`
}

// Counts holds the denominators: what was parsed out of what was found.
type Counts struct {
	Repos              int    `json:"repos"`
	Branches           int    `json:"branches"`
	DetachedWorktrees  int    `json:"detached_worktrees"`
	Worktrees          int    `json:"worktrees"`
	LanesShown         int    `json:"lanes_shown"`
	GateOnlyLanes      int    `json:"gate_only_lanes"`
	Stages             int    `json:"stages"`
	StagesLinked       int    `json:"stages_linked"`
	LatestStages       int    `json:"latest_stages_in_window"`
	LatestUnattributed int    `json:"latest_stages_unattributed"`
	LanesWithNote      int    `json:"lanes_with_session_note"`
	NotesAtTip         int    `json:"notes_at_tip"`
	LanesLive          int    `json:"lanes_live"`
	Panes              int    `json:"panes"`
	AgentPanes         int    `json:"agent_panes"`
	AgentPanesMatched  int    `json:"agent_panes_matched"`
	Transcripts        int    `json:"recent_transcripts"`
	It2Error           string `json:"it2_error,omitempty"`
	TranscriptError    string `json:"transcript_error,omitempty"`
}

// A Report is the lanes board.
type Report struct {
	Generated time.Time   `json:"generated"`
	Main      string      `json:"main"`
	Since     string      `json:"since"`
	Lanes     []*Lane     `json:"lanes"`
	Alerts    []Alert     `json:"alerts"`
	Counts    Counts      `json:"counts"`
	Gates     GateScan    `json:"gates"`
	Unmatched []AgentPane `json:"unmatched_panes,omitempty"`
}

type config struct {
	repos      []string
	main       string
	gateRoots  []string
	now        time.Time
	since      time.Duration // show lanes active within since
	stale      time.Duration // flag a non-PASS gate unchanged for longer
	running    time.Duration // a stage written within running is live
	notesDepth int           // lane commits searched for a session note

	// it2 returns it2 session list JSON. A nil it2 or an error leaves
	// liveness unknown.
	it2 func() ([]byte, error)
	// transcripts returns recently written agent transcripts.
	transcripts func() ([]string, error)
}

func buildReport(cfg config) (*Report, error) {
	rep := &Report{Generated: cfg.now, Main: cfg.main, Since: cfg.since.String()}
	stages, scan := scanGates(cfg.gateRoots, cfg.now, cfg.running)
	rep.Gates = scan
	rep.Counts.Stages = len(stages)

	type repoRefs struct {
		r     *repo
		refs  []*ref
		byTip map[string][]*ref
	}
	var repos []*repoRefs
	for _, dir := range cfg.repos {
		rr := &repoRefs{r: &repo{dir: dir, main: cfg.main}, byTip: make(map[string][]*ref)}
		branches, err := rr.r.branches()
		if err != nil {
			return nil, fmt.Errorf("%s: %w", dir, err)
		}
		wts, err := rr.r.worktrees()
		if err != nil {
			return nil, fmt.Errorf("%s: %w", dir, err)
		}
		rep.Counts.Worktrees += len(wts)
		wtOf := make(map[string]string)
		var detached []worktree
		for _, wt := range wts {
			if wt.Branch != "" {
				wtOf[wt.Branch] = wt.Path
			} else if wt.HEAD != "" {
				detached = append(detached, wt)
			}
		}
		for i := range branches {
			b := &branches[i]
			b.Worktree = wtOf[b.Branch]
			rr.refs = append(rr.refs, b)
		}
		var heads []string
		for _, wt := range detached {
			heads = append(heads, wt.HEAD)
		}
		times, err := rr.r.commitTimes(heads)
		if err != nil {
			return nil, fmt.Errorf("%s: detached worktrees: %w", dir, err)
		}
		for _, wt := range detached {
			rr.refs = append(rr.refs, &ref{Tip: wt.HEAD, TipTime: times[wt.HEAD], Worktree: wt.Path, Ahead: -1})
		}
		for _, rf := range rr.refs {
			rr.byTip[rf.Tip] = append(rr.byTip[rf.Tip], rf)
		}
		rep.Counts.Repos++
		rep.Counts.Branches += len(branches)
		rep.Counts.DetachedWorktrees += len(detached)
		repos = append(repos, rr)
	}

	// Link gate stages to refs by commit. A stage whose commit is a tip
	// gates that ref. The newest stage of each lane directory, if it gated
	// no tip, is matched to the closest branch whose history holds its
	// commit; failing that it becomes a lane of its own.
	gateOf := make(map[*ref]*Stage)
	gateBehind := make(map[*ref]int)
	link := func(rf *ref, st *Stage, behind int) {
		if cur := gateOf[rf]; cur == nil || st.Modified.After(cur.Modified) {
			gateOf[rf] = st
			gateBehind[rf] = behind
		}
	}
	latest := make(map[string]*Stage)
	linked := make(map[*Stage]bool)
	for i := range stages {
		st := &stages[i]
		key := filepath.Dir(st.Path)
		if st.Format == "summary" {
			key = filepath.Dir(key)
		}
		if cur := latest[key]; cur == nil || st.Modified.After(cur.Modified) {
			latest[key] = st
		}
		if st.SHA == "" {
			continue
		}
		for _, rr := range repos {
			for _, rf := range rr.byTip[st.SHA] {
				link(rf, st, 0)
				linked[st] = true
			}
		}
	}
	var gateOnly []*Lane
	keys := make([]string, 0, len(latest))
	for k := range latest {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		st := latest[k]
		if cfg.now.Sub(st.Modified) > cfg.since {
			continue
		}
		rep.Counts.LatestStages++
		if linked[st] {
			continue
		}
		if st.SHA != "" {
			for _, rr := range repos {
				if !rr.r.hasCommit(st.SHA) {
					continue
				}
				dist, err := rr.r.containing(st.SHA)
				if err != nil {
					return nil, err
				}
				best := -1
				for _, d := range dist {
					if best < 0 || d < best {
						best = d
					}
				}
				for _, rf := range rr.refs {
					if d, ok := dist[rf.Branch]; ok && rf.Branch != "" && d == best {
						link(rf, st, d)
						linked[st] = true
					}
				}
			}
		}
		if !linked[st] {
			rep.Counts.LatestUnattributed++
			gateOnly = append(gateOnly, &Lane{Repo: "", Gate: st, Ahead: -1})
		}
	}
	rep.Counts.StagesLinked = len(linked)

	// Select the lanes active within the window.
	type shown struct {
		rr   *repoRefs
		lane *Lane
	}
	var rows []shown
	for _, rr := range repos {
		for _, rf := range rr.refs {
			l := &Lane{
				Repo:       filepath.Base(rr.r.dir),
				Branch:     rf.Branch,
				Worktree:   rf.Worktree,
				Tip:        rf.Tip,
				TipTime:    rf.TipTime,
				Ahead:      rf.Ahead,
				Behind:     rf.Behind,
				Gate:       gateOf[rf],
				GateBehind: gateBehind[rf],
			}
			if cfg.now.Sub(l.activity()) <= cfg.since {
				rows = append(rows, shown{rr, l})
			}
		}
	}

	// Fill in signatures, distances and notes for the shown lanes.
	for _, rr := range repos {
		var tips []string
		for _, row := range rows {
			if row.rr == rr {
				tips = append(tips, row.lane.Tip)
			}
		}
		sigs, err := rr.r.signatures(tips)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			if row.rr == rr {
				row.lane.Sig = sigs[row.lane.Tip]
			}
		}
	}
	var g errgroup.Group
	g.SetLimit(8)
	for _, row := range rows {
		g.Go(func() error {
			l := row.lane
			if l.Ahead < 0 {
				a, b, err := row.rr.r.aheadBehind(l.Tip)
				if err != nil {
					return err
				}
				l.Ahead, l.Behind = a, b
			}
			n, ok, err := row.rr.r.laneNote(l.Tip, l.Ahead, cfg.notesDepth)
			if err != nil {
				return err
			}
			if ok {
				l.Note = &n
			}
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return nil, err
	}

	// Liveness.
	var panes []AgentPane
	known := false
	if cfg.it2 != nil {
		data, err := cfg.it2()
		if err == nil {
			panes, rep.Counts.Panes, err = parseIt2(data)
		}
		switch {
		case err != nil:
			rep.Counts.It2Error = err.Error()
		case len(panes) == 0 && rep.Counts.Panes > 0:
			// A run on 2026-11-28 listed 223 panes and no agents,
			// minutes after a listing with 34. An empty agent list
			// says nothing about whether agents are live.
			rep.Counts.It2Error = fmt.Sprintf("it2 listed %d panes but no agent panes", rep.Counts.Panes)
		default:
			known = true
		}
	} else {
		rep.Counts.It2Error = "it2 not consulted"
	}
	var transcripts map[string]string
	if cfg.transcripts != nil {
		files, err := cfg.transcripts()
		if err != nil {
			rep.Counts.TranscriptError = err.Error()
		}
		transcripts = transcriptIDs(files)
	}
	rep.Counts.AgentPanes = len(panes)
	rep.Counts.Transcripts = len(transcripts)
	live := newLiveness(panes, known, transcripts)

	for _, row := range rows {
		rep.Lanes = append(rep.Lanes, row.lane)
	}
	rep.Lanes = append(rep.Lanes, gateOnly...)
	rep.Counts.GateOnlyLanes = len(gateOnly)
	sort.SliceStable(rep.Lanes, func(i, j int) bool {
		return rep.Lanes[i].activity().After(rep.Lanes[j].activity())
	})
	for _, l := range rep.Lanes {
		l.Live = live.find(l.Note, l.Worktree)
		if l.Note != nil {
			rep.Counts.LanesWithNote++
			if l.Note.AtTip {
				rep.Counts.NotesAtTip++
			}
		}
		if l.Live != nil {
			rep.Counts.LanesLive++
		}
	}
	rep.Counts.LanesShown = len(rep.Lanes)
	rep.Unmatched = live.unused()
	rep.Counts.AgentPanesMatched = len(panes) - len(rep.Unmatched)
	rep.Alerts = alerts(rep.Lanes, rep.Unmatched, known, cfg.now, cfg.stale)
	return rep, nil
}

// alerts returns the lanes and panes that need attention: a failing or
// paused gate with no live session, a non-PASS gate whose log has not
// changed within stale, and a live agent pane on no lane.
func alerts(lanes []*Lane, unmatched []AgentPane, known bool, now time.Time, stale time.Duration) []Alert {
	var out []Alert
	for _, l := range lanes {
		g := l.Gate
		if g == nil {
			continue
		}
		where := g.Lane + "/" + g.Name
		if (g.Result == resultFail || g.Result == resultPaused) && l.Live == nil {
			kind, why := alertUnattended, "no live session"
			if !known {
				kind, why = alertUnverified, "liveness unknown"
			}
			out = append(out, Alert{kind, l.Name(),
				fmt.Sprintf("%s %s ago at %s, %s: %s", g.Result, age(now, g.Modified), where, why, g.Detail)})
		}
		if g.Result != resultPass && g.Result != resultRunning && now.Sub(g.Modified) > stale {
			out = append(out, Alert{alertStale, l.Name(),
				fmt.Sprintf("%s gate log unchanged for %s at %s", g.Result, age(now, g.Modified), where)})
		}
	}
	for _, p := range unmatched {
		out = append(out, Alert{alertNoLane, "pane:" + p.Short(),
			fmt.Sprintf("%s/%s in %s matches no lane", p.Harness, p.State, p.CWD)})
	}
	return out
}

// age formats the time from t to now compactly: 45s, 12m, 9h, 3d.
func age(now, t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	d := max(now.Sub(t), 0)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh", int(d.Hours()))
	}
	return fmt.Sprintf("%dd", int(d.Hours()/24))
}
