package main

import (
	"database/sql"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	_ "modernc.org/sqlite"
	"rsc.io/script"
	"rsc.io/script/scripttest"
)

// Exercise the programs together. Use binaries from this checkout even if
// another version of a command is installed on PATH.
func TestCommands(t *testing.T) {
	if testing.Short() {
		t.Skip("builds command binaries")
	}
	root, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	bin := t.TempDir()
	args := []string{"build", "-mod=readonly", "-o", bin, "./internal/cmd/ccroundtrip"}
	for _, name := range []string{"cccat", "ccfmt", "ccswarm", "cctime", "ccfiles", "ccdiff", "ccerr", "cctool", "ccresume"} {
		args = append(args, "./cmd/"+name)
	}
	build := exec.CommandContext(t.Context(), "go", args...)
	build.Dir = root
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build commands: %v\n%s", err, out)
	}
	dbFile := filepath.Join(t.TempDir(), "opencode.db")
	ddl, err := os.ReadFile(filepath.Join(root, "testdata", "opencode.sql"))
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("sqlite", dbFile)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(string(ddl)); err != nil {
		db.Close()
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	engine := &script.Engine{Cmds: scripttest.DefaultCmds(), Conds: scripttest.DefaultConds(), Quiet: !testing.Verbose()}
	env := []string{"DB=" + dbFile, "OPENCODE_HOME=" + filepath.Dir(dbFile), "HOME=" + t.TempDir(), "GEMINI_HOME=" + t.TempDir(), "BIN=" + bin, "DATA=" + filepath.Join(root, "testdata"), "PATH=" + os.Getenv("PATH")}
	scripttest.Test(t, t.Context(), engine, env, "testdata/*.txt")
}
