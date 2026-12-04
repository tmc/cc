package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/tmc/cc/cass"
	"github.com/tmc/cc/cass/service"
)

func runDecisions(ctx context.Context, svc *service.Service, args []string, jsonOut bool, out io.Writer) error {
	var q cass.DecisionQuery
	fs := flag.NewFlagSet("decisions", flag.ContinueOnError)
	fs.StringVar(&q.Repo, "repo", "", "exact indexed Git common directory")
	fs.StringVar(&q.SessionID, "session", "", "exact indexed session ID")
	since := fs.String("since", "", "include decisions at or after a date or RFC3339 time, or within Nd or Nw")
	until := fs.String("until", "", "include decisions strictly before a date or RFC3339 time")
	fs.IntVar(&q.Limit, "n", 0, "maximum decisions to list (0 for all)")
	format := fs.String("format", "", "output format: table or ndjson")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("decisions: unexpected argument %q", fs.Arg(0))
	}
	if q.Limit < 0 {
		return errors.New("-n must be non-negative")
	}
	jsonOut, err := rowFormat(*format, jsonOut)
	if err != nil {
		return err
	}
	if *since != "" {
		q.Since, err = decisionSince(*since, time.Now().UTC())
		if err != nil {
			return err
		}
	}
	if *until != "" {
		q.Until, err = parseTime(*until)
		if err != nil {
			return fmt.Errorf("-until: %w", err)
		}
	}
	if !q.Until.IsZero() && q.Until.Before(q.Since) {
		return errors.New("-until precedes -since")
	}

	rows, err := svc.Decisions(ctx, q)
	if err != nil {
		return err
	}
	enc := json.NewEncoder(out)
	tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	if !jsonOut {
		fmt.Fprintln(tw, "TIME\tREPO\tKIND\tTEXT\tOPTIONS\tANSWER\tNOTES\tAUTHOR\tSOURCE")
	}
	cmd := []string{"cass"}
	if !isLiveCassDB(svc.DBPath()) {
		path, err := filepath.Abs(svc.DBPath())
		if err != nil {
			return err
		}
		cmd = append(cmd, "-db", path)
	}
	for _, d := range rows {
		show := append(slices.Clone(cmd), "show")
		if d.Sidechain != "" {
			show = append(show, "-sidechain", d.Sidechain)
		}
		if d.EntryUUID != "" {
			show = append(show, "-entry", d.EntryUUID)
		}
		show = append(show, "--", d.SessionID)
		if jsonOut {
			row := struct {
				cass.Decision
				Show []string `json:"show"`
			}{d, show}
			if err := enc.Encode(row); err != nil {
				return err
			}
			continue
		}
		var options []string
		for _, o := range d.Options {
			option := o.Label
			if o.Description != "" {
				option += " (" + o.Description + ")"
			}
			options = append(options, option)
		}
		for i, arg := range show {
			show[i] = shellQuote(arg)
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n",
			recordTime(d.Time), tableField(d.Repo), tableField(d.Kind), tableField(d.Text),
			tableField(strings.Join(options, ", ")), tableField(d.Answer), tableField(d.Notes),
			tableField(d.Author), tableField(strings.Join(show, " ")))
	}
	return tw.Flush()
}

func decisionSince(s string, now time.Time) (time.Time, error) {
	if s == "0" {
		return time.Time{}, nil
	}
	if t, err := parseTime(s); err == nil {
		return t, nil
	}
	if len(s) > 1 && (strings.HasSuffix(s, "d") || strings.HasSuffix(s, "w")) {
		n, err := strconv.ParseUint(s[:len(s)-1], 10, 16)
		if err == nil {
			days := int(n)
			if strings.HasSuffix(s, "w") {
				days *= 7
			}
			return now.AddDate(0, 0, -days), nil
		}
	}
	return time.Time{}, fmt.Errorf("-since %q: want a date, RFC3339 time, Nd, Nw, or 0", s)
}

func mcpDecisions(ctx context.Context, svc *service.Service, a mcpArgs) (mcpResult, error) {
	since, err := mcpTime(a.text("after"))
	if err != nil {
		return mcpResult{}, fmt.Errorf("after: %w", err)
	}
	until, err := mcpTime(a.text("before"))
	if err != nil {
		return mcpResult{}, fmt.Errorf("before: %w", err)
	}
	if !until.IsZero() && until.Before(since) {
		return mcpResult{}, errors.New("before precedes after")
	}
	limit := a.number("limit", 20)
	offset := a.number("cursor", 0)
	rows, err := svc.Decisions(ctx, cass.DecisionQuery{
		Repo: a.text("repo"), SessionID: a.text("session_id"), Since: since, Until: until,
		Limit: limit + 1, Offset: offset,
	})
	if err != nil {
		return mcpResult{}, err
	}
	res := mcpResult{Rows: []map[string]any{}}
	if len(rows) > limit {
		next := offset + limit
		res.NextCursor = &next
		res.Truncated = true
		rows = rows[:limit]
	}
	for _, d := range rows {
		options := []cass.DecisionOption{}
		for _, o := range d.Options[:min(8, len(d.Options))] {
			options = append(options, cass.DecisionOption{Label: mcpClip(o.Label, 128), Description: mcpClip(o.Description, 192)})
		}
		row := map[string]any{
			"session_id": d.SessionID, "repo": mcpClip(d.Repo, 512),
			"kind": mcpClip(d.Kind, 64), "text": mcpClip(d.Text, 1024), "answer": mcpClip(d.Answer, 512),
			"notes": mcpClip(d.Notes, 512), "author": mcpClip(d.Author, 192),
			"options": options, "option_count": len(d.Options),
		}
		if d.EntryUUID != "" {
			row["entry_uuid"] = d.EntryUUID
		}
		if d.Sidechain != "" {
			row["sidechain"] = d.Sidechain
		}
		if !d.Time.IsZero() {
			row["time"] = d.Time
		}
		res.Rows = append(res.Rows, row)
	}
	return res, nil
}
