package collector

import (
	"context"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tmc/cc"
	"github.com/tmc/cc/cass"
	"github.com/tmc/cc/ccswarm"
)

// agySwarmBrain is a synthetic Antigravity CLI swarm.
var agySwarmBrain = filepath.Join("..", "..", "ccswarm", "testdata", "agy-swarm", "brain")

const agySwarmID = "00000009-1111-4111-8111-000000000009"

func TestAntigravitySwarmSessions(t *testing.T) {
	c := &Antigravity{}

	lead, err := c.parseBrainSession(filepath.Join(agySwarmBrain, agySwarmID))
	if err != nil {
		t.Fatal(err)
	}
	if lead.TeamName != agySwarmID || lead.AgentName != "" || !lead.IsTeamLead {
		t.Errorf("coordinator team = %q agent = %q lead = %v; want %q, \"\", true",
			lead.TeamName, lead.AgentName, lead.IsTeamLead, agySwarmID)
	}
	if lead.Workspace != "/home/user/example" {
		t.Errorf("coordinator Workspace = %q", lead.Workspace)
	}
	st := lead.Stats
	if st.TeamMembersSpawned != 1 || st.TeamInboxSends != 1 || st.TeamInboxReads != 1 {
		t.Errorf("coordinator stats spawned=%d sends=%d reads=%d; want 1, 1, 1",
			st.TeamMembersSpawned, st.TeamInboxSends, st.TeamInboxReads)
	}
	if lead.Metadata["swarm_role"] != "coordinator" || lead.Metadata["swarm_id"] != agySwarmID {
		t.Errorf("coordinator swarm metadata = %v", lead.Metadata)
	}

	links, _ := lead.Metadata["session_links"].([]cass.SessionLink)
	got := make(map[string]bool)
	for _, l := range links {
		if l.Kind == "team" {
			got[l.Action+" "+l.SourceSession+"->"+l.TargetSession] = true
		}
	}
	for _, want := range []string{
		"team-spawn team-lead->interface-reviewer",
		"team-message team-lead->interface-reviewer",
	} {
		if !got[want] {
			t.Errorf("missing team link %q; have %v", want, got)
		}
	}
	// The post also mentions doc-reviewer and test-reviewer, who are not
	// in the trimmed fixture roster, and @coordinator (the lead itself).
	for _, unwanted := range []string{
		"team-message team-lead->doc-reviewer",
		"team-message team-lead->test-reviewer",
		"team-message team-lead->team-lead",
	} {
		if got[unwanted] {
			t.Errorf("unexpected team link %q", unwanted)
		}
	}

	if lead.Stats.SubagentSpawns != 0 {
		t.Errorf("coordinator SubagentSpawns = %d, want 0 (swarm adds are team spawns)", lead.Stats.SubagentSpawns)
	}
	runs := make(map[string]cass.SubagentRun)
	for _, r := range lead.Subagents {
		runs[r.AgentID] = r
	}
	fp := runs["00000004-1111-4111-8111-000000000004"]
	if fp.AgentType != "swarm-worker" || fp.Description != "interface-reviewer: Check the API" ||
		fp.ParentSessionID != "ag-"+agySwarmID || fp.EntryCount == 0 {
		t.Errorf("interface-reviewer run = %+v", fp)
	}
	if len(lead.Subagents) != 2 {
		t.Errorf("coordinator has %d subagent runs, want 2 (interface-reviewer, tester)", len(lead.Subagents))
	}

	worker, err := c.parseBrainSession(filepath.Join(agySwarmBrain, "00000004-1111-4111-8111-000000000004"))
	if err != nil {
		t.Fatal(err)
	}
	if worker.TeamName != agySwarmID || worker.AgentName != "interface-reviewer" || worker.IsTeamLead {
		t.Errorf("worker team = %q agent = %q lead = %v; want %q, interface-reviewer, false",
			worker.TeamName, worker.AgentName, worker.IsTeamLead, agySwarmID)
	}
}

func TestBoardMentionPattern(t *testing.T) {
	tests := []struct {
		text string
		want []string
	}{
		{"@coordinator [done] wrote it", []string{"coordinator"}},
		{"**Group A — @interface-reviewer & @doc-reviewer", []string{"interface-reviewer", "doc-reviewer"}},
		{"Respond to `@interface-reviewer` (#10) and `@test-reviewer`", []string{"interface-reviewer", "test-reviewer"}},
		{"mail me at user@example.com", nil},
		{"see @types/node", []string{"types"}},
	}
	for _, tt := range tests {
		var got []string
		for _, m := range boardMentionPattern.FindAllStringSubmatch(tt.text, -1) {
			got = append(got, m[1])
		}
		if strings.Join(got, ",") != strings.Join(tt.want, ",") {
			t.Errorf("mentions(%q) = %v, want %v", tt.text, got, tt.want)
		}
	}
}

func TestAntigravitySwarmConfigs(t *testing.T) {
	opts := ccswarm.Options{AntigravityHome: filepath.Dir(agySwarmBrain)}
	configs := antigravitySwarmConfigs(context.Background(), opts)
	if len(configs) != 1 {
		t.Fatalf("got %d configs, want 1", len(configs))
	}
	tc := configs[0]
	if tc.Name != agySwarmID || tc.LeadSessionID != "ag-"+agySwarmID || tc.LeadAgentID != "team-lead@"+agySwarmID {
		t.Errorf("config = %q lead session %q lead agent %q", tc.Name, tc.LeadSessionID, tc.LeadAgentID)
	}
	got := make(map[string]string)
	for _, m := range tc.Members {
		got[m.AgentID] = m.CWD
	}
	want := map[string]string{
		"team-lead@" + agySwarmID:          "/home/user/example",
		"interface-reviewer@" + agySwarmID: "/home/user/example",
		"tester@" + agySwarmID:             "/home/user/example",
	}
	for id, cwd := range want {
		if got[id] != cwd {
			t.Errorf("member %s cwd = %q, want %q (members %v)", id, got[id], cwd, got)
		}
	}
}

func TestExtractFileStatsArgShapes(t *testing.T) {
	tests := []struct {
		name     string
		in       string
		wantPath string
		wantNew  string
	}{
		{"claude edit", `{"file_path":"/a.go","old_string":"x","new_string":"y"}`, "/a.go", "y"},
		{"agy read_file", `{"Path":"/b.go","StartLine":1,"EndLine":9}`, "/b.go", ""},
		{"agy edit_file", `{"Path":"/c.go","Target":"x","Replacement":"y\nz"}`, "/c.go", "y\nz"},
		{"agy edit_file edits", `{"Path":"/d.go","Edits":[{"Target":"a","Replacement":"b"},{"Target":"c","Replacement":"d"}]}`, "/d.go", "b\nd"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			b := cc.ContentBlock{Input: []byte(tt.in)}
			if got := b.InputPath(); got != tt.wantPath {
				t.Errorf("InputPath = %q, want %q", got, tt.wantPath)
			}
			var parts []string
			for _, edit := range b.TextEdits() {
				parts = append(parts, edit.New)
			}
			if got := strings.Join(parts, "\n"); got != tt.wantNew {
				t.Errorf("edits = %q, want %q", got, tt.wantNew)
			}
		})
	}
}
