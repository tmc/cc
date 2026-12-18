package antigravityread

import (
	"context"
	"path/filepath"
	"reflect"
	"testing"
)

var fixtureRoster = []string{"coordinator", "interface-reviewer", "tester"}

func TestSwarmMembership(t *testing.T) {
	tests := []struct {
		name   string
		conv   string
		want   SwarmMember
		wantOK bool
	}{
		{
			name:   "coordinator",
			conv:   fixtureCoordinator,
			want:   SwarmMember{SwarmID: fixtureCoordinator, Title: fixtureTitle, Name: "coordinator", Role: "coordinator", Members: fixtureRoster},
			wantOK: true,
		},
		{
			name:   "worker",
			conv:   fixtureWorker,
			want:   SwarmMember{SwarmID: fixtureCoordinator, Title: fixtureTitle, Name: "interface-reviewer", Role: "worker", Members: fixtureRoster},
			wantOK: true,
		},
		{
			name: "not a swarm conversation",
			conv: "00000000-0000-0000-0000-000000000000",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok := SwarmMembership(filepath.Join(swarmFixture, tt.conv))
			if ok && got.Names[tt.conv] != tt.want.Name {
				t.Errorf("roster names = %v", got.Names)
			}
			got.Names = nil
			got.forks = nil
			got.coordinatorDir, got.workspaceMode = "", ""
			if ok != tt.wantOK || !reflect.DeepEqual(got, tt.want) {
				t.Errorf("SwarmMembership(%s) = %+v, %v; want %+v, %v", tt.conv, got, ok, tt.want, tt.wantOK)
			}
		})
	}
}

func TestReadTranscriptSwarmIdentity(t *testing.T) {
	tests := []struct {
		name      string
		conv      string
		wantAgent string
	}{
		{"coordinator is the team lead", fixtureCoordinator, ""},
		{"worker carries its board name", fixtureWorker, "interface-reviewer"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(swarmFixture, tt.conv, ".system_generated", "logs", "transcript_full.jsonl")
			entries, err := ReadFile(context.Background(), path)
			if err != nil {
				t.Fatal(err)
			}
			if len(entries) == 0 {
				t.Fatal("no entries")
			}
			for _, e := range entries {
				if e.TeamName != fixtureCoordinator || e.AgentName != tt.wantAgent {
					t.Fatalf("entry %s: team=%q agent=%q; want team=%q agent=%q",
						e.Type, e.TeamName, e.AgentName, fixtureCoordinator, tt.wantAgent)
				}
				if e.CWD != fixtureWorkspace {
					t.Fatalf("entry %s: cwd=%q, want %q", e.Type, e.CWD, fixtureWorkspace)
				}
			}
		})
	}
}
