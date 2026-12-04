package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestStatusJSON(t *testing.T) {
	bin := buildCapture(t)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(root, "home")
	claude := filepath.Join(home, ".claude")
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("APPDATA", filepath.Join(home, "AppData", "Roaming"))
	t.Setenv("CLAUDE_HOME", claude)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, ".config"))
	t.Setenv("CLAUDE_SESSION_ID", "")
	t.Setenv("CODEX_THREAD_ID", "")
	configDir, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}

	repo := filepath.Join(root, "repo")
	privateRepo := filepath.Join(root, "private-repo")
	for _, dir := range []string{repo, privateRepo} {
		cmd := exec.Command("git", "init", "-q", dir)
		cmd.Env = []string{"HOME=" + home, "PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_TEMPLATE_DIR="}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git init: %s: %v", out, err)
		}
	}

	public := filepath.Join(repo, "public")
	localOff := filepath.Join(repo, "local-off")
	projectOff := filepath.Join(repo, "project-off")
	globalOff := filepath.Join(repo, "global-off")
	for _, dir := range []string{public, localOff, projectOff, globalOff} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	write := func(path, content string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(claude, "config"), "[capture]\nenabled = true\nexclude = "+globalOff+"\n")
	write(filepath.Join(repo, ".claude", "config"), "[capture]\nexclude = project-off\n")
	write(filepath.Join(localOff, ".claude", "config"), "[capture]\nexclude = .\n")
	write(filepath.Join(privateRepo, ".claude", "config"), "[capture]\nenabled = false\n")
	write(filepath.Join(configDir, "cc", "capture", "state.json"), fmt.Sprintf(
		`{"sessions":{"s-on":true,"s-off":false},"paths":{%q:false,%q:true}}`, repo, public))

	input := func(cwd, session string) string {
		return fmt.Sprintf(`{"cwd":%q,"session_id":%q}`, cwd, session)
	}
	tests := []struct {
		name  string
		input string
		flags []string
		want  string
	}{
		{"missing cwd", `{"session_id":"s-on"}`, nil, `{"capture":false,"reason":"unknown-cwd"}`},
		{"project off beats session on", input(privateRepo, "s-on"), nil, `{"capture":false,"reason":"project-disabled"}`},
		{"project exclusion beats session on", input(projectOff, "s-on"), nil, `{"capture":false,"reason":"exclude"}`},
		{"project exclusion preserves global exclusion", input(globalOff, "s-on"), nil, `{"capture":false,"reason":"exclude"}`},
		{"local exclusion beats session on", input(localOff, "s-on"), nil, `{"capture":false,"reason":"exclude"}`},
		{"session on beats path off", input(repo, "s-on"), nil, `{"capture":true,"reason":"session"}`},
		{"session off beats path on", input(public, "s-off"), nil, `{"capture":false,"reason":"session"}`},
		{"shorter path off", input(repo, "new"), nil, `{"capture":false,"reason":"path"}`},
		{"longer path on", input(public, "new"), nil, `{"capture":true,"reason":"path"}`},
		{"global on", input(root, "new"), nil, `{"capture":true,"reason":"global"}`},
		{"workspace cwd", fmt.Sprintf(`{"workspace":{"current_dir":%q}}`, public), nil, `{"capture":true,"reason":"path"}`},
		{"explicit flags take precedence", input(privateRepo, "s-on"), []string{"-cwd", public, "-session", "s-off"}, `{"capture":false,"reason":"session"}`},
		{"empty stdin uses working directory", "", nil, `{"capture":true,"reason":"global"}`},
	}
	run := func(t *testing.T, stdin string, flags []string, want string) {
		t.Helper()
		cmd := exec.Command(bin, append([]string{"status", "-json"}, flags...)...)
		cmd.Dir = root
		cmd.Stdin = strings.NewReader(stdin)
		out, err := cmd.CombinedOutput()
		if err != nil || string(out) != want+"\n" {
			t.Fatalf("status -json %v = %q, %v; want %q", flags, out, err, want+"\n")
		}
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			run(t, tt.input, tt.flags, tt.want)
		})
	}
	t.Run("default global off", func(t *testing.T) {
		t.Setenv("CLAUDE_HOME", filepath.Join(home, "unconfigured"))
		run(t, input(root, "new"), nil, `{"capture":false,"reason":"global"}`)
	})
}
