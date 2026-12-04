package service

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/tmc/cc/cass"
	"github.com/tmc/cc/cass/collector"
	"github.com/tmc/cc/cass/store"
)

func TestMemoryIndexScope(t *testing.T) {
	root := filepath.Join(t.TempDir(), "projects")
	svc := newTestService(t, &collector.ClaudeCode{Root: root})
	ctx := t.Context()
	project := func(name string) string { return filepath.Join(root, name, "memory") }
	for _, name := range []string{"red", "blue"} {
		dir := project(name)
		if err := os.MkdirAll(dir, 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "MEMORY.md"), []byte("synthetic "+name), 0600); err != nil {
			t.Fatal(err)
		}
	}
	list := func() []string {
		t.Helper()
		rows, err := svc.Memory(ctx, store.MemoryQuery{Query: "synthetic"})
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, r := range rows {
			out = append(out, r.Project)
		}
		return out
	}
	if _, err := svc.IndexRoots(ctx, []string{filepath.Dir(project("red"))}); err != nil {
		t.Fatal(err)
	}
	if got := list(); len(got) != 1 || got[0] != "red" {
		t.Fatalf("targeted import found %v, want red", got)
	}
	if _, err := svc.IndexPaths(ctx, []string{project("blue")}); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(project("red")); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.IndexPaths(ctx, []string{project("red")}); err != nil {
		t.Fatal(err)
	}
	if got := list(); len(got) != 1 || got[0] != "blue" {
		t.Fatalf("after memory directory removal found %v, want blue", got)
	}
}

func TestDecisionRepoWithoutUsage(t *testing.T) {
	root := t.TempDir()
	gitDir := initRepo(t, filepath.Join(root, "demo"), "https://example.invalid/demo")
	s := newTestStoreDB(t)
	sessions := []cass.Session{{ID: "demo", Workspace: filepath.Dir(gitDir),
		Decisions: []cass.Decision{{Kind: "plan", Text: "verify", Answer: "accepted"}},
	}}
	ctx := t.Context()
	newRepoAttributor(ctx, s).attribute(sessions)
	if err := s.BatchIndex(ctx, sessions); err != nil {
		t.Fatal(err)
	}
	rows, err := s.Decisions(ctx, cass.DecisionQuery{Repo: gitDir})
	if err != nil || len(rows) != 1 || rows[0].Repo != gitDir {
		t.Fatalf("repo decisions = %v, %v", rows, err)
	}
}
