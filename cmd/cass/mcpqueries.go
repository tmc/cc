package main

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/tmc/cc/cass"
	"github.com/tmc/cc/cass/service"
)

func mcpSearch(ctx context.Context, svc *service.Service, a mcpArgs) (mcpResult, error) {
	req := cass.SearchRequest{
		Query: a.text("query"), Limit: a.number("limit", 20), Offset: a.number("cursor", 0),
		SkipCount: true,
		Filters: cass.Filters{
			Agent: a.text("agent"), Workspace: a.text("workspace"), GitCommonDir: a.text("repo"),
			Team: a.text("team"), GoalStatus: a.text("goal_status"), Skill: a.text("skill"),
		},
	}
	var err error
	if req.Filters.After, err = mcpTime(a.text("after")); err != nil {
		return mcpResult{}, fmt.Errorf("after: %w", err)
	}
	if req.Filters.Before, err = mcpTime(a.text("before")); err != nil {
		return mcpResult{}, fmt.Errorf("before: %w", err)
	}
	if !req.Filters.Before.IsZero() && req.Filters.Before.Before(req.Filters.After) {
		return mcpResult{}, errors.New("before precedes after")
	}

	hits, err := svc.SearchSummary(ctx, req)
	if err != nil {
		return mcpResult{}, err
	}
	res := mcpResult{Rows: make([]map[string]any, 0, len(hits.Hits))}
	for _, h := range hits.Hits {
		row := map[string]any{
			"session_id": mcpClip(h.SessionID, 1024), "agent": mcpClip(h.Agent, 128),
			"title": mcpClip(h.Title, 512), "workspace": mcpClip(h.Workspace, 512),
			"git_common_dir": mcpClip(h.GitCommonDir, 512),
			"started_at":     h.StartedAt, "ended_at": h.EndedAt,
		}
		if req.Query != "" {
			row["snippet"] = mcpClip(h.Snippet, 1024)
		}
		res.Rows = append(res.Rows, row)
	}
	if !hits.TotalCountExact {
		next := req.Offset + len(hits.Hits)
		res.NextCursor = &next
		res.Truncated = true
	}
	return res, nil
}

func mcpTime(s string) (time.Time, error) {
	if s == "" {
		return time.Time{}, nil
	}
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		return time.Time{}, errors.New("want an RFC3339 timestamp")
	}
	return t, nil
}

func mcpGoals(ctx context.Context, svc *service.Service, a mcpArgs) (mcpResult, error) {
	limit := a.number("limit", 20)
	goals, err := svc.Goals(ctx, a.text("status"), limit+1)
	if err != nil {
		return mcpResult{}, err
	}
	res := mcpResult{Rows: []map[string]any{}, Truncated: len(goals) > limit}
	for _, g := range goals[:min(len(goals), limit)] {
		gates := []map[string]string{}
		for _, gate := range g.CompletionGates[:min(8, len(g.CompletionGates))] {
			gates = append(gates, map[string]string{"name": mcpClip(gate.Name, 192), "status": mcpClip(gate.Status, 64)})
		}
		res.Rows = append(res.Rows, map[string]any{
			"session_id": mcpClip(g.SessionID, 1024), "objective": mcpClip(g.Objective, 1024),
			"status": mcpClip(g.Status, 64), "effective_status": mcpClip(g.EffectiveStatus, 64),
			"completion_gates": gates, "gate_count": len(g.CompletionGates),
		})
	}
	return res, nil
}

func mcpSkills(ctx context.Context, svc *service.Service, a mcpArgs) (mcpResult, error) {
	limit := a.number("limit", 20)
	q := cass.SkillQuery{
		Skill: a.text("skill"), Agent: a.text("agent"), Workspace: a.text("workspace"), Limit: limit + 1,
	}
	res := mcpResult{Rows: []map[string]any{}}
	if q.Skill == "" {
		stats, err := svc.SkillStats(ctx, q)
		if err != nil {
			return mcpResult{}, err
		}
		res.Truncated = len(stats) > limit
		for _, s := range stats[:min(len(stats), limit)] {
			res.Rows = append(res.Rows, map[string]any{"name": mcpClip(s.Name, 256), "sessions": s.Sessions})
		}
		return res, nil
	}

	sessions, err := svc.SkillSessions(ctx, q)
	if err != nil {
		return mcpResult{}, err
	}
	res.Truncated = len(sessions) > limit
	for _, s := range sessions[:min(len(sessions), limit)] {
		skills := []map[string]any{}
		for _, sk := range s.Skills[:min(8, len(s.Skills))] {
			skills = append(skills, map[string]any{
				"name": mcpClip(sk.Name, 192), "kind": mcpClip(sk.Kind, 64), "count": sk.Count,
			})
		}
		res.Rows = append(res.Rows, map[string]any{
			"session_id": mcpClip(s.SessionID, 1024), "agent": mcpClip(s.Agent, 128),
			"title": mcpClip(s.Title, 512), "skills": skills, "skill_signals": len(s.Skills),
		})
	}
	return res, nil
}

func mcpWorkflows(ctx context.Context, svc *service.Service, a mcpArgs) (mcpResult, error) {
	runs, err := svc.Workflows(ctx, a.text("session_id"))
	if err != nil {
		return mcpResult{}, err
	}
	limit, status := a.number("limit", 20), a.text("status")
	res := mcpResult{Rows: []map[string]any{}}
	for _, r := range runs {
		if status != "" && r.Status != status {
			continue
		}
		if len(res.Rows) == limit {
			res.Truncated = true
			break
		}
		res.Rows = append(res.Rows, map[string]any{
			"parent_session_id": mcpClip(r.ParentSessionID, 1024), "run_id": mcpClip(r.RunID, 512),
			"name": mcpClip(r.Name, 256), "status": mcpClip(r.Status, 64), "summary": mcpClip(r.Summary, 512),
			"agent_count": r.AgentCount, "started_at": r.StartedAt, "completed_at": r.CompletedAt,
		})
	}
	return res, nil
}
