package main

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const fixtureName = "ccmcp-local-fixture"

func fixture() error {
	s := mcp.NewServer(&mcp.Implementation{Name: fixtureName, Version: "1"}, nil)
	mcp.AddTool(s, &mcp.Tool{Name: "ccmcp_ping"}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, struct{}, error) {
		return nil, struct{}{}, nil
	})
	return s.Run(context.Background(), &mcp.StdioTransport{})
}

func (o options) harnesses() ([]row, bool, error) {
	ts, err := targets(".", true)
	if err != nil {
		return nil, false, err
	}
	projects, err := targets(".", false)
	if err != nil {
		return nil, false, err
	}
	project := map[string]bool{}
	for _, t := range projects {
		project[t.name] = true
	}
	var rows []row
	failed := false
	for _, t := range ts[1:] {
		if o.harness != "" && !contains(o.harness, t.name) || len(o.names) > 0 && o.names[0] != t.name {
			continue
		}
		_, _, toggle := t.toggle(true)
		allow, _ := filterKeys(t.name)
		r := row{Name: t.name, Harness: t.name, State: "unverified", Metrics: object{"project": project[t.name], "user": true, "toggle": toggle == nil, "tool_filter": allow != "", "format": t.key()}}
		bin := t.name
		if bin == "cursor" {
			bin = "cursor-agent"
		}
		path, err := exec.LookPath(bin)
		if err != nil {
			r.State = "CLI unavailable"
		} else {
			r.Origin = path
			if o.verify {
				if err := o.verifyNative(t.name, path, &r); err != nil {
					return nil, false, err
				}
			}
		}
		if o.verify && r.State != "recognized" && r.State != "connected" {
			failed = true
		}
		rows = append(rows, r)
	}
	if len(rows) == 0 {
		return nil, false, errors.New("unknown harness")
	}
	return rows, failed, nil
}

func (o options) verifyNative(name, bin string, r *row) error {
	root, err := os.MkdirTemp("", "ccmcp-verify-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(root)
	home := filepath.Join(root, "home")
	repo := filepath.Join(root, "repo")
	for _, p := range []string{home, filepath.Join(repo, ".git")} {
		if err := os.MkdirAll(p, 0700); err != nil {
			return err
		}
	}
	run := func(args ...string) (string, error) {
		ctx, cancel := context.WithTimeout(context.Background(), o.timeout)
		defer cancel()
		cmd := exec.CommandContext(ctx, bin, args...)
		cmd.WaitDelay = time.Second
		cmd.Dir = repo
		cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + home, "XDG_CONFIG_HOME=" + filepath.Join(home, ".config"), "TMPDIR=" + root, "CI=1", "NO_COLOR=1"}
		b, err := cmd.Output()
		if e, ok := err.(*exec.ExitError); ok {
			b = append(b, e.Stderr...)
		}
		return string(b), err
	}
	if name == "antigravity" {
		r.State = "no CLI check"
		return nil
	}
	if v, err := run("--version"); err == nil {
		r.Metrics["version"] = strings.Split(strings.TrimSpace(v), "\n")[0]
	}
	args := []string{"mcp", "list"}
	switch name {
	case "claude", "codex":
		args = []string{"mcp", "get", fixtureName}
	case "opencode":
		args = append(args, "--standalone")
	case "pi":
		args = append(args, "--json")
	case "agy", "gemini", "grok", "cursor":
	default:
		r.State = "no CLI check"
		return nil
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	// Derive fixture paths from the defaults, ignoring host overrides.
	rel := map[string]string{"claude": ".claude.json", "codex": ".codex/config.toml", "cursor": ".cursor/mcp.json", "pi": ".pi/agent/mcp.json", "grok": ".grok/config.toml", "gemini": ".gemini/settings.json", "agy": ".gemini/config/mcp_config.json", "opencode": ".config/opencode/opencode.json"}
	t := target{name, filepath.Join(home, rel[name])}
	f, err := t.read()
	if err != nil {
		return err
	}
	if err := f.set(fixtureName, t.merge(nil, server{Command: exe, Args: []string{"fixture"}})); err != nil {
		return err
	}
	if err := f.save(); err != nil {
		return err
	}
	out, err := run(args...)
	r.State = "unconfirmed"
	if err == nil && strings.Contains(out, fixtureName) {
		r.State = "recognized"
		if strings.Contains(out, "ccmcp_ping") {
			r.State = "connected"
			r.Tools = []string{"ccmcp_ping"}
		}
	}
	if err != nil && strings.Contains(strings.ToLower(out), "auth") {
		r.State = "authentication required"
	}
	return nil
}
