package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/tmc/cc/ccpaths"
	"github.com/tmc/cc/internal/mcpprobe"
)

type object = map[string]any

type target struct {
	name, path string
}

func (t target) key() string {
	switch t.name {
	case "opencode":
		return "mcp"
	case "codex", "grok", "nac":
		return "mcp_servers"
	}
	return "mcpServers"
}

func targets(root string, global bool) ([]target, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	config := os.Getenv("XDG_CONFIG_HOME")
	// These tools use XDG paths even on macOS.
	if config == "" {
		config = filepath.Join(home, ".config")
	}
	join := filepath.Join
	oc := join(root, "opencode.json")
	if global {
		oc = join(config, "opencode", "opencode.json")
	}
	if _, err := os.Stat(oc + "c"); err == nil {
		if _, err := os.Stat(oc); err == nil {
			return nil, errors.New("both opencode.json and opencode.jsonc exist")
		}
		oc += "c"
	}
	if !global {
		return []target{
			{"claude", join(root, ".mcp.json")}, {"codex", join(root, ".codex/config.toml")},
			{"gemini", join(root, ".gemini/settings.json")}, {"cursor", join(root, ".cursor/mcp.json")},
			{"opencode", oc}, {"pi", join(root, ".pi/mcp.json")}, {"grok", join(root, ".grok/config.toml")},
		}, nil
	}
	dirs := map[string]string{}
	for _, h := range ccpaths.Harnesses {
		dir, err := ccpaths.DataHome(h)
		if err != nil {
			return nil, err
		}
		dirs[h] = dir
	}
	claude := join(home, ".claude.json")
	if d := os.Getenv("CLAUDE_CONFIG_DIR"); d != "" {
		claude = join(d, ".claude.json")
	}
	return []target{
		{"source", join(config, "ccsync/mcp.json")}, {"claude", claude}, {"codex", join(dirs["codex"], "config.toml")},
		{"gemini", join(dirs["gemini"], "settings.json")}, {"cursor", join(home, ".cursor/mcp.json")},
		{"opencode", oc}, {"pi", join(dirs["pi"], "mcp.json")}, {"grok", join(dirs["grok"], "config.toml")},
		{"nac", join(dirs["nac"], "config.toml")}, {"agy", join(dirs["gemini"], "config/mcp_config.json")},
		{"antigravity", join(dirs["antigravity"], "mcp_config.json")},
	}, nil
}

type server = mcpprobe.Server

func (t target) fields() (endpoint, env, headers string) {
	endpoint, env, headers = "url", "env", "headers"
	switch t.name {
	case "gemini":
		endpoint = "httpUrl"
	case "antigravity", "agy":
		endpoint = "serverUrl"
	case "opencode":
		env = "environment"
	case "codex":
		headers = "http_headers"
	}
	return
}

func (t target) decode(m object) (server, error) {
	endpoint, env, headers := t.fields()
	var s server
	invalid := errors.New("invalid or unsupported server definition")
	if m == nil {
		return s, invalid
	}
	typ := m["type"]
	if t.name == "nac" {
		if m["url"] != nil && m["transport"] != "streamable_http" || m["command"] != nil && m["transport"] != "stdio" {
			return s, invalid
		}
	}
	if t.name == "opencode" && typ != "local" && typ != "remote" {
		return s, invalid
	}
	for _, k := range []string{"disabled", "enabled"} {
		if v, ok := m[k]; ok {
			if _, ok := v.(bool); !ok {
				return s, invalid
			}
		}
	}
	if typ != nil && typ != "stdio" && typ != "http" && typ != "streamable-http" && !(t.name == "opencode" && (typ == "local" || typ == "remote")) {
		return s, invalid
	}
	if t.name == "gemini" && m["url"] != nil {
		return s, errors.New("SSE transport is unsupported")
	}
	v := object{"command": m["command"], "args": m["args"], "env": m[env], "url": m[endpoint], "headers": m[headers]}
	if t.name == "opencode" && m["command"] != nil {
		a, ok := m["command"].([]any)
		if !ok || len(a) == 0 {
			return s, invalid
		}
		v["command"], v["args"] = a[0], a[1:]
	}
	b, err := json.Marshal(v)
	if err != nil || json.Unmarshal(b, &s) != nil {
		return server{}, invalid
	}
	if len(s.Args) == 0 {
		s.Args = nil
	}
	if len(s.Env) == 0 {
		s.Env = nil
	}
	if len(s.Headers) == 0 {
		s.Headers = nil
	}
	if s.URL != "" {
		u, err := url.Parse(s.URL)
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || s.Command != "" || s.Args != nil || s.Env != nil || typ == "stdio" || typ == "local" {
			return server{}, invalid
		}
	} else if strings.TrimSpace(s.Command) == "" || s.Headers != nil || typ == "http" || typ == "remote" || typ == "streamable-http" {
		return server{}, invalid
	}
	return s, nil
}

// merge changes only transport fields. In particular, policy and timeouts stay local.
func (t target) merge(old object, s server) object {
	v := object{}
	maps.Copy(v, old)
	endpoint, env, headers := t.fields()
	for _, k := range []string{"command", "args", env, endpoint, headers} {
		delete(v, k)
	}
	if s.Command != "" {
		v["command"] = s.Command
		if len(s.Args) > 0 {
			v["args"] = s.Args
		}
		if len(s.Env) > 0 {
			v[env] = s.Env
		}
		if t.name == "opencode" {
			v["type"] = "local"
			v["command"] = append([]string{s.Command}, s.Args...)
			delete(v, "args")
		} else if t.name == "nac" {
			v["transport"] = "stdio"
		} else if old["type"] != nil {
			v["type"] = "stdio"
		}
	} else {
		v[endpoint] = s.URL
		if len(s.Headers) > 0 {
			v[headers] = s.Headers
		}
		switch t.name {
		case "opencode":
			v["type"] = "remote"
		case "nac":
			v["transport"] = "streamable_http"
		case "claude", "source", "catalog", "pi":
			v["type"] = "http"
		}
	}
	return v
}

func (t target) toggle(enabled bool) (string, bool, error) {
	switch t.name {
	case "agy", "antigravity":
		return "disabled", !enabled, nil
	case "pi", "codex", "grok", "nac", "opencode":
		return "enabled", enabled, nil
	}
	return "", false, fmt.Errorf("%s has no supported per-server toggle", t.name)
}

func changed(a, b object) []string {
	keys := maps.Clone(b)
	if keys == nil {
		keys = object{}
	}
	maps.Copy(keys, a)
	var fields []string
	for _, k := range slices.Sorted(maps.Keys(keys)) {
		x, _ := json.Marshal(a[k])
		y, _ := json.Marshal(b[k])
		if !bytes.Equal(x, y) {
			fields = append(fields, k)
		}
	}
	return fields
}
