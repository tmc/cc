package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// Secrets planted in the fixtures. None may appear in any output.
var secrets = []string{
	"src-env-value-7f3a",
	"sk-ant-api03-AAAAbbbbCCCCddddEEEEffff0000111122223333",
	"ghp_ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefgh12",
	"claude-header-value-91c2",
	"agy-env-value-55d0",
}

func writeTree(t *testing.T, root string, files map[string]string) {
	t.Helper()
	for name, body := range files {
		p := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// treeHash hashes every path, mode and file content under root.
func treeHash(t *testing.T, root string) string {
	t.Helper()
	h := sha256.New()
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := d.Info()
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		h.Write([]byte(rel + "\x00" + fi.Mode().String() + "\x00"))
		if d.Type().IsRegular() {
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			h.Write(b)
		}
		h.Write([]byte{0})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(h.Sum(nil))
}

const agents = "# Agent rules\n\n- write code like Russ Cox would\n- never write go.sum by hand\n"

func fixture(t *testing.T) (home, src string) {
	t.Helper()
	dir := t.TempDir()
	home = filepath.Join(dir, "home")
	src = filepath.Join(dir, "src")
	for _, v := range []string{"CLAUDE_HOME", "CODEX_HOME", "GEMINI_HOME", "ANTIGRAVITY_HOME"} {
		t.Setenv(v, "")
	}
	t.Setenv("HOME", home)
	writeTree(t, src, map[string]string{
		"AGENTS.md":          agents,
		"skills/a/SKILL.md":  "---\nname: a\n---\nDo A.\n",
		"skills/a/notes.txt": "extra file\n",
		"mcp.json": `{"mcpServers": {
			"x": {"command": "xmcp", "args": ["-v"], "env": {"X_TOKEN": "` + secrets[0] + `"}},
			"web": {"type": "http", "url": "https://example.com/mcp", "headers": {"Authorization": "Bearer ` + secrets[3] + `"}}
		}}`,
	})
	writeTree(t, home, map[string]string{
		".claude/CLAUDE.md":            "# Agent rules\n\n- write code like Russ Cox would\n",
		".claude/skills/a/SKILL.md":    "---\nname: a\n---\nDo A, old.\n",
		".claude/skills/mine/SKILL.md": "unmanaged\n",
		".claude.json": `{"numStartups": 9, "mcpServers": {
			"x": {"command": "xmcp", "env": {"X_TOKEN": "` + secrets[1] + `"}}
		}, "oauthAccount": {"accessToken": "` + secrets[1] + `"}}`,
		".codex/AGENTS.md": agents,
		".codex/config.toml": `model = "gpt-6"
api_key = "` + secrets[2] + `"

[projects."/src/x"]
trust_level = "trusted"

[mcp_servers.x]
command = "xmcp"
env = { X_TOKEN = "` + secrets[2] + `" }

[mcp_servers.old]
command = "old"

[mcp_servers.old.env]
OLD_TOKEN = "` + secrets[2] + `"

[tui]
theme = "dark"
`,
		".gemini/config/AGENTS.md":            agents,
		".gemini/config/mcp_config.json":      `{"mcpServers": {"x": {"command": "xmcp", "env": {"A": "` + secrets[4] + `"}}}}`,
		".gemini/antigravity/mcp_config.json": `{"mcpServers": {}}`,
	})
	return home, src
}

func TestDryRun(t *testing.T) {
	home, src := fixture(t)
	before := treeHash(t, filepath.Dir(home))
	var out, errb bytes.Buffer
	code := run([]string{"-dry-run", "-src", src}, &out, &errb)
	if code != 1 {
		t.Fatalf("exit = %d, want 1\nstderr: %s", code, errb.String())
	}
	if after := treeHash(t, filepath.Dir(home)); after != before {
		t.Fatalf("fixture tree changed during a dry run")
	}
	got := out.String()
	for _, s := range append(secrets, home) {
		if strings.Contains(got+errb.String(), s) {
			t.Errorf("output contains %q", s)
		}
	}
	for _, want := range []string{
		"+++ ~/.claude/CLAUDE.md (synced)",
		"+- never write go.sum by hand",
		"+++ ~/.claude/skills/a/SKILL.md (synced)",
		"+Do A.",
		"+++ ~/.claude/skills/a/notes.txt (synced)",
		"+++ ~/.claude.json mcpServers (synced)",
		`"X_TOKEN": "[redacted`,
		`"A": "REDACTED"`,
		"+++ ~/.codex/skills/a/SKILL.md (synced)",
		"+++ ~/.codex/config.toml [mcp_servers] (synced)",
		"-[mcp_servers.old]",
		"+[mcp_servers.web]",
		`+[mcp_servers.web.http_headers]`,
		`env = { REDACTED }`,
		"+++ ~/.gemini/config/mcp_config.json mcpServers (synced)",
		"+++ ~/.gemini/antigravity/mcp_config.json mcpServers (synced)",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("output lacks %q", want)
		}
	}
	for _, unwanted := range []string{
		"~/.codex/AGENTS.md",         // already in sync
		"~/.gemini/config/AGENTS.md", // already in sync
		"skills/mine",                // unmanaged
		"numStartups",                // outside mcpServers
		"trust_level",                // outside [mcp_servers.*]
		"theme",
	} {
		if strings.Contains(got, unwanted) {
			t.Errorf("output mentions %q", unwanted)
		}
	}
	for _, want := range []string{"claude: 1 skills not in the source left alone", "agy: 1 skills not synced"} {
		if !strings.Contains(errb.String(), want) {
			t.Errorf("stderr lacks %q:\n%s", want, errb.String())
		}
	}
}

func TestInSync(t *testing.T) {
	dir := t.TempDir()
	home, src := filepath.Join(dir, "home"), filepath.Join(dir, "src")
	for _, v := range []string{"CLAUDE_HOME", "CODEX_HOME", "GEMINI_HOME", "ANTIGRAVITY_HOME"} {
		t.Setenv(v, "")
	}
	t.Setenv("HOME", home)
	writeTree(t, src, map[string]string{"AGENTS.md": agents})
	writeTree(t, home, map[string]string{
		".claude/CLAUDE.md":        agents,
		".codex/AGENTS.md":         agents,
		".gemini/config/AGENTS.md": agents,
	})
	var out, errb bytes.Buffer
	if code := run([]string{"-dry-run", "-src", src}, &out, &errb); code != 0 || out.Len() != 0 {
		t.Errorf("exit = %d, output %q; want 0 and no output", code, out.String())
	}
}

func TestRequiresDryRun(t *testing.T) {
	home, src := fixture(t)
	before := treeHash(t, filepath.Dir(home))
	var out, errb bytes.Buffer
	if code := run([]string{"-src", src}, &out, &errb); code != 2 {
		t.Errorf("exit = %d without -dry-run, want 2", code)
	}
	if treeHash(t, filepath.Dir(home)) != before {
		t.Errorf("fixture tree changed")
	}
}

// writeFuncs are the os functions that create, write, move or remove
// files or change their metadata.
var writeFuncs = map[string]bool{
	"WriteFile": true, "Create": true, "CreateTemp": true, "OpenFile": true,
	"Mkdir": true, "MkdirAll": true, "MkdirTemp": true, "Remove": true,
	"RemoveAll": true, "Rename": true, "Symlink": true, "Link": true,
	"Chmod": true, "Chown": true, "Lchown": true, "Chtimes": true,
	"Truncate": true, "NewFile": true, "CopyFS": true,
}

// forbiddenImports can write files or run programs that do.
var forbiddenImports = map[string]bool{
	"os/exec": true, "syscall": true, "io/ioutil": true,
	"golang.org/x/sys/unix": true, "unsafe": true, "plugin": true,
}

// TestNoWritePath fails if the command's source gains any way to write a
// file: a forbidden import, or a reference to a writing function of
// package os under any import name. ccsync's only mode is a dry run.
func TestNoWritePath(t *testing.T) {
	fset := token.NewFileSet()
	pkgs, err := parser.ParseDir(fset, ".", func(fi fs.FileInfo) bool {
		return !strings.HasSuffix(fi.Name(), "_test.go")
	}, 0)
	if err != nil {
		t.Fatal(err)
	}
	scanned := 0
	for _, pkg := range pkgs {
		for name, f := range pkg.Files {
			scanned++
			osNames := map[string]bool{}
			for _, imp := range f.Imports {
				path, _ := strconv.Unquote(imp.Path.Value)
				if forbiddenImports[path] {
					t.Errorf("%s: imports %s", name, path)
				}
				if path == "os" {
					local := "os"
					if imp.Name != nil {
						local = imp.Name.Name
					}
					if local == "." || local == "_" {
						t.Errorf("%s: imports os as %q", name, local)
					}
					osNames[local] = true
				}
			}
			ast.Inspect(f, func(n ast.Node) bool {
				sel, ok := n.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				if id, ok := sel.X.(*ast.Ident); ok && osNames[id.Name] && writeFuncs[sel.Sel.Name] {
					t.Errorf("%s: file-writing reference %s.%s in a dry-run-only command", fset.Position(sel.Pos()), id.Name, sel.Sel.Name)
				}
				return true
			})
		}
	}
	if scanned < 3 {
		t.Fatalf("scanned %d source files, want at least 3 (doc.go, main.go, diff.go)", scanned)
	}
}

func TestMissingEmptyFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "empty")
	got, err := textDiff(path, "")
	if err != nil || !strings.HasPrefix(got, "--- /dev/null\n+++ "+path) {
		t.Fatalf("missing: %q, %v", got, err)
	}
	if err := os.WriteFile(path, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if got, err := textDiff(path, ""); err != nil || got != "" {
		t.Fatalf("present: %q, %v", got, err)
	}
}

func TestUnified(t *testing.T) {
	tests := []struct {
		name, a, b, want string
	}{
		{"equal", "x\n", "x\n", ""},
		{"newline", "a", "a\n", "--- A\n+++ B\n@@ -1,1 +1,1 @@\n-a\n\\ No newline at end of file\n+a\n"},
		{"add", "", "a\n", "--- A\n+++ B\n@@ -0,0 +1,1 @@\n+a\n"},
		{"change", "a\nb\nc\n", "a\nB\nc\n", "--- A\n+++ B\n@@ -1,3 +1,3 @@\n a\n-b\n+B\n c\n"},
		{"two hunks", "1\n2\n3\n4\n5\n6\n7\n8\n9\n10\n", "x\n2\n3\n4\n5\n6\n7\n8\n9\ny\n",
			"--- A\n+++ B\n@@ -1,4 +1,4 @@\n-1\n+x\n 2\n 3\n 4\n@@ -7,4 +7,4 @@\n 7\n 8\n 9\n-10\n+y\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := unified("A", "B", tt.a, tt.b); got != tt.want {
				t.Errorf("unified:\n%s\nwant:\n%s", got, tt.want)
			}
		})
	}
}
