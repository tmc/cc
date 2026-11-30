package main

import (
	"encoding/json"
	"errors"
	"flag"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/tmc/cc/ccpeer"
)

// hook runs as an agent lifecycle hook. It reads the hook's JSON input on
// stdin, counts unread mail in the mailboxes of bridges started by the
// same agent process, and prints the agent's hook output: a fixed reminder
// when there is mail, and an empty object otherwise. It never prints a
// message body.
func hook(args []string, stdin io.Reader, stdout io.Writer) error {
	fs := flag.NewFlagSet("hook", flag.ContinueOnError)
	mailboxRoot := fs.String("mailbox-root", "", "directory holding per-bridge mailboxes")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 || (fs.Arg(0) != "codex" && fs.Arg(0) != "agy") {
		return errors.New("usage: ccpeer hook [-mailbox-root DIR] codex|agy")
	}
	root, err := mailboxRootDir(*mailboxRoot)
	if err != nil {
		return err
	}
	var in map[string]any
	data, _ := io.ReadAll(io.LimitReader(stdin, 1<<20))
	json.Unmarshal(data, &in)
	unread := unreadForAncestors(root, ancestors(os.Getpid()))
	out := map[string]any{}
	if unread > 0 {
		switch fs.Arg(0) {
		case "codex":
			out = codexHookOutput(in)
		case "agy":
			out = agyHookOutput(in)
		}
	}
	enc := json.NewEncoder(stdout)
	enc.SetEscapeHTML(false)
	return enc.Encode(out)
}

// codexHookOutput answers Codex's Claude-style hook events.
func codexHookOutput(in map[string]any) map[string]any {
	event, _ := in["hook_event_name"].(string)
	switch event {
	case "UserPromptSubmit", "SessionStart", "PostToolUse":
		return map[string]any{"hookSpecificOutput": map[string]any{"hookEventName": event, "additionalContext": nudgeText}}
	case "Stop":
		if active, _ := in["stop_hook_active"].(bool); active {
			return map[string]any{}
		}
		return map[string]any{"decision": "block", "reason": nudgeText}
	}
	return map[string]any{}
}

// agyHookOutput answers Antigravity's PreInvocation event only. It never
// asks agy to continue or loop.
func agyHookOutput(in map[string]any) map[string]any {
	event, _ := in["hookEventName"].(string)
	if event != "PreInvocation" {
		return map[string]any{}
	}
	return map[string]any{"injectSteps": []any{
		map[string]any{"systemMessage": map[string]any{"systemMessage": nudgeText}},
	}}
}

// ancestors returns pid and its ancestors, nearest first.
func ancestors(pid int) map[int]bool {
	m := map[int]bool{}
	for i := 0; i < 32 && pid > 1 && !m[pid]; i++ {
		m[pid] = true
		out, err := exec.Command("ps", "-o", "ppid=", "-p", strconv.Itoa(pid)).Output()
		if err != nil {
			break
		}
		pid, err = strconv.Atoi(strings.TrimSpace(string(out)))
		if err != nil {
			break
		}
	}
	return m
}

// unreadForAncestors counts unread mail in mailboxes under root whose
// bridge is alive and was started by one of the given processes.
func unreadForAncestors(root string, anc map[int]bool) int {
	ents, err := os.ReadDir(root)
	if err != nil {
		return 0
	}
	total := 0
	for _, e := range ents {
		dir := filepath.Join(root, e.Name())
		data, err := os.ReadFile(filepath.Join(dir, "owner.json"))
		if err != nil {
			continue
		}
		var o mailboxOwner
		if json.Unmarshal(data, &o) != nil || !anc[o.HostPID] {
			continue
		}
		if !ccpeer.Alive(&ccpeer.Record{PID: o.PID, ProcStart: o.ProcStart}) {
			continue
		}
		mb, err := ccpeer.OpenMailbox(dir)
		if err != nil {
			continue
		}
		if n, err := mb.Unread(); err == nil {
			total += n
		}
	}
	return total
}
