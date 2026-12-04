package main

import (
	"encoding/json"
	"math"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/tmc/cc/cass"
	"github.com/tmc/cc/cass/service"
	"github.com/tmc/cc/cass/store"
	"github.com/tmc/cc/ccusage"
)

func outcomeFixture(t *testing.T) *service.Service {
	t.Helper()
	at := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	priced := ccusage.Record{Time: at, Model: "claude-sonnet-4-6", Input: 100, Output: 4,
		CacheRead: 3, CacheCreate: 6, CacheCreate5m: 2, CacheCreate1h: 3}
	unknown := ccusage.Record{Time: at, Model: "unknown", Input: 11, Output: 13}
	return validationService(t,
		cass.Session{
			ID: "alpha", Agent: "claude-code", StartedAt: at,
			Goals:     []cass.Goal{{Objective: "ship"}, {Objective: "audit"}},
			Workflows: []cass.WorkflowRun{{RunID: "w2"}, {RunID: "w1"}},
			Skills: []cass.SkillUse{
				{Name: "plugin:alpha", Kind: "selected"}, {Name: "plugin:alpha", Kind: "loaded"},
				{Name: "beta", Kind: "loaded"}, {Name: "gamma", Kind: "expanded"},
			},
			Usage: cass.UsageEvents([]ccusage.Record{priced, unknown}),
		},
		cass.Session{
			ID: "beta", Agent: "codex-cli", StartedAt: at,
			Skills: []cass.SkillUse{{Name: "available-only", Kind: "available"}},
			Usage: cass.UsageEvents([]ccusage.Record{
				{Time: at, Model: "unknown", Input: 17}, {Time: at, Model: "unknown"},
			}),
		},
		cass.Session{
			ID: "gamma", Agent: "claude-code", StartedAt: at,
			Goals:     []cass.Goal{{Objective: "audit"}},
			Workflows: []cass.WorkflowRun{{RunID: "w1"}},
			Skills:    []cass.SkillUse{{Name: "unlinked", Kind: "selected"}},
			Usage: cass.UsageEvents([]ccusage.Record{
				{Time: at, Model: priced.Model, Input: 200, IsSidechain: true},
				{Time: at.Add(24 * time.Hour), Model: "future", Input: 777},
			}),
		},
	)
}

func TestUsageByOutcome(t *testing.T) {
	svc := outcomeFixture(t)
	for _, tt := range []struct {
		by        string
		first     []string
		joint     []string
		arguments []string
	}{
		{"goal", []string{"audit"}, []string{"audit", "ship"}, []string{"-by", "goal"}},
		{"workflow", []string{"w1"}, []string{"w1", "w2"}, []string{"sessions", "-by", "workflow"}},
		{"skill", []string{"unlinked"}, []string{"alpha", "beta"}, []string{"-unit", "usd", "-by", "skill"}},
	} {
		t.Run(tt.by, func(t *testing.T) {
			args := append(slices.Clone(tt.arguments), "-since", "1d", "-until", "2026-12-04", "-tz", "UTC")
			out, err := captureStdout(t, func() error { return runUsage(t.Context(), svc, args, true) })
			if err != nil {
				t.Fatal(err)
			}
			var report store.OutcomeReport
			if err := json.Unmarshal([]byte(out), &report); err != nil {
				t.Fatal(err)
			}
			check := func(s store.Spend, usd float64, requests, priced, unpriced, uncovered int) {
				t.Helper()
				if s.USD == nil || math.Abs(*s.USD-usd) > 1e-12 || s.Requests != requests ||
					s.PricedTokens != priced || s.UnpricedTokens != unpriced || s.UnpricedRequests != uncovered {
					t.Fatalf("wrong spend: %s", out)
				}
			}
			if report.By != tt.by || len(report.Rows) != 3 {
				t.Fatalf("wrong groups: %s", out)
			}
			check(report.Total, 0.0009864, 5, 312, 42, 4)
			var usd float64
			var requests, priced, unpriced, uncovered int
			for _, r := range report.Rows {
				if r.USD != nil {
					usd += *r.USD
				}
				requests += r.Requests
				priced += r.PricedTokens
				unpriced += r.UnpricedTokens
				uncovered += r.UnpricedRequests
				switch {
				case len(r.Outcomes) == 0:
					if r.SessionID != "" || r.USD != nil || r.Requests != 2 || r.UnpricedRequests != 2 || r.UnpricedTokens != 17 || r.PricedTokens != 0 {
						t.Fatalf("wrong unlinked coverage: %s", out)
					}
				case slices.Equal(r.Outcomes, tt.joint):
					check(r.Spend, 0.0003864, 2, 112, 25, 2)
					if tt.by != "skill" && r.SessionID != "alpha" {
						t.Fatalf("wrong joint session: %s", out)
					}
				case slices.Equal(r.Outcomes, tt.first):
					check(r.Spend, 0.0006, 1, 200, 0, 0)
					if tt.by != "skill" && r.SessionID != "gamma" {
						t.Fatalf("wrong single session: %s", out)
					}
				default:
					t.Fatalf("unexpected group: %s", out)
				}
			}
			check(report.Total, usd, requests, priced, unpriced, uncovered)
		})
	}
}

func TestUsageOutcomeTable(t *testing.T) {
	svc := outcomeFixture(t)
	args := []string{"-by", "skill", "-since", "0", "-until", "2026-12-04", "-tz", "UTC"}
	out, err := captureStdout(t, func() error { return runUsage(t.Context(), svc, args, false) })
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile("testdata/usage-by-skill.golden")
	if err != nil {
		t.Fatal(err)
	}
	if out != string(want) {
		t.Fatalf("got:\n%s\nwant:\n%s", out, want)
	}
}

func TestUsageUSDWindow(t *testing.T) {
	svc := outcomeFixture(t)
	args := []string{"-by", "skill", "-since", "-1w", "-until", "2026-12-04"}
	if err := runUsage(t.Context(), svc, args, false); err == nil {
		t.Fatal("negative window accepted")
	}
	for _, tt := range []struct {
		name    string
		args    []string
		want    store.Spend
		hasRate bool
	}{
		{"unknown", []string{"-agent", "codex"}, store.Spend{Requests: 2, UnpricedRequests: 2, UnpricedTokens: 17}, false},
		{"no sidechains", []string{"-no-sidechain", "-model", "claude-sonnet-4-6"}, store.Spend{Requests: 1, PricedTokens: 112, UnpricedRequests: 1, UnpricedTokens: 1}, true},
		{"empty", []string{"-model", "missing"}, store.Spend{}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			args := append([]string{"-unit", "usd", "-since", "0", "-until", "2026-12-04", "-tz", "UTC"}, tt.args...)
			out, err := captureStdout(t, func() error { return runUsage(t.Context(), svc, args, true) })
			if err != nil {
				t.Fatal(err)
			}
			var report store.OutcomeReport
			if err := json.Unmarshal([]byte(out), &report); err != nil {
				t.Fatal(err)
			}
			if len(report.Rows) != 0 || (report.Total.USD != nil) != tt.hasRate {
				t.Fatalf("wrong price coverage: %s", out)
			}
			report.Total.USD = nil
			if report.Total != tt.want {
				t.Fatalf("total = %+v, want %+v", report.Total, tt.want)
			}
		})
	}
}
