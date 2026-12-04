package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"rsc.io/script"
	"rsc.io/script/scripttest"
)

func buildCapture(t testing.TB) string {
	t.Helper()
	bin := filepath.Join(t.TempDir(), "cccapture")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	cmd := exec.Command("go", "build", "-o", bin, ".")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build cccapture: %v\n%s", err, out)
	}
	return bin
}

type hookFixture struct {
	bin, home, cwd, dir string
	env                 []string
}

func newHookFixture(t testing.TB, bin string) hookFixture {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cwd := filepath.Join(home, "project", "work")
	if err := os.MkdirAll(cwd, 0700); err != nil {
		t.Fatal(err)
	}
	writeHookFile(t, filepath.Join(home, ".claude", "config"), "[capture]\nenabled = true\n")
	config := filepath.Join(home, "config")
	if runtime.GOOS == "darwin" {
		config = filepath.Join(home, "Library", "Application Support")
	}
	return hookFixture{
		bin: bin, home: home, cwd: cwd, dir: filepath.Join(config, "cc", "capture"),
		env: []string{"HOME=" + home, "USERPROFILE=" + home, "APPDATA=" + config,
			"XDG_CONFIG_HOME=" + config, "PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1"},
	}
}

func writeHookFile(t testing.TB, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

const hookCanary = "synthetic-private-prompt-7eb23c"

func (f hookFixture) payload(id string) string {
	return fmt.Sprintf(`{"hook_event_name":"Stop","session_id":%q,"cwd":%q,"transcript_path":%q,"last_assistant_message":%q,"tool_input":{"command":%q}}`,
		id, f.cwd, filepath.Join(f.cwd, "session.jsonl"), hookCanary, hookCanary)
}

func (f hookFixture) hook(ctx context.Context, agent string, stdin io.Reader) error {
	cmd := exec.CommandContext(ctx, f.bin, "hook", agent, "Stop")
	cmd.Env = f.env
	cmd.Dir = f.home
	cmd.Stdin = stdin
	out, err := cmd.CombinedOutput()
	if err != nil || len(out) != 0 {
		return fmt.Errorf("hook %s Stop: err=%v, output=%q", agent, err, out)
	}
	return nil
}

// records checks every file, including any interrupted or incomplete publication.
func (f hookFixture) records(t testing.TB, agent string) map[string]bool {
	t.Helper()
	dir := filepath.Join(f.dir, "spool")
	files, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	ids := make(map[string]bool)
	for _, file := range files {
		data, err := os.ReadFile(filepath.Join(dir, file.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Count(data, []byte("\n")) != 1 || !bytes.HasSuffix(data, []byte("\n")) {
			t.Fatalf("%s: want one complete line, got %q", file.Name(), data)
		}
		var record map[string]string
		if err := json.Unmarshal(data, &record); err != nil {
			t.Fatal(err)
		}
		id := record["session_id"]
		if len(record) != 6 || record["agent"] != agent || record["event"] != "Stop" ||
			record["cwd"] != f.cwd || record["transcript_path"] != filepath.Join(f.cwd, "session.jsonl") ||
			id == "" || bytes.Contains(data, []byte(hookCanary)) {
			t.Fatalf("unexpected spool record: %s", data)
		}
		if _, err := time.Parse(time.RFC3339Nano, record["timestamp"]); err != nil {
			t.Fatal(err)
		}
		if ids[id] {
			t.Fatalf("duplicate session %q", id)
		}
		ids[id] = true
	}
	return ids
}

func (f hookFixture) checkLog(t *testing.T) {
	t.Helper()
	log, err := os.ReadFile(filepath.Join(f.dir, "hook.log"))
	if err != nil || len(bytes.TrimSpace(log)) == 0 || bytes.Contains(log, []byte(hookCanary)) {
		t.Fatalf("want a diagnostic without payload text, got %q, %v", log, err)
	}
}

func TestHook(t *testing.T) {
	bin := buildCapture(t)
	for _, agent := range []string{"claude-code", "codex"} {
		t.Run(agent, func(t *testing.T) {
			f := newHookFixture(t, bin)
			if err := f.hook(t.Context(), agent, strings.NewReader(f.payload("accepted"))); err != nil {
				t.Fatal(err)
			}
			if ids := f.records(t, agent); len(ids) != 1 || !ids["accepted"] {
				t.Fatalf("recorded sessions = %v", ids)
			}
		})
	}

	for _, tc := range []struct {
		name  string
		input func(string) string
	}{
		{"malformed", func(s string) string { return strings.TrimSuffix(s, "}") }},
		{"trailing", func(s string) string { return s + s }},
		{"wrong event", func(s string) string { return strings.Replace(s, `"Stop"`, `"SessionEnd"`, 1) }},
		{"null transcript", func(s string) string {
			return strings.Replace(s, `"transcript_path":`, `"transcript_path":null,"ignored":`, 1)
		}},
		{"oversize", func(s string) string { return s + strings.Repeat(" ", 1<<20) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newHookFixture(t, bin)
			stdin := strings.NewReader(tc.input(f.payload("invalid")))
			if err := f.hook(t.Context(), "claude-code", stdin); err != nil {
				t.Fatal(err)
			}
			f.checkLog(t)
			if ids := f.records(t, "claude-code"); len(ids) != 0 {
				t.Fatalf("recorded sessions = %v", ids)
			}
		})
	}

	t.Run("empty", func(t *testing.T) {
		f := newHookFixture(t, bin)
		env := append(f.env, "CAPTURE="+bin, "CAPTURE_DIR="+f.dir)
		scripttest.Test(t, t.Context(), script.NewEngine(), env, "testdata/hook-empty.txtar")
	})

	t.Run("blocked-stdin", func(t *testing.T) {
		f := newHookFixture(t, bin)
		r, w, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		defer r.Close()
		defer w.Close() // Keep the pipe open while the child waits for input.
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		if err := f.hook(ctx, "codex", r); err != nil {
			t.Fatal(err)
		}
		f.checkLog(t)
		if ids := f.records(t, "codex"); len(ids) != 0 {
			t.Fatalf("recorded sessions = %v", ids)
		}
	})

	t.Run("blocked-log", func(t *testing.T) {
		if runtime.GOOS == "windows" || runtime.GOOS == "plan9" {
			t.Skip("no named pipes")
		}
		f := newHookFixture(t, bin)
		if err := os.MkdirAll(f.dir, 0700); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("mkfifo", filepath.Join(f.dir, "hook.log")).CombinedOutput(); err != nil {
			t.Fatalf("mkfifo: %s: %v", out, err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
		defer cancel()
		if err := f.hook(ctx, "codex", nil); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("invalid-policy", func(t *testing.T) {
		f := newHookFixture(t, bin)
		writeHookFile(t, filepath.Join(f.home, ".claude", "config"), "[capture]\nenabled = misspelled\n")
		writeHookFile(t, filepath.Join(f.dir, "state.json"), `{"sessions":{"invalid":true}}`)
		if err := f.hook(t.Context(), "codex", strings.NewReader(f.payload("invalid"))); err != nil {
			t.Fatal(err)
		}
		f.checkLog(t)
		if ids := f.records(t, "codex"); len(ids) != 0 {
			t.Fatalf("recorded sessions = %v", ids)
		}
	})

	t.Run("project-off", func(t *testing.T) {
		f := newHookFixture(t, bin)
		project := filepath.Dir(f.cwd)
		cmd := exec.Command("git", "init", "-q", project)
		cmd.Env = f.env
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git init: %s: %v", out, err)
		}
		writeHookFile(t, filepath.Join(project, ".claude", "config"), "[capture]\nenabled = false\n")
		if err := f.hook(t.Context(), "codex", strings.NewReader(f.payload("private"))); err != nil {
			t.Fatal(err)
		}
		if ids := f.records(t, "codex"); len(ids) != 0 {
			t.Fatalf("recorded sessions = %v", ids)
		}
	})

	t.Run("spool-error", func(t *testing.T) {
		f := newHookFixture(t, bin)
		writeHookFile(t, filepath.Join(f.dir, "spool"), "regular file")
		if err := f.hook(t.Context(), "codex", strings.NewReader(f.payload("denied"))); err != nil {
			t.Fatal(err)
		}
		f.checkLog(t)
	})

	t.Run("session-off", func(t *testing.T) {
		f := newHookFixture(t, bin)
		writeHookFile(t, filepath.Join(f.dir, "state.json"), `{"sessions":{"private":false}}`)
		if err := f.hook(t.Context(), "codex", strings.NewReader(f.payload("private"))); err != nil {
			t.Fatal(err)
		}
		if ids := f.records(t, "codex"); len(ids) != 0 {
			t.Fatalf("recorded sessions = %v", ids)
		}
	})

	t.Run("concurrent", func(t *testing.T) {
		f := newHookFixture(t, bin)
		const n = 100
		start := make(chan struct{})
		done := make(chan error, n)
		for i := range n {
			go func() {
				<-start
				id := fmt.Sprintf("session-%03d", i)
				done <- f.hook(t.Context(), "codex", strings.NewReader(f.payload(id)))
			}()
		}
		close(start)
		for range n {
			if err := <-done; err != nil {
				t.Error(err)
			}
		}
		ids := f.records(t, "codex")
		for i := range n {
			id := fmt.Sprintf("session-%03d", i)
			if !ids[id] {
				t.Errorf("missing session %s", id)
			}
		}
		if len(ids) != n {
			t.Fatalf("got %d sessions, want %d", len(ids), n)
		}
	})
}

func BenchmarkHook(b *testing.B) {
	f := newHookFixture(b, buildCapture(b))
	for i := 0; b.Loop(); i++ {
		if err := f.hook(b.Context(), "claude-code", strings.NewReader(f.payload(fmt.Sprint(i)))); err != nil {
			b.Fatal(err)
		}
	}
	if ids := f.records(b, "claude-code"); len(ids) != b.N {
		b.Fatalf("got %d sessions, want %d", len(ids), b.N)
	}
}

// BenchmarkHookHandler measures the same accepted-event path without the
// process launch included in BenchmarkHook.
func BenchmarkHookHandler(b *testing.B) {
	f := newHookFixture(b, "")
	for _, entry := range f.env {
		key, value, _ := strings.Cut(entry, "=")
		b.Setenv(key, value)
	}
	b.Setenv("CLAUDE_HOME", filepath.Join(f.home, ".claude"))
	args := []string{"claude-code", "Stop"}
	for i := 0; b.Loop(); i++ {
		if err := appendHook(args, strings.NewReader(f.payload(fmt.Sprint(i)))); err != "" {
			b.Fatal(err)
		}
	}
	if ids := f.records(b, "claude-code"); len(ids) != b.N {
		b.Fatalf("got %d sessions, want %d", len(ids), b.N)
	}
}
