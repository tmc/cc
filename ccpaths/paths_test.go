package ccpaths

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestEncodePath(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"absolute", "/Volumes/example/go/src/github.com/tmc/cc", "-Volumes-example-go-src-github-com-tmc-cc"},
		{"with dot", "/home/user/.config/claude", "-home-user--config-claude"},
		{"empty", "", ""},
		{"root", "/", "-"},
		{"no slash", "name", "name"},
		{"only dots", "a.b.c", "a-b-c"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := EncodePath(tt.in)
			if got != tt.want {
				t.Errorf("EncodePath(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestDecodeSegments(t *testing.T) {
	// Build a directory tree under a dash-free root to avoid ambiguity
	// when DecodeSegments tries multiple separators on each token.
	root := filepath.Join(t.TempDir(), "decode")
	want := filepath.Join(root, "src", "tmc", "cc")
	if err := os.MkdirAll(want, 0o755); err != nil {
		t.Fatal(err)
	}

	// EncodePath maps "/" and "." to "-"; passing the encoded path's
	// post-root segments and using `root` as the seed lets DecodeSegments
	// recover the original.
	got, ok := DecodeSegments(root, []string{"src", "tmc", "cc"})
	if !ok {
		t.Fatalf("DecodeSegments returned !ok")
	}
	if got != want {
		t.Errorf("DecodeSegments = %q, want %q", got, want)
	}
}

func TestDecodeSegmentsDotPrefix(t *testing.T) {
	// Empty segment from "--" split must consume the next segment with a
	// "." prefix. Build /<root>/.config and verify decoding from ["", "config"].
	root := filepath.Join(t.TempDir(), "decode")
	want := filepath.Join(root, ".config")
	if err := os.MkdirAll(want, 0o755); err != nil {
		t.Fatal(err)
	}
	got, ok := DecodeSegments(root, []string{"", "config"})
	if !ok {
		t.Fatalf("DecodeSegments returned !ok")
	}
	if got != want {
		t.Errorf("DecodeSegments = %q, want %q", got, want)
	}
}

func TestDecodeSegmentsFileName(t *testing.T) {
	root := filepath.Join(t.TempDir(), "decode")
	for _, name := range []string{"archive.tar.gz", "dash-separated-name"} {
		want := filepath.Join(root, name)
		if err := os.MkdirAll(want, 0o755); err != nil {
			t.Fatal(err)
		}
		got, ok := DecodeSegments(root, strings.Split(EncodePath(name), "-"))
		if !ok {
			t.Errorf("DecodeSegments(%q) returned !ok", name)
		} else if got != want {
			t.Errorf("DecodeSegments(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestDecodeSegmentsMissing(t *testing.T) {
	if _, ok := DecodeSegments("", []string{"nope-not-here-" + t.Name()}); ok {
		t.Errorf("DecodeSegments returned ok for missing path")
	}
}

func TestDecodeSegmentsLongMissing(t *testing.T) {
	remaining := strings.Split(strings.Repeat("missing-", 21)+"missing", "-")
	if got, ok := DecodeSegments(t.TempDir(), remaining); ok {
		t.Errorf("DecodeSegments returned %q, true", got)
	}
}

func BenchmarkDecodeSegmentsMissing(b *testing.B) {
	root := b.TempDir()
	remaining := strings.Split(strings.Repeat("missing-", 9)+"missing", "-")
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if got, ok := DecodeSegments(root, remaining); ok {
			b.Fatalf("DecodeSegments returned %q, true", got)
		}
	}
	b.ReportMetric(float64(len(remaining)), "segments/op")
}

func TestParseDuration(t *testing.T) {
	tests := []struct {
		in   string
		want time.Duration
	}{
		{"16h", 16 * time.Hour},
		{"30m", 30 * time.Minute},
		{"7d", 7 * 24 * time.Hour},
		{"2w", 14 * 24 * time.Hour},
	}
	for _, tt := range tests {
		got, err := ParseDuration(tt.in)
		if err != nil {
			t.Fatalf("ParseDuration(%q): %v", tt.in, err)
		}
		if got != tt.want {
			t.Errorf("ParseDuration(%q) = %v, want %v", tt.in, got, tt.want)
		}
	}
}

func TestClaudeHomeOverride(t *testing.T) {
	t.Setenv("CLAUDE_HOME", "/custom/claude")
	got, err := ClaudeHome()
	if err != nil {
		t.Fatal(err)
	}
	if got != "/custom/claude" {
		t.Errorf("ClaudeHome with CLAUDE_HOME = %q, want /custom/claude", got)
	}
}

func TestGeminiHomeOverride(t *testing.T) {
	t.Setenv("GEMINI_HOME", "/custom/gemini")
	got, err := GeminiHome()
	if err != nil {
		t.Fatal(err)
	}
	if got != "/custom/gemini" {
		t.Errorf("GeminiHome with GEMINI_HOME = %q, want /custom/gemini", got)
	}
}

func TestCodexHomeOverride(t *testing.T) {
	t.Setenv("CODEX_HOME", "/custom/codex")
	got, err := CodexHome()
	if err != nil {
		t.Fatal(err)
	}
	if got != "/custom/codex" {
		t.Errorf("CodexHome with CODEX_HOME = %q, want /custom/codex", got)
	}
}

func TestOpenCodeHome(t *testing.T) {
	for _, tt := range []struct {
		name, override, xdg, want string
	}{
		{"override", "/custom/opencode", "/var/data", "/custom/opencode"},
		{"XDG", "", "/var/data", "/var/data/opencode"},
		{"default", "", "", "/home/user/.local/share/opencode"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("HOME", "/home/user")
			t.Setenv("OPENCODE_HOME", tt.override)
			t.Setenv("XDG_DATA_HOME", tt.xdg)
			got, err := OpenCodeHome()
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Errorf("OpenCodeHome() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestPiHome(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home dir")
	}
	tests := []struct {
		name string
		env  string
		want string
	}{
		{"default", "", filepath.Join(home, ".pi", "agent")},
		{"absolute override", "/custom/pi", "/custom/pi"},
		{"tilde override", "~/work/pi", filepath.Join(home, "work", "pi")},
		{"bare tilde", "~", home},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("PI_CODING_AGENT_DIR", tt.env)
			got, err := PiHome()
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Errorf("PiHome with PI_CODING_AGENT_DIR=%q = %q, want %q", tt.env, got, tt.want)
			}
		})
	}
}

func TestAntigravityHomeOverride(t *testing.T) {
	t.Setenv("ANTIGRAVITY_HOME", "/custom/antigravity")
	got, err := AntigravityHome()
	if err != nil {
		t.Fatal(err)
	}
	if got != "/custom/antigravity" {
		t.Errorf("AntigravityHome with ANTIGRAVITY_HOME = %q, want /custom/antigravity", got)
	}
}

func TestAntigravityHomesAltProfiles(t *testing.T) {
	realHome := t.TempDir()
	mainCLI := filepath.Join(realHome, ".gemini", "antigravity-cli")
	julietCLI := filepath.Join(realHome, ".agy-alt", "juliet", ".gemini", "antigravity-cli")
	travisCLI := filepath.Join(realHome, ".agy-alt", "travis", ".gemini", "antigravity-cli")
	backupDir := filepath.Join(realHome, ".agy-alt", "backup-main")
	for _, d := range []string{mainCLI, julietCLI, travisCLI, backupDir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}

	contains := func(list []string, target string) bool {
		for _, item := range list {
			if item == target {
				return true
			}
		}
		return false
	}

	t.Run("from real home", func(t *testing.T) {
		t.Setenv("HOME", realHome)
		t.Setenv("ANTIGRAVITY_HOME", "")
		t.Setenv("GEMINI_HOME", "")
		got := AntigravityHomes()
		for _, want := range []string{mainCLI, julietCLI, travisCLI} {
			if !contains(got, want) {
				t.Errorf("AntigravityHomes() = %v, missing %q", got, want)
			}
		}
	})

	t.Run("from alt home", func(t *testing.T) {
		t.Setenv("HOME", filepath.Join(realHome, ".agy-alt", "juliet"))
		t.Setenv("ANTIGRAVITY_HOME", "")
		t.Setenv("GEMINI_HOME", "")
		got := AntigravityHomes()
		for _, want := range []string{julietCLI, mainCLI, travisCLI} {
			if !contains(got, want) {
				t.Errorf("AntigravityHomes() from alt home = %v, missing %q", got, want)
			}
		}
		seen := make(map[string]int)
		for _, h := range got {
			seen[h]++
			if seen[h] > 1 {
				t.Errorf("AntigravityHomes() returned duplicate %q in %v", h, got)
			}
		}
	})

	t.Run("explicit override disables alt scan", func(t *testing.T) {
		t.Setenv("HOME", realHome)
		t.Setenv("ANTIGRAVITY_HOME", filepath.Join(realHome, "custom"))
		t.Setenv("GEMINI_HOME", "")
		got := AntigravityHomes()
		if contains(got, julietCLI) || contains(got, travisCLI) {
			t.Errorf("AntigravityHomes() with ANTIGRAVITY_HOME set leaked alt profiles: %v", got)
		}
	})
}

func TestGrokHome(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip("no home dir")
	}
	tests := []struct {
		name string
		env  string
		want string
	}{
		{"default", "", filepath.Join(home, ".grok")},
		{"absolute override", "/custom/grok", "/custom/grok"},
		{"tilde override", "~/work/grok", filepath.Join(home, "work", "grok")},
		{"bare tilde", "~", home},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("GROK_HOME", tt.env)
			got, err := GrokHome()
			if err != nil {
				t.Fatal(err)
			}
			if got != tt.want {
				t.Errorf("GrokHome with GROK_HOME=%q = %q, want %q", tt.env, got, tt.want)
			}
		})
	}
}
