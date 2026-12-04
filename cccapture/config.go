package cccapture

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"

	"github.com/tmc/cc/ccconfig"
	"github.com/tmc/cc/ccpaths"
)

// Lookup returns the current capture decision for sessionID in cwd. It reads
// the scoped ccconfig files and the state at statePath, and discovers the Git
// worktree containing cwd. An empty, relative, or missing cwd cannot opt in.
func Lookup(statePath, sessionID, cwd string) (Decision, error) {
	p := Place{SessionID: sessionID}
	if !filepath.IsAbs(cwd) {
		return Decide(nil, Config{}, p), nil
	}
	dir, err := filepath.EvalSymlinks(cwd)
	if errors.Is(err, os.ErrNotExist) {
		return Decide(nil, Config{}, p), nil
	}
	if err != nil {
		return Decision{}, err
	}
	p.CWD = dir
	p.Repo, err = ccconfig.Worktree(dir)
	if err != nil {
		return Decision{}, err
	}
	home, err := ccpaths.ClaudeHome()
	if err != nil {
		return Decision{}, err
	}
	if !filepath.IsAbs(home) {
		return Decision{}, errors.New("relative Claude configuration directory")
	}
	var cfg Config
	for _, file := range ccconfig.Scopes(dir, p.Repo, home, ".claude") {
		settings, err := file.Read()
		if err != nil {
			return Decision{}, err
		}
		if value, ok := settings["capture.enabled"]; ok && file.Scope != "local" {
			enabled, err := strconv.ParseBool(value)
			if err != nil {
				return Decision{}, fmt.Errorf("invalid capture.enabled in %s", file.Path)
			}
			switch file.Scope {
			case "global":
				cfg.GlobalEnabled = enabled
			case "project":
				cfg.ProjectDisabled = !enabled
			}
		}
		if path := settings["capture.exclude"]; path != "" {
			if !filepath.IsAbs(path) {
				path = filepath.Join(filepath.Dir(filepath.Dir(file.Path)), path)
			}
			root, err := rulePath(path)
			if err != nil {
				return Decision{}, fmt.Errorf("resolve capture.exclude: %w", err)
			}
			cfg.Exclude = append(cfg.Exclude, root)
		}
	}
	st, err := OpenState(statePath)
	if err != nil {
		return Decision{}, err
	}
	return Decide(st, cfg, p), nil
}
