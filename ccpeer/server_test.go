package ccpeer

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// socketDir returns a fresh directory short enough for Unix socket paths.
// It never points at Claude Code's own socket directory.
func socketDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "ccp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	return dir
}

type errLog struct {
	mu   sync.Mutex
	errs []error
}

func (l *errLog) add(err error) {
	l.mu.Lock()
	l.errs = append(l.errs, err)
	l.mu.Unlock()
}

func (l *errLog) waitFor(t *testing.T, substr string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		l.mu.Lock()
		for _, e := range l.errs {
			if strings.Contains(e.Error(), substr) {
				l.mu.Unlock()
				return
			}
		}
		l.mu.Unlock()
		time.Sleep(10 * time.Millisecond)
	}
	t.Errorf("no server error containing %q; got %v", substr, l.errs)
}

func startServer(t *testing.T, cfg ServerConfig) (*Server, *errLog) {
	t.Helper()
	log := new(errLog)
	cfg.OnError = log.add
	srv, err := Listen(filepath.Join(socketDir(t), "1.sock"), cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { srv.Close() })
	return srv, log
}

func receive(t *testing.T, srv *Server) *Message {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	m, err := srv.Receive(ctx)
	if err != nil {
		t.Fatalf("Receive: %v", err)
	}
	return m
}

func TestSendReceive(t *testing.T) {
	child, _ := NewToken()
	srv, _ := startServer(t, ServerConfig{PeerToken: fakeToken, ChildToken: child})
	fi, err := os.Stat(srv.Path())
	if err != nil {
		t.Fatal(err)
	}
	if perm := fi.Mode().Perm(); perm != 0o600 {
		t.Errorf("socket mode = %v, want 0600", perm)
	}

	env := &Envelope{From: "uds:/tmp/sender.sock", FromName: "lead", Body: "hello </cross-session-message> world"}
	content, _ := env.Encode()
	f := &UserFrame{MsgID: NewMsgID(), Message: UserMessage{Role: "user", Content: content}, Priority: "next", From: env.From}
	if err := Send(t.Context(), srv.Path(), fakeToken, f); err != nil {
		t.Fatal(err)
	}
	m := receive(t, srv)
	if m.Role != RolePeer {
		t.Errorf("Role = %q, want peer", m.Role)
	}
	u, ok := m.Frame.(*UserFrame)
	if !ok || u.MsgID != f.MsgID {
		t.Fatalf("Frame = %#v", m.Frame)
	}
	if m.Envelope == nil || m.Envelope.FromName != "lead" || m.Envelope.FromMode != "" {
		t.Errorf("Envelope = %+v", m.Envelope)
	}
	if want := EscapeBody(env.Body); m.Envelope.Body != want {
		t.Errorf("Body = %q, want %q", m.Envelope.Body, want)
	}

	if err := Send(t.Context(), srv.Path(), child, &ControlFrame{Action: ActionRename, Name: "x", MsgID: NewMsgID()}); err != nil {
		t.Fatal(err)
	}
	if m := receive(t, srv); m.Role != RoleChild {
		t.Errorf("Role = %q, want child", m.Role)
	}
}

// rawSend writes raw bytes to the server and closes the connection.
func rawSend(t *testing.T, path, data string) {
	t.Helper()
	c, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.Write([]byte(data))
}

func TestServerRejects(t *testing.T) {
	good, _ := EncodeFrame(&ControlFrame{Action: ActionRename, Name: "x", MsgID: fakeMsgID})
	auth := `{"type":"auth","token":"` + string(fakeToken) + `"}` + "\n"
	tests := []struct {
		name string
		data string
		want string
	}{
		{"no auth", string(good) + "\n", "no auth line"},
		{"bad token", `{"type":"auth","token":"ffffffffffffffffffffffffffffffff"}` + "\n" + string(good) + "\n", "bad auth token"},
		{"garbage first", "hello\n", "undecodable first line"},
		{"blank first", "\n", "blank line"},
		{"unknown field after auth", auth + `{"type":"control","action":"rename","name":"x","msgV":1,"msg_id":"` + fakeMsgID + `","color":"red"}` + "\n", `unknown field "color"`},
		{"new version after auth", auth + `{"type":"control","action":"rename","name":"x","msgV":2,"msg_id":"` + fakeMsgID + `"}` + "\n", "msgV 2"},
		{"too long", auth + strings.Repeat("x", MaxLine+1), "exceeds"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, log := startServer(t, ServerConfig{PeerToken: fakeToken})
			rawSend(t, srv.Path(), tt.data)
			log.waitFor(t, tt.want)
			ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
			defer cancel()
			if m, err := srv.Receive(ctx); err == nil {
				t.Errorf("server delivered %#v", m.Frame)
			}
		})
	}
}

func TestServerTokenNotLogged(t *testing.T) {
	srv, log := startServer(t, ServerConfig{PeerToken: fakeToken})
	rawSend(t, srv.Path(), `{"type":"auth","token":"`+string(fakeToken)+`"}`+"\n"+`{"type":"auth","token":"`+string(fakeToken)+`","x":1}`+"\n")
	rawSend(t, srv.Path(), `{"type":"auth","token":"`+string(fakeToken)+`","x":1}`+"\n")
	log.waitFor(t, "undecodable")
	log.mu.Lock()
	defer log.mu.Unlock()
	for _, e := range log.errs {
		if strings.Contains(e.Error(), string(fakeToken)) {
			t.Errorf("error leaked token: %v", e)
		}
	}
}

func TestServerFirstLineTimeout(t *testing.T) {
	srv, log := startServer(t, ServerConfig{PeerToken: fakeToken, FirstLineTimeout: 50 * time.Millisecond})
	c, err := net.Dial("unix", srv.Path())
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	log.waitFor(t, "no complete line")
}

func TestListenRefusesLiveSocket(t *testing.T) {
	srv, _ := startServer(t, ServerConfig{PeerToken: fakeToken})
	if _, err := Listen(srv.Path(), ServerConfig{PeerToken: fakeToken}); err == nil {
		t.Error("Listen bound over a live socket")
	}
	long := "/" + strings.Repeat("d", MaxSocketPath) + ".sock"
	if _, err := Listen(long, ServerConfig{PeerToken: fakeToken}); err == nil || !strings.Contains(err.Error(), "limit") {
		t.Errorf("Listen(long path) error = %v", err)
	}
	if _, err := Listen(filepath.Join(socketDir(t), "x.sock"), ServerConfig{}); err == nil {
		t.Error("Listen without a token succeeded")
	}
}

func TestSendRefusesSymlink(t *testing.T) {
	srv, _ := startServer(t, ServerConfig{PeerToken: fakeToken})
	link := filepath.Join(socketDir(t), "l.sock")
	os.Symlink(srv.Path(), link)
	err := Send(t.Context(), link, fakeToken, &ControlFrame{Action: ActionRename, Name: "x", MsgID: fakeMsgID})
	if err == nil || !strings.Contains(err.Error(), "symbolic link") {
		t.Errorf("Send(symlink) error = %v", err)
	}
}

func TestSendEnvelope(t *testing.T) {
	sessions := t.TempDir()
	tok, _ := NewToken()
	srv, _ := startServer(t, ServerConfig{PeerToken: tok})
	if _, err := WriteKey(sessions, os.Getpid(), srv.Path(), &Key{PeerToken: tok}); err != nil {
		t.Fatal(err)
	}
	id, err := SendEnvelope(t.Context(), sessions, srv.Path(), &Envelope{From: "uds:/tmp/me.sock", Body: "ping"})
	if err != nil {
		t.Fatal(err)
	}
	m := receive(t, srv)
	if m.Role != RolePeer || m.Frame.(*UserFrame).MsgID != id || m.Envelope.Body != "ping" {
		t.Errorf("got %+v %+v", m, m.Envelope)
	}
	srv.Close()
	if _, err := srv.Receive(t.Context()); !errors.Is(err, net.ErrClosed) {
		t.Errorf("Receive after Close = %v", err)
	}
}

func TestKeyFiles(t *testing.T) {
	dir := t.TempDir()
	sock := "/tmp/cc-socks/4242.sock"
	path, err := WriteKey(dir, 4242, sock, &Key{PeerToken: fakeToken, ProcStart: "Mon Nov 30 04:02:50 2026", PIDDomain: "darwin"})
	if err != nil {
		t.Fatal(err)
	}
	fi, _ := os.Stat(path)
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("key mode = %v, want 0600", fi.Mode().Perm())
	}
	want, _ := os.ReadFile(filepath.Join("testdata", "sessions", KeyFileName(4242, sock)))
	got, _ := os.ReadFile(path)
	if string(got) != string(want) {
		t.Errorf("key file differs from fixture")
	}
	k, err := ReadKey(filepath.Join("testdata", "sessions"), sock)
	if err != nil || !k.PeerToken.Equal(fakeToken) {
		t.Errorf("ReadKey(fixture) = %v", err)
	}
	if _, err := ReadKey(dir, "/tmp/other.sock"); err == nil {
		t.Error("ReadKey found a key for an unregistered socket")
	}
	if _, err := DecodeKey([]byte(`{"peerToken":"` + string(fakeToken) + `","extra":1}`)); err == nil {
		t.Error("DecodeKey accepted an unknown field")
	} else if strings.Contains(err.Error(), string(fakeToken)) {
		t.Errorf("DecodeKey error leaked the token: %v", err)
	}
}

func TestServerStringRedacts(t *testing.T) {
	srv, _ := startServer(t, ServerConfig{PeerToken: fakeToken})
	for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
		if s := fmt.Sprintf(verb, srv); strings.Contains(s, string(fakeToken)) {
			t.Errorf("fmt %s leaked the token: %s", verb, s)
		}
	}
}

func TestListenRefusesNonSocket(t *testing.T) {
	path := filepath.Join(socketDir(t), "f.sock")
	os.WriteFile(path, []byte("keep"), 0o600)
	if _, err := Listen(path, ServerConfig{PeerToken: fakeToken}); err == nil {
		t.Error("Listen replaced a regular file")
	}
	if data, _ := os.ReadFile(path); string(data) != "keep" {
		t.Error("Listen removed a regular file")
	}
}

func TestCloseConcurrent(t *testing.T) {
	srv, _ := startServer(t, ServerConfig{PeerToken: fakeToken})
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() { defer wg.Done(); srv.Close() }()
	}
	wg.Wait()
}
