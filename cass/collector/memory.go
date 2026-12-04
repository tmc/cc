package collector

import (
	"cmp"
	"context"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/tmc/cc"
	"github.com/tmc/cc/cass"
	"gopkg.in/yaml.v3"
)

// ScanMemoryFiles reads the Markdown files below each project's memory directory,
// including MEMORY.md. projectsRoot is Claude Code's projects directory.
// It skips symbolic links.
func ScanMemoryFiles(ctx context.Context, projectsRoot string) ([]cass.MemoryFile, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	root, err := filepath.Abs(projectsRoot)
	if err != nil {
		return nil, err
	}
	projects, err := os.ReadDir(root)
	if err != nil {
		return nil, err
	}
	var files []cass.MemoryFile
	for _, project := range projects {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if !project.IsDir() {
			continue
		}
		found, err := ScanProjectMemory(ctx, filepath.Join(root, project.Name()))
		if err != nil {
			return nil, err
		}
		files = append(files, found...)
	}
	return files, nil
}

// ScanProjectMemory reads the memory directory of a single Claude Code project.
// A project without a memory directory has no memory files.
func ScanProjectMemory(ctx context.Context, projectDir string) ([]cass.MemoryFile, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	projectDir, err := filepath.Abs(projectDir)
	if err != nil {
		return nil, err
	}
	project, err := os.Lstat(projectDir)
	if err != nil {
		return nil, err
	}
	if !project.IsDir() {
		return nil, nil
	}
	dir := filepath.Join(projectDir, "memory")
	var files []cass.MemoryFile
	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if path == dir && os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if !d.Type().IsRegular() || filepath.Ext(path) != ".md" {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		file := memoryDocument(string(data))
		file.Project = project.Name()
		file.Path = path
		file.ModifiedAt = info.ModTime().UTC()
		files = append(files, file)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return files, nil
}

func memoryDocument(text string) cass.MemoryFile {
	line, rest, ok := strings.Cut(text, "\n")
	if !ok || strings.TrimSuffix(line, "\r") != "---" {
		return cass.MemoryFile{Body: text}
	}
	for tail := rest; tail != ""; {
		line, body, _ := strings.Cut(tail, "\n")
		if strings.TrimSuffix(line, "\r") == "---" {
			var header struct {
				Name        string
				Description string
				Type        string
			}
			if yaml.Unmarshal([]byte(rest[:len(rest)-len(tail)]), &header) == nil {
				return cass.MemoryFile{Name: header.Name, Description: header.Description, Type: header.Type, Body: body}
			}
			break
		}
		tail = body
	}
	// Markdown may start with a horizontal rule or malformed frontmatter.
	// A plain document is still searchable.
	return cass.MemoryFile{Body: text}
}

// ExtractMemoryReads counts distinct file-read tool calls to Markdown files in
// projectsRoot/<project>/memory. It resolves relative paths against the
// entry's working directory. LastRead is zero if no call has a timestamp.
func ExtractMemoryReads(entries []cc.Entry, projectsRoot string) []cass.MemoryRead {
	set := newMemoryReadSet(projectsRoot)
	for _, e := range entries {
		if e.Message == nil || e.Message.Role != "assistant" || e.IsMeta || strings.HasPrefix(e.Type, "api-request") {
			continue
		}
		for _, b := range e.Message.ToolUses() {
			set.add(e.CWD, e.Timestamp, b)
		}
	}
	return set.list()
}

// Other harnesses may explicitly read files from the local Claude memory tree.
func configuredMemoryRoot() string {
	root, _ := (&ClaudeCode{}).root()
	return root
}

func memoryReads(entries []cc.Entry) []cass.MemoryRead {
	return ExtractMemoryReads(entries, configuredMemoryRoot())
}

type memoryReadSet struct {
	root  string
	seen  map[string]bool
	reads map[string]cass.MemoryRead
}

func newMemoryReadSet(root string) *memoryReadSet {
	if root != "" {
		root, _ = filepath.Abs(root)
	}
	return &memoryReadSet{root: root, seen: make(map[string]bool), reads: make(map[string]cass.MemoryRead)}
}

func (s *memoryReadSet) add(cwd string, at time.Time, b cc.ContentBlock) {
	if s.root == "" || b.Type != "tool_use" || (b.ID != "" && s.seen[b.ID]) {
		return
	}
	switch strings.ToLower(b.Name) {
	case "read", "read_file", "view": // Gemini and Antigravity normalize file reads to View.
	default:
		return
	}
	var in struct {
		FilePath     string `json:"file_path"`
		FilePathCC   string `json:"filePath"`
		Path         string `json:"path"`
		AbsolutePath string `json:"absolute_path"`
		Absolute     string `json:"AbsolutePath"`
	}
	if json.Unmarshal(b.Input, &in) != nil {
		return
	}
	path := memoryReadPath(s.root, cwd, cmp.Or(in.FilePath, in.FilePathCC, in.Path, in.AbsolutePath, in.Absolute))
	if path == "" {
		return
	}
	if b.ID != "" {
		s.seen[b.ID] = true
	}
	read := s.reads[path]
	read.Path = path
	read.Count++
	if at.After(read.LastRead) {
		read.LastRead = at.UTC()
	}
	s.reads[path] = read
}

func (s *memoryReadSet) list() []cass.MemoryRead {
	var out []cass.MemoryRead
	for _, r := range s.reads {
		out = append(out, r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

func memoryReadPath(root, cwd, path string) string {
	if filepath.Ext(path) != ".md" {
		return ""
	}
	if strings.HasPrefix(path, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		path = filepath.Join(home, path[2:])
	}
	if !filepath.IsAbs(path) {
		if !filepath.IsAbs(cwd) {
			return ""
		}
		path = filepath.Join(cwd, path)
	}
	rel, err := filepath.Rel(root, path)
	if err != nil || !filepath.IsLocal(rel) {
		return ""
	}
	_, rest, _ := strings.Cut(filepath.ToSlash(rel), "/")
	if !strings.HasPrefix(rest, "memory/") {
		return ""
	}
	return filepath.Join(root, rel)
}
