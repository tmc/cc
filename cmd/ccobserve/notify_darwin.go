package main

import (
	"context"
	"log"
	"path/filepath"
	"strings"
	"time"

	"github.com/tmc/apple/x/fswatch"
)

// Each notification is a hint. Tail checks the file and committed offset.
// Never use a stream path to expand the set of configured roots.
func changes(ctx context.Context, roots []string) <-chan string {
	stream, err := fswatch.Watch(ctx, roots, fswatch.Options{FileEvents: true, Latency: 200 * time.Millisecond, IgnoreDotGit: true})
	if err != nil {
		log.Printf("FSEvents unavailable, polling: %v", err)
		return nil
	}
	c := make(chan string)
	go func() {
		defer close(c)
		defer stream.Close()
		for batch := range stream.Events() {
			for _, e := range batch {
				p := filepath.Clean(e.Path)
				if e.Flags.Has(fswatch.MustScanSubDirs) {
					p = ""
				} else if filepath.Ext(p) != ".jsonl" || !inRoots(p, roots) {
					continue
				}
				select {
				case c <- p:
				case <-ctx.Done():
					return
				}
				if p == "" {
					break
				}
			}
		}
	}()
	return c
}

func inRoots(path string, roots []string) bool {
	for _, root := range roots {
		if path == root || strings.HasPrefix(path, strings.TrimSuffix(root, "/")+"/") {
			return true
		}
	}
	return false
}
