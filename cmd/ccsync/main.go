package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/tmc/cc/ccpaths"
	"github.com/tmc/cc/ccredact"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("ccsync", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dryRun := fs.Bool("dry-run", false, "print the diff a sync would apply (the only mode)")
	src := fs.String("src", "", "source directory (default ~/.config/ccsync)")
	harnesses := fs.String("harness", "claude,codex,agy", "comma-separated harnesses to diff")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if !*dryRun {
		fmt.Fprintln(stderr, "ccsync: only -dry-run is implemented")
		return 2
	}
	home, err := os.UserHomeDir()
	if err != nil {
		fmt.Fprintf(stderr, "ccsync: %v\n", err)
		return 2
	}
	if *src == "" {
		*src = filepath.Join(home, ".config", "ccsync")
	}
	diffs, notes, err := plan(*src, home, strings.Split(*harnesses, ","))
	if err != nil {
		fmt.Fprintf(stderr, "ccsync: %v\n", err)
		return 2
	}
	out, _ := ccredact.Redactor{Home: home}.String(strings.Join(diffs, ""))
	io.WriteString(stdout, out)
	for _, n := range notes {
		fmt.Fprintln(stderr, "ccsync:", n)
	}
	if out != "" {
		return 1
	}
	return 0
}

// A source is the parsed source directory.
type source struct {
	dir     string
	agents  *string        // AGENTS.md, nil when absent
	skills  []string       // skill directory names
	servers map[string]any // mcp.json mcpServers, nil when absent
}

func readSource(dir string) (*source, error) {
	s := &source{dir: dir}
	if fi, err := os.Stat(dir); err != nil {
		return nil, fmt.Errorf("source: %w", err)
	} else if !fi.IsDir() {
		return nil, fmt.Errorf("source %s: not a directory", dir)
	}
	if b, err := os.ReadFile(filepath.Join(dir, "AGENTS.md")); err == nil {
		t := string(b)
		s.agents = &t
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	ents, err := os.ReadDir(filepath.Join(dir, "skills"))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	for _, e := range ents {
		if e.IsDir() {
			s.skills = append(s.skills, e.Name())
		}
	}
	if b, err := os.ReadFile(filepath.Join(dir, "mcp.json")); err == nil {
		var doc struct {
			MCPServers map[string]any `json:"mcpServers"`
		}
		if err := json.Unmarshal(b, &doc); err != nil {
			return nil, fmt.Errorf("parse mcp.json: %w", err)
		}
		if doc.MCPServers == nil {
			doc.MCPServers = map[string]any{}
		}
		s.servers = doc.MCPServers
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	return s, nil
}

// plan returns the diffs for the named harnesses and notes about what was
// left alone.
func plan(srcDir, home string, harnesses []string) (diffs, notes []string, err error) {
	src, err := readSource(srcDir)
	if err != nil {
		return nil, nil, err
	}
	for _, h := range harnesses {
		var d, n []string
		switch strings.TrimSpace(h) {
		case "claude":
			d, n, err = planClaude(src, home)
		case "codex":
			d, n, err = planCodex(src)
		case "agy":
			d, n, err = planAgy(src)
		default:
			err = fmt.Errorf("unknown harness %q", h)
		}
		if err != nil {
			return nil, nil, fmt.Errorf("%s: %w", h, err)
		}
		diffs = append(diffs, d...)
		notes = append(notes, n...)
	}
	return diffs, notes, nil
}

func planClaude(src *source, home string) (diffs, notes []string, err error) {
	root, err := ccpaths.ClaudeHome()
	if err != nil {
		return nil, nil, err
	}
	if src.agents != nil {
		if d, err := textDiff(filepath.Join(root, "CLAUDE.md"), *src.agents); err != nil {
			return nil, nil, err
		} else {
			diffs = append(diffs, d)
		}
	}
	d, n, err := skillsDiff("claude", src, filepath.Join(root, "skills"))
	if err != nil {
		return nil, nil, err
	}
	diffs, notes = append(diffs, d...), append(notes, n...)
	if src.servers != nil {
		d, err := jsonKeyDiff(filepath.Join(home, ".claude.json"), src.servers)
		if err != nil {
			return nil, nil, err
		}
		diffs = append(diffs, d)
	}
	return diffs, notes, nil
}

func planCodex(src *source) (diffs, notes []string, err error) {
	root, err := ccpaths.CodexHome()
	if err != nil {
		return nil, nil, err
	}
	if src.agents != nil {
		d, err := textDiff(filepath.Join(root, "AGENTS.md"), *src.agents)
		if err != nil {
			return nil, nil, err
		}
		diffs = append(diffs, d)
	}
	d, n, err := skillsDiff("codex", src, filepath.Join(root, "skills"))
	if err != nil {
		return nil, nil, err
	}
	diffs, notes = append(diffs, d...), append(notes, n...)
	if src.servers != nil {
		path := filepath.Join(root, "config.toml")
		cur, err := readOptional(path)
		if err != nil {
			return nil, nil, err
		}
		a := redactTOML(mcpTables(cur))
		b := redactTOML(renderTOML(src.servers))
		diffs = append(diffs, unified(path+" [mcp_servers]", path+" [mcp_servers] (synced)", a, b))
	}
	return diffs, notes, nil
}

func planAgy(src *source) (diffs, notes []string, err error) {
	gem, err := ccpaths.GeminiHome()
	if err != nil {
		return nil, nil, err
	}
	ag, err := ccpaths.AntigravityHome()
	if err != nil {
		return nil, nil, err
	}
	if src.agents != nil {
		d, err := textDiff(filepath.Join(gem, "config", "AGENTS.md"), *src.agents)
		if err != nil {
			return nil, nil, err
		}
		diffs = append(diffs, d)
	}
	if len(src.skills) > 0 {
		notes = append(notes, fmt.Sprintf("agy: %d skills not synced: no agy skills directory is known", len(src.skills)))
	}
	if src.servers != nil {
		for _, p := range []string{filepath.Join(gem, "config", "mcp_config.json"), filepath.Join(ag, "mcp_config.json")} {
			d, err := jsonKeyDiff(p, src.servers)
			if err != nil {
				return nil, nil, err
			}
			diffs = append(diffs, d)
		}
	}
	return diffs, notes, nil
}

// readOptional returns the file's contents, or "" when it does not exist.
func readOptional(path string) (string, error) {
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	return string(b), err
}

func textDiff(path, want string) (string, error) {
	data, err := os.ReadFile(path)
	from := path
	if errors.Is(err, fs.ErrNotExist) {
		from = "/dev/null"
		if want == "" {
			return fmt.Sprintf("--- /dev/null\n+++ %s (synced)\n", path), nil
		}
	} else if err != nil {
		return "", err
	}
	cur := string(data)
	if cur != want && (strings.IndexByte(want, 0) >= 0 || strings.IndexByte(cur, 0) >= 0) {
		return fmt.Sprintf("Binary files %s and %s (synced) differ\n", from, path), nil
	}
	return unified(from, path+" (synced)", cur, want), nil
}

// skillsDiff compares every file of every source skill with its copy under
// root. Skills under root that the source does not have are counted, not
// diffed.
func skillsDiff(harness string, src *source, root string) (diffs, notes []string, err error) {
	if len(src.skills) == 0 {
		return nil, nil, nil
	}
	owned := map[string]bool{}
	for _, name := range src.skills {
		owned[name] = true
		base := filepath.Join(src.dir, "skills", name)
		err := filepath.WalkDir(base, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			rel, _ := filepath.Rel(base, p)
			want, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			dst := filepath.Join(root, name, rel)
			differ, err := textDiff(dst, string(want))
			if err != nil {
				return err
			}
			if differ != "" {
				diffs = append(diffs, differ)
			}
			return nil
		})
		if err != nil {
			return nil, nil, err
		}
	}
	ents, err := os.ReadDir(root)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, nil, err
	}
	extra := 0
	for _, e := range ents {
		if !owned[e.Name()] {
			extra++
		}
	}
	if extra > 0 {
		notes = append(notes, fmt.Sprintf("%s: %d skills not in the source left alone", harness, extra))
	}
	return diffs, notes, nil
}

// jsonKeyDiff compares the mcpServers value of a JSON file with servers.
func jsonKeyDiff(path string, servers map[string]any) (string, error) {
	cur, err := readOptional(path)
	if err != nil {
		return "", err
	}
	var a string
	if cur != "" {
		var doc map[string]json.RawMessage
		if err := json.Unmarshal([]byte(cur), &doc); err != nil {
			return "", fmt.Errorf("parse %s: %w", path, err)
		}
		if raw, ok := doc["mcpServers"]; ok {
			var v any
			if err := json.Unmarshal(raw, &v); err != nil {
				return "", fmt.Errorf("parse %s mcpServers: %w", path, err)
			}
			a = renderJSON(v)
		}
	}
	b := renderJSON(any(servers))
	return unified(path+" mcpServers", path+" mcpServers (synced)", a, b), nil
}

var secretKey = regexp.MustCompile(`(?i)token|secret|key|passw|auth|credential|cookie`)

// redactValue replaces secret-bearing values in a decoded JSON value.
func redactValue(v any) any {
	switch v := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, x := range v {
			switch {
			case k == "env" || k == "headers" || k == "http_headers":
				if m, ok := x.(map[string]any); ok {
					r := make(map[string]any, len(m))
					for mk := range m {
						r[mk] = "REDACTED"
					}
					out[k] = r
				} else {
					out[k] = "REDACTED"
				}
			case secretKey.MatchString(k):
				if _, ok := x.(string); ok {
					out[k] = "REDACTED"
					continue
				}
				out[k] = redactValue(x)
			default:
				out[k] = redactValue(x)
			}
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, x := range v {
			out[i] = redactValue(x)
		}
		return out
	}
	return v
}

func renderJSON(v any) string {
	b, err := json.MarshalIndent(redactValue(v), "", "  ")
	if err != nil {
		return fmt.Sprintf("unrenderable: %v\n", err)
	}
	return string(b) + "\n"
}

// mcpTables returns the [mcp_servers...] tables of a Codex config.toml.
func mcpTables(toml string) string {
	var out []string
	in := false
	for _, line := range strings.Split(toml, "\n") {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "[") {
			in = strings.HasPrefix(t, "[mcp_servers.") || t == "[mcp_servers]"
		}
		if in {
			out = append(out, line)
		}
	}
	return trimBlank(out)
}

func trimBlank(lines []string) string {
	for len(lines) > 0 && strings.TrimSpace(lines[len(lines)-1]) == "" {
		lines = lines[:len(lines)-1]
	}
	if len(lines) == 0 {
		return ""
	}
	return strings.Join(lines, "\n") + "\n"
}

var inlineSecret = regexp.MustCompile(`^(\s*(?:env|headers|http_headers)\s*=\s*)\{.*$`)

// redactTOML replaces values in env and header tables, inline env and
// header tables, and keys that name a secret.
func redactTOML(toml string) string {
	var out []string
	secretTable := false
	for _, line := range strings.Split(toml, "\n") {
		t := strings.TrimSpace(line)
		if strings.HasPrefix(t, "[") {
			secretTable = strings.HasSuffix(t, ".env]") || strings.HasSuffix(t, ".headers]") || strings.HasSuffix(t, ".http_headers]")
			out = append(out, line)
			continue
		}
		if m := inlineSecret.FindStringSubmatch(line); m != nil {
			out = append(out, m[1]+"{ REDACTED }")
			continue
		}
		if k, _, ok := strings.Cut(line, "="); ok && !strings.HasPrefix(t, "#") && (secretTable || secretKey.MatchString(k)) {
			out = append(out, strings.TrimRight(k, " ")+" = \"REDACTED\"")
			continue
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

// renderTOML renders servers as Codex [mcp_servers.NAME] tables.
func renderTOML(servers map[string]any) string {
	names := make([]string, 0, len(servers))
	for n := range servers {
		names = append(names, n)
	}
	sort.Strings(names)
	var lines []string
	for _, n := range names {
		s, _ := servers[n].(map[string]any)
		lines = append(lines, "[mcp_servers."+tomlKey(n)+"]")
		for _, k := range []string{"command", "url"} {
			if v, ok := s[k].(string); ok {
				lines = append(lines, k+" = "+strconv.Quote(v))
			}
		}
		if args, ok := s["args"].([]any); ok {
			q := make([]string, len(args))
			for i, a := range args {
				q[i] = strconv.Quote(fmt.Sprint(a))
			}
			lines = append(lines, "args = ["+strings.Join(q, ", ")+"]")
		}
		for _, sub := range []struct{ from, to string }{{"env", "env"}, {"headers", "http_headers"}} {
			m, ok := s[sub.from].(map[string]any)
			if !ok || len(m) == 0 {
				continue
			}
			lines = append(lines, "", "[mcp_servers."+tomlKey(n)+"."+sub.to+"]")
			keys := make([]string, 0, len(m))
			for k := range m {
				keys = append(keys, k)
			}
			sort.Strings(keys)
			for _, k := range keys {
				lines = append(lines, tomlKey(k)+" = "+strconv.Quote(fmt.Sprint(m[k])))
			}
		}
		lines = append(lines, "")
	}
	return trimBlank(lines)
}

var bareKey = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

func tomlKey(k string) string {
	if bareKey.MatchString(k) {
		return k
	}
	return strconv.Quote(k)
}
