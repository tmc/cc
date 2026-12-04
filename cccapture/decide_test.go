package cccapture

import "testing"

func TestDecide(t *testing.T) {
	st := &State{data: stateData{
		Sessions: map[string]bool{"include": true, "omit": false},
		Paths: map[string]bool{
			"/work": false, "/work/open": true, "/work/open/private": false,
			"/repo/site": true, "/local/dev": false,
		},
	}}
	for _, tt := range []struct {
		name            string
		projectDisabled bool
		exclude         []string
		global          bool
		id, cwd, repo   string
		want            Decision
	}{
		{"project off beats session on", true, nil, true, "include", "/work/open", "/work", Decision{false, "project-disabled"}},
		{"excluded folder beats session on", false, []string{"/work/open"}, true, "include", "/work/open/nested", "/work", Decision{false, "exclude"}},
		{"excluded repo beats session on", false, []string{"/repo"}, true, "include", "/else", "/repo/site", Decision{false, "exclude"}},
		{"excluded sibling distinct", false, []string{"/else/foo"}, true, "", "/else/foobar", "", Decision{true, "global"}},
		{"session on beats folder off", false, nil, false, "include", "/work", "/work", Decision{true, "session"}},
		{"session off beats folder on", false, nil, true, "omit", "/work/open", "/work", Decision{false, "session"}},
		{"longest allows", false, nil, false, "", "/work/open/nested", "/work", Decision{true, "path"}},
		{"longest denies", false, nil, true, "", "/work/open/private/nested", "/work", Decision{false, "path"}},
		{"whole components", false, nil, true, "", "/work/opener", "/work", Decision{false, "path"}},
		{"clean cwd", false, nil, false, "", "/work/open/../opener", "", Decision{false, "path"}},
		{"repo rule", false, nil, false, "", "/else", "/repo/site", Decision{true, "path"}},
		{"equal specificity favors off", false, nil, true, "", "/local/dev", "/repo/site", Decision{false, "path"}},
		{"global opt in", false, nil, true, "", "/else", "", Decision{true, "global"}},
		{"default off", false, nil, false, "", "/else", "", Decision{false, "global"}},
		{"unknown cwd", false, nil, true, "include", "", "/work/open", Decision{false, "unknown-cwd"}},
		{"relative cwd", false, nil, true, "include", "work", "/work/open", Decision{false, "unknown-cwd"}},
		{"filesystem root exclusion", false, []string{"/"}, true, "", "/work", "", Decision{false, "exclude"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg := Config{tt.projectDisabled, tt.exclude, tt.global}
			p := Place{SessionID: tt.id, CWD: tt.cwd, Repo: tt.repo}
			if got := Decide(st, cfg, p); got != tt.want {
				t.Fatalf("Decide = %+v, want %+v", got, tt.want)
			}
		})
	}
}
