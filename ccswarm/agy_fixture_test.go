package ccswarm

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"
)

// testdata/agy-swarm is a synthetic Antigravity CLI swarm.
func TestReadAntigravityFixture(t *testing.T) {
	const coord = "00000009-1111-4111-8111-000000000009"
	opts := Options{AntigravityHome: filepath.Join("testdata", "agy-swarm")}
	s, err := Read(context.Background(), coord, opts)
	if err != nil {
		t.Fatal(err)
	}

	if want := "/home/user/example"; s.Workspace != want {
		t.Errorf("Workspace = %q, want %q", s.Workspace, want)
	}
	if want := "Review the example: Check the API and the tests."; s.Goal != want {
		t.Errorf("Goal = %q, want %q", s.Goal, want)
	}
	wantThreads := []Thread{
		{ID: "t-api", Title: "API", Goal: "Check exported names.", Members: []string{"interface-reviewer"}},
		{ID: "t-tests", Title: "Tests", Goal: "Check test coverage.", Members: []string{"tester"}},
	}
	if !reflect.DeepEqual(s.Threads, wantThreads) {
		t.Errorf("Threads = %+v\nwant %+v", s.Threads, wantThreads)
	}
	if len(s.Tasks) != 2 || s.Tasks[0].Owner != "interface-reviewer" || s.Tasks[0].Subject != "Check the API" {
		t.Errorf("Tasks = %+v", s.Tasks)
	}

	byName := make(map[string]Member)
	for _, m := range s.Members {
		byName[m.Name] = m
	}
	fp := byName["interface-reviewer"]
	if fp.Liveness != "killed" || !fp.Killed || fp.ParentID != coord {
		t.Errorf("interface-reviewer = %+v, want killed liveness with parent %s", fp, coord)
	}
	if fp.Workspace != "/home/user/example" {
		t.Errorf("interface-reviewer Workspace = %q", fp.Workspace)
	}
	if fp.SessionPath == "" {
		t.Error("interface-reviewer SessionPath not resolved")
	}
	if c := byName["coordinator"]; c.Role != "coordinator" || c.ParentID != "" || c.Task != "" {
		t.Errorf("coordinator = %+v", c)
	}
}

func TestPlanGoalAndGroups(t *testing.T) {
	tests := []struct {
		name        string
		goal        string
		wantGoal    string
		plan        agPlan
		wantThreads []Thread
	}{
		{
			name:     "string goal with groups",
			goal:     `"Extend x/apfs"`,
			wantGoal: "Extend x/apfs",
			plan: agPlan{Groups: []agThread{
				{Name: "Carbon Independent Review", Status: "done", Members: []string{"carbon-reviewer"}},
				{ID: "wave1", Title: "Wave 1", Status: "done"},
			}},
			wantThreads: []Thread{
				{Title: "Carbon Independent Review", Status: "done", Members: []string{"carbon-reviewer"}},
				{ID: "wave1", Title: "Wave 1", Status: "done"},
			},
		},
		{
			name:     "title only",
			goal:     `{"title":"Audit"}`,
			wantGoal: "Audit",
		},
		{
			name:     "malformed goal",
			goal:     `[1]`,
			wantGoal: "",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := planGoal([]byte(tt.goal)); got != tt.wantGoal {
				t.Errorf("planGoal(%s) = %q, want %q", tt.goal, got, tt.wantGoal)
			}
			if got := planThreads(tt.plan); !reflect.DeepEqual(got, tt.wantThreads) {
				t.Errorf("planThreads = %+v, want %+v", got, tt.wantThreads)
			}
		})
	}
}
