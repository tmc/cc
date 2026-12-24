package main

import (
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
)

var version = "dev"

type subcommandSpec struct {
	binary string
	args   []string
}

// subcommands maps command names and aliases to binaries and default args.
var subcommands = map[string]subcommandSpec{
	// Full names
	"cass":     {binary: "cass"},
	"msg":      {binary: "cmsg"},
	"replay":   {binary: "creplay"},
	"sid":      {binary: "mksid"},
	"history":  {binary: "cchistory"},
	"config":   {binary: "ccconfig"},
	"loc":      {binary: "ccloc"},
	"sessions": {binary: "ccsessions"},
	"browse":   {binary: "ccbrowse"},
	"render":   {binary: "ccrender"},
	"resume":   {binary: "ccresume"},
	"fmt":      {binary: "ccfmt"},
	"cat":      {binary: "cccat"},
	"stats":    {binary: "ccstats"},
	"tool":     {binary: "cctool"},
	"files":    {binary: "ccfiles"},
	"diff":     {binary: "ccdiff"},
	"distill":  {binary: "ccdistill"},
	"time":     {binary: "cctime"},
	"capture":  {binary: "cccapture"},
	"export":   {binary: "ccexport"},
	"redact":   {binary: "ccredact"},
	"specgate": {binary: "specgate"},
	"sync":     {binary: "ccsync"},
	"mcp":      {binary: "ccmcp"},
	"snapshot": {binary: "ccsnapshot"},
	"observe":  {binary: "ccobserve"},
	"lanes":    {binary: "cclanes"},
	"err":      {binary: "ccerr"},
	"hooks":    {binary: "cchooks"},
	"import":   {binary: "ccimport"},
	"peer":     {binary: "ccpeer"},
	"swarm":    {binary: "ccswarm"},
	"team":     {binary: "ccteam"},
	"spawn":    {binary: "ccspawn"},
	"inbox":    {binary: "ccinbox"},
	"task":     {binary: "cctask"},
	"agent":    {binary: "ccagent"},
	"approve":  {binary: "ccapprove"},
	"handoff":  {binary: "cchandoff"},
	"memory":   {binary: "ccmemory"},
	"goals":    {binary: "cass", args: []string{"goals"}},
	"skills":   {binary: "cass", args: []string{"skills"}},
	"requests": {binary: "cass", args: []string{"requests"}},
	"web":      {binary: "cass", args: []string{"web"}},

	// Short aliases
	"m":  {binary: "cmsg"},
	"r":  {binary: "creplay"},
	"s":  {binary: "mksid"},
	"h":  {binary: "cchistory"},
	"c":  {binary: "ccconfig"},
	"l":  {binary: "ccloc"},
	"ss": {binary: "ccsessions"},
	"t":  {binary: "ccteam"},
	"sp": {binary: "ccspawn"},
	"in": {binary: "ccinbox"},
	"tk": {binary: "cctask"},
	"ag": {binary: "ccagent"},
	"ap": {binary: "ccapprove"},
	"ho": {binary: "cchandoff"},
	"mm": {binary: "ccmemory"},
}

func resolveSubcommand(name string) (subcommandSpec, bool) {
	spec, ok := subcommands[name]
	return spec, ok
}

func main() {
	if len(os.Args) < 2 {
		usage(os.Stdout)
		os.Exit(2)
	}

	cmd := os.Args[1]
	args := os.Args[2:]

	switch cmd {
	case "help", "--help", "-h":
		os.Exit(runHelp(args))
		return

	case "version", "--version", "-v":
		printVersion(os.Stdout)
		return
	}

	// Look up subcommand
	spec, ok := resolveSubcommand(cmd)
	if !ok {
		fmt.Fprintf(os.Stderr, "cctl: unknown command %q\n", cmd)
		fmt.Fprintf(os.Stderr, "Run 'cctl help' for usage.\n")
		os.Exit(2)
	}

	os.Exit(runSubcommand(spec.binary, append(spec.args, args...)))
}

func runSubcommand(binary string, args []string) int {
	// Try to find binary in PATH first
	path, err := exec.LookPath(binary)
	if err != nil {
		// Try relative to cctl binary
		self, err := os.Executable()
		if err == nil {
			path = filepath.Join(filepath.Dir(self), binary)
			if _, err := os.Stat(path); err != nil {
				path = ""
			}
		}
	}

	if path == "" {
		fmt.Fprintf(os.Stderr, "cctl: subcommand %q not found\n", binary)
		fmt.Fprintf(os.Stderr, "Try: go install github.com/tmc/cc/cmd/%s@latest\n", binary)
		return 2
	}

	// Execute subcommand
	cmd := exec.Command(path, args...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	if err := cmd.Run(); err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok {
			return exitErr.ExitCode()
		}
		fmt.Fprintf(os.Stderr, "cctl: %v\n", err)
		return 1
	}

	return 0
}

func runHelp(args []string) int {
	if len(args) == 0 {
		usage(os.Stdout)
		return 0
	}
	spec, ok := resolveSubcommand(args[0])
	if !ok {
		fmt.Fprintf(os.Stderr, "cctl: unknown command %q\n", args[0])
		fmt.Fprintf(os.Stderr, "Run 'cctl help' for usage.\n")
		return 2
	}
	return runSubcommand(spec.binary, append(spec.args, "--help"))
}

func usage(w io.Writer) {
	fmt.Fprint(w, `cctl - Claude Code Utilities

Usage:
  cctl <command> [options] [args]

Commands:
  cass         Show the cass CLI
  msg, m       Format stdin as Claude messages
  replay, r    Replay Claude Code sessions in TUI
  sid, s       Generate session IDs
  history, h   Search session history
  config, c    Manage configuration
  loc, l       Show agent cache location
  sessions, ss List recent sessions
  browse       Browse sessions in a read-only TUI
  render       Render a session transcript in the pager
  resume       Find and resume a recent session
  fmt          Format session transcripts
  cat          Filter and display session entries
  stats        Report token usage and tool counts
  tool         Extract tool-use details
  files        Extract file operations
  diff         Show file changes from sessions
  distill      Turn session histories into SFT records
  time         Show event timeline
  capture      Capture API traffic
  export       Export session records
  redact       Redact transcripts
  specgate     Check a spec against a reviewer report
  sync         Preview harness configuration changes
  mcp          Manage MCP servers across harnesses
  snapshot     Snapshot harness sessions or MCP configurations
  observe      Stream session events to observers
  lanes        List worktrees, gates and live agents
  err          Find errors and retries
  hooks        Report coding-agent hook configuration
  import       Convert Claude Code sessions to Gemini format
  peer         Exchange messages between Claude Code sessions
  swarm        Inspect multi-agent swarms and teams
  team, t      Manage agent teams
  spawn, sp    Spawn Claude Code agents
  inbox, in    Read/write agent inbox messages
  task, tk     Manage persistent tasks
  agent, ag    Inspect agent status
  approve, ap  Handle approval workflows
  handoff, ho  Build cross-tool session handoff prompt
  memory, mm   List and read auto-memory files
  goals        Show goal-mode objectives indexed by cass
  skills       Look up which sessions used a skill
  requests     Show indexed API request breakdown
  web          Show the cass web UI
  help         Show help for a command
  version      Show version information

Examples:
  echo "Hello" | cctl msg
  cctl sid
  cctl history -since 24h "error"
  cctl team -create review
  echo "Review PR" | cctl inbox -team review -to reviewer
  cctl handoff -from session.jsonl -to gemini

Run 'cctl help <command>' for more information on a specific command.
`)
}

func printVersion(w io.Writer) {
	fmt.Fprintf(w, "cctl version %s\n", version)
	fmt.Fprintln(w, "\nSubcommands:")
	names := make([]string, 0, len(subcommands))
	for name := range subcommands {
		if len(name) == 1 {
			continue
		}
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		spec := subcommands[name]
		if path, err := exec.LookPath(spec.binary); err == nil {
			fmt.Fprintf(w, "  %-10s %s\n", name, path)
		} else {
			fmt.Fprintf(w, "  %-10s (not installed)\n", name)
		}
	}
}
