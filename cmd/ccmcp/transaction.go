package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

func digest(b []byte) string { return fmt.Sprintf("%x", sha256.Sum256(b)) }
func homeDir(variable, def string) string {
	if d := os.Getenv(variable); d != "" {
		return filepath.Join(d, "ccmcp")
	}
	return filepath.Join(os.Getenv("HOME"), def, "ccmcp")
}
func stateDir() string  { return homeDir("XDG_STATE_HOME", ".local/state") }
func configDir() string { return homeDir("XDG_CONFIG_HOME", ".config") }

type transaction struct {
	ID, Action, Status, Created string
	Entries                     []change
	Rows                        []row
}
type change struct {
	Path, Input, Output string
	Before, After       []byte
	Exists, Write       bool
}

func privateWrite(path string, b []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".state-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.Write(b); err == nil {
		err = tmp.Sync()
	}
	if e := tmp.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
func journal() string { return filepath.Join(stateDir(), "transactions") }
func (t *transaction) save() error {
	b, err := json.Marshal(t)
	if err != nil {
		return err
	}
	return privateWrite(filepath.Join(journal(), t.ID+".json"), b)
}
func loadPlan(id string) (transaction, error) {
	var t transaction
	if id == "" || filepath.Base(id) != id || strings.ContainsAny(id, "/\\") {
		return t, errors.New("invalid plan ID")
	}
	b, err := os.ReadFile(filepath.Join(journal(), id+".json"))
	if err != nil {
		return t, err
	}
	if json.Unmarshal(b, &t) != nil || t.ID != id {
		return t, errors.New("invalid transaction")
	}
	return t, nil
}
func (o options) commit(files []*file, rows []row) ([]row, bool, error) {
	now := time.Now().UTC()
	t := transaction{ID: now.Format("20060102T150405.000000000Z"), Created: now.Format(time.RFC3339), Action: o.action, Status: "planned", Rows: rows}
	written := false
	seen := map[string]bool{}
	for _, f := range files {
		path, err := filepath.Abs(f.path)
		if err != nil {
			return nil, false, err
		}
		if seen[path] {
			return nil, false, fmt.Errorf("duplicate target %s", path)
		}
		seen[path] = true
		if err := f.stale(); err != nil {
			return nil, false, err
		}
		c := change{Path: path, Exists: f.exists, Input: digest(f.before), Write: f.modified()}
		if c.Write || o.action == "snapshot" {
			if err := f.checkPath(); err != nil {
				return nil, false, err
			}
			c.Before = f.before
			c.After = f.data
			c.Output = digest(c.After)
			written = true
		}
		t.Entries = append(t.Entries, c)
	}
	if !written {
		return rows, false, nil
	}
	if o.action == "snapshot" {
		t.Status = "snapshot"
	}
	for i := range rows {
		rows[i].Plan = t.ID
	}
	if err := t.save(); err != nil {
		return nil, false, err
	}
	if o.action == "snapshot" || o.action == "plan" {
		return t.report(), false, nil
	}
	if err := t.apply(false); err != nil {
		return t.report(), false, err
	}
	if o.action == "sync" {
		for i := range rows {
			rows[i].State = "synced"
		}
	}
	return rows, false, nil
}
func (t transaction) report() []row {
	rows := []row{{Name: t.Action, State: t.Status, Plan: t.ID, Fields: []string{t.Created}}}
	for _, e := range t.Entries {
		if !e.Write && t.Action != "snapshot" {
			rows = append(rows, row{Name: filepath.Base(e.Path), Origin: e.Path, State: "input", Plan: t.ID, Metrics: object{"input": e.Input, "existed": e.Exists}})
			continue
		}
		rows = append(rows, row{Name: filepath.Base(e.Path), Origin: e.Path, State: t.Status, Plan: t.ID, Metrics: object{"input": e.Input, "output": e.Output, "existed": e.Exists}})
	}
	return append(rows, t.Rows...)
}

// apply preflights the entire set. A partial transaction can resume or
// roll back only if every affected path still matches a known image.
func (t *transaction) apply(reverse bool) error {
	if reverse {
		if t.Status != "applied" && t.Status != "applying" && t.Status != "rolling-back" {
			return errors.New("transaction is not reversible")
		}
	} else if t.Status != "planned" && t.Status != "applying" {
		return errors.New("transaction is not pending")
	}
	type operation struct {
		f      *file
		remove bool
	}
	var ops []operation
	for _, e := range t.Entries {
		if reverse && !e.Write {
			continue
		}
		current, err := os.ReadFile(e.Path)
		exists := err == nil
		if err != nil && !os.IsNotExist(err) {
			return err
		}
		before := e.Exists == exists && digest(current) == e.Input
		after := exists && digest(current) == e.Output
		if !e.Write {
			if !before {
				return fmt.Errorf("%s changed since planning", e.Path)
			}
			continue
		}
		if digest(e.Before) != e.Input || digest(e.After) != e.Output {
			return errors.New("damaged transaction")
		}
		if reverse && before && t.Status != "applied" || !reverse && after && t.Status == "applying" {
			continue
		}
		if reverse && !after || !reverse && !before {
			return fmt.Errorf("%s changed since planning", e.Path)
		}
		f := &file{target: target{path: e.Path}, exists: exists, before: current, data: e.After}
		if err := f.checkPath(); err != nil {
			return err
		}
		if reverse {
			f.data = e.Before
		}
		ops = append(ops, operation{f, reverse && !e.Exists})
	}
	t.Status = "applying"
	if reverse {
		t.Status = "rolling-back"
		slices.Reverse(ops)
	}
	if err := t.save(); err != nil {
		return err
	}
	for _, op := range ops {
		if op.remove {
			if err := op.f.stale(); err != nil {
				return err
			}
			if err := os.Remove(op.f.path); err != nil {
				return err
			}
		} else if err := op.f.save(); err != nil {
			return err
		}
	}
	t.Status = "applied"
	if reverse {
		t.Status = "rolled-back"
	}
	return t.save()
}
func (o options) transactions() ([]row, bool, error) {
	if o.action == "history" {
		entries, err := os.ReadDir(journal())
		if os.IsNotExist(err) {
			return nil, false, nil
		}
		if err != nil {
			return nil, false, err
		}
		var rows []row
		for _, e := range entries {
			if !strings.HasSuffix(e.Name(), ".json") {
				continue
			}
			t, err := loadPlan(strings.TrimSuffix(e.Name(), ".json"))
			if err != nil {
				return nil, false, err
			}
			rows = append(rows, t.report()[0])
		}
		slices.Reverse(rows)
		return rows, false, nil
	}
	t, err := loadPlan(o.names[0])
	if err != nil {
		return nil, false, err
	}
	err = t.apply(o.action == "rollback")
	return t.report(), false, err
}

// Only entries created from an absent target by an applied sync are
// candidates. A later local edit invalidates ownership.
func (o options) prune(files []*file, record recorder) error {
	if !files[0].exists {
		return errors.New("cannot prune without a source file")
	}
	entries, err := os.ReadDir(journal())
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	owned := map[[2]string][]byte{}
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		t, err := loadPlan(strings.TrimSuffix(entry.Name(), ".json"))
		if err != nil {
			return err
		}
		if t.Status != "applied" {
			continue
		}
		for _, c := range t.Entries {
			if !c.Write {
				continue
			}
			for _, f := range files[1:] {
				path, _ := filepath.Abs(f.path)
				if path != c.Path {
					continue
				}
				prev, err := f.serverMap(c.Before)
				if err != nil {
					return err
				}
				next, err := f.serverMap(c.After)
				if err != nil {
					return err
				}
				for name := range prev {
					if next[name] == nil {
						delete(owned, [2]string{path, name})
					}
				}
				for name, m := range next {
					key := [2]string{path, name}
					before, _ := json.Marshal(prev[name])
					after, _ := json.Marshal(m)
					if bytes.Equal(before, after) {
						continue
					}
					if (t.Action == "plan" || t.Action == "sync") && (prev[name] == nil || bytes.Equal(owned[key], before)) {
						owned[key] = after
					} else {
						delete(owned, key)
					}
				}
			}
		}
	}
	for _, f := range files[1:] {
		path, _ := filepath.Abs(f.path)
		for _, name := range sortedKeys(f.servers) {
			if _, ok := files[0].servers[name]; ok {
				continue
			}
			b, _ := json.Marshal(f.servers[name])
			if !bytes.Equal(owned[[2]string{path, name}], b) {
				continue
			}
			if err := f.set(name, nil); err != nil {
				return err
			}
			record(f, name, "prune").Origin = path
		}
	}
	return nil
}

func (f *file) serverMap(b []byte) (object, error) {
	if len(b) == 0 {
		return nil, nil
	}
	doc, err := f.parse(b)
	if err != nil {
		return nil, err
	}
	m, _ := doc[f.key()].(object)
	if f.nested {
		m, _ = m["servers"].(object)
	}
	return m, nil
}
