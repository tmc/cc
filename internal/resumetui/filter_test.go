package resumetui

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestParseQuery(t *testing.T) {
	tests := []struct {
		name  string
		input string
		check func(t *testing.T, pq ParsedQuery)
	}{
		{
			name:  "structured tokens and free text",
			input: `h:cx since:24h branch:main dir:cc wrote:*_test.go has:"foo bar" cmd:go res:PASS is:running is:sub auth refactor`,
			check: func(t *testing.T, pq ParsedQuery) {
				if pq.Harness != "codex" {
					t.Errorf("Harness = %q, want codex", pq.Harness)
				}
				if pq.Since == nil || *pq.Since != 24*time.Hour {
					t.Errorf("Since = %v, want 24h", pq.Since)
				}
				if pq.Branch != "main" {
					t.Errorf("Branch = %q, want main", pq.Branch)
				}
				if pq.Dir != "cc" {
					t.Errorf("Dir = %q, want cc", pq.Dir)
				}
				if pq.Wrote != "*_test.go" {
					t.Errorf("Wrote = %q, want *_test.go", pq.Wrote)
				}
				if pq.Has != "foo bar" {
					t.Errorf("Has = %q, want %q", pq.Has, "foo bar")
				}
				if pq.Cmd != "go" {
					t.Errorf("Cmd = %q, want go", pq.Cmd)
				}
				if pq.Result != "PASS" {
					t.Errorf("Result = %q, want PASS", pq.Result)
				}
				if !pq.RunningOnly || !pq.Subagents {
					t.Errorf("RunningOnly=%v Subagents=%v, want both true", pq.RunningOnly, pq.Subagents)
				}
				if pq.FreeText != "auth refactor" {
					t.Errorf("FreeText = %q, want %q", pq.FreeText, "auth refactor")
				}
				if !pq.HasDeepOperators() {
					t.Errorf("HasDeepOperators = false, want true")
				}
			},
		},
		{
			name:  "harness badges and since all",
			input: `h:ag since:all is:named is:needs-you +sub`,
			check: func(t *testing.T, pq ParsedQuery) {
				if pq.Harness != "antigravity" {
					t.Errorf("Harness = %q, want antigravity", pq.Harness)
				}
				if pq.Since == nil || *pq.Since != 0 {
					t.Errorf("Since = %v, want 0 (all)", pq.Since)
				}
				if !pq.NamedOnly || !pq.NeedsYouOnly || !pq.Subagents {
					t.Errorf("NamedOnly=%v NeedsYouOnly=%v Subagents=%v, want all true", pq.NamedOnly, pq.NeedsYouOnly, pq.Subagents)
				}
				if pq.HasDeepOperators() {
					t.Errorf("HasDeepOperators = true, want false")
				}
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			pq := ParseQuery(tc.input)
			tc.check(t, pq)
		})
	}
}

func TestBuildRowsRecencyScopeAndRunning(t *testing.T) {
	now := time.Date(2026, 12, 20, 16, 0, 0, 0, time.UTC)
	sessions := []Session{
		{ID: "s1", FullPath: "/p/s1", Harness: "claude", Title: "Oldest", ProjectPath: "/repo/cc", GitCommonDir: "/repo/cc/.git", GitBranch: "main", Modified: now.Add(-48 * time.Hour), SizeBytes: 5000},
		{ID: "s2", FullPath: "/p/s2", Harness: "codex", Summary: "Newest in repo", ProjectPath: "/repo/cc-wt", GitCommonDir: "/repo/cc/.git", GitBranch: "feat", Modified: now.Add(-10 * time.Minute), SizeBytes: 1000},
		{ID: "s3", FullPath: "/p/s3", Harness: "antigravity", Summary: "Other repo", ProjectPath: "/repo/other", GitCommonDir: "/repo/other/.git", GitBranch: "main", Modified: now.Add(-5 * time.Minute), SizeBytes: 9000},
		{ID: "s4", FullPath: "/p/s4", Harness: "claude", Summary: "Subagent", ProjectPath: "/repo/cc", GitCommonDir: "/repo/cc/.git", Modified: now.Add(-1 * time.Minute), IsSubagent: true, ParentID: "s2"},
	}

	// Default repo scope (matches sibling worktree via GitCommonDir), recency order, subagents hidden.
	fs := FilterState{
		Now:              now,
		CurrentDir:       "/repo/cc",
		CurrentGitCommon: "/repo/cc/.git",
		Since:            7 * 24 * time.Hour,
		Running: map[string]RunningInfo{
			"/p/s2": {PIDs: []int{1234}},
		},
	}
	rows := BuildRows(sessions, fs, ViewFlat, SortRecency, nil)
	if len(rows) != 2 {
		t.Fatalf("got %d rows, want 2", len(rows))
	}
	if rows[0].Session.ID != "s2" || rows[1].Session.ID != "s1" {
		t.Errorf("recency order = [%s, %s], want [s2, s1]", rows[0].Session.ID, rows[1].Session.ID)
	}

	// Running-only filter keeps only s2.
	fs.RunningOnly = true
	rows = BuildRows(sessions, fs, ViewFlat, SortRecency, nil)
	if len(rows) != 1 || rows[0].Session.ID != "s2" {
		t.Fatalf("running filter got %d rows, want [s2]", len(rows))
	}

	// AllRepos + Size sort puts s3 (9000) first, then s1 (5000), then s2 (1000).
	fs.RunningOnly = false
	fs.AllRepos = true
	rows = BuildRows(sessions, fs, ViewFlat, SortSize, nil)
	if len(rows) != 3 || rows[0].Session.ID != "s3" || rows[1].Session.ID != "s1" {
		t.Fatalf("size sort got %d rows (first=%v), want [s3, s1, s2]", len(rows), rows[0].Session.ID)
	}
}

func TestBuildRowsTreeAndRepoGroup(t *testing.T) {
	now := time.Date(2026, 12, 20, 16, 0, 0, 0, time.UTC)
	sessions := []Session{
		{ID: "ag-parent-1", FullPath: "/p/parent", Harness: "antigravity", Summary: "Coordinator", ProjectPath: "/repo/cc", GitBranch: "main", Modified: now.Add(-5 * time.Minute)},
		{ID: "ag-child-1", FullPath: "/p/child1", Harness: "antigravity", Summary: "Worker 1", ProjectPath: "/repo/cc", GitBranch: "main", Modified: now.Add(-4 * time.Minute), IsSubagent: true, ParentID: "parent-1"},
		{ID: "ag-child-2", FullPath: "/p/child2", Harness: "antigravity", Summary: "Worker 2", ProjectPath: "/repo/cc", GitBranch: "main", Modified: now.Add(-3 * time.Minute), IsSubagent: true, ParentID: "ag-parent-1"},
		{ID: "s-other", FullPath: "/p/other", Harness: "claude", Summary: "Other", ProjectPath: "/repo/lib", GitBranch: "dev", Modified: now.Add(-2 * time.Minute)},
	}
	fs := FilterState{Now: now, AllRepos: true}

	// Tree view expanded.
	rows := BuildRows(sessions, fs, ViewTree, SortRecency, map[string]bool{})
	if len(rows) != 4 {
		t.Fatalf("tree expanded got %d rows, want 4", len(rows))
	}
	var parentRow *ListRow
	for i := range rows {
		if rows[i].Session.ID == "ag-parent-1" {
			parentRow = &rows[i]
			if !parentRow.HasChildren || parentRow.TreePrefix != "▾ " {
				t.Errorf("parent row HasChildren=%v TreePrefix=%q", parentRow.HasChildren, parentRow.TreePrefix)
			}
			if rows[i+1].TreePrefix != "├─ " || rows[i+2].TreePrefix != "└─ " {
				t.Errorf("child prefixes = %q, %q; want ├─ , └─ ", rows[i+1].TreePrefix, rows[i+2].TreePrefix)
			}
		}
	}
	if parentRow == nil {
		t.Fatal("parent row not found")
	}

	// Tree view collapsed hides the 2 children.
	collapsed := map[string]bool{parentRow.GroupKey: true}
	rows = BuildRows(sessions, fs, ViewTree, SortRecency, collapsed)
	if len(rows) != 2 {
		t.Fatalf("tree collapsed got %d rows, want 2", len(rows))
	}

	// RepoGroup view creates group headers and supports collapsing.
	rows = BuildRows(sessions, fs, ViewRepoGroup, SortRecency, map[string]bool{})
	headers := 0
	var firstHeaderKey string
	for _, r := range rows {
		if r.IsGroupHeader {
			headers++
			if firstHeaderKey == "" {
				firstHeaderKey = r.GroupKey
			}
		}
	}
	if headers != 2 {
		t.Fatalf("repo group headers = %d, want 2", headers)
	}
	rowsCollapsed := BuildRows(sessions, fs, ViewRepoGroup, SortRecency, map[string]bool{firstHeaderKey: true})
	if len(rowsCollapsed) >= len(rows) {
		t.Errorf("collapsing repo group did not reduce rows: %d vs %d", len(rowsCollapsed), len(rows))
	}
}

func TestPreviewCacheLRU(t *testing.T) {
	c := newPreviewCache(2)
	k1 := previewCacheKey{path: "a", tab: TabConversation}
	k2 := previewCacheKey{path: "b", tab: TabConversation}
	k3 := previewCacheKey{path: "c", tab: TabConversation}

	c.put(k1, PreviewData{Body: "1"})
	c.put(k2, PreviewData{Body: "2"})
	// Touch k1 so k2 becomes LRU.
	if d, ok := c.get(k1); !ok || d.Body != "1" {
		t.Fatalf("get(k1) = (%v, %v), want 1", d, ok)
	}
	c.put(k3, PreviewData{Body: "3"})
	if _, ok := c.get(k2); ok {
		t.Errorf("expected k2 to be evicted")
	}
	if _, ok := c.get(k1); !ok {
		t.Errorf("expected k1 to remain cached")
	}
	if _, ok := c.get(k3); !ok {
		t.Errorf("expected k3 to be cached")
	}
}

func TestMatchesScopeSymlinkCanonicalization(t *testing.T) {
	tmp := t.TempDir()
	realDir := filepath.Join(tmp, "volumes", "repo")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	linkDir := filepath.Join(tmp, "home-repo")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatal(err)
	}

	now := time.Now()
	sessions := []Session{
		{ID: "s1", FullPath: "/p/s1", Harness: "antigravity", Summary: "Symlinked repo", ProjectPath: realDir, Modified: now.Add(-time.Minute)},
	}
	fs := FilterState{
		Now:        now,
		CurrentDir: linkDir,
		Since:      24 * time.Hour,
	}
	rows := BuildRows(sessions, fs, ViewFlat, SortRecency, nil)
	if len(rows) != 1 || rows[0].Session.ID != "s1" {
		t.Fatalf("expected symlinked repo to match scope; got %d rows", len(rows))
	}
}
