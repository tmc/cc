package main

import (
	"bufio"
	"bytes"
	"context"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/tmc/cc"
)

// filesWrittenBy returns the set of file paths a session wrote to, extracted from
// its transcript entries. It reads the normalized cc model, so it works across
// harnesses: the structured write tools (Write/Edit/MultiEdit/NotebookEdit from
// Claude and opencode; write_to_file/replace_file_content from Antigravity) carry
// the path in a tool-input field, codex apply_patch carries it in the patch text,
// and shell writes (redirects, tee, sed -i, cp/mv, …) are parsed from Bash
// commands. Reads are never included. The result is deduplicated, order-stable.
func filesWrittenBy(entries []cc.Entry) []string {
	var out []string
	seen := map[string]bool{}
	add := func(p string) {
		p = strings.TrimSpace(p)
		if p == "" || seen[p] {
			return
		}
		seen[p] = true
		out = append(out, p)
	}
	for _, e := range entries {
		if e.Type == "frame-link" && e.FrameURL != "" {
			add(e.FrameURL)
		}
		if e.Message == nil || e.Type == "api-request-blob" {
			continue
		}
		for _, tu := range e.Message.ToolUses() {
			for _, p := range writtenPathsForTool(tu) {
				add(p)
			}
		}
	}
	return out
}

// writeToolNames are the tool names, across harnesses, whose input names a file
// the session wrote. Claude and opencode normalize to Write/Edit/MultiEdit/
// NotebookEdit. Include the raw names as well as the normalized ones.
var writeToolNames = map[string]bool{
	"Write":                      true,
	"Edit":                       true,
	"MultiEdit":                  true,
	"NotebookEdit":               true,
	"write_to_file":              true,
	"write_file":                 true,
	"edit_file":                  true,
	"replace_file_content":       true,
	"multi_replace_file_content": true,
}

// writtenPathsForTool returns the file paths a single tool_use block wrote to.
func writtenPathsForTool(tu cc.ContentBlock) []string {
	// apply_patch (codex) carries paths inside a plain-text patch body, either as
	// its own tool or embedded in a shell heredoc; handle both by scanning any
	// input and the Bash command for the patch markers.
	if tu.Name == "apply_patch" {
		return cc.ApplyPatchPaths(tu.PatchText())
	}
	if writeToolNames[tu.Name] {
		if p := tu.InputPath(); p != "" {
			return []string{p}
		}
		return nil
	}
	// codex unified-exec blocks carry a JS harness string ("const r = await
	// tools.exec_command({\"cmd\": ...})") that embeds shell commands and
	// apply_patch bodies as escaped text; normalize the escaping and scan the
	// whole text for both shell writes and patch markers.
	if strings.EqualFold(tu.Name, "exec") || strings.EqualFold(tu.Name, "exec_command") {
		text := strings.ReplaceAll(tu.PatchText(), `\n`, "\n")
		return append(bashWrittenFiles(text), cc.ApplyPatchPaths(text)...)
	}
	if cmd := tu.BashCommand(); cmd != "" {
		paths := bashWrittenFiles(cmd)
		// A shell heredoc apply_patch writes files too; catch its markers.
		paths = append(paths, cc.ApplyPatchPaths(cmd)...)
		return paths
	}
	return nil
}

// Bash write patterns, mirroring cmd/ccfiles: the destinations a shell command
// creates or overwrites. Reads (cat, grep, <) are intentionally excluded.
var (
	bashRedirectRe = regexp.MustCompile(`(?:^|[^&0-9])>+\s+([a-zA-Z_~/.\-][^\s;|&]*)`)
	bashTeeRe      = regexp.MustCompile(`tee\s+(?:-a\s+)?(\S+)`)
	bashCpMvRe     = regexp.MustCompile(`(?:cp|mv)\s+(?:-[a-zA-Z]+\s+)*\S+\s+(\S+)`)
	bashHeredocRe  = regexp.MustCompile(`cat\s+>+\s*(\S+)\s*<<`)
	// sed -i, tolerating the BSD/macOS form with a separate backup-suffix arg and
	// any number of quoted script arguments before the file (sed -i '' 's/…/' f).
	bashSedRe   = regexp.MustCompile(`sed\s+-i['"e]?\s+(?:'[^']*'\s+)*(\S+)`)
	bashTouchRe = regexp.MustCompile(`touch\s+(\S+)`)
)

// bashWrittenFiles extracts written file paths from a shell command,
// deduplicated (a heredoc redirect, say, matches more than one pattern).
func bashWrittenFiles(cmd string) []string {
	if cmd == "" {
		return nil
	}
	var paths []string
	seen := map[string]bool{}
	for _, re := range []*regexp.Regexp{bashRedirectRe, bashTeeRe, bashCpMvRe, bashHeredocRe, bashSedRe, bashTouchRe} {
		for _, m := range re.FindAllStringSubmatch(cmd, -1) {
			p := m[1]
			if p == "" || p == "-" || p == "." || strings.HasPrefix(p, "-") ||
				strings.HasPrefix(p, "/dev/") || seen[p] {
				continue
			}
			seen[p] = true
			paths = append(paths, p)
		}
	}
	return paths
}

// pathMatches reports whether a written file path matches the -wrote pattern. A
// pattern with glob metacharacters (*?[) is matched with filepath.Match against
// both the full path and its basename, so "*.go" matches by basename and
// "cmd/ccresume/*.go" by the full path. Any other pattern is a case-insensitive
// substring, the same convenience the other content filters use.
func pathMatches(pattern, path string) bool {
	if pattern == "" {
		return false
	}
	if strings.ContainsAny(pattern, "*?[") {
		if ok, _ := filepath.Match(pattern, path); ok {
			return true
		}
		if ok, _ := filepath.Match(pattern, filepath.Base(path)); ok {
			return true
		}
		return false
	}
	return strings.Contains(strings.ToLower(path), strings.ToLower(pattern))
}

// sessionWroteMatch reports whether a session wrote any file matching the
// pattern.
func sessionWroteMatch(path, pattern string) bool {
	if pattern == "" {
		return false
	}
	// Stream JSONL transcripts line-by-line and pre-filter with a raw literal
	// substring before decoding JSON, avoiding loading multi-hundred-MB
	// transcripts into memory via cc.ReadFile.
	if strings.HasSuffix(path, ".jsonl") && !hasSplitTranscript(path) {
		if matched, ok := streamJSONLWroteMatch(path, pattern); ok {
			return matched
		}
	}
	entries, err := cc.ReadFile(context.Background(), path)
	if err != nil {
		return false
	}
	for _, f := range filesWrittenBy(entries) {
		if pathMatches(pattern, f) {
			return true
		}
	}
	return false
}

// streamJSONLWroteMatch checks a JSONL transcript for a write matching pattern
// without decoding non-matching lines. It returns (matched, true) when it
// handled the file, or (false, false) to fall back to cc.ReadFile.
func streamJSONLWroteMatch(path, pattern string) (bool, bool) {
	harness := cc.Harness(path)
	if harness != "claude" && harness != "codex" && harness != "gemini" && harness != "pi" {
		return false, false
	}
	f, err := os.Open(path)
	if err != nil {
		return false, true
	}
	defer f.Close()

	tok := rawLineLiteralToken(pattern)
	qLower := strings.ToLower(tok)
	qASCII := isAllASCII(qLower)

	br := bufio.NewReaderSize(f, 256*1024)
	var lineBuf []byte
	var header []byte
	var probe bytes.Buffer
	lineNum := 0
	for {
		line, rerr := readLineReuse(br, &lineBuf)
		if len(line) > 0 {
			if lineNum == 0 {
				header = append(header[:0], line...)
			}
			lineNum++
			if qLower == "" || countOccurrencesLowerBytes(qLower, qASCII, line) > 0 {
				probe.Reset()
				if lineNum > 1 && len(header) > 0 && harness != "claude" {
					probe.Write(header)
					probe.WriteByte('\n')
				}
				probe.Write(line)
				probe.WriteByte('\n')
				if entries, err := cc.ReadAll(context.Background(), bytes.NewReader(probe.Bytes())); err == nil {
					for _, written := range filesWrittenBy(entries) {
						if pathMatches(pattern, written) {
							return true, true
						}
					}
				}
			}
		}
		if rerr != nil {
			break
		}
	}
	return false, true
}

// rawLineLiteralToken returns the longest run of pattern characters that must
// appear verbatim (modulo ASCII case) inside a raw JSON string value, excluding
// glob metacharacters and characters that JSON encoders may escape ('/', '\', '"').
func rawLineLiteralToken(pattern string) string {
	longest := ""
	for _, seg := range strings.FieldsFunc(pattern, func(r rune) bool {
		return r == '*' || r == '?' || r == '[' || r == ']' || r == '/' || r == '\\' || r == '"'
	}) {
		if len(seg) > len(longest) {
			longest = seg
		}
	}
	return longest
}

// filterWroteMatches keeps only sessions that wrote a file matching pattern.
func filterWroteMatches(matches []cc.IndexEntry, pattern string) []cc.IndexEntry {
	if len(matches) <= 1 {
		var out []cc.IndexEntry
		for _, m := range matches {
			if sessionWroteMatch(m.FullPath, pattern) {
				out = append(out, m)
			}
		}
		return out
	}
	keep := make([]bool, len(matches))
	var wg sync.WaitGroup
	sem := make(chan struct{}, runtime.GOMAXPROCS(0))
	for i, m := range matches {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int, path string) {
			defer wg.Done()
			defer func() { <-sem }()
			keep[i] = sessionWroteMatch(path, pattern)
		}(i, m.FullPath)
	}
	wg.Wait()
	var out []cc.IndexEntry
	for i, m := range matches {
		if keep[i] {
			out = append(out, m)
		}
	}
	return out
}

// grepWroteMatches finds sessions modified within since that wrote a file
// matching pattern. It narrows candidates with a literal-substring ripgrep pass
// on the path text (which appears verbatim in the transcript — as an input
// value or a patch marker) before the exact structured check, so it does not
// read every recent session. A pattern with no usable literal falls back to
// scanning all recent sessions.
func grepWroteMatches(pattern string, since time.Duration, harness string) ([]cc.IndexEntry, error) {
	token := literalToken(pattern)
	var (
		matches []cc.IndexEntry
		err     error
	)
	if token != "" {
		matches, err = recentContentMatchesForHarness(token, since, harness)
	} else {
		matches, err = recentContentMatchesForHarness("", since, harness)
	}
	if err != nil {
		return nil, err
	}
	matches = filterWroteMatches(matches, pattern)
	cutoff := time.Now().Add(-since)
	out := matches[:0]
	for _, m := range matches {
		if m.ModifiedTime().After(cutoff) {
			out = append(out, m)
		}
	}
	return out, nil
}

// literalToken returns the longest run of non-glob characters in pattern, used
// to pre-filter candidate transcripts with a literal ripgrep search. For a plain
// substring pattern this is the whole pattern; for "*.go" it is ".go"; for
// "cmd/*/main.go" it is "/main.go".
func literalToken(pattern string) string {
	longest := ""
	for _, seg := range strings.FieldsFunc(pattern, func(r rune) bool {
		return r == '*' || r == '?' || r == '[' || r == ']'
	}) {
		if len(seg) > len(longest) {
			longest = seg
		}
	}
	return longest
}
