package store

import (
	"context"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tmc/cc/cass"
	"github.com/tmc/cc/ccfriction"
)

// These writers can bypass BatchIndex. Check the stored columns, including the
// denormalized copies used by search and API request correlation.
func TestAncillaryWritesRedact(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("CC_INDEX_REDACT", "true")
	db := newTestStore(t)
	ctx := t.Context()
	const canary = "ancillarysyntheticcanary"
	const value = "example password=" + canary
	const clean = "example password=[redacted:credential-assignment]"
	work := filepath.Join(home, "work")
	write := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check := func(query string, parts ...string) {
		t.Helper()
		var got string
		if err := db.db.QueryRowContext(ctx, query).Scan(&got); err != nil {
			t.Fatal(err)
		}
		for _, want := range parts {
			if !strings.Contains(got, want) {
				t.Errorf("%s = %q, missing %q", query, got, want)
			}
		}
		if strings.Contains(got, canary) || strings.Contains(got, home) {
			t.Errorf("%s contains an unredacted value: %q", query, got)
		}
	}
	write(db.BatchIndex(ctx, []cass.Session{{ID: "sid", SourcePath: filepath.Join(work, "input"), Agent: "synthetic"}}))
	_, err := db.ReplaceSessionSkills(ctx, []cass.Session{{ID: "sid", Skills: []cass.SkillUse{{Name: "skillexample", Evidence: []string{value}}}}})
	write(err)
	check("SELECT evidence_json FROM session_skills", clean)
	write(db.BackfillArtifactEvents(ctx, "sid", []cass.Artifact{{EventID: "event", Source: "tool_result", Title: value}}))
	check("SELECT title FROM artifact_events", clean)
	write(db.SaveMapping(ctx, "tty", "native", "sid", work, value, 1))
	check("SELECT workspace || title FROM session_mapping", "~/work", clean)
	write(db.SaveRepos(ctx, []Repo{{GitCommonDir: work, Remote: value}}))
	check("SELECT git_common_dir || remote FROM repos", "~/work", clean)
	write(db.SaveJob(ctx, Job{ShortID: "job", Intent: value, OutputResult: value, LinkScanPath: work}))
	check("SELECT intent || output_result || link_scan_path FROM jobs", clean, "~/work")

	encoded := `{"password":"` + canary + `","label":"example"}`
	write(db.SaveAgentDef(ctx, AgentDef{Name: "agent", Description: value, ToolsJSON: encoded, Searchable: value}))
	check("SELECT description || tools_json || searchable FROM agent_defs", clean, `"label":"example"`)
	write(db.SaveTeamConfig(ctx, TeamConfig{Name: "team", Description: value, Members: []TeamMember{{Prompt: value, CWD: work}}}))
	check("SELECT description || members_json FROM team_configs", clean, "~/work")
	check("SELECT prompt || cwd FROM team_members", clean, "~/work")

	_, err = db.RefreshFriction(ctx, func(_ context.Context, _, _, path string) ([]ccfriction.Event, error) {
		if path != filepath.Join(work, "input") {
			t.Fatalf("source path = %q", path)
		}
		return []ccfriction.Event{{Kind: "failed", Tool: value}}, nil
	})
	write(err)
	check("SELECT tool FROM friction_events", clean)

	// A request can copy an old session's title and workspace even if it
	// does not contain a prompt of its own.
	_, err = db.db.ExecContext(ctx, "UPDATE sessions SET title=?, workspace=? WHERE id='sid'", value, work)
	write(err)
	write(db.BatchIndexRequests(ctx, []cass.APIRequest{{ID: "request", IT2SessionID: "tty", SessionID: "sid", SourceFile: work,
		Breakdown: &cass.ContextBreakdown{ToolBytes: map[string]int{value: 3}, SkillNames: []string{value}},
	}}))
	check("SELECT workspace || title FROM session_mapping", "~/work", clean)
	check("SELECT context_breakdown_json || source_file FROM api_requests", clean, "~/work")
	reqs, err := db.QueryRequests(ctx, "sid")
	write(err)
	if len(reqs) != 1 || reqs[0].SourceFile != work || reqs[0].Breakdown == nil || reqs[0].Breakdown.ToolBytes[clean] != 3 {
		t.Fatalf("request readback = %+v", reqs)
	}
	var raw string
	write(db.db.QueryRowContext(ctx, "SELECT tools_json FROM agent_defs").Scan(&raw))
	if !json.Valid([]byte(raw)) {
		t.Fatalf("invalid JSON after redaction: %q", raw)
	}
}
