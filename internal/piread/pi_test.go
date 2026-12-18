package piread

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tmc/cc/internal/ccmodel"
)

func writeTestFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestIsPiSessionPath(t *testing.T) {
	// Fast-path cases that do not require a header sniff (agent+sessions
	// adjacency), plus negatives. Sniff-only cases (sessions present but no
	// agent parent) are covered by TestIsPiSessionPathSniff with real files.
	tests := []struct {
		path string
		want bool
	}{
		{"/home/u/.pi/agent/sessions/--p--/ts_id.jsonl", true},
		{"/custom/agent/sessions/proj/x.jsonl", true},
		{"/a/agent/sessions/proj/x.jsonl", true},           // shallow agent/sessions/<proj>/<file> (off-by-one regression).
		{"/home/u/.claude/projects/-enc/abc.jsonl", false}, // claude jsonl, no agent/sessions.
		{"/home/u/.pi/agent/sessions/--p--/x.json", false}, // not jsonl.
		{"/agent/sessions/x.jsonl", false},                 // file directly under sessions, no project dir.
	}
	for _, tt := range tests {
		if got := IsSessionPath(tt.path); got != tt.want {
			t.Errorf("IsSessionPath(%q) = %v, want %v", tt.path, got, tt.want)
		}
	}
}

func TestIsPiSessionPathSniff(t *testing.T) {
	// A PI_CODING_AGENT_DIR override whose dir is not named "agent": detection
	// must fall back to sniffing the session header, including for shallow
	// sessions/ paths that the loop bound previously skipped.
	root := t.TempDir()
	piFile := filepath.Join(root, "sessions", "proj", "x.jsonl")
	writeTestFile(t, piFile, `{"type":"session","id":"s","timestamp":"2026-01-01T00:00:00.000Z","cwd":"/w"}`+"\n")
	if !IsSessionPath(piFile) {
		t.Errorf("IsSessionPath(%q) = false, want true (sniff)", piFile)
	}

	// A codex-style file under sessions/ whose first line is session_meta, not
	// session, must not be mistaken for pi.
	codexFile := filepath.Join(root, "sessions", "2026", "rollout.jsonl")
	writeTestFile(t, codexFile, `{"type":"session_meta","payload":{}}`+"\n")
	if IsSessionPath(codexFile) {
		t.Errorf("IsSessionPath(%q) = true, want false (codex session_meta)", codexFile)
	}
}

func TestReadFilePiErrors(t *testing.T) {
	tests := []struct {
		name    string
		content string
		want    string
	}{
		{"empty", "", "pi session empty"},
		{"missing header", `{"type":"message","id":"a"}` + "\n", "pi session missing header"},
		{"not session type", `{"type":"model_change"}` + "\n", "pi session missing header"},
		{"missing id", `{"type":"session","timestamp":"2026-04-19T00:00:00.000Z"}` + "\n", "pi session missing id"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "s.jsonl")
			writeTestFile(t, path, tt.content)
			_, err := ReadFile(context.Background(), path)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("ReadFile err = %v, want containing %q", err, tt.want)
			}
		})
	}
}

func TestPiToolName(t *testing.T) {
	tests := []struct{ in, want string }{
		{"bash", "Bash"},
		{"edit", "Edit"},
		{"write", "Write"},
		{"read", "Read"},
		{"grep", "Grep"},
		{"glob", "Glob"},
		{"find", "Glob"},
		{"ls", "LS"},
		{"GREP", "Grep"},     // case-insensitive.
		{"mytool", "mytool"}, // custom names pass through unchanged.
	}
	for _, tt := range tests {
		if got := piToolName(tt.in); got != tt.want {
			t.Errorf("piToolName(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}

// TestReadFilePiUsageShapes checks that both serializations of a pi assistant
// message decode: the TypeScript agent writes lowercase usage keys and
// "toolCall" blocks, the Go agent marshals llm.Usage and llm.Block with their
// Go field and type names. Both appear on disk, and Go's case-insensitive JSON
// matching does not bridge "InputTokens" to `input`, so the Go shape used to
// read as an all-zero usage with its tool call dropped.
func TestReadFilePiUsageShapes(t *testing.T) {
	const header = `{"type":"session","id":"s1","timestamp":"2026-07-31T18:13:19.379Z","cwd":"/w"}`
	tests := []struct {
		name                string
		line                string
		wantIn              int
		wantOut             int
		wantRead, wantWrite int
	}{
		{
			name:   "typescript",
			line:   `{"type":"message","id":"m1","timestamp":"2026-07-31T18:14:53.959Z","message":{"role":"assistant","content":[{"type":"toolCall","id":"t1","name":"bash","arguments":{}}],"model":"claude-opus-4-8","usage":{"input":2,"output":91,"cacheRead":10,"cacheWrite":3478}}}`,
			wantIn: 2, wantOut: 91, wantRead: 10, wantWrite: 3478,
		},
		{
			// A real go-pi line.
			name:   "go",
			line:   `{"type":"message","id":"m1","timestamp":"2026-07-31T18:14:53.959Z","message":{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"bash","arguments":{}}],"model":"claude-opus-4-8","usage":{"InputTokens":2,"OutputTokens":91,"CacheReadTokens":10,"CacheWriteTokens":3478}}}`,
			wantIn: 2, wantOut: 91, wantRead: 10, wantWrite: 3478,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "s.jsonl")
			writeTestFile(t, path, header+"\n"+tt.line+"\n")
			entries, err := ReadFile(context.Background(), path)
			if err != nil {
				t.Fatalf("ReadFile: %v", err)
			}
			var msg *ccmodel.Message
			for _, e := range entries {
				if e.Message != nil && e.Message.Role == "assistant" {
					msg = e.Message
				}
			}
			if msg == nil {
				t.Fatalf("no assistant entry in %d entries", len(entries))
			}
			u := msg.Usage
			if u == nil {
				t.Fatal("assistant entry carries no usage")
			}
			if u.InputTokens != tt.wantIn || u.OutputTokens != tt.wantOut ||
				u.CacheReadInputTokens != tt.wantRead || u.CacheCreationInputTokens != tt.wantWrite {
				t.Errorf("usage = %+v; want in %d, out %d, read %d, write %d",
					u, tt.wantIn, tt.wantOut, tt.wantRead, tt.wantWrite)
			}
			blocks := msg.ContentBlocks()
			if len(blocks) != 1 || blocks[0].Type != "tool_use" || blocks[0].Name != "Bash" {
				t.Errorf("blocks = %+v; want one tool_use named Bash", blocks)
			}
		})
	}
}

func TestCompactionAcrossReaders(t *testing.T) {
	const header = `{"type":"session","version":3,"id":"test-session","cwd":"/fixture"}` + "\n"
	const compaction = `{"type":"compaction","id":"c","parentId":"p","timestamp":"2026-01-01T10:00:00Z","tokensBefore":43}`
	path := filepath.Join(t.TempDir(), "pi.jsonl")
	writeTestFile(t, path, header+compaction+"\n")
	full, err := ReadFile(t.Context(), path)
	if err != nil || len(full) != 2 {
		t.Fatalf("ReadFile returned %d entries, %v", len(full), err)
	}
	tail, _, err := ReadFileFrom(t.Context(), path, int64(len(header)))
	if err != nil || len(tail) != 1 {
		t.Fatalf("ReadFileFrom returned %d entries, %v", len(tail), err)
	}
	single, err := DecodeRecord([]byte(compaction))
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		name, session string
		e             ccmodel.Entry
	}{
		{"full", "test-session", full[1]},
		{"tail", "test-session", tail[0]},
		{"record", "", single},
	} {
		e := tt.e
		if e.SessionID != tt.session || e.Source != "pi" || e.UUID != "c" || e.ParentUUID != "p" || e.Timestamp.IsZero() ||
			e.Type != "system" || e.Subtype != "compact_boundary" || e.CompactMetadata == nil || e.CompactMetadata.PreTokens != 43 {
			t.Errorf("%s compaction = %+v", tt.name, e)
		}
	}
}

func TestAssistantStopReasonAndErrorMessage(t *testing.T) {
	for _, tt := range []struct {
		reason, detail string
		want           bool
	}{
		{"error", "request failed", true},
		{"error", "", false},
		{"aborted", "request cancelled", true},
		{"aborted", "", false},
		{"", "request failed", true},
	} {
		raw := fmt.Sprintf(`{"type":"message","message":{"role":"assistant","content":[],"stopReason":%q,"errorMessage":%q}}`, tt.reason, tt.detail)
		e, err := DecodeRecord([]byte(raw))
		if err != nil || e.IsAPIErrorMessage != tt.want || e.Message == nil || e.Message.StopReason != tt.reason {
			t.Errorf("reason %q, detail %q: got %+v, %v", tt.reason, tt.detail, e, err)
		}
	}
}

func TestPiCustomSessionDirectory(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PI_CODING_AGENT_SESSION_DIR", dir)
	header := `{"type":"session","version":3,"id":"custom-id"}`
	for _, test := range []struct {
		name, line string
		want       bool
	}{
		{"custom.jsonl", header, true},
		{"other.jsonl", `{"type":"session_meta","payload":{}}`, false},
	} {
		path := filepath.Join(dir, test.name)
		writeTestFile(t, path, test.line)
		if got := IsSessionPath(path); got != test.want {
			t.Errorf("IsSessionPath(%s) = %t, want %t", test.name, got, test.want)
		}
	}
	// --session-dir can write outside the configured root.
	path := filepath.Join(t.TempDir(), "2026-12-16T11-19-14-405Z_custom-id.jsonl")
	writeTestFile(t, path, header)
	if !IsSessionPath(path) {
		t.Errorf("did not recognize %q", path)
	}
}

func TestPiBranchModel(t *testing.T) {
	const prefix = `{"type":"session","version":3,"id":"tree"}
{"type":"model_change","id":"a","modelId":"first","parentId":null}
{"type":"message","id":"b","parentId":"a","message":{"role":"user","content":"start"}}
{"type":"model_change","id":"c","parentId":"b","modelId":"second"}
`
	const suffix = `{"type":"message","id":"d","parentId":"c","message":{"role":"assistant","content":"second"}}
{"type":"branch_summary","id":"e","parentId":"b","fromId":"d","summary":"back"}
{"type":"message","id":"f","parentId":"e","message":{"role":"assistant","content":"first"}}
{"type":"message","id":"g","parentId":"f","message":{"role":"assistant","model":"third","content":"resumed","provider":"omlx","responseModel":"keepalive"}}
{"type":"message","id":"h","parentId":"g","message":{"role":"assistant","content":"third"}}
{"type":"message","id":"i","parentId":null,"message":{"role":"assistant","content":"new root"}}`
	path := filepath.Join(t.TempDir(), "tree.jsonl")
	writeTestFile(t, path, prefix+suffix)
	for _, offset := range []int64{0, int64(len(prefix))} {
		es, end, err := ReadFileFrom(t.Context(), path, offset)
		if err != nil || end != int64(len(prefix+suffix)) {
			t.Fatalf("offset %d: end %d, %v", offset, end, err)
		}
		if offset == 0 {
			es = es[4:]
		}
		if len(es) != 6 {
			t.Fatalf("offset %d: %d suffix entries", offset, len(es))
		}
		for i, want := range map[int]string{0: "second", 2: "first", 3: "third", 4: "third", 5: ""} {
			if es[i].Message == nil || es[i].Message.Model != want {
				t.Errorf("offset %d: suffix %d: got %+v, want model %q", offset, i, es[i].Message, want)
			}
		}
	}
}
