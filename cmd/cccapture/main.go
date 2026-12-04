package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

func main() {
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "hook":
			hook(os.Args[2:])
			return
		case "status":
			if err := status(os.Args[2:]); err != nil {
				fmt.Fprintln(os.Stderr, "cccapture status:", err)
				os.Exit(1)
			}
			return
		}
	}
	fmt.Fprintln(os.Stderr, "usage: cccapture hook AGENT EVENT | cccapture status [-json] [-cwd DIR] [-session ID]")
	os.Exit(2)
}

func captureDir() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	if !filepath.IsAbs(dir) {
		return "", errors.New("relative user config directory")
	}
	return filepath.Join(dir, "cc", "capture"), nil
}
