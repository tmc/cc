package ccpaths

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// EncodePath converts a filesystem path to Claude Code's project-directory
// encoding: "/" and "." are both replaced with "-".
//
//	/Volumes/example/go/src/github.com/tmc/cc
//	→ -Volumes-example-go-src-github-com-tmc-cc
func EncodePath(path string) string {
	s := strings.ReplaceAll(path, string(filepath.Separator), "-")
	return strings.ReplaceAll(s, ".", "-")
}

// ShortPath returns p with the current user's home directory replaced by "~".
func ShortPath(p string) string {
	home, _ := os.UserHomeDir()
	if home != "" && strings.HasPrefix(p, home) {
		return "~" + p[len(home):]
	}
	return p
}

// ParseDuration parses a time duration, accepting d and w suffixes in addition
// to the standard library syntax.
func ParseDuration(s string) (time.Duration, error) {
	if len(s) < 2 {
		return 0, fmt.Errorf("invalid duration: %s", s)
	}
	suffix := s[len(s)-1]
	numStr := s[:len(s)-1]
	num, err := strconv.Atoi(numStr)
	if err != nil {
		return time.ParseDuration(s)
	}
	switch suffix {
	case 'd':
		return time.Duration(num) * 24 * time.Hour, nil
	case 'w':
		return time.Duration(num) * 7 * 24 * time.Hour, nil
	default:
		return time.ParseDuration(s)
	}
}

// ClaudeHome returns the base directory for Claude data.
// It uses CLAUDE_HOME if set, otherwise defaults to ~/.claude.
func ClaudeHome() (string, error) {
	if h := os.Getenv("CLAUDE_HOME"); h != "" {
		return h, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".claude"), nil
}

// NACHome returns NAC_HOME, XDG_CONFIG_HOME/nac, or ~/.config/nac.
// Relative environment paths are resolved against the working directory.
// With no HOME environment variable, it returns the absolute .nac directory.
func NACHome() (string, error) {
	if h, ok := os.LookupEnv("NAC_HOME"); ok {
		return filepath.Abs(h)
	}
	if h, ok := os.LookupEnv("XDG_CONFIG_HOME"); ok {
		return filepath.Abs(filepath.Join(h, "nac"))
	}
	if home, ok := os.LookupEnv("HOME"); ok {
		return filepath.Abs(filepath.Join(home, ".config", "nac"))
	}
	return filepath.Abs(".nac")
}

// GeminiHome returns the base directory for Gemini CLI data.
// It uses GEMINI_HOME if set, otherwise defaults to ~/.gemini.
func GeminiHome() (string, error) {
	if h := os.Getenv("GEMINI_HOME"); h != "" {
		return h, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".gemini"), nil
}

// AntigravityHome returns the base directory for Antigravity data.
// It uses ANTIGRAVITY_HOME if set, otherwise defaults to ~/.gemini/antigravity.
func AntigravityHome() (string, error) {
	if h := os.Getenv("ANTIGRAVITY_HOME"); h != "" {
		return h, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".gemini", "antigravity"), nil
}

// AntigravityHomes returns all Antigravity data directories on this machine:
// the primary AntigravityHome, the CLI store under GeminiHome, and — when
// neither ANTIGRAVITY_HOME nor GEMINI_HOME is explicitly overridden — any
// alternate profile homes under ~/.agy-alt/*/.gemini/{antigravity,antigravity-cli}
// (as well as the real home's ~/.gemini store when HOME itself points inside
// ~/.agy-alt/<profile>). Paths are deduplicated by resolved target.
func AntigravityHomes() []string {
	var homes []string
	seen := make(map[string]bool)
	add := func(dir string, requireExists bool) {
		if dir == "" {
			return
		}
		if requireExists {
			info, err := os.Stat(dir)
			if err != nil || !info.IsDir() {
				return
			}
		}
		clean := filepath.Clean(dir)
		key := clean
		if resolved, err := filepath.EvalSymlinks(clean); err == nil {
			key = resolved
		}
		if seen[key] {
			return
		}
		seen[key] = true
		homes = append(homes, clean)
	}

	if ah, err := AntigravityHome(); err == nil {
		add(ah, false)
	}
	if gh, err := GeminiHome(); err == nil && gh != "" {
		add(filepath.Join(gh, "antigravity-cli"), false)
	}
	if os.Getenv("ANTIGRAVITY_HOME") != "" || os.Getenv("GEMINI_HOME") != "" {
		return homes
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return homes
	}
	realHome := realHomeForAgyAlt(home)
	add(filepath.Join(realHome, ".gemini", "antigravity"), true)
	add(filepath.Join(realHome, ".gemini", "antigravity-cli"), true)
	altRoot := filepath.Join(realHome, ".agy-alt")
	entries, err := os.ReadDir(altRoot)
	if err != nil {
		return homes
	}
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		base := filepath.Join(altRoot, e.Name(), ".gemini")
		add(filepath.Join(base, "antigravity"), true)
		add(filepath.Join(base, "antigravity-cli"), true)
	}
	return homes
}

// realHomeForAgyAlt strips a trailing /.agy-alt/<profile> suffix when HOME
// points into an alternate Antigravity profile home.
func realHomeForAgyAlt(home string) string {
	clean := filepath.Clean(home)
	marker := string(filepath.Separator) + ".agy-alt" + string(filepath.Separator)
	if prefix, _, ok := strings.Cut(clean, marker); ok && prefix != "" {
		return prefix
	}
	return clean
}

// CodexHome returns the base directory for Codex data.
// It uses CODEX_HOME if set, otherwise defaults to ~/.codex.
func CodexHome() (string, error) {
	if h := os.Getenv("CODEX_HOME"); h != "" {
		return h, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".codex"), nil
}

// GrokHome returns the base directory for Grok Build data, the directory that
// holds the sessions/ tree.
//
// It uses GROK_HOME if set, otherwise defaults to ~/.grok. A leading "~" in
// GROK_HOME is expanded to the home directory, matching Grok Build itself.
func GrokHome() (string, error) {
	if d := os.Getenv("GROK_HOME"); d != "" {
		if d == "~" || strings.HasPrefix(d, "~/") {
			home, err := os.UserHomeDir()
			if err != nil {
				return "", err
			}
			return filepath.Join(home, strings.TrimPrefix(d[1:], "/")), nil
		}
		return d, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".grok"), nil
}

// OpenCodeHome returns the base directory for opencode data.
// It uses OPENCODE_HOME or $XDG_DATA_HOME/opencode, in that order, and
// defaults to ~/.local/share/opencode.
func OpenCodeHome() (string, error) {
	if h := os.Getenv("OPENCODE_HOME"); h != "" {
		return h, nil
	}
	if h := os.Getenv("XDG_DATA_HOME"); h != "" {
		return filepath.Join(h, "opencode"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".local", "share", "opencode"), nil
}

// PiHome returns the base directory for pi (pi-coding-agent) data, the
// directory that holds the sessions/ tree.
//
// It uses PI_CODING_AGENT_DIR if set, otherwise defaults to ~/.pi/agent. A
// leading "~" in PI_CODING_AGENT_DIR is expanded to the home directory, since
// pi accepts that form.
func PiHome() (string, error) {
	if d := os.Getenv("PI_CODING_AGENT_DIR"); d != "" {
		return expandPiPath(d)
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".pi", "agent"), nil
}

// DecodeSegments tries all possible decodings of dash-separated path segments
// and returns the first existing path.
//
// Claude Code encodes paths by replacing "/" and "." with "-". This means
// "--" in the encoded form represents a separator dash followed by a dot,
// which appears as an empty segment when split on "-". When we encounter
// an empty segment, we consume the next segment and prefix it with "."
// (e.g., "--codex" decodes to "/.codex").
func DecodeSegments(current string, remaining []string) (string, bool) {
	d := segmentDecoder{dirs: make(map[string][]string)}
	return d.decode(current, remaining)
}

type segmentDecoder struct {
	dirs map[string][]string
}

func (d *segmentDecoder) decode(current string, remaining []string) (string, bool) {
	if len(remaining) == 0 {
		_, err := os.Stat(current)
		return current, err == nil
	}

	seg := remaining[0]
	rest := remaining[1:]

	// Empty segment from "--" split means the next segment starts with ".".
	if seg == "" {
		if len(rest) == 0 {
			return "", false
		}
		dotSeg := "." + rest[0]
		rest = rest[1:]
		for _, sep := range []string{"/", ".", "-"} {
			candidate := current + sep + dotSeg
			if d.viable(candidate) {
				if result, ok := d.decode(candidate, rest); ok {
					return result, true
				}
			}
		}
		return "", false
	}

	// Try "/" (path separator), "." (dot in name), "-" (literal dash).
	// For each, recurse and return the first result that resolves to a real path.
	for _, sep := range []string{"/", ".", "-"} {
		candidate := current + sep + seg
		if d.viable(candidate) {
			if result, ok := d.decode(candidate, rest); ok {
				return result, true
			}
		}
	}

	return "", false
}

// viable reports whether path exists or could become an existing path by
// appending more characters to its final element.
func (d *segmentDecoder) viable(path string) bool {
	if _, err := os.Stat(path); err == nil {
		return true
	}
	dir, base := filepath.Split(path)
	names, ok := d.dirs[dir]
	if !ok {
		entries, err := os.ReadDir(dir)
		if err != nil {
			d.dirs[dir] = nil
			return false
		}
		names = make([]string, len(entries))
		for i, entry := range entries {
			names[i] = entry.Name()
		}
		d.dirs[dir] = names
	}
	for _, name := range names {
		if strings.HasPrefix(name, base) {
			return true
		}
	}
	return false
}

func expandPiPath(d string) (string, error) {
	if d == "~" || strings.HasPrefix(d, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		return filepath.Join(home, strings.TrimPrefix(d[1:], "/")), nil
	}
	return d, nil
}
