package main

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/pelletier/go-toml/v2"
	"github.com/tmc/cc/internal/mcpcatalog"
)

func sortedKeys[V any](m map[string]V) []string { return slices.Sorted(maps.Keys(m)) }
func expand(names []string) ([]string, error) {
	c, err := mcpcatalog.Read()
	if err != nil {
		return nil, err
	}
	return c.Expand(names)
}

func setting(path string) (*file, error) {
	b, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	return &file{target: target{name: "settings", path: path}, before: b, data: b, exists: err == nil, servers: object{"settings": true}}, nil
}

func (o options) selection() (*file, string, error) {
	root, err := o.root()
	if err != nil {
		return nil, "", err
	}
	id := digest([]byte(root))
	if o.global {
		id = "user"
	}
	f, err := setting(filepath.Join(configDir(), "targets", id+".txt"))
	if err != nil {
		return nil, "", err
	}
	return f, strings.TrimSpace(string(f.before)), nil
}

func (o options) settings() ([]row, bool, error) {
	if o.action == "targets" {
		f, current, err := o.selection()
		if err != nil {
			return nil, false, err
		}
		root, err := o.root()
		if err != nil {
			return nil, false, err
		}
		ts, err := targets(root, o.global)
		if err != nil {
			return nil, false, err
		}
		var allowed, selected []string
		for _, t := range ts[1:] {
			allowed = append(allowed, t.name)
		}
		for _, csv := range []string{o.harness, o.exclude} {
			if csv == "" {
				continue
			}
			for _, h := range strings.Split(csv, ",") {
				if !slices.Contains(allowed, h) {
					return nil, false, fmt.Errorf("unavailable sync target %q", h)
				}
			}
		}
		want := o.harness
		if want == "" && !o.write && o.exclude == "" {
			want = current
		}
		for _, h := range allowed {
			if (want == "" || contains(want, h)) && !contains(o.exclude, h) {
				selected = append(selected, h)
			}
		}
		if len(selected) == 0 {
			return nil, false, errors.New("no targets selected")
		}
		rows := []row{{Name: "targets", State: "selected", Origin: f.path, Fields: selected}}
		if !o.write {
			return rows, false, nil
		}
		f.data = []byte(strings.Join(selected, ",") + "\n")
		return o.commit([]*file{f}, rows)
	}
	f, err := setting(filepath.Join(configDir(), "profiles.toml"))
	if err != nil {
		return nil, false, err
	}
	var cfg mcpcatalog.Config
	if err := toml.Unmarshal(f.before, &cfg); err != nil {
		return nil, false, err
	}
	if cfg.Profiles == nil {
		cfg.Profiles = map[string]mcpcatalog.Profile{}
	}
	if o.action == "profile list" {
		var rows []row
		for _, name := range sortedKeys(cfg.Profiles) {
			rows = append(rows, row{Name: name, State: "profile", Fields: cfg.Profiles[name].Servers})
		}
		return rows, false, nil
	}
	name := strings.TrimPrefix(o.names[0], "@")
	if name == "" {
		return nil, false, errors.New("empty profile name")
	}
	_, exists := cfg.Profiles[name]
	if o.action == "profile remove" {
		if !exists {
			return nil, false, errors.New("unknown profile")
		}
		delete(cfg.Profiles, name)
	} else {
		if exists {
			return nil, false, errors.New("profile already exists")
		}
		names, err := cfg.Expand(o.names[1:])
		if err != nil {
			return nil, false, err
		}
		cfg.Profiles[name] = mcpcatalog.Profile{Servers: names}
	}
	f.data, err = toml.Marshal(cfg)
	if err != nil {
		return nil, false, err
	}
	return o.commit([]*file{f}, []row{{Name: name, State: o.action}})
}

func filterKeys(h string) (string, string) {
	switch h {
	case "codex":
		return "enabled_tools", "disabled_tools"
	case "gemini":
		return "includeTools", "excludeTools"
	}
	return "", ""
}

func (o options) filter(f *file, m object) error {
	a, b := filterKeys(f.name)
	if a == "" {
		return fmt.Errorf("%s has no supported tool filter", f.name)
	}
	if o.action == "deny" {
		a = b
	}
	v := maps.Clone(m)
	v[a] = o.names[1:]
	return f.set(o.names[0], v)
}
