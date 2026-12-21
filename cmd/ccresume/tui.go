package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/mattn/go-isatty"
	"github.com/tmc/cc"
	"github.com/tmc/cc/ccgit"
	"github.com/tmc/cc/ccpaths"
	"github.com/tmc/cc/internal/resumetui"
)

// isTerminalFn is a seam for testing the non-TTY guard on -i.
var isTerminalFn = func(fd uintptr) bool {
	return isatty.IsTerminal(fd)
}

func runInteractive() error {
	if !isTerminalFn(os.Stdin.Fd()) || !isTerminalFn(os.Stderr.Fd()) {
		return fmt.Errorf("-i requires a terminal")
	}

	dir, err := cleanDirectory(*dirFlag)
	if err != nil {
		return err
	}
	harness, err := cleanHarness(*harnessFlag)
	if err != nil {
		return err
	}
	since, err := ccpaths.ParseDuration(*sinceFlag)
	if err != nil {
		return fmt.Errorf("invalid duration: %w", err)
	}
	if flagExplicitlySet("sort") && *sortFlag != "relevance" && *sortFlag != "recency" {
		return fmt.Errorf("invalid -sort %q (want relevance or recency)", *sortFlag)
	}

	query := strings.Join(flag.Args(), " ")
	// When -i is set, do not hijack the picker with stale clipboard contents
	// unless the user explicitly passed -clip=true.
	if query == "" && flagExplicitlySet("clip") && *clipFlag {
		if out, err := exec.Command("pbpaste").Output(); err == nil {
			query = strings.TrimSpace(string(out))
		}
	}

	cwd, _ := os.Getwd()
	if resolved, err := filepath.EvalSymlinks(cwd); err == nil {
		cwd = resolved
	}
	var curGitCommon, curBranch string
	if cur, err := ccgit.ResolveGitContext(""); err == nil {
		curGitCommon = cur.GitCommonDir
		curBranch = cur.Branch
	}

	sortMode := resumetui.SortRecency
	sortExplicit := flagExplicitlySet("sort")
	if sortExplicit && *sortFlag == "relevance" {
		sortMode = resumetui.SortRelevance
	}

	splitKind := detectSplitKind()
	cfg := resumetui.Config{
		InitialQuery:     query,
		Since:            since,
		Harness:          harness,
		Dir:              dir,
		CurrentDir:       cwd,
		CurrentGitCommon: curGitCommon,
		CurrentBranch:    curBranch,
		IncludeSubagents: *subagentsFlag,
		Sort:             sortMode,
		SortExplicit:     sortExplicit,
		Has:              strings.TrimSpace(*hasFlag),
		Cmd:              strings.TrimSpace(*cmdFlag),
		Result:           strings.TrimSpace(*resultFlag),
		Wrote:            strings.TrimSpace(*wroteFlag),
		PrintOnly:        *printCmdFlag,
		NoColor:          *noColorFlag || os.Getenv("NO_COLOR") != "",
		CanSplit:         splitKind != "",
		SplitKind:        splitKind,
	}

	backend := &tuiBackend{sidSide: *sidSideFlag}
	action, err := resumetui.Run(context.Background(), backend, cfg)
	// Always release cached SQLite handles before exec or exit.
	closeAntigravityDBPool()
	if err != nil {
		return err
	}
	return executeInteractiveAction(action, *printCmdFlag)
}

func detectSplitKind() string {
	if os.Getenv("ITERM_SESSION_ID") != "" {
		return "iterm2"
	}
	if os.Getenv("TMUX") != "" {
		return "tmux"
	}
	return ""
}

func executeInteractiveAction(action resumetui.Action, printOnly bool) error {
	switch action.Kind {
	case resumetui.ActionNone:
		return nil

	case resumetui.ActionPrint:
		if action.Command != "" {
			fmt.Println(action.Command)
		}
		return nil

	case resumetui.ActionResume:
		if printOnly {
			if action.Command != "" {
				fmt.Println(action.Command)
			}
			return nil
		}
		bin, args := resumeInvocation(indexEntryFromSession(action.Session))
		target := action.TargetDir
		if action.UseCurrentDir {
			target = ""
		}
		return execAgent(bin, args, target)

	case resumetui.ActionFork:
		if printOnly {
			if action.Command != "" {
				fmt.Println(action.Command)
			}
			return nil
		}
		bin, args, ok := forkInvocation(indexEntryFromSession(action.Session))
		if !ok {
			return fmt.Errorf("fork not supported for harness %q", action.Session.Harness)
		}
		target := action.TargetDir
		if action.UseCurrentDir {
			target = ""
		}
		return execAgent(bin, args, target)

	case resumetui.ActionSplit:
		return launchInSplit(action.Command)

	case resumetui.ActionOpen:
		return openTarget(action.OpenPath)

	case resumetui.ActionJumpPane:
		if action.PaneID == "" {
			return fmt.Errorf("no iTerm2 pane bound to session")
		}
		cmd := exec.Command("it2", "session", "focus", action.PaneID)
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		return cmd.Run()

	default:
		return nil
	}
}

func indexEntryFromSession(s resumetui.Session) cc.IndexEntry {
	return cc.IndexEntry{
		SessionID:   s.ID,
		FullPath:    s.FullPath,
		ProjectPath: s.ProjectPath,
		GitBranch:   s.GitBranch,
		FirstPrompt: s.FirstPrompt,
		Summary:     s.Summary,
		IsSidechain: s.IsSubagent,
	}
}

// execAgent replaces the current process with bin after changing to projectPath,
// ensuring clean TTY/signal ownership and zero orphan wrapper processes.
func execAgent(bin string, args []string, projectPath string) error {
	if projectPath != "" {
		if err := os.Chdir(projectPath); err != nil {
			return fmt.Errorf("chdir %s: %w", projectPath, err)
		}
	}
	binPath, err := exec.LookPath(bin)
	if err != nil {
		return fmt.Errorf("lookup %s: %w", bin, err)
	}
	argv := append([]string{bin}, args...)
	return syscall.Exec(binPath, argv, os.Environ())
}

func launchInSplit(command string) error {
	if command == "" {
		return fmt.Errorf("empty command for split launch")
	}
	switch detectSplitKind() {
	case "iterm2":
		out, err := exec.Command("it2", "session", "split", "-q").Output()
		if err != nil {
			return fmt.Errorf("it2 session split: %w", err)
		}
		sid := strings.TrimSpace(string(out))
		if sid == "" {
			return fmt.Errorf("it2 session split returned empty session id")
		}
		cmd := exec.Command("it2", "session", "send-text", sid, command)
		cmd.Stderr = os.Stderr
		return cmd.Run()
	case "tmux":
		cmd := exec.Command("tmux", "split-window", "-h", command)
		cmd.Stderr = os.Stderr
		return cmd.Run()
	default:
		return fmt.Errorf("split launch requires iTerm2 ($ITERM_SESSION_ID) or tmux ($TMUX)")
	}
}

func openTarget(target string) error {
	target = strings.TrimSpace(target)
	if target == "" {
		return fmt.Errorf("nothing to open")
	}
	if strings.HasPrefix(target, "http://") || strings.HasPrefix(target, "https://") {
		return exec.Command("open", target).Run()
	}
	if editor := strings.TrimSpace(os.Getenv("EDITOR")); editor != "" {
		parts := strings.Fields(editor)
		args := append(parts[1:], target)
		cmd := exec.Command(parts[0], args...)
		cmd.Stdin = os.Stdin
		cmd.Stdout = os.Stdout
		cmd.Stderr = os.Stderr
		return cmd.Run()
	}
	return exec.Command("open", target).Run()
}
