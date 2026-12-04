package main

import (
	"cmp"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"maps"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/tmc/cc/cass"
	"github.com/tmc/cc/cass/service"
	"github.com/tmc/cc/ccfriction"
)

func runFriction(ctx context.Context, svc *service.Service, args []string, jsonOut bool, out io.Writer) error {
	fs := flag.NewFlagSet("friction", flag.ContinueOnError)
	by := fs.String("by", "session", "group by session, tool, harness, repo, or day (UTC)")
	session := fs.String("session", "", "restrict to one exact cass session ID")
	format := fs.String("format", "", "output format: table, ndjson, or json (alias for ndjson)")
	labels := fs.String("validate", "", "score signals against an external labels.jsonl file")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("friction: unexpected argument %q", fs.Arg(0))
	}
	switch *format {
	case "": // Use the global -json flag.
	case "table":
		jsonOut = false
	case "ndjson", "json":
		jsonOut = true
	default:
		return fmt.Errorf("friction: unknown format %q", *format)
	}
	if *labels != "" {
		if *session != "" || *by != "session" {
			return fmt.Errorf("friction: -validate uses the sessions and harnesses in the labels file")
		}
		return validateFriction(ctx, svc, *labels, jsonOut, out)
	}

	switch *by {
	case "session", "tool", "harness", "repo", "day":
	default:
		return fmt.Errorf("friction: unknown grouping %q", *by)
	}

	groups := make(map[frictionGroup]*frictionCounts)
	sessions := 0
	err := svc.Friction(ctx, *session, func(s cass.FrictionSession) error {
		sessions++
		addFrictionSession(groups, *by, s)
		return nil
	})
	if err != nil {
		return err
	}
	if sessions == 0 && *session != "" {
		return fmt.Errorf("no indexed friction data for session %q", *session)
	}
	if len(groups) == 0 && !jsonOut {
		if sessions == 0 {
			_, err = fmt.Fprintln(out, "No indexed friction data. Run cass index -friction to refresh existing sessions.")
		} else {
			_, err = fmt.Fprintln(out, "No tool calls in the selected sessions.")
		}
		return err
	}
	return writeFriction(out, *by, groups, jsonOut)
}

type frictionGroup struct {
	value, agent string
	sidechain    bool
}

type frictionCounts struct {
	counts ccfriction.Counts
	// details breaks a signal down by denial source, exit status, or trigger.
	details map[string]map[string]int
}

var toolSignals = slices.Concat(outcomeSignals, callSignals)

func addFrictionSession(groups map[frictionGroup]*frictionCounts, by string, s cass.FrictionSession) {
	group := func(e ccfriction.Event) *frictionCounts {
		key := frictionGroup{s.SessionID, s.Agent, e.IsSidechain}
		switch by {
		case "tool":
			key.value = e.Tool
			if key.value == "" {
				key.value = "(unnamed)"
			}
		case "harness":
			key.value = s.Agent
		case "repo":
			key.value = s.GitCommonDir
			if key.value == "" {
				key.value = "(unattributed)"
			}
		case "day":
			key.value = "(unknown)"
			if !e.Time.IsZero() {
				key.value = e.Time.UTC().Format(time.DateOnly)
			}
		}
		if groups[key] == nil {
			groups[key] = &frictionCounts{counts: make(ccfriction.Counts)}
		}
		return groups[key]
	}
	if len(s.Events) == 0 && by != "tool" {
		// A measured session can contain no tool calls, prompts, or requests.
		group(ccfriction.Event{Time: s.StartedAt})
	}
	for _, e := range s.Events {
		if by == "tool" && !slices.Contains(toolSignals, e.Kind) {
			continue
		}
		g := group(e)
		g.counts[e.Kind]++
		var detail string
		switch e.Kind {
		case "failed":
			if e.ExitCode != nil {
				detail = "exit " + strconv.Itoa(*e.ExitCode)
			}
		case "denied":
			detail = e.Source
		case "compaction":
			detail = e.Trigger
		}
		if detail != "" {
			if g.details == nil {
				g.details = make(map[string]map[string]int)
			}
			if g.details[e.Kind] == nil {
				g.details[e.Kind] = make(map[string]int)
			}
			g.details[e.Kind][detail]++
		}
	}
}

type frictionRow struct {
	By              string         `json:"by"`
	Group           string         `json:"group"`
	Agent           string         `json:"agent"`
	Sidechain       bool           `json:"sidechain"`
	Signal          string         `json:"signal"`
	Breakdown       map[string]int `json:"breakdown,omitempty"`
	Experimental    bool           `json:"experimental,omitempty"`
	Numerator       int            `json:"numerator"`
	Denominator     int            `json:"denominator"`
	DenominatorUnit string         `json:"denominator_unit"`
	Per100          *float64       `json:"per_100"`
}

func writeFriction(out io.Writer, by string, groups map[frictionGroup]*frictionCounts, jsonOut bool) error {
	enc := json.NewEncoder(out)
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	if !jsonOut {
		fmt.Fprintln(w, "Detector measurements per 100 (correction_heuristic is experimental)")
		if by != "harness" {
			fmt.Fprintf(w, "%s\t", strings.ToUpper(by))
		}
		fmt.Fprintln(w, "HARNESS\tCHAIN\tSIGNAL\tCOUNT\tDENOMINATOR\tPER 100\tBREAKDOWN")
	}
	write := func(row frictionRow) error {
		if row.Denominator != 0 {
			rate := 100 * float64(row.Numerator) / float64(row.Denominator)
			row.Per100 = &rate
		}
		if jsonOut {
			return enc.Encode(row)
		}
		if by != "harness" {
			fmt.Fprintf(w, "%s\t", row.Group)
		}
		chain := "main"
		if row.Sidechain {
			chain = "sidechain"
		}
		rate := "—"
		if row.Per100 != nil {
			rate = fmt.Sprintf("%.2f", *row.Per100)
		}
		var details []string
		for _, detail := range slices.Sorted(maps.Keys(row.Breakdown)) {
			details = append(details, fmt.Sprintf("%s=%d", detail, row.Breakdown[detail]))
		}
		_, err := fmt.Fprintf(w, "%s\t%s\t%s\t%d\t%d %s\t%s\t%s\n",
			row.Agent, chain, row.Signal, row.Numerator, row.Denominator, row.DenominatorUnit, rate, strings.Join(details, ", "))
		return err
	}

	keys := slices.SortedFunc(maps.Keys(groups), func(a, b frictionGroup) int {
		if n := cmp.Or(cmp.Compare(a.value, b.value), cmp.Compare(a.agent, b.agent)); n != 0 {
			return n
		}
		if a.sidechain == b.sidechain {
			return 0
		}
		if a.sidechain {
			return 1
		}
		return -1
	})
	signals := toolSignals
	if by != "tool" {
		signals = slices.Concat(toolSignals, entrySignals)
	}
	for _, key := range keys {
		g := groups[key]
		for _, signal := range signals {
			rate, _ := g.counts.Rate(signal)
			unit := "tool_calls"
			switch signal {
			case "retry", "recovery":
				unit = "failed_calls"
			case "interrupt", "correction_heuristic":
				unit = "user_turns"
			case "compaction", "api_error":
				unit = "model_requests"
			}
			row := frictionRow{
				By: by, Group: key.value, Agent: key.agent, Sidechain: key.sidechain,
				Signal: signal, Numerator: rate.Numerator, Denominator: rate.Denominator, DenominatorUnit: unit,
				Breakdown: g.details[signal], Experimental: signal == "correction_heuristic",
			}
			if err := write(row); err != nil {
				return err
			}
		}
	}
	return w.Flush()
}
