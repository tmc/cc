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

func TestMain(m *testing.M) {
	if os.Getenv("CCSNAPSHOT_TEST") == "1" {
		main()
		return
	}
	os.Exit(m.Run())
}

func TestScript(t *testing.T) {
	for _, name := range []string{"git", "git-lfs", "sqlite3"} {
		if _, err := exec.LookPath(name); err != nil {
			t.Skip(err)
		}
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	scripttest.Test(t, t.Context(), script.NewEngine(), []string{
		"CCSNAPSHOT_TEST=1", "SNAP=" + exe, "PATH=" + os.Getenv("PATH"),
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_AUTHOR_NAME=test", "GIT_AUTHOR_EMAIL=test@example.org",
		"GIT_COMMITTER_NAME=test", "GIT_COMMITTER_EMAIL=test@example.org",
	}, "testdata/*.txtar")
}

func TestWAL(t *testing.T) {
	if _, err := exec.LookPath("sqlite3"); err != nil {
		t.Skip(err)
	}
	root := t.TempDir()
	db, err := sql.Open("sqlite", filepath.Join(root, "state.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("pragma journal_mode=wal; create table t(x); insert into t values(42)"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, "state.db-wal")); err != nil {
		t.Fatal(err)
	}
	tree := filepath.Join(t.TempDir(), "tree")
	lfs, err := copySession(root, tree, "state.db")
	if err != nil || !lfs {
		t.Fatalf("backup: lfs=%v err=%v", lfs, err)
	}
	got, err := command(tree, nil, "sqlite3", "-init", os.DevNull, "-readonly", "file:state.db?immutable=1", "select x from t")
	if err != nil || got != "42" {
		t.Fatalf("restored value = %q, %v", got, err)
	}
}

func TestSizeLimit(t *testing.T) {
	root, tree := t.TempDir(), t.TempDir()
	for _, tt := range []struct {
		name string
		size int64
		want bool
	}{
		{"limit.jsonl", 10 << 20, false},
		{"large.jsonl", 10<<20 + 1, true},
		{"small.pb", 10, true},
	} {
		p := filepath.Join(root, tt.name)
		if err := os.WriteFile(p, nil, 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Truncate(p, tt.size); err != nil {
			t.Fatal(err)
		}
		got, err := copySession(root, tree, tt.name)
		if err != nil || got != tt.want {
			t.Errorf("%s: lfs=%v, %v, want %v", tt.name, got, err, tt.want)
		}
	}
}
