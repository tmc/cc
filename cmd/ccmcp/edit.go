package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/pelletier/go-toml/v2"
	"github.com/pelletier/go-toml/v2/unstable"
	"github.com/tidwall/jsonc"
)

type file struct {
	target
	before, data []byte
	exists       bool
	servers      object
	nested       bool
}

func (t target) read() (*file, error) {
	if info, err := os.Stat(t.path); err == nil && !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s: expected regular file", t.path)
	}
	b, err := os.ReadFile(t.path)
	f := &file{target: t, before: b, data: b, exists: err == nil}
	if errors.Is(err, fs.ErrNotExist) {
		if t.key() != "mcp_servers" {
			f.data = []byte("{}\n")
		}
	} else if err != nil {
		return nil, err
	}
	doc, err := t.parse(f.data)
	if err != nil {
		return nil, err
	}
	f.servers, _ = doc[t.key()].(object)
	if t.name == "opencode" {
		// OpenCode 2 uses mcp.servers. Retain the v1 layout in existing files.
		f.nested = true
		for _, entry := range f.servers {
			if m, ok := entry.(object); ok && (m["type"] == "local" || m["type"] == "remote") {
				f.nested = false
			}
		}
		if v, exists := f.servers["servers"]; exists {
			m, ok := v.(object)
			if !ok || !f.nested && m["type"] == nil {
				return nil, fmt.Errorf("%s: ambiguous OpenCode layout", t.path)
			}
		}
		if f.nested {
			f.servers, _ = f.servers["servers"].(object)
		}
	}
	if f.servers == nil {
		f.servers = object{}
	}
	return f, nil
}

func (t target) parse(b []byte) (object, error) {
	doc := object{}
	var err error
	if t.key() == "mcp_servers" {
		err = toml.Unmarshal(b, &doc)
	} else {
		plain := jsonc.ToJSON(b)
		d := json.NewDecoder(bytes.NewReader(plain))
		d.UseNumber()
		if !json.Valid(plain) || !unique(d) {
			return nil, fmt.Errorf("%s: invalid JSON or duplicate key", t.path)
		}
		d = json.NewDecoder(bytes.NewReader(plain))
		d.UseNumber()
		err = d.Decode(&doc)
	}
	if err != nil || doc == nil {
		return nil, fmt.Errorf("%s: invalid configuration", t.path)
	}
	if v, ok := doc[t.key()]; ok {
		if _, ok := v.(object); !ok {
			return nil, fmt.Errorf("%s: expected %s object", t.path, t.key())
		}
	}
	return doc, nil
}

// unique rejects ambiguous keys before editing a syntactically valid document.
func unique(d *json.Decoder) bool {
	tok, err := d.Token()
	if err != nil {
		return false
	}
	if tok != json.Delim('{') && tok != json.Delim('[') {
		return true
	}
	seen := map[string]bool{}
	for d.More() {
		if tok == json.Delim('{') {
			k, _ := d.Token()
			key := k.(string)
			if seen[key] {
				return false
			}
			seen[key] = true
		}
		if !unique(d) {
			return false
		}
	}
	_, err = d.Token()
	return err == nil
}

func (f *file) set(name string, v object) error {
	old, _ := f.servers[name].(object)
	var b []byte
	var err error
	if f.key() == "mcp_servers" {
		b, err = editTOML(f.data, name, old, v)
	} else {
		path := []string{f.key(), name}
		if f.nested {
			path = []string{"mcp", "servers", name}
		}
		if v == nil {
			b, err = editJSON(f.data, path, nil, 1)
		} else if old == nil {
			b, err = editJSON(f.data, path, v, 1)
		} else {
			b = f.data
			for _, k := range changed(old, v) {
				b, err = editJSON(b, append(path, k), v[k], 1)
				if err != nil {
					break
				}
			}
		}
	}
	if err != nil {
		return fmt.Errorf("%s: %w", f.path, err)
	}
	// Compare the complete result, including all unrelated fields, with
	// the intended edit before admitting the bytes to the write plan.
	want, err := f.parse(f.data)
	if err != nil {
		return err
	}
	servers := maps.Clone(f.servers)
	if v == nil {
		delete(servers, name)
	} else {
		servers[name] = v
	}
	if f.nested {
		m, _ := want["mcp"].(object)
		if m == nil {
			m = object{}
			want["mcp"] = m
		}
		m["servers"] = servers
	} else {
		want[f.key()] = servers
	}
	got, err := f.parse(b)
	if err != nil {
		return err
	}
	x, e1 := json.Marshal(want)
	y, e2 := json.Marshal(got)
	if e1 != nil || e2 != nil || !bytes.Equal(x, y) {
		return fmt.Errorf("%s: edit would change unrelated settings", f.path)
	}
	f.data = b
	f.servers = got[f.key()].(object)
	if f.nested {
		f.servers = f.servers["servers"].(object)
	}
	return nil
}

func splice(b []byte, start, end int, value []byte) []byte {
	out := make([]byte, 0, len(b)+len(value))
	out = append(out, b[:start]...)
	out = append(out, value...)
	return append(out, b[end:]...)
}

// editJSON tracks offsets in a same-length, comment-free view of b.
func editJSON(b []byte, path []string, value any, depth int) ([]byte, error) {
	plain := jsonc.ToJSON(b)
	d := json.NewDecoder(bytes.NewReader(plain))
	if tok, _ := d.Token(); tok != json.Delim('{') {
		return nil, errors.New("expected object")
	}
	pos := int(d.InputOffset())
	first := true
	for d.More() {
		tok, err := d.Token()
		if err != nil {
			return nil, errors.New("invalid object key")
		}
		keyStart := pos + bytes.IndexByte(plain[pos:], '"')
		var raw json.RawMessage
		if d.Decode(&raw) != nil {
			return nil, errors.New("invalid object value")
		}
		end := int(d.InputOffset())
		if tok == path[0] {
			start := end - len(raw)
			if len(path) > 1 {
				inner, err := editJSON(b[start:end], path[1:], value, depth+1)
				if err != nil {
					return nil, err
				}
				return splice(b, start, end, inner), nil
			}
			if value == nil {
				if !first {
					comma := pos + bytes.IndexByte(plain[pos:keyStart], ',')
					return splice(splice(b, keyStart, end, nil), comma, comma+1, nil), nil
				} else if d.More() {
					comma := end + bytes.IndexByte(plain[end:], ',')
					return splice(splice(b, comma, comma+1, nil), keyStart, end, nil), nil
				} else if i := bytes.IndexByte(jsonc.ToJSON(append(bytes.Clone(b[end:len(b)-1]), '0')), ','); i >= 0 {
					return splice(splice(b, end+i, end+i+1, nil), keyStart, end, nil), nil
				}
				return splice(b, keyStart, end, nil), nil
			}
			data, err := json.Marshal(value)
			return splice(b, start, end, data), err
		}
		first = false
		pos = end
	}
	for i := len(path) - 1; i > 0; i-- {
		value = object{path[i]: value}
	}
	indent := strings.Repeat("  ", depth)
	data, err := json.MarshalIndent(value, indent, "  ")
	if err != nil {
		return nil, err
	}
	key, _ := json.Marshal(path[0])
	prefix := ","
	if first {
		prefix = ""
	}
	line := prefix + "\n" + indent + string(key) + ": " + string(data)
	if first {
		line += "\n" + strings.TrimSuffix(indent, "  ")
	}
	return splice(b, pos, pos, []byte(line)), nil
}

// editTOML uses parser offsets so table-looking text in a multiline
// string cannot be mistaken for a server. Keep all unowned expressions.
func editTOML(b []byte, name string, old, v object) ([]byte, error) {
	var p unstable.Parser
	p.Reset(b)
	var out bytes.Buffer
	var table []string
	at := 0
	fields := changed(old, v)
	header := false
	insert := func() error {
		add := object{}
		for _, k := range fields {
			if x, ok := v[k]; ok {
				add[k] = x
			}
		}
		if len(add) == 0 {
			return nil
		}
		return toml.NewEncoder(&out).SetTablesInline(true).Encode(add)
	}
	for p.NextExpression() {
		n := p.Expression()
		var keys []string
		start := 0
		for it := n.Key(); it.Next(); {
			if len(keys) == 0 {
				start = int(it.Node().Raw.Offset)
			}
			keys = append(keys, string(it.Node().Data))
		}
		isTable := n.Kind != unstable.KeyValue
		if isTable {
			table = keys
		} else {
			keys = slices.Concat(table, keys)
		}
		if len(keys) < 2 || keys[0] != "mcp_servers" || keys[1] != name {
			continue
		}
		if !isTable && len(keys) == 2 {
			return nil, errors.New("cannot edit inline server table")
		}
		if isTable {
			start = bytes.LastIndexByte(b[:start], '\n') + 1
			end := len(b)
			if i := bytes.IndexByte(b[start:], '\n'); i >= 0 {
				end = start + i + 1
			}
			if len(keys) == 2 && v != nil {
				header = true
				out.Write(b[at:end])
				at = end
				if b[end-1] != '\n' {
					out.WriteByte('\n')
				}
				if err := insert(); err != nil {
					return nil, err
				}
			} else if v == nil || slices.Contains(fields, keys[2]) {
				out.Write(b[at:start])
				at = end
			}
		} else if v == nil || slices.Contains(fields, keys[2]) {
			out.Write(b[at:start])
			at = int(n.Raw.Offset + n.Raw.Length)
			if at < len(b) && b[at] == '\n' {
				at++
			}
		}
	}
	if p.Error() != nil {
		return nil, errors.New("invalid TOML")
	}
	out.Write(b[at:])
	if !header && v != nil {
		if len(b) > 0 {
			if b[len(b)-1] != '\n' {
				out.WriteByte('\n')
			}
			out.WriteString("\n")
		}
		fmt.Fprintf(&out, "[mcp_servers.%s]\n", strconv.Quote(name))
		if err := insert(); err != nil {
			return nil, err
		}
	}
	return out.Bytes(), nil
}

func (f *file) modified() bool {
	return (f.exists || len(f.servers) > 0) && !bytes.Equal(f.before, f.data)
}

func (f *file) stale() error {
	b, err := os.ReadFile(f.path)
	if !f.exists && errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if !f.exists || err != nil || !bytes.Equal(b, f.before) {
		return fmt.Errorf("%s changed during planning", f.path)
	}
	return nil
}

// checkPath refuses a redirected target before any planned file is written.
func (f *file) checkPath() error {
	for _, p := range []string{filepath.Dir(f.path), f.path} {
		info, err := os.Lstat(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		if p == f.path && !info.Mode().IsRegular() || p != f.path && !info.IsDir() {
			return fmt.Errorf("%s: refusing redirected or nonregular target", p)
		}
	}
	return nil
}

func (f *file) save() error {
	dir := filepath.Dir(f.path)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	mode := fs.FileMode(0600)
	if f.exists {
		info, err := os.Lstat(f.path)
		if err != nil {
			return err
		}
		if !info.Mode().IsRegular() {
			return fmt.Errorf("%s: refusing to replace nonregular file", f.path)
		}
		mode = info.Mode().Perm()
	}
	tmp, err := os.CreateTemp(dir, ".ccmcp-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.Write(f.data); err == nil {
		err = tmp.Chmod(mode)
	}
	if e := tmp.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	if err = f.stale(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), f.path)
}
