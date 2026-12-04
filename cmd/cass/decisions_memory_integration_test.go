package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tmc/cc/cass"
	"github.com/tmc/cc/cass/collector"
	"github.com/tmc/cc/cass/service"
	"github.com/tmc/cc/cass/store"
)

// TestIndexDecisionsAndMemory crosses six labelled decision cases with five
// file-access patterns. Twenty sessions belong to the project with the memory
// files. The other ten exercise project isolation.
func TestIndexDecisionsAndMemory(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("CLAUDE_HOME", filepath.Join(root, ".claude"))
	t.Setenv("XDG_CACHE_HOME", filepath.Join(root, "cache"))
	t.Setenv("CC_INDEX_REDACT", "")
	projects := filepath.Join(root, ".claude", "projects")
	project := "-fixture-alpha"
	memDir := filepath.Join(projects, project, "memory")

	const question = `{"type":"assistant","uuid":"question","timestamp":"2026-01-02T09:00:00Z","message":{"role":"assistant","content":[{"type":"tool_use","id":"ask","name":"AskUserQuestion","input":{"questions":[{"question":"Which tile?","options":[{"label":"blue","description":"A cool color"},{"label":"red","description":"A warm color"}]}]}}]}}` + "\n"
	const answered = `{"type":"user","uuid":"answer","timestamp":"2026-01-02T09:01:00Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"ask","content":"Selected blue."}]},"toolUseResult":{"answers":{"Which tile?":"blue"},"annotations":{"Which tile?":{"notes":"Match the sky"}}}}` + "\n"
	const plan = `{"type":"assistant","uuid":"plan","timestamp":"2026-01-02T09:02:00Z","message":{"role":"assistant","content":[{"type":"tool_use","id":"exit","name":"ExitPlanMode","input":{"plan":"Paint a tile"}}]}}` + "\n"
	const approved = `{"type":"user","uuid":"approval","timestamp":"2026-01-02T09:03:00Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"exit","content":"User has approved your plan. You can now start coding."}]}}` + "\n"
	const rejected = `{"type":"user","uuid":"rejection","timestamp":"2026-01-02T09:03:00Z","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"exit","is_error":true,"content":"The user doesn't want to proceed with this tool use."}]}}` + "\n"
	const gate = `{"type":"attachment","uuid":"gate","timestamp":"2026-01-02T09:04:00Z","attachment":{"type":"goal_status","condition":"The tile is dry","met":true,"reason":"Inspection passed"}}` + "\n"
	const decoy = `{"type":"user","uuid":"prose","timestamp":"2026-01-02T09:05:00Z","message":{"role":"user","content":"AskUserQuestion what should we do? User has approved your plan."}}` + "\n"
	decisions := []struct {
		lines string
		want  []string // one kind/answer label per indexed decision
	}{
		{question + answered, []string{"question/blue"}},
		{plan + approved + decoy, []string{"plan/accepted"}},
		{plan + rejected, []string{"plan/rejected"}},
		{question + decoy, []string{"question/"}},
		{question + answered + gate, []string{"question/blue", "gate/complete"}},
		{decoy, nil},
	}
	accesses := [][]string{
		{"Read MEMORY.md"},
		{"Read MEMORY.md", "Read MEMORY.md"},
		{"Read MEMORY.md", "Read colors.md"},
		{"Read colors.md", "Read ../memory-copy/colors.md"},
		{"Write MEMORY.md", "Read ../README.md"},
	}

	mtime := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	write := func(path, content string, mt time.Time) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, mt, mt); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(memDir, "MEMORY.md"), "---\nname: Fixtures\ndescription: An index of tiles\ntype: project\n---\n", mtime)
	write(filepath.Join(memDir, "colors.md"), "---\nname: Palette\ndescription: Synthetic swatch\ntype: reference\n---\nMix a periwinkle glaze.\n", mtime.Add(7*24*time.Hour))
	write(filepath.Join(memDir, "unused.md"), "Never opened.\n", mtime)
	wantDecisions := make(map[string]int)
	for i, d := range decisions {
		p := project
		if i >= 4 {
			p = "-fixture-beta"
		}
		for j, access := range accesses {
			file := fmt.Sprintf("fixture-%d-%d.jsonl", i, j)
			var b strings.Builder
			b.WriteString(d.lines)
			for k, a := range access {
				tool, name, _ := strings.Cut(a, " ")
				path := filepath.Join(projects, p, "memory", name)
				fmt.Fprintf(&b, `{"type":"assistant","uuid":"access-%d","timestamp":"2026-01-02T10:00:00Z","message":{"role":"assistant","content":[{"type":"tool_use","id":"read-%d","name":%q,"input":{"file_path":%q}}]}}`+"\n", k, k, tool, path)
			}
			write(filepath.Join(projects, p, file), b.String(), mtime)
			for _, label := range d.want {
				wantDecisions[file+" "+label]++
			}
		}
	}

	// The child reuses both its parent's call IDs and entry UUIDs. Its
	// answer and source link must remain distinct, and its Read adds
	// one call while leaving the number of readers unchanged.
	const childSource = "subagents/agent-probe.jsonl"
	child := filepath.Join(projects, project, "fixture-0-0", childSource)
	childQuestion := strings.ReplaceAll(question, "Which tile?", "Which grout?")
	childAnswer := strings.NewReplacer("Which tile?", "Which grout?", "blue", "red").Replace(answered)
	childRead := fmt.Sprintf(`{"type":"assistant","uuid":"child-read","timestamp":"2026-01-03T10:00:00Z","message":{"role":"assistant","content":[{"type":"tool_use","id":"read-0","name":"Read","input":{"file_path":%q}}]}}`+"\n", filepath.Join(memDir, "MEMORY.md"))
	write(child, childQuestion+childAnswer+childRead, mtime)
	wantDecisions["fixture-0-0.jsonl question/red"]++

	// An index created before these extractors already has a scan cursor.
	// Every fixture's mtime precedes it, so an ordinary incremental scan
	// would skip the entire corpus.
	dbPath := filepath.Join(root, "index.db")
	st, err := store.New(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetMeta(t.Context(), "last_indexed_at", "1767398400"); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	svc, err := service.New(service.Config{DBPath: dbPath, Collectors: []cass.Collector{&collector.ClaudeCode{Root: projects}}})
	if err != nil {
		t.Fatal(err)
	}
	defer svc.Close()
	for _, want := range []int{30, 0} {
		n, err := svc.Index(t.Context(), false)
		if err != nil || n != want {
			t.Fatalf("index: %d sessions, %v; want %d", n, err, want)
		}
	}

	var out bytes.Buffer
	if err := runDecisions(t.Context(), svc, []string{"-format", "ndjson"}, false, &out); err != nil {
		t.Fatal(err)
	}
	gotDecisions := make(map[string]int)
	for dec := json.NewDecoder(&out); dec.More(); {
		var row struct {
			cass.Decision
			Show []string
		}
		if err := dec.Decode(&row); err != nil {
			t.Fatal(err)
		}
		path, err := svc.SourcePath(t.Context(), row.SessionID)
		if err != nil {
			t.Fatal(err)
		}
		gotDecisions[filepath.Base(path)+" "+row.Kind+"/"+row.Answer]++
		if len(row.Show) < 5 || !slices.Equal(row.Show[:4], []string{"cass", "-db", dbPath, "show"}) {
			t.Fatalf("decision show link = %q", row.Show)
		}
		var page bytes.Buffer
		if err := runShow(t.Context(), svc, row.Show[4:], &page); err != nil {
			t.Fatalf("%q: %v", row.Show, err)
		}
		if filepath.Base(path) == "fixture-0-0.jsonl" {
			source, wantText, otherText := "", "Which tile?", "Which grout?"
			if row.Answer == "red" {
				source, wantText, otherText = childSource, otherText, wantText
			}
			if row.EntryUUID != "answer" || row.Sidechain != source {
				t.Errorf("answer %q source = %q entry %q, want %q entry answer", row.Answer, row.Sidechain, row.EntryUUID, source)
			}
			if !strings.Contains(page.String(), wantText) || strings.Contains(page.String(), otherText) {
				t.Errorf("%q: expected transcript containing %q only, got %q", row.Show, wantText, page.String())
			}
		}
	}
	if !maps.Equal(gotDecisions, wantDecisions) {
		t.Errorf("decisions = %v, want %v", gotDecisions, wantDecisions)
	}

	if err := runMemory(t.Context(), svc, []string{"-project", project, "-format", "ndjson"}, false, &out); err != nil {
		t.Fatal(err)
	}
	type counts struct {
		calls, sessions int
		staleness       string
	}
	got := make(map[string]counts)
	for dec := json.NewDecoder(&out); dec.More(); {
		var row store.MemoryRow
		if err := dec.Decode(&row); err != nil {
			t.Fatal(err)
		}
		got[filepath.Base(row.Path)] = counts{row.ReadCount, row.SessionCount, row.Staleness}
		if row.ProjectSessions != 20 || row.ProjectReadSessions != 16 {
			t.Errorf("%s: project read rate %d/%d, want 16/20", row.Path, row.ProjectReadSessions, row.ProjectSessions)
		}
	}
	want := map[string]counts{"MEMORY.md": {17, 12, "current"}, "colors.md": {8, 8, "modified"}, "unused.md": {0, 0, "unread"}}
	if !maps.Equal(got, want) {
		t.Errorf("memory use = %v, want %v", got, want)
	}
	search := func(want bool) {
		t.Helper()
		result, err := captureStdout(t, func() error {
			return runSearch(t.Context(), svc, []string{"-kind", "memory", "periwinkle"}, true)
		})
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(result, "colors.md") != want {
			t.Fatalf("memory search for periwinkle = %s, want colors.md present = %t", result, want)
		}
	}
	search(true)
	if err := os.Remove(filepath.Join(memDir, "colors.md")); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Index(t.Context(), false); err != nil {
		t.Fatal(err)
	}
	search(false)
}
