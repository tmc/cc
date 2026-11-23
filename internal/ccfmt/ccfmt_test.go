package ccfmt

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tmc/cc"
)

func TestRunMarkdown(t *testing.T) {
	tmp := t.TempDir()
	path := filepath.Join(tmp, "session.jsonl")
	writeFile(t, path, strings.Join([]string{
		`{"timestamp":"2026-04-10T21:03:53Z","type":"session_meta","payload":{"id":"sid-123","cwd":"/work/repo","cli_version":"0.1.0","originator":"Codex Desktop","source":"vscode"}}`,
		`{"timestamp":"2026-04-10T21:03:54Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"fix the failing test"}]}}`,
		`{"timestamp":"2026-04-10T21:03:55Z","type":"response_item","payload":{"type":"message","role":"assistant","phase":"commentary","content":[{"type":"output_text","text":"I am checking the tests."}]}}`,
		`{"timestamp":"2026-04-10T21:03:56Z","type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"call-1","arguments":"{\"cmd\":\"go test ./...\"}"}}`,
		`{"timestamp":"2026-04-10T21:03:57Z","type":"response_item","payload":{"type":"function_call_output","call_id":"call-1","output":"{\"output\":\"ok\",\"metadata\":{\"exit_code\":0}}"}}`,
	}, "\n")+"\n")

	resetFlagsForTest()
	topts.Format = "markdown"

	var out bytes.Buffer
	if err := runFormat(&out, []string{path}); err != nil {
		t.Fatalf("run: %v", err)
	}

	got := out.String()
	for _, want := range []string{
		"# repo",
		"- Session: `sid-123`",
		"## User",
		"> fix the failing test",
		"## Assistant (commentary)",
		"### Tool: `Bash`",
		"```sh",
		"go test ./...",
		"## Tool Result",
		"```text",
		"ok",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("markdown output missing %q\n%s", want, got)
		}
	}
}

func TestRunMarkdownQuotesMessageBodies(t *testing.T) {
	tmp := t.TempDir()
	path := filepath.Join(tmp, "session.jsonl")
	writeFile(t, path, strings.Join([]string{
		`{"timestamp":"2026-04-10T21:03:53Z","type":"session_meta","payload":{"id":"sid-123","cwd":"/work/repo","cli_version":"0.1.0","originator":"Codex Desktop","source":"vscode"}}`,
		"{\"timestamp\":\"2026-04-10T21:03:54Z\",\"type\":\"response_item\",\"payload\":{\"type\":\"message\",\"role\":\"user\",\"content\":[{\"type\":\"input_text\",\"text\":\"# heading\\n- item\\n```go\\nfmt.Println(1)\\n```\"}]}}",
	}, "\n")+"\n")

	resetFlagsForTest()
	topts.Format = "markdown"

	var out bytes.Buffer
	if err := runFormat(&out, []string{path}); err != nil {
		t.Fatalf("run: %v", err)
	}

	got := out.String()
	for _, want := range []string{
		"> # heading",
		"> - item",
		"> ```go",
		"> fmt.Println(1)",
		"> ```",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("quoted markdown body missing %q\n%s", want, got)
		}
	}
}

func TestRunMarkdownInlinesLocalImage(t *testing.T) {
	tmp := t.TempDir()
	imgPath := filepath.Join(tmp, "dot.png")
	writePNGFile(t, imgPath, color.RGBA{R: 255, A: 255})
	path := filepath.Join(tmp, "session.jsonl")
	writeFile(t, path, strings.Join([]string{
		`{"timestamp":"2026-04-10T21:03:53Z","type":"session_meta","payload":{"id":"sid-123","cwd":"/work/repo","cli_version":"0.1.0","originator":"Codex Desktop","source":"vscode"}}`,
		fmt.Sprintf("{\"timestamp\":\"2026-04-10T21:03:54Z\",\"type\":\"response_item\",\"payload\":{\"type\":\"message\",\"role\":\"user\",\"content\":[{\"type\":\"input_image\",\"path\":%q}]}}", imgPath),
	}, "\n")+"\n")

	resetFlagsForTest()
	topts.Format = "markdown"

	var out bytes.Buffer
	if err := runFormat(&out, []string{path}); err != nil {
		t.Fatalf("run: %v", err)
	}
	got := out.String()
	if !strings.Contains(got, "![image-1](data:") {
		t.Fatalf("markdown output missing inline image:\n%s", got)
	}
}

func TestRunMarkdownInlinesLocalImageThroughRedactor(t *testing.T) {
	tmp := t.TempDir()
	imgPath := filepath.Join(tmp, "dot.png")
	writePNGFile(t, imgPath, color.RGBA{R: 255, A: 255})
	path := filepath.Join(tmp, "session.jsonl")
	writeFile(t, path, strings.Join([]string{
		`{"timestamp":"2026-04-10T21:03:53Z","type":"session_meta","payload":{"id":"sid-123","cwd":"/work/repo","cli_version":"0.1.0","originator":"Codex Desktop","source":"vscode"}}`,
		fmt.Sprintf("{\"timestamp\":\"2026-04-10T21:03:54Z\",\"type\":\"response_item\",\"payload\":{\"type\":\"message\",\"role\":\"user\",\"content\":[{\"type\":\"input_image\",\"path\":%q}]}}", imgPath),
	}, "\n")+"\n")

	old := redactImageDataFunc
	redactImageDataFunc = func(data []byte) ([]byte, error) {
		return solidPNG(color.RGBA{G: 255, A: 255}), nil
	}
	defer func() { redactImageDataFunc = old }()

	resetFlagsForTest()
	topts.Format = "markdown"

	var out bytes.Buffer
	if err := runFormat(&out, []string{path}); err != nil {
		t.Fatalf("run: %v", err)
	}
	if !strings.Contains(out.String(), base64.StdEncoding.EncodeToString(solidPNG(color.RGBA{G: 255, A: 255}))) {
		t.Fatalf("markdown output missing redacted image payload:\n%s", out.String())
	}
}

func TestRunMarkdownToolResultRendersInlineImage(t *testing.T) {
	tmp := t.TempDir()
	path := filepath.Join(tmp, "session.jsonl")
	writeFile(t, path, strings.Join([]string{
		`{"timestamp":"2026-04-10T21:03:53Z","type":"session_meta","payload":{"id":"sid-123","cwd":"/work/repo","cli_version":"0.1.0","originator":"Codex Desktop","source":"vscode"}}`,
		`{"timestamp":"2026-04-10T21:03:54Z","type":"response_item","payload":{"type":"function_call_output","call_id":"call-1","output":"[{\"type\":\"input_text\",\"text\":\"saved screenshot\"},{\"type\":\"image\",\"image_url\":\"data:image/png;base64,AAAA\"}]"}}`,
	}, "\n")+"\n")

	resetFlagsForTest()
	topts.Format = "markdown"

	var out bytes.Buffer
	if err := runFormat(&out, []string{path}); err != nil {
		t.Fatalf("run: %v", err)
	}
	got := out.String()
	if !strings.Contains(got, "saved screenshot") {
		t.Fatalf("markdown output missing tool result text:\n%s", got)
	}
	if !strings.Contains(got, "![tool-result-image-2](data:image/png;base64,AAAA)") {
		t.Fatalf("markdown output missing tool result image:\n%s", got)
	}
}

func TestRunMarkdownToolResultImageUsesRedactor(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session.jsonl")
	orig := solidPNG(color.RGBA{R: 255, A: 255})
	orig64 := base64.StdEncoding.EncodeToString(orig)
	want := solidPNG(color.RGBA{B: 255, A: 255})
	want64 := base64.StdEncoding.EncodeToString(want)
	writeFile(t, path, strings.Join([]string{
		`{"timestamp":"2026-04-10T21:03:53Z","type":"session_meta","payload":{"id":"sid-123","cwd":"/work/repo","cli_version":"0.1.0","originator":"Codex Desktop","source":"vscode"}}`,
		fmt.Sprintf("{\"timestamp\":\"2026-04-10T21:03:54Z\",\"type\":\"response_item\",\"payload\":{\"type\":\"function_call_output\",\"call_id\":\"call-1\",\"output\":\"[{\\\"type\\\":\\\"image\\\",\\\"image_url\\\":\\\"data:image/png;base64,%s\\\"}]\"}}", orig64),
	}, "\n")+"\n")

	old := redactImageDataFunc
	redactImageDataFunc = func(data []byte) ([]byte, error) { return want, nil }
	defer func() { redactImageDataFunc = old }()

	resetFlagsForTest()
	topts.Format = "markdown"

	var out bytes.Buffer
	if err := runFormat(&out, []string{path}); err != nil {
		t.Fatalf("run: %v", err)
	}
	got := out.String()
	if strings.Contains(got, orig64) {
		t.Fatalf("tool result image was not redacted:\n%s", got)
	}
	if !strings.Contains(got, want64) {
		t.Fatalf("tool result image missing redacted payload:\n%s", got)
	}
}

func TestRunMarkdownIncludesSubagentEntries(t *testing.T) {
	tmp := t.TempDir()
	path := filepath.Join(tmp, "session.jsonl")
	writeFile(t, path, strings.Join([]string{
		`{"timestamp":"2026-04-10T21:03:53Z","type":"session_meta","payload":{"id":"sid-123","cwd":"/work/repo","cli_version":"0.1.0","originator":"Codex Desktop","source":"vscode"}}`,
		`{"timestamp":"2026-04-10T21:03:54Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"review the changes"}]}}`,
	}, "\n")+"\n")

	subDir := filepath.Join(tmp, "session", "subagents")
	if err := os.MkdirAll(subDir, 0o755); err != nil {
		t.Fatalf("MkdirAll: %v", err)
	}
	writeFile(t, filepath.Join(subDir, "agent-reviewer.jsonl"), strings.Join([]string{
		`{"timestamp":"2026-04-10T21:03:55Z","type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"I found the regression in the retry path."}]}}`,
	}, "\n")+"\n")

	resetFlagsForTest()
	topts.Format = "markdown"

	var out bytes.Buffer
	if err := runFormat(&out, []string{path}); err != nil {
		t.Fatalf("run: %v", err)
	}

	got := out.String()
	for _, want := range []string{
		"## Assistant (subagent reviewer)",
		"I found the regression in the retry path.",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("markdown output missing %q\n%s", want, got)
		}
	}
}

func TestRunMarkdownRedactsMessageSecrets(t *testing.T) {
	tmp := t.TempDir()
	path := filepath.Join(tmp, "session.jsonl")
	writeFile(t, path, strings.Join([]string{
		`{"timestamp":"2026-04-10T21:03:53Z","type":"session_meta","payload":{"id":"sid-123","cwd":"/work/repo"}}`,
		`{"timestamp":"2026-04-10T21:03:54Z","type":"response_item","payload":{"type":"message","role":"assistant","content":[{"type":"output_text","text":"use pk_test_12345 and sk_test_67890"}]}}`,
	}, "\n")+"\n")

	resetFlagsForTest()
	topts.Format = "markdown"

	var out bytes.Buffer
	if err := runFormat(&out, []string{path}); err != nil {
		t.Fatalf("run: %v", err)
	}
	got := out.String()
	if strings.Contains(got, "pk_test_12345") || strings.Contains(got, "sk_test_67890") {
		t.Fatalf("markdown output leaked secret:\n%s", got)
	}
	for _, want := range []string{"pk_test_XXXXX...", "sk_test_XXXXX..."} {
		if !strings.Contains(got, want) {
			t.Fatalf("markdown output missing redaction %q:\n%s", want, got)
		}
	}
}

func TestToolCommandRedactsSecrets(t *testing.T) {
	block := cc.ContentBlock{
		Name:  "Bash",
		Input: jsonRaw(`{"cmd":"echo sk_test_67890 pk_test_12345"}`),
	}
	if got := newTestFormatter(t).toolCommand(block); got != "echo sk_test_XXXXX... pk_test_XXXXX..." {
		t.Fatalf("toolCommand redaction = %q", got)
	}
}

func TestToolResultTextRedactsSecrets(t *testing.T) {
	resetFlagsForTest()
	block := cc.ContentBlock{
		Content: "secret: sk_test_67890\npublishable: pk_test_12345",
	}
	got := newTestFormatter(t).toolResultText(block)
	if strings.Contains(got, "sk_test_67890") || strings.Contains(got, "pk_test_12345") {
		t.Fatalf("tool result leaked secret: %q", got)
	}
	for _, want := range []string{"sk_test_XXXXX...", "pk_test_XXXXX..."} {
		if !strings.Contains(got, want) {
			t.Fatalf("tool result missing redaction %q: %q", want, got)
		}
	}
}

func TestRunTextSkipsMetaByDefault(t *testing.T) {
	tmp := t.TempDir()
	path := filepath.Join(tmp, "session.jsonl")
	writeFile(t, path, strings.Join([]string{
		`{"timestamp":"2026-04-10T21:03:53Z","type":"session_meta","payload":{"id":"sid-123","cwd":"/work/repo","cli_version":"0.1.0","originator":"Codex Desktop","source":"vscode"}}`,
		`{"timestamp":"2026-04-10T21:03:54Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"# AGENTS.md instructions for /work/repo"}]}}`,
		`{"timestamp":"2026-04-10T21:03:55Z","type":"response_item","payload":{"type":"message","role":"user","content":[{"type":"input_text","text":"real request"}]}}`,
	}, "\n")+"\n")

	resetFlagsForTest()

	var out bytes.Buffer
	if err := runFormat(&out, []string{path}); err != nil {
		t.Fatalf("run: %v", err)
	}

	got := out.String()
	if strings.Contains(got, "AGENTS.md") {
		t.Fatalf("text output unexpectedly included meta preamble:\n%s", got)
	}
	if !strings.Contains(got, "real request") {
		t.Fatalf("text output missing user text:\n%s", got)
	}
}

func TestRunMarkdownPublishCleanupSummarizesTools(t *testing.T) {
	tmp := t.TempDir()
	path := filepath.Join(tmp, "session.jsonl")
	writeFile(t, path, strings.Join([]string{
		`{"timestamp":"2026-04-10T21:03:53Z","type":"session_meta","payload":{"id":"sid-123","cwd":"/work/repo","cli_version":"0.1.0","originator":"Codex Desktop","source":"vscode"}}`,
		`{"timestamp":"2026-04-10T21:03:54Z","type":"response_item","payload":{"type":"message","role":"assistant","phase":"commentary","content":[{"type":"output_text","text":"checking"}]}}`,
		`{"timestamp":"2026-04-10T21:03:56Z","type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"call-1","arguments":"{\"cmd\":\"rg --files .\"}"}}`,
		`{"timestamp":"2026-04-10T21:03:57Z","type":"response_item","payload":{"type":"function_call_output","call_id":"call-1","output":"{\"output\":\"line1\\nline2\\nline3\\nline4\",\"metadata\":{\"exit_code\":0}}"}}`,
	}, "\n")+"\n")

	resetFlagsForTest()
	topts.Format = "markdown"
	topts.Cleanup = "publish"

	var out bytes.Buffer
	if err := runFormat(&out, []string{path}); err != nil {
		t.Fatalf("run: %v", err)
	}

	got := out.String()
	if !strings.Contains(got, "- Tool `Bash`: `rg --files .`") {
		t.Fatalf("missing summarized tool line:\n%s", got)
	}
	if strings.Contains(got, "### Tool: `Bash`") {
		t.Fatalf("unexpected full tool block in publish cleanup:\n%s", got)
	}
	if strings.Contains(got, "```text") {
		t.Fatalf("unexpected full tool result block in publish cleanup:\n%s", got)
	}
}

func TestRunOmitCommentaryAndToolResults(t *testing.T) {
	tmp := t.TempDir()
	path := filepath.Join(tmp, "session.jsonl")
	writeFile(t, path, strings.Join([]string{
		`{"timestamp":"2026-04-10T21:03:53Z","type":"session_meta","payload":{"id":"sid-123","cwd":"/work/repo","cli_version":"0.1.0","originator":"Codex Desktop","source":"vscode"}}`,
		`{"timestamp":"2026-04-10T21:03:54Z","type":"response_item","payload":{"type":"message","role":"assistant","phase":"commentary","content":[{"type":"output_text","text":"checking"}]}}`,
		`{"timestamp":"2026-04-10T21:03:56Z","type":"response_item","payload":{"type":"function_call","name":"exec_command","call_id":"call-1","arguments":"{\"cmd\":\"go test ./...\"}"}}`,
		`{"timestamp":"2026-04-10T21:03:57Z","type":"response_item","payload":{"type":"function_call_output","call_id":"call-1","output":"{\"output\":\"ok\",\"metadata\":{\"exit_code\":0}}"}}`,
	}, "\n")+"\n")

	resetFlagsForTest()
	topts.Commentary = false
	topts.ToolResults = "omit"

	var out bytes.Buffer
	if err := runFormat(&out, []string{path}); err != nil {
		t.Fatalf("run: %v", err)
	}

	got := out.String()
	if strings.Contains(got, "checking") {
		t.Fatalf("unexpected commentary in output:\n%s", got)
	}
	if strings.Contains(got, "[tool result]") {
		t.Fatalf("unexpected tool result in output:\n%s", got)
	}
}

func TestToolCommandAcceptsCmdField(t *testing.T) {
	block := cc.ContentBlock{
		Name:  "Bash",
		Input: jsonRaw(`{"cmd":"rg --files ."}`),
	}
	if got := newTestFormatter(t).toolCommand(block); got != "rg --files ." {
		t.Fatalf("newTestFormatter(t).toolCommand(cmd) = %q, want %q", got, "rg --files .")
	}
}

func TestSummarizeToolResultPatchedFiles(t *testing.T) {
	body := "Success. Updated the following files:\nM /tmp/a.go\nA /tmp/b.go\n"
	if got := newTestFormatter(t).summarizeToolResult(body); got != "Updated files: /tmp/a.go, /tmp/b.go" {
		t.Fatalf("summarizeToolResult = %q", got)
	}
}

func TestNoiseEntryIsDropped(t *testing.T) {
	resetFlagsForTest()
	var out bytes.Buffer
	err := runEntries(&out, "stdin", []cc.Entry{
		{Type: "reasoning", Content: "encrypted"},
		{Type: "event_msg", Content: "token_count"},
		{Type: "user", Message: &cc.Message{Role: "user", Content: jsonRaw(`[{"type":"text","text":"hello"}]`)}},
	})
	if err != nil {
		t.Fatalf("runEntries: %v", err)
	}
	got := out.String()
	if strings.Contains(got, "encrypted") || strings.Contains(got, "token_count") {
		t.Fatalf("noise leaked into output:\n%s", got)
	}
	if !strings.Contains(got, "hello") {
		t.Fatalf("user message missing:\n%s", got)
	}
}

func runEntries(w *bytes.Buffer, source string, entries []cc.Entry) error {
	f, err := New(topts)
	if err != nil {
		return err
	}
	switch topts.Format {
	case "text":
		return f.writeText(w, source, entries)
	case "markdown", "md":
		return f.writeMarkdown(w, source, entries)
	default:
		return fmt.Errorf("unsupported test format %q", topts.Format)
	}
}

// topts is the option set each test configures before calling runFormat.
var topts Options

func resetFlagsForTest() {
	topts = Default()
	topts.Format = "text"
	topts.RedactImages = true
}

// newTestFormatter returns a Formatter for the current test options.
func newTestFormatter(t *testing.T) *Formatter {
	t.Helper()
	f, err := New(topts)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// runFormat formats args with the current test options.
func runFormat(w io.Writer, args []string) error {
	f, err := New(topts)
	if err != nil {
		return err
	}
	return f.Format(w, args)
}

func TestRunSkipsBodylessEntries(t *testing.T) {
	tmp := t.TempDir()
	path := filepath.Join(tmp, "session.jsonl")
	writeFile(t, path, strings.Join([]string{
		`{"type":"mode","timestamp":"2026-04-10T21:03:52Z","sessionId":"sid-1"}`,
		`{"type":"bridge-session","timestamp":"2026-04-10T21:03:52Z","sessionId":"sid-1"}`,
		`{"type":"user","timestamp":"2026-04-10T21:03:53Z","sessionId":"sid-1","cwd":"/work/repo","message":{"role":"user","content":"hello"}}`,
	}, "\n")+"\n")

	// Bookkeeping entries with no body render as bare labels; the default
	// output drops them.
	resetFlagsForTest()
	var out bytes.Buffer
	if err := runFormat(&out, []string{path}); err != nil {
		t.Fatalf("run: %v", err)
	}
	got := out.String()
	if strings.Contains(got, "[mode]") || strings.Contains(got, "[bridge-session]") {
		t.Errorf("text output includes body-less entries:\n%s", got)
	}
	if !strings.Contains(got, "hello") {
		t.Errorf("text output missing user message:\n%s", got)
	}

	// -meta keeps the raw record stream, labels and all.
	resetFlagsForTest()
	topts.Meta = true
	out.Reset()
	if err := runFormat(&out, []string{path}); err != nil {
		t.Fatalf("run -meta: %v", err)
	}
	if got := out.String(); !strings.Contains(got, "[mode]") {
		t.Errorf("-meta output missing [mode] entry:\n%s", got)
	}

	// Markdown drops them too.
	resetFlagsForTest()
	topts.Format = "markdown"
	out.Reset()
	if err := runFormat(&out, []string{path}); err != nil {
		t.Fatalf("run markdown: %v", err)
	}
	if got := out.String(); strings.Contains(got, "## Mode") {
		t.Errorf("markdown output includes body-less entries:\n%s", got)
	}
}

func TestRunResolvesSessionID(t *testing.T) {
	root := t.TempDir()
	t.Setenv("CLAUDE_HOME", root)
	t.Setenv("GEMINI_HOME", filepath.Join(root, "gemini-empty"))
	t.Setenv("CODEX_HOME", filepath.Join(root, "codex-empty"))
	t.Setenv("OPENCODE_HOME", filepath.Join(root, "opencode-empty"))
	t.Setenv("PI_CODING_AGENT_DIR", filepath.Join(root, "pi-empty"))
	t.Setenv("ANTIGRAVITY_HOME", filepath.Join(root, "antigravity-empty"))

	dir := filepath.Join(root, "projects", "-work-repo")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "c82a34fb-042b-48f2-8b00-023df3309812.jsonl"),
		`{"type":"user","timestamp":"2026-04-10T21:03:53Z","sessionId":"c82a34fb-042b-48f2-8b00-023df3309812","cwd":"/work/repo","message":{"role":"user","content":"hello from a resolved session"}}`+"\n")

	resetFlagsForTest()

	var out bytes.Buffer
	if err := runFormat(&out, []string{"c82a34fb"}); err != nil {
		t.Fatalf("run: %v", err)
	}
	if got := out.String(); !strings.Contains(got, "hello from a resolved session") {
		t.Fatalf("output missing resolved session body:\n%s", got)
	}

	if err := runFormat(io.Discard, []string{"deadbeef"}); err == nil || !strings.Contains(err.Error(), "no session matches") {
		t.Fatalf("runFormat(unknown ID) err = %v; want no-match error", err)
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func jsonRaw(s string) []byte {
	return []byte(s)
}

func writePNGFile(t *testing.T, path string, c color.RGBA) {
	t.Helper()
	if err := os.WriteFile(path, solidPNG(c), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func solidPNG(c color.RGBA) []byte {
	img := image.NewRGBA(image.Rect(0, 0, 1, 1))
	img.SetRGBA(0, 0, c)
	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	return buf.Bytes()
}

func TestRunMarkdownCodeMode(t *testing.T) {
	resetFlagsForTest()
	topts.Format = "markdown"

	var out bytes.Buffer
	if err := runFormat(&out, []string{"../../testdata/repl-session.jsonl"}); err != nil {
		t.Fatalf("run: %v", err)
	}

	got := out.String()
	for _, want := range []string{
		"### Tool: `REPL`",
		"```js",
		"const sid='fa5c9eff-f4e5-428a-846b-617691308cf7';",
		"### Tool: `Bash`",
		"echo nested-bash",
		"nested-bash\n```",
		"hello\nthere",
	} {
		if !strings.Contains(got, want) {
			t.Fatalf("markdown output missing %q\n%s", want, got)
		}
	}
}

func TestRunScriptErrorUnlinked(t *testing.T) {
	data, err := os.ReadFile("../../testdata/repl-error-session.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	var lines []string
	for l := range strings.SplitSeq(strings.TrimSpace(string(data)), "\n") {
		if !strings.Contains(l, `"content":"(dispatched #100)"`) {
			lines = append(lines, l)
		}
	}
	path := filepath.Join(t.TempDir(), "session.jsonl")
	writeFile(t, path, strings.Join(lines, "\n")+"\n")
	for _, tt := range []struct {
		format string
		want   string
	}{
		{"text", "[assistant]\nREPL script error\n"},
		{"markdown", "### REPL script error\n\n## Tool Result"},
	} {
		t.Run(tt.format, func(t *testing.T) {
			resetFlagsForTest()
			topts.Format = tt.format

			var out bytes.Buffer
			if err := runFormat(&out, []string{path}); err != nil {
				t.Fatalf("run: %v", err)
			}
			if got := out.String(); !strings.Contains(got, tt.want) {
				t.Errorf("output missing %q\n%s", tt.want, got)
			}
		})
	}
}

func TestRunScriptError(t *testing.T) {
	for _, tt := range []struct {
		format string
		want   string
	}{
		{"text", "(dispatched #100)\nScript error: ShellError: [still running]"},
		{"markdown", "(dispatched #100)\nScript error: ShellError: [still running]"},
		{"transcript", "(dispatched #100)\n     Script error: ShellError: [still running]"},
	} {
		t.Run(tt.format, func(t *testing.T) {
			resetFlagsForTest()
			topts.Format = tt.format
			topts.Width = 200

			var out bytes.Buffer
			if err := runFormat(&out, []string{"../../testdata/repl-error-session.jsonl"}); err != nil {
				t.Fatalf("run: %v", err)
			}
			got := out.String()
			if !strings.Contains(got, tt.want) {
				t.Errorf("output missing %q\n%s", tt.want, got)
			}
			if strings.Count(got, "ShellError: [still running]") != 2 {
				t.Errorf("want the error once under its call and once in the Poll event\n%s", got)
			}
		})
	}
}
