package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// openSidechain opens one direct or workflow child of the indexed parent.
// Pin each directory before descending so a rename cannot redirect the read.
func openSidechain(parent, child string) (*os.File, error) {
	if !fs.ValidPath(child) || strings.ContainsAny(child, "\\\x00") {
		return nil, errors.New("invalid sidechain path")
	}
	parts := strings.Split(child, "/")
	name := parts[len(parts)-1]
	direct := len(parts) == 2
	workflow := len(parts) == 4 && parts[1] == "workflows" && strings.HasPrefix(name, "agent-")
	if parts[0] != "subagents" || !direct && !workflow || !strings.HasSuffix(name, ".jsonl") || strings.HasPrefix(name, "agent-acompact") {
		return nil, errors.New("invalid sidechain layout")
	}
	session, ok := strings.CutSuffix(filepath.Base(parent), ".jsonl")
	if !ok || !filepath.IsLocal(session) || session == "." {
		return nil, errors.New("invalid sidechain parent")
	}
	dir, err := os.OpenRoot(filepath.Dir(parent))
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	for _, component := range append([]string{session}, parts[:len(parts)-1]...) {
		info, err := dir.Lstat(component)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("sidechain component %q is not a directory", component)
		}
		next, err := dir.OpenRoot(component)
		if err != nil {
			return nil, err
		}
		defer next.Close()
		actual, err := next.Stat(".")
		if err != nil {
			return nil, err
		}
		if !os.SameFile(info, actual) {
			return nil, errors.New("sidechain directory changed during open")
		}
		dir = next
	}
	info, err := dir.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errors.New("sidechain is not a regular file")
	}
	f, err := dir.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	actual, err := f.Stat()
	if err != nil || !os.SameFile(info, actual) {
		f.Close()
		return nil, errors.New("sidechain file changed during open")
	}
	return f, nil
}
