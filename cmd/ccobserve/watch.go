package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"time"

	"github.com/tmc/cc"
)

type file struct {
	info    fs.FileInfo
	tail    *cc.Tail
	skip    int64
	session session
}

type watcher struct {
	live  bool
	files map[string]*file
	emit  func(event)
}

// Record only sizes at startup. Load old context lazily when a file grows.
func (w *watcher) scan(ctx context.Context, roots []string, baseline bool) error {
	if w.files == nil {
		w.files = make(map[string]*file)
	}
	seen := make(map[string]*file)
	for _, root := range roots {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if errors.Is(err, fs.ErrNotExist) && path != root {
				return nil
			}
			if err != nil {
				return err
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if d.IsDir() || !d.Type().IsRegular() || filepath.Ext(path) != ".jsonl" || seen[path] != nil {
				return nil
			}
			info, err := d.Info()
			if errors.Is(err, fs.ErrNotExist) && path != root {
				return nil
			}
			if err != nil {
				return err
			}
			err = w.poll(ctx, path, info, baseline)
			seen[path] = w.files[path]
			if err != nil && w.live && ctx.Err() == nil {
				log.Printf("skipping file: %v", err)
				return nil
			}
			return err
		})
		if err != nil {
			return err
		}
	}
	w.files = seen
	return nil
}

// A rewrite cannot be distinguished from a replay of old events.
func (f *file) reset(path string, info fs.FileInfo) {
	log.Printf("%s changed, skipping replacement through byte %d", path, info.Size())
	f.tail.Reset()
	*f = file{tail: f.tail, info: info, skip: info.Size()}
}

func (w *watcher) poll(ctx context.Context, path string, info fs.FileInfo, baseline bool) error {
	f := w.files[path]
	if f == nil {
		t, err := cc.NewTail(path)
		if err != nil {
			return err
		}
		f = &file{tail: t}
		if baseline {
			f.skip = info.Size()
		}
	}
	w.files[path] = f
	if f.info != nil {
		if !os.SameFile(info, f.info) || info.Size() < f.info.Size() || info.ModTime().Before(f.info.ModTime()) {
			f.reset(path, info)
			return nil
		}
		if info.Size() == f.info.Size() && info.ModTime().Equal(f.info.ModTime()) {
			return nil
		}
	}
	if baseline {
		f.info = info
		return nil
	}
	u, err := f.tail.Poll(ctx)
	if errors.Is(err, cc.ErrTailInvalid) && f.info != nil {
		f.reset(path, info)
		return nil
	}
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if len(u.EndOffsets) != len(u.Entries) {
		return fmt.Errorf("%s: expected append-only JSONL", path)
	}
	f.info = info
	for i, e := range u.Entries {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		end := u.EndOffsets[i]
		f.session.observe(path, end, e, func(h event) {
			if end > f.skip {
				w.emit(h)
			}
		})
	}
	return nil
}

func (w *watcher) follow(ctx context.Context, roots []string, interval time.Duration, background bool) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	w.live = true
	events := changes(ctx, roots)
	if err := w.scan(ctx, roots, true); err != nil {
		return err
	}
	if interval == 0 {
		interval = 3 * time.Second
		if events != nil {
			interval = time.Minute
		}
	}
	if background {
		log.Printf("ready, watching %d files, notifications=%t, rescan=%s", len(w.files), events != nil, interval)
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case path, ok := <-events:
			if !ok {
				events = nil
				if interval > 3*time.Second {
					ticker.Reset(3 * time.Second)
				}
			}
			if path != "" {
				info, err := os.Lstat(path)
				if err == nil && info.Mode().IsRegular() {
					err = w.poll(ctx, path, info, false)
				}
				if err != nil && !os.IsNotExist(err) {
					log.Print(err)
				}
				continue
			}
		case <-ticker.C:
		}
		if err := w.scan(ctx, roots, false); err != nil && ctx.Err() == nil {
			log.Printf("rescan: %v", err)
		}
	}
}
