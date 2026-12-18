package antigravityread

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRecordedWorkspace(t *testing.T) {
	tests := []struct {
		name string
		conv string
		want string
	}{
		{"coordinator from history", fixtureCoordinator, fixtureWorkspace},
		{"worker from parent subagent record", fixtureWorker, fixtureWorkspace},
		{"unknown", "00000000-0000-0000-0000-000000000000", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := recordedWorkspace(filepath.Join(swarmFixture, tt.conv)); got != tt.want {
				t.Errorf("recordedWorkspace(%s) = %q, want %q", tt.conv, got, tt.want)
			}
		})
	}
}

// Without a CLI history entry, a coordinator takes the workspace its
// inherit-mode members were given.
func TestRecordedWorkspaceInheritedFromMembers(t *testing.T) {
	brain := filepath.Join(t.TempDir(), "brain")
	if err := os.CopyFS(brain, os.DirFS(swarmFixture)); err != nil {
		t.Fatal(err)
	}
	if got := recordedWorkspace(filepath.Join(brain, fixtureCoordinator)); got != fixtureWorkspace {
		t.Errorf("recordedWorkspace(coordinator) = %q, want %q", got, fixtureWorkspace)
	}
}
