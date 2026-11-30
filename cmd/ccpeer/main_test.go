package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/tmc/cc/ccpeer"
)

// sandboxEnv points every location Claude Code would use at fresh
// temporary directories, so a mistake cannot reach a live session.
func sandboxEnv(t *testing.T) (home string) {
	t.Helper()
	home = t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", home)
	t.Setenv("CLAUDE_CODE_TMPDIR", filepath.Join(home, "tmp"))
	t.Setenv("XDG_RUNTIME_DIR", "")
	t.Setenv("CC_SESSIONS_DIR", "")
	return home
}

func shortDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("", "ccp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(d) })
	return d
}

func TestSendRefuses(t *testing.T) {
	home := sandboxEnv(t)
	live := filepath.Join(home, "sessions")
	os.MkdirAll(live, 0o700)
	realHome, _ := os.UserHomeDir()
	tests := []struct {
		name string
		args []string
		want string
	}{
		{"no dir", []string{"-to", "1", "hi"}, "required"},
		{"live registry", []string{"-dir", live, "-socket-dir", shortDir(t), "-to", "1", "hi"}, "live session registry"},
		{"home registry", []string{"-dir", filepath.Join(realHome, ".claude", "sessions"), "-socket-dir", shortDir(t), "-to", "1", "hi"}, "live session registry"},
		{"claude socket dir", []string{"-dir", t.TempDir(), "-socket-dir", filepath.Join(home, "tmp", "cc-socks"), "-to", "1", "hi"}, "where live sessions bind sockets"},
		{"parent of claude socket dir", []string{"-dir", t.TempDir(), "-socket-dir", filepath.Join(home, "tmp"), "-to", "1", "hi"}, "where live sessions bind sockets"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := run(t.Context(), append([]string{"send"}, tt.args...), strings.NewReader(""), io.Discard)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("send error = %v, want %q", err, tt.want)
			}
		})
	}
}

// TestSendRefusesLiveSessionSocketDir checks that a socket directory is
// refused because a live registry record binds a socket there, even when
// no environment variable names that directory.
func TestSendRefusesLiveSessionSocketDir(t *testing.T) {
	home := sandboxEnv(t)
	sockDir := shortDir(t)
	liveSock := filepath.Join(sockDir, "77.sock")
	live := filepath.Join(home, "sessions")
	os.MkdirAll(live, 0o700)
	os.WriteFile(filepath.Join(live, "77.json"), []byte(`{"pid":77,"messagingSocketPath":"`+liveSock+`","unknownToStrictDecoder":1}`), 0o644)

	dir := t.TempDir()
	ccpeer.WriteRecord(dir, &ccpeer.Record{PID: 77, SessionID: "s", CWD: "/", MessagingSocketPath: liveSock, Name: "victim"})
	err := run(t.Context(), []string{"send", "-dir", dir, "-socket-dir", sockDir, "-to", "victim", "hi"}, nil, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "where live sessions bind sockets") {
		t.Errorf("send error = %v", err)
	}

	os.WriteFile(filepath.Join(live, "78.json"), []byte(`{torn`), 0o644)
	err = run(t.Context(), []string{"send", "-dir", dir, "-socket-dir", shortDir(t), "-to", "victim", "hi"}, nil, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "unreadable") {
		t.Errorf("send with unreadable live record: error = %v", err)
	}
}

func TestSendRefusesSocketOutsideSocketDir(t *testing.T) {
	sandboxEnv(t)
	dir := t.TempDir()
	elsewhere := filepath.Join(shortDir(t), "9.sock")
	rec := &ccpeer.Record{PID: 9, SessionID: "s", CWD: "/", MessagingSocketPath: elsewhere, Name: "victim"}
	if err := ccpeer.WriteRecord(dir, rec); err != nil {
		t.Fatal(err)
	}
	err := run(t.Context(), []string{"send", "-dir", dir, "-socket-dir", shortDir(t), "-to", "victim", "hi"}, nil, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "outside -socket-dir") {
		t.Errorf("send error = %v", err)
	}
}

// syncBuffer hands each write to a reader through a channel.
type syncBuffer struct {
	ch chan []byte
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.ch <- bytes.Clone(p)
	return len(p), nil
}

func TestWatchSend(t *testing.T) {
	sandboxEnv(t)
	dir := t.TempDir()
	sockDir := shortDir(t)
	out := &syncBuffer{ch: make(chan []byte, 4)}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		done <- run(ctx, []string{"watch", "-dir", dir, "-socket-dir", sockDir, "-name", "inbox", "-n", "1"}, nil, out)
	}()
	recPath := filepath.Join(dir, fmt.Sprintf("%d.json", os.Getpid()))
	for {
		if _, err := os.Stat(recPath); err == nil {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("watch exited early: %v", err)
		case <-ctx.Done():
			t.Fatal("watch never registered")
		case <-time.After(10 * time.Millisecond):
		}
	}

	var sendOut bytes.Buffer
	err := run(ctx, []string{"send", "-dir", dir, "-socket-dir", sockDir, "-to", "inbox", "-name", "tester", "-from", "uds:/tmp/tester.sock"}, strings.NewReader("hello\n"), &sendOut)
	if err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatalf("watch: %v", err)
	}
	var ev map[string]any
	if err := json.Unmarshal(<-out.ch, &ev); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"untrusted_peer_input": true,
		"auth_role":            "peer",
		"kind":                 "user",
		"claimed_from":         "uds:/tmp/tester.sock",
		"claimed_name":         "tester",
		"body":                 "hello",
	}
	for k, v := range want {
		if ev[k] != v {
			t.Errorf("event[%q] = %v, want %v (event %v)", k, ev[k], v, ev)
		}
	}
	if _, ok := ev["claimed_mode"]; ok {
		t.Errorf("send claimed a mode nobody asked for: %v", ev)
	}
	if _, err := os.Stat(recPath); !os.IsNotExist(err) {
		t.Errorf("watch left its record behind: %v", err)
	}
	keys, _ := filepath.Glob(filepath.Join(dir, "*.key"))
	if len(keys) != 0 {
		t.Errorf("watch left key files behind: %v", keys)
	}
}

func TestList(t *testing.T) {
	sandboxEnv(t)
	var out bytes.Buffer
	if err := run(t.Context(), []string{"list", "-dir", filepath.Join("..", "..", "ccpeer", "testdata", "sessions")}, nil, &out); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"4242", "example-lead", "4343", "dead"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("list output missing %q:\n%s", want, out.String())
		}
	}
}
