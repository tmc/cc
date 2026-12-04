package ccconfig

import (
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestRead(t *testing.T) {
	dir := t.TempDir()
	for _, tc := range []struct {
		name    string
		content string
		want    map[string]string
		wantErr bool
	}{
		{"comments", "; semi\n# hash\n\n", nil, false},
		{"keys", "key = one\nmalformed\nkey='two'\n[sec]\nk=\"words here\"\n", map[string]string{"key": "two", "sec.k": "words here"}, false},
		{"scan error", "one = two\n" + strings.Repeat("x", 65536), map[string]string{"one": "two"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := File{Path: filepath.Join(dir, tc.name)}
			if err := os.WriteFile(f.Path, []byte(tc.content), 0600); err != nil {
				t.Fatal(err)
			}
			got, err := f.Read()
			if (err != nil) != tc.wantErr || !maps.Equal(got, tc.want) {
				t.Fatalf("Read() = %v, %v; want %v, error %v", got, err, tc.want, tc.wantErr)
			}
		})
	}
	missing := File{Path: filepath.Join(dir, "missing")}
	got, err := missing.Read()
	if err != nil || got == nil || len(got) != 0 {
		t.Fatalf("missing file = %v, %v; want empty map", got, err)
	}
	if _, err := (File{Path: dir}).Read(); err == nil {
		t.Error("reading directory succeeded")
	}
	if err := os.Symlink("missing", filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if _, err := (File{Path: filepath.Join(dir, "link")}).Read(); err == nil {
		t.Error("reading dangling config symlink succeeded")
	}
}

func TestWorktree(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	outer := filepath.Join(root, "outer")
	inner := filepath.Join(outer, "inner")
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_CONFIG_NOSYSTEM=1")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q", outer)
	git("-C", outer, "-c", "user.name=Example", "-c", "user.email=example@example.invalid", "commit", "-qm", "fixture", "--allow-empty", "--no-gpg-sign")
	git("-C", outer, "worktree", "add", "-q", "--detach", inner)
	for _, dir := range []string{filepath.Join(inner, "nested"), filepath.Join(outer, "empty", ".git"), filepath.Join(outer, "file"), filepath.Join(outer, "malformed")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for dir, content := range map[string]string{"file": "gitdir: missing\n", "malformed": "not a gitdir\n"} {
		if err := os.WriteFile(filepath.Join(outer, dir, ".git"), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	alias := filepath.Join(root, "alias")
	if err := os.Symlink(inner, alias); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name, cwd, want string
		wantErr         bool
	}{
		{"ordinary", outer, outer, false},
		{"worktree file", filepath.Join(inner, "nested"), inner, false},
		{"symlink", alias, inner, false},
		{"outside", root, "", false},
		{"empty nested marker", filepath.Join(outer, "empty"), "", true},
		{"dangling gitdir", filepath.Join(outer, "file"), "", true},
		{"malformed gitdir", filepath.Join(outer, "malformed"), "", true},
		{"relative", "dir", "", true},
		{"missing", filepath.Join(outer, "missing"), "", true},
		{"file", filepath.Join(inner, ".git"), "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := Worktree(tc.cwd)
			if (err != nil) != tc.wantErr || got != tc.want {
				t.Fatalf("Worktree(%q) = %q, %v; want %q, error %v", tc.cwd, got, err, tc.want, tc.wantErr)
			}
		})
	}
}

func TestWrite(t *testing.T) {
	for _, viaLink := range []bool{false, true} {
		dir := t.TempDir()
		target := filepath.Join(dir, "target")
		if err := os.WriteFile(target, []byte("old = true\n"), 0640); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(target, 0640); err != nil {
			t.Fatal(err)
		}
		old, err := os.Open(target)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { old.Close() })
		path := target
		if viaLink {
			path = filepath.Join(dir, "link")
			if err := os.Symlink("target", path); err != nil {
				t.Fatal(err)
			}
		}
		if err := (File{Path: path}).Write(map[string]string{"new": "true"}); err != nil {
			t.Fatal(err)
		}
		if viaLink {
			if dst, err := os.Readlink(path); err != nil || dst != "target" {
				t.Fatalf("symlink target = %q, %v", dst, err)
			}
		}
		if got, err := os.ReadFile(target); err != nil || string(got) != "new = true\n\n" {
			t.Fatalf("new version = %q, %v", got, err)
		}
		if got, err := io.ReadAll(old); err != nil || string(got) != "old = true\n" {
			t.Fatalf("open reader saw %q, %v", got, err)
		}
		info, err := os.Stat(target)
		if err != nil || info.Mode().Perm() != 0640 {
			t.Fatalf("target info = %v, %v", info, err)
		}
		if err := os.Chmod(target, 0400); err != nil {
			t.Fatal(err)
		}
		if os.Geteuid() != 0 {
			if err := (File{Path: path}).Write(nil); err == nil {
				t.Fatal("write to read-only target succeeded")
			}
			if got, err := os.ReadFile(target); err != nil || string(got) != "new = true\n\n" {
				t.Fatalf("read-only target = %q, %v", got, err)
			}
		}
	}
}
