package ccpaths

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpenCodeDatabaseRoot(t *testing.T) {
	home := t.TempDir()
	t.Setenv("OPENCODE_HOME", home)
	if err := os.WriteFile(filepath.Join(home, "opencode.db"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if got, err := SessionsRoot("opencode"); err != nil || got != home {
		t.Errorf("SessionsRoot = %q, %v, want %q", got, err, home)
	}
}

func TestPiEncodePath(t *testing.T) {
	tests := []struct {
		path, want string
	}{
		{"/private/tmp", "--private-tmp--"},
		{"/Users/example/go/src/github.com/tmc/go-pi", "--Users-example-go-src-github.com-tmc-go-pi--"},
	}
	for _, tt := range tests {
		if got := PiEncodePath(tt.path); got != tt.want {
			t.Errorf("PiEncodePath(%q) = %q, want %q", tt.path, got, tt.want)
		}
	}
}

func TestProjectDir(t *testing.T) {
	t.Setenv("CLAUDE_HOME", "/home/u/.claude")
	t.Setenv("GEMINI_HOME", "/home/u/.gemini")
	t.Setenv("PI_CODING_AGENT_DIR", "/home/u/.pi/agent")

	tests := []struct {
		harness, want string
	}{
		{"claude", filepath.Join("/home/u/.claude", "projects", "-work-proj")},
		{"gemini", filepath.Join("/home/u/.gemini", "projects", "-work-proj")},
		{"pi", filepath.Join("/home/u/.pi/agent", "sessions", "--work-proj--")},
	}
	for _, tt := range tests {
		got, err := ProjectDir(tt.harness, "/work/proj")
		if err != nil {
			t.Errorf("ProjectDir(%q): %v", tt.harness, err)
			continue
		}
		if got != tt.want {
			t.Errorf("ProjectDir(%q) = %q, want %q", tt.harness, got, tt.want)
		}
	}

	for _, harness := range []string{"codex", "opencode", "antigravity"} {
		if _, err := ProjectDir(harness, "/work/proj"); err == nil {
			t.Errorf("ProjectDir(%q) = nil error, want no-per-project-directory error", harness)
		}
	}
	if _, err := ProjectDir("bogus", "/work/proj"); err == nil || !strings.Contains(err.Error(), "unknown harness") {
		t.Errorf("ProjectDir(bogus) err = %v, want unknown harness", err)
	}
}

func TestSessionsRoot(t *testing.T) {
	t.Setenv("CLAUDE_HOME", "/home/u/.claude")
	t.Setenv("CODEX_HOME", "/home/u/.codex")
	t.Setenv("OPENCODE_HOME", "/home/u/.local/share/opencode")

	tests := []struct {
		harness, want string
	}{
		{"claude", "/home/u/.claude/projects"},
		{"codex", "/home/u/.codex/sessions"},
		{"opencode", "/home/u/.local/share/opencode/storage/session"},
	}
	for _, tt := range tests {
		got, err := SessionsRoot(tt.harness)
		if err != nil {
			t.Errorf("SessionsRoot(%q): %v", tt.harness, err)
			continue
		}
		if got != tt.want {
			t.Errorf("SessionsRoot(%q) = %q, want %q", tt.harness, got, tt.want)
		}
	}
}

func TestPiSessionsOverride(t *testing.T) {
	t.Setenv("HOME", "/home/runner")
	t.Setenv("PI_CODING_AGENT_DIR", "/config")
	t.Setenv("PI_CODING_AGENT_SESSION_DIR", "~/history")
	if root, err := SessionsRoot("pi"); err != nil || root != "/home/runner/history" {
		t.Errorf("root %q, error %v", root, err)
	}
	if dir, err := ProjectDir("pi", "/work"); err != nil || dir != "/home/runner/history" {
		t.Errorf("project %q, error %v", dir, err)
	}
	if dir, err := PiHome(); err != nil || dir != "/config" {
		t.Errorf("home %q, error %v", dir, err)
	}
	t.Setenv("PI_CODING_AGENT_SESSION_DIR", "")
	if dir, err := ProjectDir("pi", "/work"); err != nil || dir != "/config/sessions/--work--" {
		t.Errorf("default project %q, error %v", dir, err)
	}
}
