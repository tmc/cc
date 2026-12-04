package main

import (
	"flag"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/tmc/cc/ccconfig"
	"github.com/tmc/cc/ccgit"
	"github.com/tmc/cc/ccpaths"
)

var (
	listFlag       = flag.Bool("list", false, "List all configuration")
	lFlag          = flag.Bool("l", false, "List all configuration (short)")
	unsetFlag      = flag.Bool("unset", false, "Remove a key")
	localFlag      = flag.Bool("local", false, "Use local config")
	projectFlag    = flag.Bool("project", false, "Use project config")
	showOriginFlag = flag.Bool("show-origin", false, "Show config file source")
	editFlag       = flag.Bool("edit", false, "Open config file in editor")
	fileFlag       = flag.String("file", "", "Use specific config file")
	geminiFlag     = flag.Bool("gemini", false, "Use Gemini CLI paths instead of Claude Code")
)

func main() {
	flag.Parse()

	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "ccconfig: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	// Handle list flag
	if *listFlag || *lFlag {
		return listConfig()
	}

	// Handle edit flag
	if *editFlag {
		return editConfig()
	}

	// Get key from args
	args := flag.Args()
	if len(args) == 0 {
		return fmt.Errorf("no key specified (use --list to show all)")
	}

	key := args[0]

	// Handle unset
	if *unsetFlag {
		return updateKey(key, "", true)
	}

	// Handle set (key + value provided)
	if len(args) >= 2 {
		value := strings.Join(args[1:], " ")
		return updateKey(key, value, false)
	}

	// Handle get
	return getKey(key)
}

type setting struct {
	value  string
	origin string
}

func settings() map[string]setting {
	merged := make(map[string]setting)
	for _, file := range configFiles() {
		values, _ := file.Read()
		for key, value := range values {
			merged[key] = setting{value, file.Path}
		}
	}
	return merged
}

func listConfig() error {
	merged := settings()
	for _, k := range slices.Sorted(maps.Keys(merged)) {
		v := merged[k]
		if *showOriginFlag {
			fmt.Printf("%s\t", v.origin)
		}
		fmt.Printf("%s=%s\n", k, v.value)
	}
	return nil
}

func getKey(key string) error {
	v, ok := settings()[key]
	if !ok {
		return fmt.Errorf("key not found: %s", key)
	}
	if *showOriginFlag {
		fmt.Printf("%s\t", v.origin)
	}
	fmt.Println(v.value)
	return nil
}

func updateKey(key, value string, unset bool) error {
	path, err := getConfigPath()
	if err != nil {
		return err
	}
	file := ccconfig.File{Path: path}
	values, err := file.Read()
	if err != nil {
		return err
	}
	if unset {
		delete(values, key)
	} else {
		values[key] = value
	}
	return file.Write(values)
}

func editConfig() error {
	path, err := getConfigPath()
	if err != nil {
		return err
	}

	// Ensure file exists
	if _, err := os.Stat(path); os.IsNotExist(err) {
		dir := filepath.Dir(path)
		if err := os.MkdirAll(dir, 0755); err != nil {
			return fmt.Errorf("create config directory: %w", err)
		}
		if err := os.WriteFile(path, []byte{}, 0644); err != nil {
			return fmt.Errorf("create config file: %w", err)
		}
	}

	editor := os.Getenv("EDITOR")
	if editor == "" {
		editor = "vi"
	}

	fmt.Printf("Opening %s with %s\n", path, editor)
	// Note: In a real implementation, we'd exec the editor
	// For now, just print the path
	fmt.Println(path)
	return nil
}

func configDirs() (home, dotDir string) {
	if *geminiFlag {
		home, _ = ccpaths.GeminiHome()
		return home, ".gemini"
	}
	home, _ = ccpaths.ClaudeHome()
	return home, ".claude"
}

func configFiles() []ccconfig.File {
	home, dotDir := configDirs()
	var repo string
	if ctx, err := ccgit.ResolveGitContext(""); err == nil {
		repo = ctx.WorktreePath
	}
	return ccconfig.Scopes("", repo, home, dotDir)
}

func getConfigPath() (string, error) {
	if *fileFlag != "" {
		return *fileFlag, nil
	}
	home, dotDir := configDirs()
	if *localFlag {
		return filepath.Join(dotDir, "config"), nil
	}
	if *projectFlag {
		ctx, err := ccgit.ResolveGitContext("")
		if err != nil {
			return "", fmt.Errorf("not in a git repository")
		}
		return filepath.Join(ctx.WorktreePath, dotDir, "config"), nil
	}
	return filepath.Join(home, "config"), nil
}
