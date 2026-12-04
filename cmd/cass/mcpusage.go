package main

import (
	"context"
	"fmt"
	"sort"
	"time"

	"github.com/tmc/cc/cass/service"
	"github.com/tmc/cc/cass/store"
	"github.com/tmc/cc/ccusage"
)

func mcpUsage(ctx context.Context, svc *service.Service, a mcpArgs) (mcpResult, error) {
	view, unit := a.text("view"), a.text("unit")
	if view == "" {
		view = "weekday"
	}
	if unit == "" {
		unit = "total"
	}
	end := time.Now().UTC()
	if until := a.text("until"); until != "" {
		day, err := time.Parse(time.DateOnly, until)
		if err != nil {
			return mcpResult{}, fmt.Errorf("until must be a UTC date in YYYY-MM-DD format")
		}
		end = day.AddDate(0, 0, 1)
	}
	window := ccusage.WindowEnding(end, a.number("days", 84), time.UTC, nil)
	filter := store.UsageFilter{
		After: window.Start, Before: window.End,
		Agent: a.text("agent"), Repo: a.text("repo"), Model: a.text("model"),
	}
	opts := service.UsageReportOptions{Filter: filter, Window: window, Unit: unit}
	rep, err := svc.UsageReport(ctx, opts)
	if err != nil {
		return mcpResult{}, err
	}
	total := rep.Summary.Tokens.Unit(unit, opts.Price)
	limit := a.number("limit", 20)
	out := mcpResult{
		View: view, Unit: unit, Total: &total,
		Start: window.Start.Format(time.RFC3339), End: window.End.Format(time.RFC3339),
		Rows: make([]map[string]any, 0),
	}
	switch view {
	case "weekday":
		for _, r := range ccusage.Weekdays(rep.Days, unit, opts.Price) {
			out.Rows = append(out.Rows, map[string]any{
				"weekday": r.Weekday.String(), "mean": r.Mean, "median": r.Median,
				"active_days": r.Active, "days": r.Count, "value": r.Unit(unit, opts.Price),
			})
		}
	case "heatmap":
		for wd, day := range ccusage.Heatmap(rep.Hours, time.UTC) {
			var hours [24]float64
			for h, t := range day {
				hours[h] = t.Unit(unit, opts.Price)
			}
			out.Rows = append(out.Rows, map[string]any{"weekday": time.Weekday(wd).String(), "hours": hours})
		}
	case "daily":
		for _, d := range rep.Days {
			out.Rows = append(out.Rows, map[string]any{
				"date": d.Date.Format(time.DateOnly), "requests": d.Requests, "value": d.Unit(unit, opts.Price),
			})
		}
	case "calendar":
		for _, d := range ccusage.Calendar(rep.Days, unit, opts.Price) {
			out.Rows = append(out.Rows, map[string]any{
				"date": d.Date.Format(time.DateOnly), "level": d.Level, "value": d.Unit(unit, opts.Price),
			})
		}
	case "repos", "providers", "models":
		dim := map[string]string{"repos": "repo", "providers": "agent", "models": "model"}[view]
		price := func(string) ccusage.Pricing { return opts.Price }
		rank, err := svc.UsageRanking(ctx, rep.Groups, filter, dim, unit, price, limit)
		if err != nil {
			return mcpResult{}, err
		}
		for _, r := range rank.Rows {
			row := map[string]any{
				dim: mcpClip(r.Name, 512), "label": mcpClip(r.Label, 512),
				"requests": r.Requests, "sessions": r.Sessions, "value": r.Value, "share": r.Share,
			}
			if view == "providers" {
				row["vendors"], row["vendor_count"] = mcpUsageNames(r.Vendors), len(r.Vendors)
			} else {
				row["agents"], row["agent_count"] = mcpUsageNames(r.Agents), len(r.Agents)
			}
			if view == "models" {
				row["input"], row["output"] = r.Input, r.Output
				row["cache_read"], row["cache_create"] = r.CacheRead, r.CacheCreate
				row["estimated_requests"] = r.Estimated
			}
			out.Rows = append(out.Rows, row)
		}
		out.Truncated = rank.Count > limit
	case "sessions":
		sort.Slice(rep.Spans, func(i, j int) bool {
			x, y := rep.Spans[i], rep.Spans[j]
			xv, yv := x.Unit(unit, opts.Price), y.Unit(unit, opts.Price)
			if xv == yv {
				return x.SessionID < y.SessionID
			}
			return xv > yv
		})
		for _, s := range rep.Spans[:min(limit, len(rep.Spans))] {
			v := s.Unit(unit, opts.Price)
			out.Rows = append(out.Rows, map[string]any{
				"session_id": mcpClip(s.SessionID, 512), "requests": s.Requests,
				"value": v, "share": ccusage.Share(v, total),
			})
		}
		out.Truncated = len(rep.Spans) > limit
	default:
		return mcpResult{}, fmt.Errorf("unknown usage view")
	}
	if len(out.Rows) > limit {
		out.Rows = out.Rows[:limit]
		out.Truncated = true
	}
	return out, nil
}

func mcpUsageNames(names []string) []string {
	out := make([]string, min(8, len(names)))
	for i := range out {
		out[i] = mcpClip(names[i], 128)
	}
	return out
}
