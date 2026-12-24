// Package mcpcatalog reads local MCP profiles and their server definitions.
package mcpcatalog

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/pelletier/go-toml/v2"
	"github.com/tidwall/jsonc"
)

type Profile struct {
	Servers []string `toml:"servers"`
}
type Config struct {
	Profiles map[string]Profile `toml:"profiles"`
}

func Dir() string {
	dir := os.Getenv("XDG_CONFIG_HOME")
	if dir == "" {
		dir = filepath.Join(os.Getenv("HOME"), ".config")
	}
	return filepath.Join(dir, "ccmcp")
}

func (c Config) Expand(args []string) ([]string, error) {
	var result []string
	seen := map[string]bool{}
	for _, name := range args {
		names := []string{name}
		if p, ok := strings.CutPrefix(name, "@"); ok {
			names = c.Profiles[p].Servers
			if len(names) == 0 {
				return nil, fmt.Errorf("unknown or empty profile %q", p)
			}
		}
		for _, n := range names {
			if n == "" || strings.HasPrefix(n, "@") {
				return nil, fmt.Errorf("invalid server name %q", n)
			}
			if !seen[n] {
				result = append(result, n)
				seen[n] = true
			}
		}
	}
	return result, nil
}

func Read() (Config, error) {
	var cfg Config
	b, err := os.ReadFile(filepath.Join(Dir(), "profiles.toml"))
	if os.IsNotExist(err) {
		return cfg, nil
	}
	if err != nil {
		return cfg, err
	}
	err = toml.Unmarshal(b, &cfg)
	return cfg, err
}

// Render returns a Claude Code configuration containing only the requested entries.
func Render(args []string) ([]byte, error) {
	cfg, err := Read()
	if err != nil {
		return nil, err
	}
	names, err := cfg.Expand(args)
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(filepath.Join(Dir(), "catalog.json"))
	if err != nil {
		return nil, err
	}
	var doc struct {
		Servers map[string]json.RawMessage `json:"mcpServers"`
	}
	if err := json.Unmarshal(jsonc.ToJSON(b), &doc); err != nil {
		return nil, err
	}
	selected := map[string]json.RawMessage{}
	for _, name := range names {
		if len(doc.Servers[name]) == 0 {
			return nil, fmt.Errorf("unknown catalog server %q", name)
		}
		selected[name] = doc.Servers[name]
	}
	doc.Servers = selected
	return json.Marshal(doc)
}
