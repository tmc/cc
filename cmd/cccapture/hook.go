package main

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/tmc/cc/cccapture"
)

const maxInput = 1 << 20

func readInput(r io.Reader) ([]byte, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxInput+1))
	if err == nil && len(data) > maxInput {
		err = errors.New("input exceeds 1 MiB")
	}
	return data, err
}

// hook runs in its own command process. Returning from main ends even a
// worker blocked in a filesystem call or waiting for the agent to close stdin.
func hook(args []string) {
	// Let a quick input failure use the rest of the hook budget for
	// logging. Even a timed-out input leaves time to open the log.
	const timeout = 750 * time.Millisecond
	deadline := time.Now().Add(2 * timeout)
	done := make(chan string, 1)
	go func() { done <- appendHook(args, os.Stdin) }()

	var reason string
	select {
	case reason = <-done:
		if reason == "" {
			return
		}
	case <-time.After(timeout):
		reason = "timeout"
	}

	logged := make(chan struct{})
	go func() {
		logFailure(reason)
		close(logged)
	}()
	select {
	case <-logged:
	case <-time.After(time.Until(deadline)):
	}
}

// appendHook returns a fixed diagnostic, safe to log even when the payload
// contains a prompt, tool output, or arbitrary user-supplied paths.
func appendHook(args []string, stdin io.Reader) string {
	if len(args) != 2 || (args[0] != "claude-code" && args[0] != "codex") {
		return "invalid hook arguments"
	}
	data, err := readInput(stdin)
	if err != nil {
		return "cannot read hook input"
	}
	var in struct {
		SessionID  string `json:"session_id"`
		Transcript string `json:"transcript_path"`
		CWD        string `json:"cwd"`
		Event      string `json:"hook_event_name"`
	}
	if json.Unmarshal(data, &in) != nil || in.SessionID == "" || in.Transcript == "" ||
		in.CWD == "" || (in.Event != "" && args[1] != in.Event) {
		return "invalid hook input"
	}
	dir, err := captureDir()
	if err != nil {
		return "cannot locate capture directory"
	}
	decision, err := cccapture.Lookup(filepath.Join(dir, "state.json"), in.SessionID, in.CWD)
	if err != nil {
		return "cannot read capture policy"
	}
	if !decision.Capture {
		return ""
	}
	spool := cccapture.Spool{Dir: filepath.Join(dir, "spool")}
	if err := spool.Append(cccapture.Event{
		Agent: args[0], Event: args[1], SessionID: in.SessionID,
		Transcript: in.Transcript, CWD: in.CWD,
	}); err != nil {
		return "cannot append capture event"
	}
	return ""
}

func logFailure(reason string) {
	dir, err := captureDir()
	if err != nil || os.MkdirAll(dir, 0700) != nil {
		return
	}
	log, err := os.OpenFile(filepath.Join(dir, "hook.log"),
		os.O_WRONLY|os.O_CREATE|os.O_APPEND|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
	if err != nil {
		return
	}
	defer log.Close()
	if st, err := log.Stat(); err == nil && st.Mode().IsRegular() {
		log.WriteString(time.Now().UTC().Format(time.RFC3339) + " " + reason + "\n")
	}
}
