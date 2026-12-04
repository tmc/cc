package ccconfig_test

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"

	"github.com/tmc/cc/ccconfig"
)

func Example() {
	f := ccconfig.File{Path: "testdata/global/config"}
	values, err := f.Read()
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(values["capture.enabled"])
	// Output: false
}

func ExampleScopes() {
	for _, f := range ccconfig.Scopes("project/src", "project", "home/.claude", ".claude") {
		fmt.Println(f.Scope, filepath.ToSlash(f.Path))
	}
	// Output:
	// global home/.claude/config
	// project project/.claude/config
	// local project/src/.claude/config
}

func ExampleFile_Read() {
	for _, f := range ccconfig.Scopes("testdata/project/src", "testdata/project", "testdata/global", ".claude") {
		values, err := f.Read()
		if err != nil {
			fmt.Println(err)
			return
		}
		if value, ok := values["capture.enabled"]; ok {
			fmt.Println(f.Scope, value)
		}
	}
	// Output: global false
}

func ExampleFile_Write() {
	dir, err := os.MkdirTemp("", "ccconfig")
	if err != nil {
		fmt.Println(err)
		return
	}
	defer os.RemoveAll(dir)
	f := ccconfig.File{Path: filepath.Join(dir, ".claude", "config")}
	if err := f.Write(map[string]string{"capture.enabled": "false"}); err != nil {
		fmt.Println(err)
		return
	}
	data, err := os.ReadFile(f.Path)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Print(string(data))
	// Output:
	// [capture]
	// enabled = false
}

func ExampleWorktree() {
	dir, err := os.MkdirTemp("", "ccconfig")
	if err != nil {
		fmt.Println(err)
		return
	}
	defer os.RemoveAll(dir)
	if err := exec.Command("git", "init", "-q", dir).Run(); err != nil {
		fmt.Println(err)
		return
	}
	repo, err := ccconfig.Worktree(dir)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(filepath.Base(repo) == filepath.Base(dir))
	// Output: true
}
