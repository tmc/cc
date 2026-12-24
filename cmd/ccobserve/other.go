//go:build !darwin

package main

import (
	"context"
	"errors"
	"os/exec"
)

func changes(context.Context, []string) <-chan string { return nil }

func daemon(context.Context, string, []string) error {
	return errors.New("daemon management requires macOS")
}

func prepareCommand(*exec.Cmd) {}
