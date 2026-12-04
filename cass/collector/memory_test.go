package collector

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/tmc/cc"
	"github.com/tmc/cc/cass"
)

func TestMemoryDocument(t *testing.T) {
	tests := []struct {
		name, text string
		want       cass.MemoryFile
	}{
		{"index", "# Links\n\n[one](one.md)\n", cass.MemoryFile{Body: "# Links\n\n[one](one.md)\n"}},
		{"yaml", "---\nname: 'Check: tools'\ntype: reference\ndescription: >-\n  two\n  lines\n---\n# Body\n",
			cass.MemoryFile{Name: "Check: tools", Type: "reference", Description: "two lines", Body: "# Body\n"}},
		{"crlf", "---\r\ndescription: \"inner # hash\"\r\n---\r\nbody\r\n",
			cass.MemoryFile{Description: "inner # hash", Body: "body\r\n"}},
		{"unterminated", "---\nname: in prose", cass.MemoryFile{Body: "---\nname: in prose"}},
		{"not yaml", "---\nname: [\n---\nbody", cass.MemoryFile{Body: "---\nname: [\n---\nbody"}},
		{"empty", "", cass.MemoryFile{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := memoryDocument(tt.text); got != tt.want {
				t.Errorf("got %+v, want %+v", got, tt.want)
			}
		})
	}
}

func TestScanMemoryFiles(t *testing.T) {
	root := t.TempDir()
	mtime := time.Date(2025, 8, 3, 12, 0, 1, 0, time.UTC)
	for _, p := range []string{
		"-alpha/memory/MEMORY.md", "-alpha/memory/nested/outline.md", "-beta/memory/notes.md",
		"-alpha/memory/ignore.txt", "-empty/other.md", "-beta/transcripts/memory/ignore.md",
	} {
		path := filepath.Join(root, p)
		if err := os.MkdirAll(filepath.Dir(path), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("# Example\n"), 0644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(root, "-beta/memory"), filepath.Join(root, "-alpha/memory/alias")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "-empty/other.md"), filepath.Join(root, "-alpha/memory/link.md")); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name    string
		project string
		want    []string
	}{
		{"all projects", "", []string{"-alpha/memory/MEMORY.md", "-alpha/memory/nested/outline.md", "-beta/memory/notes.md"}},
		{"single project", "-beta", []string{"-beta/memory/notes.md"}},
		{"empty project", "-empty", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var files []cass.MemoryFile
			var err error
			if tt.project == "" {
				files, err = ScanMemoryFiles(t.Context(), root)
			} else {
				files, err = ScanProjectMemory(t.Context(), filepath.Join(root, tt.project))
			}
			if err != nil {
				t.Fatal(err)
			}
			var paths []string
			for _, f := range files {
				rel, err := filepath.Rel(root, f.Path)
				if err != nil {
					t.Fatal(err)
				}
				path := filepath.ToSlash(rel)
				project, _, _ := strings.Cut(path, "/")
				if f.Project != project || !f.ModifiedAt.Equal(mtime) || f.Body != "# Example\n" {
					t.Fatalf("%s: project = %q, mtime = %v, body = %q", path, f.Project, f.ModifiedAt, f.Body)
				}
				paths = append(paths, path)
			}
			if !reflect.DeepEqual(paths, tt.want) {
				t.Errorf("paths = %v, want %v", paths, tt.want)
			}
		})
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := ScanMemoryFiles(ctx, root); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled scan returned %v", err)
	}
}

// Each row labels one synthetic Claude session. The labels count issued Read
// calls, even when the transcript lacks a result, and exclude repeated tool IDs.
func TestExtractMemoryReads(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	root := filepath.Join(home, ".claude", "projects")
	project := filepath.Join(root, "-demo")
	note := filepath.Join(project, "memory", "note.md")
	index := filepath.Join(project, "memory", "MEMORY.md")
	other := filepath.Join(root, "-other", "memory", "note.md")
	t0 := time.Unix(1, 0).UTC()
	t1 := time.Unix(2, 0).UTC()
	noTime := time.Time{}
	call := func(role, tool, id, path, cwd string, at time.Time) cc.Entry {
		input, _ := json.Marshal(map[string]string{"file_path": path})
		return cc.Entry{CWD: cwd, Timestamp: at, Message: toolMessage(role,
			cc.ContentBlock{Type: "tool_use", ID: id, Name: tool, Input: input})}
	}
	read := func(id, path string, at time.Time) cc.Entry {
		return call("assistant", "Read", id, path, project, at)
	}
	one := func(path string, at time.Time) []cass.MemoryRead {
		return []cass.MemoryRead{{Path: path, Count: 1, LastRead: at}}
	}
	apiCopy := read("history", note, t1)
	apiCopy.Type = "api-request-blob"
	meta := read("injected", note, t0)
	meta.IsMeta = true
	tests := []struct {
		name    string
		entries []cc.Entry
		want    []cass.MemoryRead
	}{
		{"index", []cc.Entry{read("a", index, t0)}, one(index, t0)},
		{"named memory", []cc.Entry{read("a", note, t1)}, one(note, t1)},
		{"other project's memory", []cc.Entry{read("a", other, t1)}, one(other, t1)},
		{"cwd relative", []cc.Entry{read("a", "memory/note.md", t0)}, one(note, t0)},
		{"home relative", []cc.Entry{read("a", "~/.claude/projects/-demo/memory/note.md", t0)}, one(note, t0)},
		{"clean path", []cc.Entry{read("a", "memory/nested/../note.md", t0)}, one(note, t0)},
		{"repeated id", []cc.Entry{read("a", note, t0), read("a", note, t0)}, one(note, t0)},
		{"repeated call", []cc.Entry{read("a", note, t1), read("b", note, t0)}, []cass.MemoryRead{{Path: note, Count: 2, LastRead: t1}}},
		{"no ids", []cc.Entry{read("", note, noTime), read("", note, noTime)}, []cass.MemoryRead{{Path: note, Count: 2}}},
		{"two files", []cc.Entry{read("a", note, t0), read("b", index, t1)}, []cass.MemoryRead{{Path: index, Count: 1, LastRead: t1}, {Path: note, Count: 1, LastRead: t0}}},
		{"non markdown", []cc.Entry{read("a", note+".bak", t0)}, nil},
		{"project note", []cc.Entry{read("a", "note.md", t0)}, nil},
		{"tool result", []cc.Entry{{Message: toolMessage("user", cc.ContentBlock{Type: "tool_result", ToolUseID: "a"})}}, nil},
		{"user tool echo", []cc.Entry{call("user", "Read", "a", note, project, t0)}, nil},
		{"write", []cc.Entry{call("assistant", "Write", "a", note, project, t0)}, nil},
		{"different root", []cc.Entry{read("a", root+"-old/-demo/memory/note.md", t0)}, nil},
		{"different directory", []cc.Entry{read("a", "memories/note.md", t0)}, nil},
		{"nested unrelated directory", []cc.Entry{read("a", "work/memory/note.md", t0)}, nil},
		{"outside memory", []cc.Entry{read("a", "memory/../note.md", t0)}, nil},
		{"API request history", []cc.Entry{apiCopy}, nil},
		{"injected metadata", []cc.Entry{meta}, nil},
		{"unknown cwd", []cc.Entry{call("assistant", "Read", "a", "memory/note.md", "", t0)}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := ExtractMemoryReads(tt.entries, root); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("reads = %+v, want %+v", got, tt.want)
			}
		})
	}
}
