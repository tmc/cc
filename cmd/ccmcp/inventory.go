package main

import (
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"text/tabwriter"
)

func contains(csv, s string) bool { return slices.Contains(strings.Split(csv, ","), s) }

type declaration struct {
	row
	value server
	raw   object
}

func (o options) declarations() ([]declaration, error) {
	var result []declaration
	scopes := []bool{false, true}
	if o.global {
		scopes = []bool{true}
	}
	known := map[string]bool{}
	root, err := o.root()
	if err != nil {
		return nil, err
	}
	for _, global := range scopes {
		ts, err := targets(root, global)
		if err != nil {
			return nil, err
		}
		var desired object
		if o.action != "paths" {
			source, err := ts[0].read()
			if err != nil {
				return nil, err
			}
			desired = source.servers
		}
		for _, t := range ts {
			known[t.name] = true
			if o.harness != "" && !contains(o.harness, t.name) {
				continue
			}
			if t.name == "source" && !slices.Contains([]string{"paths", "list", "budget", "tools", "logs"}, o.action) {
				continue
			}
			scope := "project"
			if global {
				scope = "user"
			}
			if o.action == "paths" {
				state := "present"
				if _, err := os.Stat(t.path); os.IsNotExist(err) {
					state = "absent"
				} else if err != nil {
					return nil, err
				}
				result = append(result, declaration{row: row{Name: t.key(), Scope: scope, Harness: t.name, State: state, Origin: t.path}})
				continue
			}
			f, err := t.read()
			if err != nil {
				return nil, err
			}
			for _, name := range slices.Sorted(maps.Keys(f.servers)) {
				m, _ := f.servers[name].(object)
				s, err := t.decode(m)
				r := row{Name: name, Scope: scope, Harness: t.name, Origin: t.path, State: "ok", Effective: "selected"}
				if err != nil {
					r.State = "invalid"
				} else if m["enabled"] == false || m["disabled"] == true {
					r.State = "disabled"
				}
				if t != ts[0] && r.State == "ok" {
					source, ok := desired[name].(object)
					if !ok {
						r.State = "unmanaged"
					} else if want, err := ts[0].decode(source); err != nil {
						r.State = "unknown"
					} else if !reflect.DeepEqual(want, s) {
						r.State = "changed"
					}
				}
				result = append(result, declaration{r, s, m})
			}
		}
	}
	if o.harness != "" {
		for _, h := range strings.Split(o.harness, ",") {
			if !known[h] {
				return nil, fmt.Errorf("unknown harness %q", h)
			}
		}
	}
	return result, nil
}

func compare(a, b declaration) string {
	if a.State == "invalid" || b.State == "invalid" {
		return "invalid"
	}
	if reflect.DeepEqual(a.raw, b.raw) {
		return "identical"
	}
	x, y := a.value, b.value
	var diff []string
	if x.Command != y.Command {
		if filepath.Base(x.Command) == filepath.Base(y.Command) {
			diff = append(diff, "path")
		} else {
			diff = append(diff, "command")
		}
	}
	if !slices.Equal(x.Args, y.Args) {
		diff = append(diff, "args")
	}
	if !maps.Equal(x.Env, y.Env) {
		diff = append(diff, "env")
	}
	if !maps.Equal(x.Headers, y.Headers) {
		diff = append(diff, "headers")
	}
	if x.URL != y.URL {
		diff = append(diff, "url")
	}
	if len(diff) > 0 {
		return strings.Join(diff, ",")
	}
	if a.State == "disabled" || b.State == "disabled" || hasLocal(a) || hasLocal(b) {
		return "local-policy"
	}
	return "equivalent"
}

func hasLocal(d declaration) bool {
	t := target{name: d.Harness}
	endpoint, env, h := t.fields()
	for k := range d.raw {
		if !slices.Contains([]string{"type", "command", "args", "transport", endpoint, env, h}, k) {
			return true
		}
	}
	return false
}

func (o options) inventory() ([]row, bool, error) {
	if o.action == "harnesses" {
		return o.harnesses()
	}
	ds, err := o.declarations()
	if err != nil {
		return nil, false, err
	}
	groups := map[string][]declaration{}
	var rows []row
	seen := map[[2]string]bool{}
	for _, d := range ds {
		if o.action == "paths" {
			rows = append(rows, d.row)
			continue
		}
		if o.action == "explain" && d.Name != o.names[0] {
			continue
		}
		key := [2]string{d.Name, d.Harness}
		if seen[key] {
			d.Effective = "shadowed"
		}
		seen[key] = true
		if d.Harness == "source" {
			d.Effective = "desired"
		}
		groups[d.Name] = append(groups[d.Name], d)
	}
	for _, name := range slices.Sorted(maps.Keys(groups)) {
		group := groups[name]
		if (o.duplicates || o.action == "duplicates" || o.action == "conflicts") && len(group) < 2 {
			continue
		}
		conflict := false
		for i := 1; i < len(group); i++ {
			c := compare(group[0], group[i])
			group[i].Comparison = c
			if c != "equivalent" && c != "identical" && c != "local-policy" {
				conflict = true
			}
		}
		if o.action == "conflicts" && !conflict {
			continue
		}
		for _, d := range group {
			if o.disabled && d.State != "disabled" {
				continue
			}
			if (o.action == "overlay" || o.action == "list" && !o.duplicates) && !o.all && d.Effective == "shadowed" {
				continue
			}
			if o.action == "explain" {
				d.Fields = slices.Sorted(maps.Keys(d.raw))
				d.Metrics = lastProbe(d)
				d.Metrics["precedence"] = "project over user (file view)"
				d.Metrics["enabled"] = d.State != "disabled" && d.State != "invalid"
				if d.State == "invalid" {
					delete(d.Metrics, "enabled")
				}
			}
			if o.action == "overlay" {
				d.Metrics = lastProbe(d)
			}
			if !o.origin && o.action == "list" {
				d.Origin = ""
			}
			rows = append(rows, d.row)
		}
	}
	if o.action == "explain" && len(rows) == 0 {
		return nil, false, errors.New("server not found")
	}
	return rows, o.action == "conflicts" && len(rows) > 0, nil
}

func matrix(out io.Writer, rows []row) {
	if len(rows) == 0 {
		return
	}
	cols := map[string]bool{}
	grid := map[string]map[string]string{}
	for _, r := range rows {
		cols[r.Harness] = true
		if grid[r.Name] == nil {
			grid[r.Name] = map[string]string{}
		}
		cell := r.Scope
		if r.State != "ok" {
			cell += "/" + r.State
		}
		if r.Effective == "shadowed" {
			cell += "/shadowed"
		}
		if prev := grid[r.Name][r.Harness]; prev != "" {
			cell = prev + "," + cell
		}
		grid[r.Name][r.Harness] = cell
	}
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	keys := slices.Sorted(maps.Keys(cols))
	fmt.Fprintln(w, "SERVER\t"+strings.ToUpper(strings.Join(keys, "\t")))
	for _, name := range slices.Sorted(maps.Keys(grid)) {
		fmt.Fprint(w, name)
		for _, h := range keys {
			v := grid[name][h]
			if v == "" {
				v = "-"
			}
			fmt.Fprint(w, "\t"+v)
		}
		fmt.Fprintln(w)
	}
	w.Flush()
}

func (o options) adopt(files []*file, record recorder) error {
	if len(files) != 2 {
		return errors.New("select a target distinct from the source")
	}
	dst, src := files[0], files[1]
	names := o.names
	if len(names) == 0 {
		names = slices.Sorted(maps.Keys(src.servers))
	}
	for _, name := range names {
		m, _ := src.servers[name].(object)
		s, err := src.decode(m)
		if err != nil {
			return fmt.Errorf("%s: missing or unsupported definition", name)
		}
		if m["enabled"] == false || m["disabled"] == true {
			return fmt.Errorf("%s: cannot implicitly activate disabled server", name)
		}
		old, exists := dst.servers[name].(object)
		if exists {
			current, err := dst.decode(old)
			if err != nil {
				return err
			}
			if reflect.DeepEqual(s, current) {
				continue
			}
			if !contains(o.resolve, name) {
				return fmt.Errorf("%s: conflicting source; select -resolve %s", name, name)
			}
		}
		v := dst.merge(old, s)
		if err := dst.set(name, v); err != nil {
			return err
		}
		r := record(dst, name, "import")
		r.Fields = changed(old, v)
		r.Origin = src.path
	}
	return nil
}

// overlay formats the cached state for a terminal status component.
func overlay(out io.Writer, rows []row) {
	var connected, tools, disabled, failed, unknown, drift int
	for _, r := range rows {
		if r.State == "changed" || r.State == "invalid" {
			drift++
		}
		if r.State == "disabled" {
			disabled++
			continue
		}
		switch r.Metrics["probe"] {
		case "connected":
			connected++
			tools += r.Metrics["tools"].(int)
		case "unmeasured", "stale", "unreadable":
			unknown++
		default:
			failed++
		}
	}
	fmt.Fprintf(out, "MCP · %d declarations · %d disabled · %d changed/invalid · last probes: %d connected (%d tools), %d failed, %d unknown\n", len(rows), disabled, drift, connected, tools, failed, unknown)
}
