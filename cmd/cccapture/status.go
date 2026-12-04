package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/tmc/cc/cccapture"
)

func status(args []string) error {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	asJSON := fs.Bool("json", false, "print a JSON decision")
	cwd := fs.String("cwd", "", "session working directory")
	id := fs.String("session", "", "session ID")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("unexpected argument")
	}
	var in struct {
		CWD       string `json:"cwd"`
		SessionID string `json:"session_id"`
		Workspace struct {
			CurrentDir string `json:"current_dir"`
		} `json:"workspace"`
	}
	stat, err := os.Stdin.Stat()
	if err != nil {
		return err
	}
	var data []byte
	if stat.Mode()&os.ModeCharDevice == 0 {
		data, err = readInput(os.Stdin)
		if err != nil {
			return err
		}
	}
	if len(data) == 0 {
		in.CWD, err = os.Getwd()
		if err != nil {
			return err
		}
	} else {
		if err := json.Unmarshal(data, &in); err != nil {
			return errors.New("invalid status input")
		}
		if in.CWD == "" {
			in.CWD = in.Workspace.CurrentDir
		}
	}
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "cwd":
			in.CWD = *cwd
		case "session":
			in.SessionID = *id
		}
	})
	dir, err := captureDir()
	if err != nil {
		return err
	}
	decision, err := cccapture.Lookup(filepath.Join(dir, "state.json"), in.SessionID, in.CWD)
	if err != nil {
		return err
	}
	if *asJSON {
		return json.NewEncoder(os.Stdout).Encode(decision)
	}
	state := "off"
	if decision.Capture {
		state = "on"
	}
	_, err = fmt.Fprintf(os.Stdout, "capture %s (%s)\n", state, decision.Reason)
	return err
}
