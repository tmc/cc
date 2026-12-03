package main

import (
	"bytes"

	"io"
	"os"
	"path/filepath"
	"testing"
)

const session = `{"type":"user","sessionId":"fixture","uuid":"u1","timestamp":"2026-01-01T00:00:01Z","message":{"role":"user","content":"synthetic prompt"}}
{"type":"assistant","sessionId":"fixture","uuid":"a1","parentUuid":"u1","timestamp":"2026-01-01T00:00:02Z","message":{"role":"assistant","id":"m1","model":"claude-test","content":[{"type":"text","text":"synthetic response"}],"stop_reason":"end_turn","usage":{"input_tokens":2,"output_tokens":3}}}
`

func TestOutput(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	if err := os.WriteFile(path, []byte(session), 0600); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"none", "inline", "linked"} {
		t.Run(mode, func(t *testing.T) {
			out := filepath.Join(dir, mode)
			args := []string{"-o", out}
			if mode != "none" { // Exercise the default.
				args = append(args, "-content", mode)
			}
			if err := run(append(args, path), io.Discard); err != nil {
				t.Fatal(err)
			}
			spans := readPrivateFile(t, filepath.Join(out, "spans.ndjson"))
			if got := bytes.Contains(spans, []byte("synthetic prompt")); got != (mode == "inline") {
				t.Errorf("prompt in spans: %v", got)
			}
			sidecar := filepath.Join(out, "items.ndjson")
			if mode == "linked" {
				if got := readPrivateFile(t, sidecar); !bytes.Contains(got, []byte("synthetic prompt")) {
					t.Error("missing prompt in items")
				}
			} else if _, err := os.Lstat(sidecar); !os.IsNotExist(err) {
				t.Errorf("unexpected items.ndjson: %v", err)
			}
		})
	}
}

func readPrivateFile(t *testing.T, path string) []byte {
	t.Helper()
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm()&0077 != 0 {
		t.Errorf("%s mode = %v", path, fi.Mode())
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestOutputCollision(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	if err := os.WriteFile(path, []byte(session), 0600); err != nil {
		t.Fatal(err)
	}
	for _, dst := range []string{dir, path} {
		if err := run([]string{"-o", dst, path}, io.Discard); err == nil {
			t.Errorf("overwrote %s", dst)
		}
	}
	if got := string(readPrivateFile(t, path)); got != session {
		t.Fatal("collision changed input")
	}
}

func TestExportFailure(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "missing-session-id.jsonl")
	if err := os.WriteFile(path, []byte(`{"type":"user","message":{"role":"user","content":"fixture"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	err := run([]string{"-o", filepath.Join(dir, "out"), "-content", "linked", path}, io.Discard)
	if err == nil {
		t.Fatal("export succeeded without a session ID")
	}
	files, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 || files[0].Name() != filepath.Base(path) {
		t.Errorf("partial export left files: %v", files)
	}
}
