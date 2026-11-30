package ccpeer

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// MaxSocketPath is the longest socket path, in bytes, Claude Code binds.
const MaxSocketPath = 103

// ClaudeSocketDirs returns the directories Claude Code may bind session
// sockets in, most likely first: cc-socks under $XDG_RUNTIME_DIR, under
// $CLAUDE_CODE_TMPDIR, under the system temporary directory, and
// /tmp/cc-socks-<uid>, the fallback for paths longer than
// [MaxSocketPath]. Tools use it to stay away from live sockets.
func ClaudeSocketDirs() []string {
	var dirs []string
	for _, base := range []string{os.Getenv("XDG_RUNTIME_DIR"), os.Getenv("CLAUDE_CODE_TMPDIR"), os.TempDir()} {
		if base != "" {
			dirs = append(dirs, filepath.Join(base, "cc-socks"))
		}
	}
	return append(dirs, fmt.Sprintf("/tmp/cc-socks-%d", os.Getuid()))
}

// A Role says which token a connection authenticated with.
type Role string

const (
	RoleNone  Role = ""      // no auth line, or authentication not required
	RolePeer  Role = "peer"  // the key file's peerToken: another session
	RoleChild Role = "child" // the child token: a process the session started
)

// A Message is a frame received by a [Server].
//
// Everything in it comes from the sending process and is untrusted input.
// Role is the only field the server verified. Envelope, when set, is parsed
// from the frame's content; its From, FromName and FromMode are claims the
// sender made about itself.
type Message struct {
	Role     Role
	Frame    Frame     // *UserFrame or *ControlFrame
	Envelope *Envelope // nil unless Frame is a *UserFrame whose content is an envelope
}

// A ServerConfig configures a [Server].
type ServerConfig struct {
	// PeerToken authenticates other sessions. It is published in the
	// session's key file.
	PeerToken Token

	// ChildToken, if set, authenticates the session's own child
	// processes. Claude Code passes it in CLAUDE_CODE_MESSAGING_TOKEN.
	ChildToken Token

	// AllowUnauthenticated accepts connections that send no valid auth
	// line. Their messages have Role RoleNone.
	AllowUnauthenticated bool

	// FirstLineTimeout bounds how long a connection may take to send its
	// first complete line. Zero means 5 seconds.
	FirstLineTimeout time.Duration

	// OnError, if set, is called for each rejected connection or line.
	// Errors never include a token.
	OnError func(error)
}

// A Server is a session inbox listening on a Unix socket.
type Server struct {
	path string
	cfg  ServerConfig
	ln   *net.UnixListener
	msgs chan *Message
	done chan struct{}
	once sync.Once
	wg   sync.WaitGroup

	mu    sync.Mutex
	conns map[net.Conn]bool
}

// Listen creates the socket's directory with mode 0700 if needed, binds
// path with mode 0600, and starts accepting connections. A socket file at
// path that no process is listening on is removed first.
func Listen(path string, cfg ServerConfig) (*Server, error) {
	if len(path) > MaxSocketPath {
		return nil, fmt.Errorf("listen: socket path is %d bytes, limit %d", len(path), MaxSocketPath)
	}
	if !cfg.AllowUnauthenticated && !cfg.PeerToken.Valid() {
		return nil, errors.New("listen: no valid peer token")
	}
	if cfg.FirstLineTimeout == 0 {
		cfg.FirstLineTimeout = 5 * time.Second
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, fmt.Errorf("listen: %w", err)
	}
	if fi, err := os.Lstat(path); err == nil {
		if fi.Mode().Type() != os.ModeSocket {
			return nil, fmt.Errorf("listen: %s exists and is not a socket", path)
		}
		if c, err := net.Dial("unix", path); err == nil {
			c.Close()
			return nil, fmt.Errorf("listen: %s is in use", path)
		}
		os.Remove(path)
	}
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, fmt.Errorf("listen: %w", err)
	}
	if err := os.Chmod(path, 0o600); err != nil {
		ln.Close()
		return nil, fmt.Errorf("listen: %w", err)
	}
	s := &Server{
		path:  path,
		cfg:   cfg,
		ln:    ln,
		msgs:  make(chan *Message, 64),
		done:  make(chan struct{}),
		conns: make(map[net.Conn]bool),
	}
	s.wg.Add(1)
	go s.accept()
	return s, nil
}

// Path returns the socket path.
func (s *Server) Path() string { return s.path }

// Receive returns the next message, waiting until one arrives, ctx is
// done, or the server is closed.
func (s *Server) Receive(ctx context.Context) (*Message, error) {
	select {
	case m := <-s.msgs:
		return m, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	case <-s.done:
		select {
		case m := <-s.msgs:
			return m, nil
		default:
		}
		return nil, net.ErrClosed
	}
}

// Close stops the server, closes open connections and removes the socket.
func (s *Server) Close() error {
	var err error
	s.once.Do(func() {
		close(s.done)
		err = s.ln.Close()
		s.mu.Lock()
		for c := range s.conns {
			c.Close()
		}
		s.mu.Unlock()
		s.wg.Wait()
	})
	return err
}

// String describes the server without revealing its tokens.
func (s *Server) String() string { return "ccpeer.Server(" + s.path + ")" }

// GoString describes the server without revealing its tokens.
func (s *Server) GoString() string { return s.String() }

func (s *Server) accept() {
	defer s.wg.Done()
	for {
		c, err := s.ln.Accept()
		if err != nil {
			select {
			case <-s.done:
				return
			default:
			}
			s.report(fmt.Errorf("accept: %w", err))
			return
		}
		s.mu.Lock()
		s.conns[c] = true
		s.mu.Unlock()
		s.wg.Add(1)
		go s.serve(c)
	}
}

func (s *Server) report(err error) {
	if s.cfg.OnError != nil {
		s.cfg.OnError(err)
	}
}

func (s *Server) serve(c net.Conn) {
	defer s.wg.Done()
	defer func() {
		c.Close()
		s.mu.Lock()
		delete(s.conns, c)
		s.mu.Unlock()
	}()
	c.SetReadDeadline(time.Now().Add(s.cfg.FirstLineTimeout))
	r := bufio.NewReaderSize(c, 64<<10)
	first := true
	role := RoleNone
	authed := s.cfg.AllowUnauthenticated
	for {
		line, err := readLine(r)
		if err != nil {
			if errors.Is(err, errLineTooLong) {
				s.report(err)
			} else if first && !errors.Is(err, io.EOF) {
				s.report(fmt.Errorf("connection sent no complete line: %w", err))
			}
			return
		}
		if first {
			c.SetReadDeadline(time.Time{})
		}
		wasFirst := first
		first = false
		if len(bytes.TrimSpace(line)) == 0 {
			if !authed {
				s.report(errors.New("dropped unauthenticated connection: blank line"))
				return
			}
			continue
		}
		f, err := DecodeFrame(line)
		if err != nil {
			if !authed {
				s.report(errors.New("dropped unauthenticated connection: undecodable first line"))
				return
			}
			s.report(err)
			continue
		}
		if a, ok := f.(*AuthFrame); ok {
			if !wasFirst {
				continue
			}
			switch {
			case a.Token.Equal(s.cfg.PeerToken):
				role, authed = RolePeer, true
			case a.Token.Equal(s.cfg.ChildToken):
				role, authed = RoleChild, true
			case !authed:
				s.report(errors.New("dropped connection: bad auth token"))
				return
			}
			continue
		}
		if !authed {
			s.report(errors.New("dropped unauthenticated connection: no auth line"))
			return
		}
		m := &Message{Role: role, Frame: f}
		if u, ok := f.(*UserFrame); ok {
			if env, err := ParseEnvelope(u.Message.Content); err == nil {
				m.Envelope = env
			}
		}
		select {
		case s.msgs <- m:
		case <-s.done:
			return
		}
	}
}

var errLineTooLong = fmt.Errorf("line exceeds %d bytes", MaxLine)

// readLine reads one newline-terminated line, without the newline. A final
// unterminated fragment is returned as a line at EOF.
func readLine(r *bufio.Reader) ([]byte, error) {
	var line []byte
	for {
		frag, err := r.ReadSlice('\n')
		line = append(line, frag...)
		if len(line) > MaxLine {
			return nil, errLineTooLong
		}
		switch {
		case err == nil:
			return line[:len(line)-1], nil
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case errors.Is(err, io.EOF) && len(bytes.TrimSpace(line)) > 0:
			return line, nil
		default:
			return nil, err
		}
	}
}
