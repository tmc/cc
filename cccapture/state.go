package cccapture

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sync"

	"github.com/tmc/cc/ccfs"
)

// State is a snapshot of the session and directory toggles. OpenState reads
// a fresh snapshot. SetSession and SetPath also refresh it on success.
// The zero value has no toggles and can be passed to Decide.
type State struct {
	path string
	mu   sync.RWMutex
	data stateData
}

type stateData struct {
	Sessions map[string]bool `json:"sessions,omitempty"`
	Paths    map[string]bool `json:"paths,omitempty"`
}

// OpenState reads path. A missing file means there are no toggles. The file
// and its parent directory are created only when a toggle is written.
func OpenState(path string) (*State, error) {
	if path == "" {
		return nil, errors.New("empty capture state path")
	}
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	data, err := readState(path)
	if err != nil {
		return nil, err
	}
	return &State{path: path, data: data}, nil
}

func readState(path string) (stateData, error) {
	var data stateData
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		// An existing but dangling link is an unreadable policy.
		if _, statErr := os.Lstat(path); errors.Is(statErr, os.ErrNotExist) {
			return data, nil
		}
	}
	if err != nil {
		return data, err
	}
	defer f.Close()

	dec := json.NewDecoder(f)
	dec.DisallowUnknownFields() // refuse to overwrite toggles from a newer format
	var saved *stateData
	if err := dec.Decode(&saved); err != nil {
		return data, fmt.Errorf("decode capture state: %w", err)
	}
	if saved == nil {
		return data, errors.New("null capture state")
	}
	if err := dec.Decode(new(any)); err != io.EOF {
		return data, errors.New("trailing data in capture state")
	}
	if _, ok := saved.Sessions[""]; ok {
		return data, errors.New("empty session id in capture state")
	}
	data.Sessions = saved.Sessions
	data.Paths = make(map[string]bool, len(saved.Paths))
	for dir, on := range saved.Paths {
		dir, err := rulePath(dir)
		if err != nil {
			return data, err
		}
		if prev, ok := data.Paths[dir]; !ok || prev {
			data.Paths[dir] = on // conflicting aliases favor off
		}
	}
	return data, nil
}

// SetSession sets a toggle for the native session ID across agents. Concurrent
// updates are serialized, including updates by other processes.
func (s *State) SetSession(id string, on bool) error {
	if id == "" {
		return errors.New("empty session id")
	}
	return s.update(func(d *stateData) {
		if d.Sessions == nil {
			d.Sessions = make(map[string]bool)
		}
		d.Sessions[id] = on
	})
}

// SetPath sets a toggle for an absolute directory and its descendants. Symlinks
// are resolved for existing paths. A missing path keeps its cleaned spelling.
func (s *State) SetPath(dir string, on bool) error {
	dir, err := rulePath(dir)
	if err != nil {
		return err
	}
	return s.update(func(d *stateData) {
		if d.Paths == nil {
			d.Paths = make(map[string]bool)
		}
		// A toggle replaces any previous spelling of this directory.
		if id, ok := directoryID(dir); ok {
			for other := range d.Paths {
				if oid, found := directoryID(other); found && oid == id {
					delete(d.Paths, other)
				}
			}
		}
		d.Paths[dir] = on
	})
}

func rulePath(dir string) (string, error) {
	if !filepath.IsAbs(dir) {
		return "", errors.New("capture directory must be absolute")
	}
	p, err := filepath.EvalSymlinks(dir)
	if errors.Is(err, os.ErrNotExist) {
		return filepath.Clean(dir), nil
	}
	return p, err
}

func (s *State) update(change func(*stateData)) error {
	if s.path == "" {
		return errors.New("missing capture state path")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := os.MkdirAll(filepath.Dir(s.path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(s.path+".lock", os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := ccfs.LockFile(f); err != nil {
		return err
	}
	data, err := readState(s.path)
	if err != nil {
		return err
	}
	change(&data)
	if err := writeState(s.path, func(w io.Writer) error {
		return json.NewEncoder(w).Encode(data)
	}); err != nil {
		return err
	}
	s.data = data
	return nil
}

// writeState publishes a private file only after the full snapshot is synced.
func writeState(path string, write func(io.Writer) error) error {
	tmp, err := os.CreateTemp(filepath.Dir(path), ".state-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := write(tmp); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}
