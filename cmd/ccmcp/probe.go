package main

import (
	"encoding/json"
	"errors"

	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/tmc/cc/internal/mcpprobe"
	"github.com/tmc/tokencount/anthropictokenizer"
)

var tokenizer = sync.OnceValues(anthropictokenizer.NewCounter)

type sample struct {
	Time       string
	State      string
	Definition string
	Result     mcpprobe.Result
	Tokens     map[string]int
}

func (d declaration) logPath() string {
	return filepath.Join(stateDir(), "probes", digest([]byte(d.Origin+"\x00"+d.Name))+".json")
}
func (d declaration) fingerprint() string {
	b, _ := json.Marshal(d.value)
	return digest(b)
}
func (d declaration) samples() ([]sample, error) {
	b, err := os.ReadFile(d.logPath())
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var samples []sample
	if json.Unmarshal(b, &samples) != nil {
		return nil, errors.New("invalid probe history")
	}
	return samples, nil
}

func lastProbe(d declaration) object {
	m := object{"probe": "unmeasured"}
	samples, err := d.samples()
	if err != nil {
		m["probe"] = "unreadable"
		return m
	}
	if len(samples) == 0 {
		return m
	}
	last := samples[len(samples)-1]
	m["time"] = last.Time
	if last.Definition != d.fingerprint() {
		m["probe"] = "stale"
		return m
	}
	m["probe"] = last.State
	if last.State == "connected" {
		m["tools"] = len(last.Result.Tools)
	}
	return m
}

func (d declaration) measure(dir string, timeout time.Duration) (sample, error) {
	s := sample{Time: time.Now().UTC().Format(time.RFC3339Nano), Definition: d.fingerprint(), State: "connected"}
	result, err := mcpprobe.Probe(d.value, timeout, dir)
	s.Result = result
	if err != nil {
		s.State = err.Error()
		return s, nil
	}
	c, err := tokenizer()
	if err != nil {
		return s, err
	}
	s.Tokens = map[string]int{}
	for name, schema := range result.Schemas {
		s.Tokens[name] = c.Count(string(schema))
	}
	return s, nil
}

func (d declaration) enabled(name string) bool {
	allow, deny := filterKeys(d.Harness)
	if d.State == "disabled" {
		return false
	}
	if allow == "" {
		return true
	}
	var a, b []string
	if v, ok := d.raw[allow]; ok {
		raw, _ := json.Marshal(v)
		if json.Unmarshal(raw, &a) != nil || !slices.Contains(a, name) {
			return false
		}
	}
	raw, _ := json.Marshal(d.raw[deny])
	return json.Unmarshal(raw, &b) == nil && !slices.Contains(b, name)
}

func (o options) runtime() ([]row, bool, error) {
	live := o.action == "probe" || o.action == "bench"
	var ds []declaration
	if o.harness == "" && !o.all && live {
		fs, err := o.files()
		if err != nil {
			return nil, false, err
		}
		f := fs[0]
		m, _ := f.servers[o.names[0]].(object)
		s, err := f.decode(m)
		if err != nil {
			return nil, false, err
		}
		if m["enabled"] == false || m["disabled"] == true {
			return nil, false, errors.New("server disabled")
		}
		r := o.result(f, o.names[0], "ok")
		r.Origin = f.path
		ds = []declaration{{r, s, m}}
	} else {
		all, err := o.declarations()
		if err != nil {
			return nil, false, err
		}
		seen := map[[2]string]bool{}
		for _, d := range all {

			if len(o.names) > 0 && o.names[0] != d.Name {
				continue
			}
			key := [2]string{d.Name, d.Harness}
			if seen[key] {
				continue
			}
			seen[key] = true
			if live && !o.global && d.Scope != "project" {
				continue
			}
			ds = append(ds, d)
		}
	}
	if len(ds) == 0 && len(o.names) > 0 {
		return nil, false, errors.New("no matching server")
	}
	root, err := o.root()
	if err != nil {
		return nil, false, err
	}
	var rows []row
	failed := false
	counts := map[string]int{}
	for _, d := range ds {
		history, err := d.samples()
		if err != nil {
			return nil, false, err
		}
		samples := history
		if live {
			if d.State == "invalid" || d.State == "disabled" {
				rows = append(rows, d.row)
				failed = failed || d.State == "invalid"
				continue
			}
			n := 1
			if o.action == "bench" {
				n = o.trials
			}
			samples = nil
			for range n {
				s, err := d.measure(root, o.timeout)
				if err != nil {
					return nil, false, err
				}
				samples = append(samples, s)
			}
			history = append(history, samples...)
			if len(history) > 100 {
				history = history[len(history)-100:]
			}
			b, err := json.Marshal(history)
			if err != nil {
				return nil, false, err
			}
			if err := privateWrite(d.logPath(), b); err != nil {
				return nil, false, err
			}
		}
		if len(samples) == 0 {
			r := d.row
			r.State = "unmeasured"
			rows = append(rows, r)
			continue
		}
		if o.action == "tools" || o.action == "budget" {
			s := samples[len(samples)-1]
			r := d.row
			if s.Definition != d.fingerprint() {
				r.State = "stale"
				rows = append(rows, r)
				continue
			}
			if s.State != "connected" {
				r.State = s.State
				rows = append(rows, r)
				failed = true
				continue
			}
			tokens, enabled, total := 0, 0, 0
			for _, name := range s.Result.Tools {
				if !strings.Contains(strings.ToLower(name), strings.ToLower(o.search)) {
					continue
				}
				counts[name]++
				total += s.Tokens[name]
				active := d.enabled(name)
				if active {
					tokens += s.Tokens[name]
					enabled++
				}
				if o.action == "tools" {
					item := r
					item.State = "enabled"
					if !active {
						item.State = "disabled"
					}
					item.Tools = []string{name}
					item.Fields = []string{name}
					item.Metrics = object{"schema_tokens": s.Tokens[name], "measured": s.Time}
					rows = append(rows, item)
				}
			}
			if o.action == "budget" {
				r.State = "measured"
				r.Metrics = object{"tools": len(s.Result.Tools), "enabled": enabled, "schema_tokens": total, "enabled_schema_tokens": tokens, "measured": s.Time}
				rows = append(rows, r)
			}
			continue
		}
		for _, s := range samples {
			r := d.row
			r.State = s.State
			r.Metrics = object{"time": s.Time, "authentication": s.Result.Auth, "startup_ns": s.Result.Startup, "handshake_ns": s.Result.Handshake}
			if s.State == "connected" {
				r.Tools = s.Result.Tools
				r.Metrics["protocol"] = s.Result.Protocol
				r.Metrics["discovery_ns"] = s.Result.Discovery
				r.Metrics["resources"] = s.Result.Resources
				r.Metrics["prompts"] = s.Result.Prompts
			} else if live {
				failed = true
			}
			if o.action == "logs" && s.Definition != d.fingerprint() {
				r.Fields = []string{"previous definition"}
			}
			rows = append(rows, r)
		}
	}
	if o.duplicates && o.action == "tools" {
		rows = slices.DeleteFunc(rows, func(r row) bool { return len(r.Tools) == 1 && counts[r.Tools[0]] < 2 })
	}

	return rows, failed, nil
}
