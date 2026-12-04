package cccapture

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestOpenState(t *testing.T) {
	for _, tt := range []struct {
		name, data string
		ok         bool
	}{
		{"empty object", "{}", true},
		{"rules", `{"sessions":{"s":false},"paths":{"/synthetic/folder":true}}`, true},
		{"truncated", `{"sessions":{`, false},
		{"empty", "", false},
		{"null", "null", false},
		{"trailing value", "{}{}", false},
		{"trailing garbage", "{}!", false},
		{"bad toggle", `{"sessions":{"s":"yes"}}`, false},
		{"relative rule", `{"paths":{"work":false}}`, false},
		{"empty id", `{"sessions":{"":true}}`, false},
		{"unknown format", `{"future-rule":"off"}`, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "state.json")
			if err := os.WriteFile(path, []byte(tt.data), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := OpenState(path)
			if (err == nil) != tt.ok {
				t.Errorf("OpenState error = %v, want success %v", err, tt.ok)
			}
		})
	}
}

func TestStateDanglingLink(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "state.json")
	if err := os.Symlink(filepath.Join(root, "missing"), path); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenState(path); err == nil {
		t.Fatal("dangling state link treated as empty")
	}
}

func TestStateUpdates(t *testing.T) {
	path := filepath.Join(t.TempDir(), "capture", "state.json")
	a, err := OpenState(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Dir(path)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("opening missing state created its directory: stat error = %v", err)
	}
	b, err := OpenState(path)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for i := range 12 {
		wg.Go(func() {
			st := a
			if i%2 != 0 {
				st = b
			}
			if err := st.SetSession(fmt.Sprintf("session-%d", i), true); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	got, err := OpenState(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.data.Sessions) != 12 {
		t.Errorf("got %d sessions, want 12", len(got.data.Sessions))
	}
	if mode, err := os.Stat(path); err != nil || mode.Mode().Perm() != 0o600 {
		t.Errorf("state file mode: stat = %v, err = %v", mode, err)
	}
	if err := os.WriteFile(path, []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := a.SetSession("more", true); err == nil {
		t.Fatal("overwrote malformed state")
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != "{" {
		t.Fatalf("state after failed update = %q, %v", data, err)
	}
}

func TestStatePathAliases(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "state.json")
	alias := filepath.Join(root, "alias")
	dir := filepath.Join(root, "dir")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(dir, alias); err != nil {
		t.Fatal(err)
	}
	st, err := OpenState(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetPath(alias, true); err != nil {
		t.Fatal(err)
	}
	physical, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatal(err)
	}
	p := Place{CWD: physical}
	if got := Decide(st, Config{}, p); got != (Decision{true, "path"}) {
		t.Fatalf("alias rule = %+v", got)
	}
	state := fmt.Sprintf(`{"paths":{%q:false,%q:true}}`, alias, physical)
	if err := os.WriteFile(path, []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := OpenState(path)
	if err != nil {
		t.Fatal(err)
	}
	if d := Decide(got, Config{GlobalEnabled: true}, p); d != (Decision{false, "path"}) {
		t.Fatalf("conflicting aliases = %+v", d)
	}
}

func TestDirectorySpellings(t *testing.T) {
	for _, tt := range []struct{ name, dir, alias string }{
		{"case", "Private", "PRIVATE"},
		{"unicode", "privat\u00e9", "private\u0301"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			dir := filepath.Join(root, tt.dir)
			alias := filepath.Join(root, tt.alias)
			if err := os.MkdirAll(filepath.Join(dir, "public", "src"), 0o700); err != nil {
				t.Fatal(err)
			}
			a, err := os.Stat(alias)
			if errors.Is(err, os.ErrNotExist) {
				t.Skip("filesystem distinguishes these spellings")
			}
			b, berr := os.Stat(dir)
			if err != nil || berr != nil || !os.SameFile(a, b) {
				t.Fatalf("stat alias: %v, stat dir: %v, want same file", err, berr)
			}
			p := Place{CWD: filepath.Join(alias, "public", "src")}
			check := func(st *State, cfg Config, want Decision) {
				t.Helper()
				if got := Decide(st, cfg, p); got != want {
					t.Fatalf("Decide = %+v, want %+v", got, want)
				}
			}
			cfg := Config{GlobalEnabled: true, Exclude: []string{dir}}
			check(nil, cfg, Decision{false, "exclude"})
			path := filepath.Join(root, "state.json")
			st, err := OpenState(path)
			if err != nil {
				t.Fatal(err)
			}
			cfg.Exclude = nil
			if err := st.SetPath(dir, false); err != nil {
				t.Fatal(err)
			}
			check(st, cfg, Decision{false, "path"})
			if err := st.SetPath(filepath.Join(dir, "public"), true); err != nil {
				t.Fatal(err)
			}
			check(st, cfg, Decision{true, "path"})

			// Both paths in an externally written file match the same ancestor.
			// A longer UTF-8 spelling must not beat the off rule.
			data := fmt.Sprintf(`{"paths":{%q:false,%q:true}}`, dir, alias)
			if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
				t.Fatal(err)
			}
			st, err = OpenState(path)
			if err != nil {
				t.Fatal(err)
			}
			check(st, cfg, Decision{false, "path"})
			if err := st.SetPath(alias, true); err != nil {
				t.Fatal(err)
			}
			check(st, cfg, Decision{true, "path"})
		})
	}
}

// Stop a real writer between its first bytes and the end of the JSON object.
// Comparing the old bytes catches an in-place truncation as well as a bad rename.
func TestStateInterruptedWrite(t *testing.T) {
	const childPath = "CC_TEST_INTERRUPTED_STATE_PATH"
	if path := os.Getenv(childPath); path != "" {
		err := writeState(path, func(w io.Writer) error {
			if _, err := io.WriteString(w, `{"sessions":{`); err != nil {
				return err
			}
			if _, err := fmt.Fprint(os.Stdout, "partial"); err != nil {
				return err
			}
			_, err := io.Copy(io.Discard, os.Stdin) // parent holds pipe open until kill
			return err
		})
		t.Fatalf("writer returned: %v", err)
	}
	path := filepath.Join(t.TempDir(), "state.json")
	st, err := OpenState(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetSession("keep", false); err != nil {
		t.Fatal(err)
	}
	old, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestStateInterruptedWrite$")
	cmd.Env = append(os.Environ(), childPath+"="+path)
	cmd.Stderr = os.Stderr
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	ready := make([]byte, len("partial"))
	_, readErr := io.ReadFull(out, ready)
	killErr := cmd.Process.Kill()
	waitErr := cmd.Wait()
	if readErr != nil || string(ready) != "partial" || killErr != nil {
		t.Fatalf("writer checkpoint = %q (%v), kill = %v", ready, readErr, killErr)
	}
	var exit *exec.ExitError
	if !errors.As(waitErr, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
		t.Fatalf("writer exit = %v, want SIGKILL", waitErr)
	}
	now, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(now, old) {
		t.Fatalf("state after kill = %q, %v; want %q", now, err, old)
	}
	got, err := OpenState(path)
	if err != nil {
		t.Fatal(err)
	}
	if d := Decide(got, Config{GlobalEnabled: true}, Place{SessionID: "keep", CWD: "/work"}); d != (Decision{false, "session"}) {
		t.Fatalf("decision after kill = %+v", d)
	}
}
