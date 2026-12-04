package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"rsc.io/script"
	"rsc.io/script/scripttest"
)

func TestMain(m *testing.M) {
	if os.Getenv("CCCONFIG_TEST_COMMAND") == "1" {
		main()
		return
	}
	os.Exit(m.Run())
}

func TestCommand(t *testing.T) {
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// Git reports physical paths, even if the system temp dir is a symlink.
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("TMPDIR", dir)
	env := []string{"CCCONFIG=" + bin, "CCCONFIG_TEST_COMMAND=1", "PATH=" + os.Getenv("PATH")}
	scripttest.Test(t, t.Context(), script.NewEngine(), env, "testdata/*.txtar")
}

// A scanner error after a valid key must never rewrite the known prefix over
// the rest of the file, whether the command was setting or unsetting a key.
func TestUpdateReadError(t *testing.T) {
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"first", "new"}, {"-unset", "first"}} {
		t.Run(args[0], func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "config")
			old := append([]byte("first = old\n"), bytes.Repeat([]byte("long "), 20000)...)
			if err := os.WriteFile(path, old, 0600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(bin, append([]string{"-file", path}, args...)...)
			cmd.Env = append(os.Environ(), "CCCONFIG_TEST_COMMAND=1")
			out, err := cmd.CombinedOutput()
			if err == nil || !bytes.Contains(out, []byte("token too long")) {
				t.Fatalf("update = %q, %v; want scanner error", out, err)
			}
			got, err := os.ReadFile(path)
			if err != nil || !bytes.Equal(got, old) {
				t.Fatalf("update changed unreadable file: %v", err)
			}
		})
	}
}
