package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"text/tabwriter"
	"time"

	"github.com/tmc/cc/ccpeer"
)

func main() {
	if err := run(context.Background(), os.Args[1:], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "ccpeer: %v\n", err)
		os.Exit(1)
	}
}

const usage = `usage:
	ccpeer list [-dir DIR] [-json] [-group]
	ccpeer send -dir DIR -socket-dir SOCKDIR -to TARGET [flags] [MESSAGE]
	ccpeer watch -dir DIR -socket-dir SOCKDIR [-name NAME]
	ccpeer mcp (-live | -dir DIR -socket-dir SOCKDIR) [-kind codex|agy] [-name NAME]
	ccpeer hook codex|agy`

func run(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	switch args[0] {
	case "list":
		return list(args[1:], stdout)
	case "send":
		return send(ctx, args[1:], stdin, stdout)
	case "watch":
		return watch(ctx, args[1:], stdout)
	case "mcp":
		return mcp(ctx, args[1:], stdin, stdout)
	case "hook":
		return hook(args[1:], stdin, stdout)
	}
	return fmt.Errorf("unknown command %q\n%s", args[0], usage)
}

func list(args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("list", flag.ContinueOnError)
	dir := fs.String("dir", "", "sessions directory (default ~/.claude/sessions)")
	asJSON := fs.Bool("json", false, "print records as NDJSON")
	group := fs.Bool("group", false, "group sessions by git repository")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *dir == "" {
		d, err := ccpeer.DefaultDir()
		if err != nil {
			return err
		}
		*dir = d
	}
	recs, readErr := ccpeer.ReadDir(*dir)
	if recs == nil && readErr != nil {
		return readErr
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetEscapeHTML(false)
		for _, r := range recs {
			v := struct {
				*ccpeer.Record
				Alive   bool   `json:"alive"`
				Address string `json:"address,omitempty"`
			}{r, ccpeer.Alive(r), r.Address()}
			if err := enc.Encode(v); err != nil {
				return err
			}
		}
		return readErr
	}
	tw := tabwriter.NewWriter(stdout, 0, 4, 2, ' ', 0)
	print := func(rs []*ccpeer.Record) {
		for _, r := range rs {
			alive := "dead"
			if ccpeer.Alive(r) {
				alive = "alive"
			}
			fmt.Fprintf(tw, "%d\t%s\t%s\t%s\t%s\t%s\n", r.PID, alive, r.Status, r.Name, r.Version, r.CWD)
		}
	}
	fmt.Fprintln(tw, "PID\tPROCESS\tSTATUS\tNAME\tVERSION\tCWD")
	if *group {
		groups := ccpeer.GroupByRepo(recs)
		keys := make([]string, 0, len(groups))
		for k := range groups {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			fmt.Fprintf(tw, "# %s\n", k)
			print(groups[k])
		}
	} else {
		print(recs)
	}
	if err := tw.Flush(); err != nil {
		return err
	}
	return readErr
}

// sandbox checks that dir and sockDir are private test locations, not the
// registry and socket directories live Claude Code sessions use. Live use
// is not approved yet. It returns the resolved socket paths of every
// session in the live registries; if a live registry cannot be read,
// sandbox refuses rather than guess.
func sandbox(dir, sockDir string) (map[string]bool, error) {
	if dir == "" || sockDir == "" {
		return nil, errors.New("-dir and -socket-dir are required: live sessions are off limits")
	}
	live, err := ccpeer.IsLiveRegistry(dir)
	if err != nil {
		return nil, err
	}
	if live {
		return nil, fmt.Errorf("refusing %s: it is the live session registry", dir)
	}
	socks, err := liveSockets()
	if err != nil {
		return nil, fmt.Errorf("refusing: %w", err)
	}
	dirs := ccpeer.ClaudeSocketDirs()
	for s := range socks {
		dirs = append(dirs, filepath.Dir(s))
	}
	rs, err := realpath(sockDir)
	if err != nil {
		return nil, err
	}
	for _, d := range dirs {
		rd, err := realpath(d)
		if err != nil {
			continue
		}
		if within(rs, rd) || within(rd, rs) {
			return nil, fmt.Errorf("refusing socket dir %s: it overlaps %s, where live sessions bind sockets", sockDir, d)
		}
	}
	return socks, nil
}

// realpath resolves symbolic links in the longest existing prefix of p.
func realpath(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	var rest []string
	for d := abs; ; d = filepath.Dir(d) {
		if r, err := filepath.EvalSymlinks(d); err == nil {
			return filepath.Join(append([]string{r}, rest...)...), nil
		}
		if d == filepath.Dir(d) {
			return abs, nil
		}
		rest = append([]string{filepath.Base(d)}, rest...)
	}
}

func within(p, dir string) bool {
	return p == dir || strings.HasPrefix(p, dir+string(filepath.Separator))
}

// liveSockets reads the live registries, $CLAUDE_CONFIG_DIR/sessions and
// ~/.claude/sessions, without changing them, and returns the resolved
// socket path of every record. It reads only the socket path, so a record
// the strict decoder would reject still counts. A registry or record it
// cannot read is an error.
func liveSockets() (map[string]bool, error) {
	var dirs []string
	if d, err := ccpeer.LiveRegistryDir(); err == nil {
		dirs = append(dirs, d)
	}
	if home, err := os.UserHomeDir(); err == nil {
		dirs = append(dirs, filepath.Join(home, ".claude", "sessions"))
	}
	m := make(map[string]bool)
	for _, d := range dirs {
		ents, err := os.ReadDir(d)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("live registry %s unreadable: %w", d, err)
		}
		for _, e := range ents {
			if !strings.HasSuffix(e.Name(), ".json") {
				continue
			}
			data, err := os.ReadFile(filepath.Join(d, e.Name()))
			if err != nil {
				return nil, fmt.Errorf("live record %s unreadable: %w", e.Name(), err)
			}
			var r struct {
				Sock string `json:"messagingSocketPath"`
			}
			if err := json.Unmarshal(data, &r); err != nil {
				return nil, fmt.Errorf("live record %s unreadable: %w", e.Name(), err)
			}
			if r.Sock != "" {
				p, err := realpath(r.Sock)
				if err != nil {
					return nil, err
				}
				m[p] = true
			}
		}
	}
	return m, nil
}

func send(ctx context.Context, args []string, stdin io.Reader, stdout io.Writer) error {
	fs := flag.NewFlagSet("send", flag.ContinueOnError)
	dir := fs.String("dir", "", "sessions directory of the target (must not be the live registry)")
	sockDir := fs.String("socket-dir", "", "directory the target's socket must be in")
	to := fs.String("to", "", "target: pid, session name or session id")
	from := fs.String("from", "", "reply address to claim, uds:<path>")
	name := fs.String("name", "", "sender name to claim")
	session := fs.String("session", "", "sender session id to claim")
	mode := fs.String("mode", "", `sender permission mode to claim: "bypass" or "prompting" (default: none)`)
	if err := fs.Parse(args); err != nil {
		return err
	}
	live, err := sandbox(*dir, *sockDir)
	if err != nil {
		return fmt.Errorf("send: %w", err)
	}
	if *to == "" {
		return errors.New("send: -to is required")
	}
	body := strings.Join(fs.Args(), " ")
	if body == "" {
		b, err := io.ReadAll(stdin)
		if err != nil {
			return fmt.Errorf("send: %w", err)
		}
		body = strings.TrimSuffix(string(b), "\n")
	}
	if body == "" {
		return errors.New("send: empty message")
	}
	recs, _ := ccpeer.ReadDir(*dir)
	target, err := findTarget(recs, *to)
	if err != nil {
		return fmt.Errorf("send: %w", err)
	}
	sock, err := realpath(target.MessagingSocketPath)
	if err != nil {
		return fmt.Errorf("send: %w", err)
	}
	rsd, err := realpath(*sockDir)
	if err != nil {
		return fmt.Errorf("send: %w", err)
	}
	if !within(sock, rsd) {
		return fmt.Errorf("send: refusing: target socket %s is outside -socket-dir", target.MessagingSocketPath)
	}
	if live[sock] {
		return fmt.Errorf("send: refusing: %s belongs to a live session", target.MessagingSocketPath)
	}
	env := &ccpeer.Envelope{From: *from, FromName: *name, FromSession: *session, FromMode: *mode, Body: body}
	id, err := ccpeer.SendEnvelope(ctx, *dir, target.MessagingSocketPath, env)
	if err != nil {
		return fmt.Errorf("send: %w", err)
	}
	fmt.Fprintf(stdout, "sent %s to pid %d\n", id, target.PID)
	return nil
}

func findTarget(recs []*ccpeer.Record, to string) (*ccpeer.Record, error) {
	pid, _ := strconv.Atoi(to)
	var match []*ccpeer.Record
	for _, r := range recs {
		if r.PID == pid || r.SessionID == to || r.Name == to {
			match = append(match, r)
		}
	}
	switch {
	case len(match) == 0:
		return nil, fmt.Errorf("no session %q", to)
	case len(match) > 1:
		return nil, fmt.Errorf("%d sessions match %q; use a pid", len(match), to)
	case match[0].MessagingSocketPath == "":
		return nil, fmt.Errorf("session %q has no socket", to)
	}
	return match[0], nil
}

// A watchEvent is one received message as watch prints it. Everything
// under claimed_* and body is what the sender said, unverified.
type watchEvent struct {
	Untrusted   bool         `json:"untrusted_peer_input"`
	Role        ccpeer.Role  `json:"auth_role"`
	Kind        string       `json:"kind"`
	MsgID       string       `json:"msg_id,omitempty"`
	ClaimedFrom string       `json:"claimed_from,omitempty"`
	ClaimedName string       `json:"claimed_name,omitempty"`
	ClaimedMode string       `json:"claimed_mode,omitempty"`
	Body        string       `json:"body,omitempty"`
	Frame       ccpeer.Frame `json:"frame,omitempty"`
}

func watch(ctx context.Context, args []string, stdout io.Writer) error {
	fs := flag.NewFlagSet("watch", flag.ContinueOnError)
	dir := fs.String("dir", "", "sessions directory to register in (must not be the live registry)")
	sockDir := fs.String("socket-dir", "", "directory to bind the socket in")
	name := fs.String("name", "ccpeer-watch", "session name to register")
	count := fs.Int("n", 0, "exit after N messages (0: run until interrupted)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if _, err := sandbox(*dir, *sockDir); err != nil {
		return fmt.Errorf("watch: %w", err)
	}
	pid := os.Getpid()
	sock := filepath.Join(*sockDir, fmt.Sprintf("%d.sock", pid))
	tok, err := ccpeer.NewToken()
	if err != nil {
		return err
	}
	start, err := ccpeer.ProcStart(pid)
	if err != nil {
		return fmt.Errorf("watch: %w", err)
	}
	srv, err := ccpeer.Listen(sock, ccpeer.ServerConfig{
		PeerToken: tok,
		OnError:   func(err error) { fmt.Fprintf(os.Stderr, "ccpeer: watch: %v\n", err) },
	})
	if err != nil {
		return fmt.Errorf("watch: %w", err)
	}
	defer srv.Close()
	keyPath, err := ccpeer.WriteKey(*dir, pid, sock, &ccpeer.Key{PeerToken: tok, ProcStart: start})
	if err != nil {
		return fmt.Errorf("watch: %w", err)
	}
	defer os.Remove(keyPath)
	now := time.Now().UnixMilli()
	rec := &ccpeer.Record{
		PID:                 pid,
		SessionID:           newSessionID(),
		CWD:                 mustGetwd(),
		StartedAt:           now,
		ProcStart:           start,
		PeerProtocol:        ccpeer.ProtocolVersion,
		Kind:                "interactive",
		Entrypoint:          "ccpeer",
		MessagingSocketPath: sock,
		Name:                *name,
		NameSource:          "user",
		NameSince:           now,
		Status:              "idle",
		UpdatedAt:           now,
	}
	if err := ccpeer.WriteRecord(*dir, rec); err != nil {
		return fmt.Errorf("watch: %w", err)
	}
	defer ccpeer.RemoveRecord(*dir, pid)
	fmt.Fprintf(os.Stderr, "ccpeer: watching %s as pid %d (%s)\n", sock, pid, rec.Address())

	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	enc := json.NewEncoder(stdout)
	enc.SetEscapeHTML(false)
	for n := 0; *count == 0 || n < *count; n++ {
		m, err := srv.Receive(ctx)
		if err != nil {
			if errors.Is(err, context.Canceled) {
				return nil
			}
			return fmt.Errorf("watch: %w", err)
		}
		ev := watchEvent{Untrusted: true, Role: m.Role, Frame: m.Frame}
		switch f := m.Frame.(type) {
		case *ccpeer.UserFrame:
			ev.Kind, ev.MsgID, ev.ClaimedFrom = "user", f.MsgID, f.From
			ev.Body = f.Message.Content
		case *ccpeer.ControlFrame:
			ev.Kind, ev.MsgID, ev.ClaimedFrom = "control:"+f.Action, f.MsgID, f.From
		}
		if e := m.Envelope; e != nil {
			ev.ClaimedFrom, ev.ClaimedName, ev.ClaimedMode, ev.Body = e.From, e.FromName, e.FromMode, e.Body
			ev.Frame = nil
		}
		if err := enc.Encode(ev); err != nil {
			return err
		}
	}
	return nil
}

func newSessionID() string { return ccpeer.NewMsgID() }

func mustGetwd() string {
	wd, err := os.Getwd()
	if err != nil {
		return "/"
	}
	return wd
}
