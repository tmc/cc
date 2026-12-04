package store

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/tmc/cc/cass"
	"github.com/tmc/cc/ccusage"
)

// Spend is the list-price equivalent of the covered part of a set of requests.
// USD is nil when no part could be priced. A partially priced request counts
// toward UnpricedRequests and can contribute to both token counts.
type Spend struct {
	USD              *float64 `json:"usd"`
	Requests         int      `json:"requests"`
	PricedTokens     int      `json:"priced_tokens"`
	UnpricedTokens   int      `json:"unpriced_tokens"`
	UnpricedRequests int      `json:"unpriced_requests"`
}

func (s *Spend) add(p ccusage.USDUsage) {
	s.Requests++
	s.PricedTokens += p.PricedTokens
	s.UnpricedTokens += p.UnpricedTokens
	s.UnpricedRequests += p.UnpricedRequests
	if p.PricedTokens > 0 || p.UnpricedRequests == 0 {
		if s.USD == nil {
			s.USD = new(float64)
		}
		*s.USD += p.USD
	}
}

// OutcomeRow groups the requests whose sessions have exactly the listed
// outcomes. Goal objectives and workflow run IDs are scoped to SessionID.
// An empty Outcomes list marks an unlinked group.
type OutcomeRow struct {
	SessionID string   `json:"session_id,omitempty"`
	Outcomes  []string `json:"outcomes"`
	Spend
}

// OutcomeReport contains the spend for a window and its optional breakdown.
type OutcomeReport struct {
	By    string       `json:"by,omitempty"`
	Rows  []OutcomeRow `json:"rows,omitempty"`
	Total Spend        `json:"total"`
}

// UsageByOutcome prices the matching requests individually at their timestamps.
// By is "goal", "workflow", "skill", or empty for the window total alone.
// A session linked to several outcomes is charged once to their joint row.
func (s *DB) UsageByOutcome(ctx context.Context, f UsageFilter, by string) (OutcomeReport, error) {
	var links string
	var linkArgs []any
	switch by {
	case "":
	case "goal":
		links = `SELECT s.id AS session_id, g.value ->> '$.objective' AS name
			FROM sessions s, json_each(s.goals_json) g WHERE s.goal_count > 0`
	case "workflow":
		links = `SELECT parent_session_id AS session_id, run_id AS name FROM workflows`
	case "skill":
		placeholders := make([]string, len(cass.SkillUseKinds))
		for i, k := range cass.SkillUseKinds {
			placeholders[i] = "?"
			linkArgs = append(linkArgs, k)
		}
		links = `SELECT session_id, bare_name AS name FROM session_skills WHERE kind IN (` + strings.Join(placeholders, ",") + `)`
	default:
		return OutcomeReport{}, fmt.Errorf("unknown outcome grouping %q", by)
	}

	// Group the links before joining the facts. Joining one request to every
	// skill signal or workflow run would multiply both tokens and dollars.
	where, args := f.where()
	cte, names, join := "", "'[]'", ""
	if links != "" {
		cte = `WITH links AS (
			SELECT session_id, json_group_array(DISTINCT name ORDER BY name) AS names
			FROM (` + links + `) WHERE name <> '' GROUP BY session_id
		) `
		names = "coalesce(links.names, '[]')"
		join = " LEFT JOIN links ON e.session_id = links.session_id"
	}
	rows, err := s.db.QueryContext(ctx, cte+`
		SELECT e.session_id, `+names+`, e.ts, e.vendor, e.model,
			e.input_tokens, e.output_tokens, e.cache_read_tokens, e.cache_creation_tokens,
			e.cache_creation_5m_tokens, e.cache_creation_1h_tokens
		FROM (SELECT * FROM usage_events WHERE `+where+`) e`+join,
		append(linkArgs, args...)...)
	if err != nil {
		return OutcomeReport{}, fmt.Errorf("query usage by outcome: %w", err)
	}
	defer rows.Close()

	type key struct{ session, names string }
	groups := make(map[key]*OutcomeRow)
	report := OutcomeReport{By: by}
	for rows.Next() {
		var session, names string
		var ts int64
		var r ccusage.Record
		if err := rows.Scan(&session, &names, &ts, &r.Vendor, &r.Model, &r.Input, &r.Output,
			&r.CacheRead, &r.CacheCreate, &r.CacheCreate5m, &r.CacheCreate1h); err != nil {
			return OutcomeReport{}, fmt.Errorf("scan usage by outcome: %w", err)
		}
		r.Time = time.Unix(ts, 0).UTC()
		p := ccusage.PriceUSD(r)
		report.Total.add(p)
		if by == "" {
			continue
		}
		k := key{names: names}
		if (by == "goal" || by == "workflow") && names != "[]" {
			k.session = session
		}
		row := groups[k]
		if row == nil {
			row = &OutcomeRow{SessionID: k.session}
			if err := json.Unmarshal([]byte(names), &row.Outcomes); err != nil {
				return OutcomeReport{}, fmt.Errorf("decode %s outcomes: %w", by, err)
			}
			groups[k] = row
		}
		row.add(p)
	}
	if err := rows.Err(); err != nil {
		return OutcomeReport{}, err
	}
	for _, row := range groups {
		report.Rows = append(report.Rows, *row)
	}
	slices.SortFunc(report.Rows, func(a, b OutcomeRow) int {
		if len(a.Outcomes) == 0 && len(b.Outcomes) != 0 {
			return 1
		}
		if len(b.Outcomes) == 0 && len(a.Outcomes) != 0 {
			return -1
		}
		if c := slices.Compare(a.Outcomes, b.Outcomes); c != 0 {
			return c
		}
		return strings.Compare(a.SessionID, b.SessionID)
	})
	return report, nil
}
