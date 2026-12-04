package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tmc/cc"
	"github.com/tmc/cc/cass"
	"github.com/tmc/cc/cass/service"
	"github.com/tmc/cc/ccfriction"
)

func TestFrictionCommand(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	path := filepath.Join(dir, "synthetic.jsonl")
	const session = `{"type":"system","subtype":"compact_boundary","compactMetadata":{"trigger":"auto","preTokens":12},"uuid":"compact","sessionId":"synthetic","timestamp":"2020-01-01T00:00:00Z"}
{"type":"user","uuid":"first","sessionId":"synthetic","timestamp":"2020-01-01T00:00:00Z","message":{"role":"user","content":"Read a file"}}
{"type":"assistant","uuid":"call","sessionId":"synthetic","timestamp":"2020-01-01T00:01:00Z","message":{"role":"assistant","content":[{"type":"tool_use","name":"Read","id":"t1","input":{"path":"x"}},{"type":"tool_use","name":"Write","id":"t2","input":{}}]}}
{"type":"user","uuid":"result","sessionId":"synthetic","timestamp":"2020-01-01T00:02:00Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","is_error":true,"content":"File does not exist"}]}}
{"type":"assistant","uuid":"side","sessionId":"synthetic","isSidechain":true,"timestamp":"2020-01-01T00:03:00Z","message":{"role":"assistant","content":[{"type":"tool_use","name":"Read","id":"t3","input":{"path":"y"}}]}}
`
	if err := os.WriteFile(path, []byte(session), 0600); err != nil {
		t.Fatal(err)
	}

	svc, err := service.New(service.Config{DBPath: filepath.Join(t.TempDir(), "index.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	if _, err := captureStdout(t, func() error { return runIndex(ctx, svc, []string{path}, false) }); err != nil {
		t.Fatal(err)
	}

	run := func(args ...string) string {
		t.Helper()
		var out bytes.Buffer
		if err := runFriction(ctx, svc, args, false, &out); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	rows := func(args ...string) []frictionRow {
		t.Helper()
		var rows []frictionRow
		for line := range strings.Lines(run(args...)) {
			var r frictionRow
			if err := json.Unmarshal([]byte(line), &r); err != nil {
				t.Fatalf("invalid NDJSON line %q: %v", line, err)
			}
			rows = append(rows, r)
		}
		return rows
	}

	// Compare the indexed session report to running the detector on the same
	// file, separately for the parent and sidechain.
	entries, err := cc.ReadFile(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	events := ccfriction.FromEntries("claude-code", entries)
	byChain := map[bool]ccfriction.Counts{true: {}, false: {}}
	for _, event := range events {
		byChain[event.IsSidechain][event.Kind]++
	}
	all := rows("-format", "json")
	if len(all) != 2*(len(toolSignals)+len(entrySignals)) {
		t.Fatalf("session reported %d rows", len(all))
	}
	for _, row := range all {
		want, ok := byChain[row.Sidechain].Rate(row.Signal)
		if !ok || row.Numerator != want.Numerator || row.Denominator != want.Denominator {
			t.Errorf("%+v: want rate %+v", row, want)
		}
		if row.Signal == "compaction" && !row.Sidechain && row.Breakdown["auto"] != 1 {
			t.Errorf("compaction trigger: %v", row.Breakdown)
		}
		if row.Experimental != (row.Signal == "correction_heuristic") {
			t.Errorf("unexpected experimental status: %+v", row)
		}
		if (row.Denominator == 0) != (row.Per100 == nil) {
			t.Errorf("rate at denominator %d: %v", row.Denominator, row.Per100)
		}
	}
	tools := rows("-by", "tool", "-session", all[0].Group, "-format", "ndjson")
	if len(tools) != 3*len(toolSignals) {
		t.Fatalf("tool view reported %d rows, want %d", len(tools), 3*len(toolSignals))
	}
	for _, r := range tools {
		if !((r.Group == "Read" || r.Group == "Write") && r.Agent == "claude-code") {
			t.Fatalf("unexpected grouping %+v", r)
		}
		if r.Signal == "failed" {
			want := 0
			if r.Group == "Read" && !r.Sidechain {
				want = 1
			}
			if r.Numerator != want || r.Denominator != 1 {
				t.Errorf("%s sidechain=%v failed = %d/%d, want %d/1",
					r.Group, r.Sidechain, r.Numerator, r.Denominator, want)
			}
		}
	}
	if table := run("-by", "day"); !strings.Contains(table, "2020-01-01") ||
		!strings.Contains(table, "1 tool_calls") || !strings.Contains(table, "sidechain") {
		t.Fatalf("day table:\n%s", table)
	}

	const added = `{"type":"user","uuid":"later","sessionId":"synthetic","timestamp":"2020-01-01T00:04:00Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t2","content":"written"}]}}
`
	if err := os.WriteFile(path, []byte(session+added), 0600); err != nil {
		t.Fatal(err)
	}
	got, err := captureStdout(t, func() error { return runIndex(ctx, svc, []string{"-friction", path}, true) })
	if err != nil || strings.TrimSpace(got) != `{"friction_sessions":1}` {
		t.Fatalf("index -friction: %q, %v", got, err)
	}
	for _, row := range rows("-by", "tool", "-format", "ndjson") {
		if row.Group == "Write" && row.Signal == "ok" && row.Numerator == 1 && row.Denominator == 1 {
			return
		}
	}
	t.Fatal("refreshed Write result missing")
}

func TestFrictionEmptyAndUnmeasured(t *testing.T) {
	svc, err := service.New(service.Config{DBPath: filepath.Join(t.TempDir(), "index.db")})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	var out bytes.Buffer
	if err := runFriction(t.Context(), svc, nil, false, &out); err != nil || !strings.Contains(out.String(), "cass index -friction") {
		t.Fatalf("unmeasured index: %q, %v", out.String(), err)
	}

	path := filepath.Join(t.TempDir(), "empty.jsonl")
	const info = `{"type":"system","subtype":"informational","sessionId":"empty","uuid":"notice","timestamp":"2020-06-01T00:00:00Z"}`
	if err := os.WriteFile(path, []byte(info+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if n, err := svc.IndexRoots(t.Context(), []string{path}); err != nil || n != 1 {
		t.Fatalf("index measured empty session: %d, %v", n, err)
	}
	out.Reset()
	if err := runFriction(t.Context(), svc, []string{"-format", "ndjson"}, false, &out); err != nil {
		t.Fatal(err)
	}
	var row frictionRow
	if err := json.NewDecoder(&out).Decode(&row); err != nil || row.Numerator != 0 || row.Denominator != 0 || row.Per100 != nil {
		t.Fatalf("measured empty session: %+v, %v", row, err)
	}
}

func TestFrictionToolGroupsSeparateHarnesses(t *testing.T) {
	groups := map[frictionGroup]*frictionCounts{}
	for _, agent := range []string{"claude-code", "pi"} {
		addFrictionSession(groups, "tool", cass.FrictionSession{Agent: agent, Events: []ccfriction.Event{
			{Kind: "ok", Tool: "Read"}, {Kind: "api_error"},
		}})
	}
	if len(groups) != 2 {
		t.Fatalf("tool groups = %v, want two harnesses", groups)
	}
	for key, g := range groups {
		if key.value != "Read" || g.counts.ToolCalls() != 1 || g.counts["api_error"] != 0 {
			t.Errorf("group %+v: counts %v", key, g.counts)
		}
	}
}
