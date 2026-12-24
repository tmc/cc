package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/tmc/cc/ccpaths"
)

func main() {
	log.SetFlags(0)
	log.SetPrefix("ccobserve: ")
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx); err != nil && !errors.Is(err, context.Canceled) {
		log.Fatal(err)
	}
}

func run(ctx context.Context) error {
	var action string
	args := os.Args[1:]
	if len(args) > 0 && args[0] == "daemon" {
		if len(args) < 2 {
			return errors.New(daemonUsage)
		}
		action, args = args[1], args[2:]
		switch action {
		case "install", "print", "run":
		case "status", "start", "stop", "uninstall":
			if len(args) != 0 {
				return errors.New(daemonUsage)
			}
			return daemon(ctx, action, nil)
		default:
			return errors.New(daemonUsage)
		}
	}
	var sel selection
	flag.StringVar(&sel.harness, "harness", "", "follow only claude or codex")
	flag.StringVar(&sel.dir, "dir", "", "follow events recorded in this working directory")
	flag.BoolVar(&sel.list, "list", false, "list recent sessions and exit")
	flag.BoolVar(&sel.pick, "pick", false, "choose from a numbered session list")
	flag.IntVar(&sel.n, "n", 20, "number of sessions for -list or -pick")
	flag.Func("session", "session ID, unique prefix (repeatable), or latest", func(id string) error {
		if id == "" {
			return errors.New("empty session ID")
		}
		sel.ids = append(sel.ids, id)
		return nil
	})
	htmlPath := flag.String("html", "", "write one session as a standalone HTML report")
	repo := flag.String("repo", "", "read Git checkpoint notes and diffs from this repository for -html")
	replay := flag.Bool("replay", false, "read existing history once and exit")
	interval := flag.Duration("interval", 0, "full rescan interval (default 1m with FSEvents, 3s otherwise)")
	timeout := flag.Duration("timeout", 30*time.Second, "time limit per command")
	checkpoint := flag.String("checkpoint", "", "run git-checkpoint on live Stop events with this exact working directory")
	eventName := flag.String("event", "", "deliver only this event to stdout or -hook")
	var hooks []string
	flag.Func("hook", "observer executable reading one event on stdin (repeatable)", func(name string) error {
		path, err := exec.LookPath(name)
		if err == nil {
			path, err = filepath.Abs(path)
		}
		if err == nil {
			hooks = append(hooks, path)
		}
		return err
	})
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: ccobserve [flags] [file.jsonl | directory ...]")
		fmt.Fprintln(os.Stderr, daemonUsage)
		flag.PrintDefaults()
	}
	if err := flag.CommandLine.Parse(args); err != nil {
		return err
	}
	if *repo != "" && *htmlPath == "" {
		return errors.New("-repo requires -html")
	}
	if *htmlPath != "" && (action != "" || *checkpoint != "" || len(hooks) > 0 || *eventName != "" || sel.list) {
		return errors.New("-html requires an unfiltered history without hooks or checkpoints")
	}
	if sel.harness == "claude-code" {
		sel.harness = "claude"
	}
	if sel.harness != "" && sel.harness != "claude" && sel.harness != "codex" {
		return errors.New("-harness must be claude or codex")
	}
	if sel.n < 1 {
		return errors.New("-n must be positive")
	}
	if sel.list && (sel.pick || action != "" || *replay || *checkpoint != "" || len(hooks) > 0) {
		return errors.New("-list only displays sessions and cannot run observers")
	}
	if (sel.list || sel.pick) && len(sel.ids) > 0 {
		return errors.New("-session cannot be combined with -list or -pick")
	}
	if sel.dir != "" {
		dir, err := filepath.Abs(sel.dir)
		if err != nil {
			return err
		}
		sel.dir = dir
	}
	if action != "" && (*replay || (len(hooks) == 0 && *checkpoint == "")) {
		return errors.New("daemon requires a live -hook or -checkpoint")
	}
	switch *eventName {
	case "", "SessionStart", "UserPromptSubmit", "PostToolUse", "PostToolUseFailure", "Stop":
	default:
		return fmt.Errorf("unknown event %q", *eventName)
	}
	if *interval < 0 || *timeout <= 0 {
		return errors.New("interval must be non-negative and timeout must be positive")
	}
	if *checkpoint != "" {
		if *replay {
			return errors.New("-checkpoint requires live events")
		}
		dir, err := filepath.Abs(*checkpoint)
		if err != nil {
			return err
		}
		info, err := os.Stat(dir)
		if err != nil {
			return err
		}
		if !info.IsDir() {
			return fmt.Errorf("%s: checkpoint path must be a directory", dir)
		}
		*checkpoint = dir
		if _, err := exec.LookPath("git-checkpoint"); err != nil {
			return err
		}
	}
	roots, err := sessionRoots(flag.Args(), sel.harness)
	if err != nil {
		return err
	}
	if sel.list || sel.pick || len(sel.ids) > 0 {
		roots, err = sel.choose(ctx, roots)
		if err != nil || sel.list {
			return err
		}
	}
	if *htmlPath != "" {
		if len(roots) != 1 || filepath.Ext(roots[0]) != ".jsonl" {
			return errors.New("-html requires one session, use -pick, -session or a JSONL file")
		}
		return render(ctx, roots[0], *repo, *htmlPath, sel)
	}
	if action == "print" || action == "install" {
		argv := []string{"daemon", "run", "-interval", interval.String(), "-timeout", timeout.String()}
		if sel.dir != "" {
			argv = append(argv, "-dir", sel.dir)
		}
		if sel.harness != "" {
			argv = append(argv, "-harness", sel.harness)
		}
		if *checkpoint != "" {
			argv = append(argv, "-checkpoint", *checkpoint)
		}
		if *eventName != "" {
			argv = append(argv, "-event", *eventName)
		}
		for _, h := range hooks {
			argv = append(argv, "-hook", h)
		}
		return daemon(ctx, action, append(argv, roots...))
	}
	if action == "run" {
		log.SetFlags(log.LstdFlags)
	}
	var failed bool
	w := watcher{emit: func(h event) {
		if !sel.matches(h.Agent, h.CWD) {
			return
		}
		h.Replay = *replay
		report := func(err error) {
			if err != nil {
				log.Printf("%s at %s:%d: %v", h.Event, h.Path, h.Offset, err)
				failed = true
			}
		}
		if *checkpoint != "" && h.Event == "Stop" && sameDir(*checkpoint, h.CWD) {
			desc, err := json.Marshal(h.position)
			if err != nil {
				report(err)
			} else {
				report(invoke(ctx, *timeout, *checkpoint, nil, "git-checkpoint", "create", "--note", "-m", string(desc)))
			}
		}
		if *eventName != "" && *eventName != h.Event {
			return
		}
		if len(hooks) == 0 {
			if *checkpoint == "" {
				report(json.NewEncoder(os.Stdout).Encode(h))
			}
			return
		}
		data, err := json.Marshal(h)
		if err != nil {
			report(err)
			return
		}
		data = append(data, '\n')
		for _, hook := range hooks {
			report(invoke(ctx, *timeout, "", data, hook))
		}
	}}

	if *replay {
		if err := w.scan(ctx, roots, false); err != nil {
			return err
		}
		if failed {
			return errors.New("delivery failed")
		}
		return nil
	}
	return w.follow(ctx, roots, *interval, action == "run")
}

const daemonUsage = "usage: ccobserve daemon {print|install} [flags] [paths...] | {status|start|stop|uninstall}"

func invoke(ctx context.Context, timeout time.Duration, dir string, data []byte, name string, args ...string) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	prepareCommand(cmd)
	cmd.Stdin = bytes.NewReader(data)
	cmd.Stderr = os.Stderr
	cmd.WaitDelay = time.Second
	if dir != "" {
		cmd.Stdout = os.Stderr
	}
	if err := cmd.Run(); err != nil {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

func sessionRoots(roots []string, harness string) ([]string, error) {
	if len(roots) == 0 {
		for _, name := range []string{"claude", "codex"} {
			if harness != "" && harness != name {
				continue
			}
			root, err := ccpaths.SessionsRoot(name)
			if err != nil {
				return nil, err
			}
			if _, err := os.Stat(root); !os.IsNotExist(err) {
				roots = append(roots, root)
			}
		}
	}
	if len(roots) == 0 {
		return nil, errors.New("no session directories found")
	}
	for i, root := range roots {
		path, err := filepath.Abs(root)
		if err != nil {
			return nil, err
		}
		path, err = filepath.EvalSymlinks(path)
		if err != nil {
			return nil, err
		}
		info, err := os.Stat(path)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() && (!info.Mode().IsRegular() || filepath.Ext(path) != ".jsonl") {
			return nil, fmt.Errorf("%s: expected directory or JSONL file", path)
		}
		roots[i] = path
	}
	return roots, nil
}

// An agent can record the physical path while the user supplied a symlink.
// Always execute in the configured directory, never in a path from the log.
func sameDir(want, got string) bool {
	if !filepath.IsAbs(got) {
		return false
	}
	if want == got {
		return true
	}
	a, err := os.Stat(want)
	if err != nil {
		return false
	}
	b, err := os.Stat(got)
	return err == nil && os.SameFile(a, b)
}
