package main

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tmc/cc/cass"
	"github.com/tmc/cc/cass/service"
	"github.com/tmc/cc/cass/store"
)

func TestDecisionReports(t *testing.T) {
	path := mcpFixture(t)
	svc, err := service.New(service.Config{DBPath: path, ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()

	for _, tc := range []struct {
		name string
		args []string
		want string
		err  string
	}{
		{"table", []string{"-session", "session-a"}, "Match the waypoint", ""},
		{"repo", []string{"-repo", "/different/.git", "-format", "ndjson"}, "", ""},
		{"session", []string{"-session", "session-b", "-format", "ndjson"}, "", ""},
		{"exclusive end", []string{"-until", fixtureFreshness, "-format", "ndjson"}, "", ""},
		{"inclusive start", []string{"-since", fixtureFreshness, "-format", "ndjson"}, "cerulean", ""},
		{"bad format", []string{"-format", "xml"}, "", "unknown format"},
		{"negative limit", []string{"-n", "-1"}, "", "non-negative"},
		{"bad start", []string{"-since", "30wd"}, "", "want a date"},
		{"reversed bounds", []string{"-since", "2025-03-01", "-until", "2025-02-01"}, "", "precedes"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out strings.Builder
			err := runDecisions(t.Context(), svc, tc.args, false, &out)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("error = %v, want %q", err, tc.err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if tc.want == "" && out.Len() != 0 || !strings.Contains(out.String(), tc.want) {
				t.Errorf("got %q, want %q", out.String(), tc.want)
			}
		})
	}
	for _, s := range []string{"28d", "4w"} {
		to := time.Date(2025, 3, 1, 1, 23, 0, 0, time.UTC)
		got, err := decisionSince(s, to)
		want := to.AddDate(0, 0, -28)
		if err != nil || !got.Equal(want) {
			t.Errorf("decisionSince(%q) = %v, %v; want %v", s, got, err, want)
		}
	}
}

func TestMCPDecisionPages(t *testing.T) {
	// UUIDs are opaque references. The presentation text can be clipped
	// independently without shortening the key that read_session needs.
	uuid := strings.Repeat("q", 300)
	path := mcpFixture(t, cass.Session{
		ID: "session-long", Agent: "claude-code",
		Decisions: []cass.Decision{
			{Kind: "plan", EntryUUID: uuid, Time: time.Unix(100, 0), Text: strings.Repeat("x", 80000)},
			{Kind: "gate", Time: time.Unix(50, 0), Text: "older decision"},
		},
	})
	c := startMCPClient(t, path)
	a := c.tool(t, "decisions", map[string]any{"session_id": "session-long", "limit": 1}, false)
	if len(a.Rows) != 1 || a.NextCursor == nil || *a.NextCursor != 1 {
		t.Fatalf("first page: %d rows, cursor %v", len(a.Rows), a.NextCursor)
	}
	var first cass.Decision
	if err := json.Unmarshal(a.Rows[0], &first); err != nil || first.EntryUUID != uuid || !strings.HasSuffix(first.Text, "…") {
		t.Fatalf("first row: uuid %q, text length %d, err %v", first.EntryUUID, len(first.Text), err)
	}
	b := c.tool(t, "decisions", map[string]any{"session_id": "session-long", "limit": 1, "cursor": 1}, false)
	if len(b.Rows) != 1 || b.NextCursor != nil || !strings.Contains(string(b.Rows[0]), "older decision") {
		t.Fatalf("second page: rows %s, cursor %v", b.Rows, b.NextCursor)
	}
}

func TestMemoryReport(t *testing.T) {
	root := filepath.Join(t.TempDir(), "projects")
	dbPath := mcpFixture(t)
	db, err := store.New(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	const project = "fixture"
	m := cass.MemoryFile{
		Project: project, Path: filepath.Join(root, project, "memory", "MEMORY.md"),
		Name: "Team colors", Description: "First line\nSecond line", Type: "project",
		ModifiedAt: time.Unix(1700000000, 0), Body: "Internal body token periwinkle.",
	}
	if err := db.ReplaceMemoryFiles(t.Context(), root, project, []cass.MemoryFile{m}); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	svc, err := service.New(service.Config{DBPath: dbPath, ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	for _, tc := range []struct {
		args []string
		want string
	}{
		{nil, "First line Second line"},
		{[]string{"-format", "ndjson", "-project", project}, `"staleness":"unread"`},
		{[]string{"-format", "ndjson", "-project", "other"}, ""},
	} {
		var out strings.Builder
		if err := runMemory(t.Context(), svc, tc.args, false, &out); err != nil {
			t.Fatal(err)
		}
		if tc.want == "" && out.Len() != 0 || !strings.Contains(out.String(), tc.want) || strings.Contains(out.String(), "periwinkle") {
			t.Errorf("memory %q = %q, want %q", tc.args, out.String(), tc.want)
		}
	}
}

func TestMemorySearchFlags(t *testing.T) {
	for _, tc := range []struct {
		args []string
		ok   bool
	}{
		{[]string{"-kind", "memory", "-n", "2", "fixture"}, true},
		{[]string{"-kind", "memory", "-render", "fixture"}, false},
		{[]string{"-kind", "memory", "-agent", "claude-code", "fixture"}, false},
		{[]string{"-kind", "unknown", "fixture"}, false},
	} {
		req, opts, err := buildSearchRequest(tc.args)
		if tc.ok {
			if err != nil || !opts.memory || req.Query != "fixture" || req.Limit != 2 {
				t.Errorf("search %q = %+v, %+v, %v", tc.args, req, opts, err)
			}
		} else if err == nil {
			t.Errorf("search %q accepted unsupported flag", tc.args)
		}
	}
}
