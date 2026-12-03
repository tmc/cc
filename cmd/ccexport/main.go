package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/tmc/cc/ccotel"
)

func main() {
	if err := run(os.Args[1:], os.Stderr); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		fmt.Fprintln(os.Stderr, "ccexport:", err)
		os.Exit(1)
	}
}

func run(args []string, stderr io.Writer) error {
	fs := flag.NewFlagSet("ccexport", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dir := fs.String("o", "", "new output directory for spans.ndjson and linked items.ndjson")
	mode := fs.String("content", "none", "content mode: none, inline, or linked")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: ccexport -o DIR [-content none|inline|linked] SESSION_FILE")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 || *dir == "" {
		return errors.New("usage: ccexport -o DIR [-content none|inline|linked] SESSION_FILE")
	}
	switch *mode {
	case "none", "inline", "linked":
	default:
		return fmt.Errorf("unknown content mode %q", *mode)
	}
	dst := filepath.Clean(*dir)
	if _, err := os.Lstat(dst); err == nil {
		return fmt.Errorf("output already exists: %s", dst)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	// Stage both files on the destination filesystem. On failure, existing
	// exports stay intact and no published span refers to a partial item file.
	stage, err := os.MkdirTemp(filepath.Dir(dst), ".ccexport-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(stage)
	spans, err := os.OpenFile(filepath.Join(stage, "spans.ndjson"), os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return err
	}
	var items *os.File
	var itemWriter io.Writer
	if *mode == "linked" {
		items, err = os.OpenFile(filepath.Join(stage, "items.ndjson"), os.O_CREATE|os.O_WRONLY, 0600)
		if err != nil {
			spans.Close()
			return err
		}
		itemWriter = items
	}
	err = ccotel.ExportFile(context.Background(), fs.Arg(0), ccotel.ContentMode(*mode), spans, itemWriter)
	err = errors.Join(err, spans.Close())
	if items != nil {
		err = errors.Join(err, items.Close())
	}
	if err != nil {
		return err
	}
	return os.Rename(stage, dst)
}
