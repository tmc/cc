package cc

import (
	"bufio"
	"bytes"
	"os"
	"path/filepath"
	"strings"

	"github.com/tmc/cc/ccpaths"
	"github.com/tmc/cc/internal/antigravityread"
	"github.com/tmc/cc/internal/geminiread"
	"github.com/tmc/cc/internal/nacread"
	"github.com/tmc/cc/internal/opencoderead"
	"github.com/tmc/cc/internal/otelread"
	"github.com/tmc/cc/internal/piread"
)

// Harness reports which coding-agent harness produced the session at path,
// one of "claude", "codex", "gemini", "grok", "opencode", "pi", "nac", or "antigravity".
// It returns "otlp" for OpenTelemetry traces and "unknown" for unrecognized
// paths. It classifies by path and performs only the I/O needed by the
// format predicates. Claude and Codex entries can omit their source.
func Harness(path string) string {
	if kind := nativeSession(path); kind != "" {
		return kind
	}
	abs := path
	if a, err := filepath.Abs(path); err == nil {
		abs = a
	}
	if ah, _ := ccpaths.AntigravityHome(); under(abs, ah) {
		return "antigravity" // ANTIGRAVITY_HOME default ~/.gemini/antigravity:
	} //                        must be tested before gemini (subset of ~/.gemini)
	if gh, _ := ccpaths.GeminiHome(); under(abs, filepath.Join(gh, "antigravity-cli")) {
		return "antigravity" // ~/.gemini/antigravity-cli/brain
	}
	if xh, _ := ccpaths.CodexHome(); under(abs, filepath.Join(xh, "sessions")) {
		return "codex"
	}
	// TODO: add a grokread predicate after real session fixtures establish the
	// record schema. Until then, Grok's documented sessions root is distinctive.
	if xh, _ := ccpaths.GrokHome(); under(abs, filepath.Join(xh, "sessions")) {
		return "grok"
	}
	if ch, _ := ccpaths.ClaudeHome(); under(abs, filepath.Join(ch, "projects")) {
		return "claude"
	}
	if gh, _ := ccpaths.GeminiHome(); under(abs, filepath.Join(gh, "projects")) || under(abs, filepath.Join(gh, "tmp")) {
		return "gemini"
	}
	if kind := streamFormat(path); kind != "" {
		return kind
	}
	return "unknown"
}

// nativeSession selects a path-based reader. All other paths go through
// ReadAll, which can also recognize a command's stdout by its first line.
func nativeSession(path string) string {
	if nacread.IsSessionPath(path) {
		return "nac"
	}
	if otelread.IsSessionPath(path) {
		return "otlp"
	}
	if opencoderead.IsSessionPath(path) {
		return "opencode"
	}
	if piread.IsSessionPath(path) {
		return "pi"
	}
	if antigravityread.IsSessionPath(path) {
		return "antigravity"
	}
	if geminiread.IsSessionPath(path) {
		return "gemini"
	}
	return ""
}

// snapshotFormat identifies inputs for which appending rows can revise
// earlier entries. Callers cannot resume at an arbitrary byte offset.
func snapshotFormat(path string) string {
	if kind := nativeSession(path); kind != "" {
		return kind
	}
	return streamFormat(path)
}

func streamFormat(path string) string {
	// A saved headless run may have no standard name.
	if filepath.Ext(path) != ".jsonl" && filepath.Ext(path) != ".ndjson" {
		return ""
	}
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(nil, MaxLineSize)
	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 {
			continue
		}
		if kind := commandStream(line); kind != "" {
			return kind
		}
		if geminiread.IsHeader(line) {
			return "gemini"
		}
		if bytes.Contains(line, []byte(`"sessionID"`)) {
			if _, ok := opencoderead.DecodeEvent(line); ok {
				return "opencode"
			}
		}
		if bytes.Contains(line, []byte(`"session"`)) {
			var pi piread.Decoder
			if _, ok, err := pi.Decode(line); ok && err == nil {
				return "pi"
			}
		}
		break
	}
	return ""
}

// under reports whether path is dir or lies beneath it. dir=="" never matches.
func under(path, dir string) bool {
	if dir == "" {
		return false
	}
	rel, err := filepath.Rel(dir, path)
	if err != nil {
		return false
	}
	return rel == "." || (!strings.HasPrefix(rel, ".."+string(filepath.Separator)) && rel != "..")
}
