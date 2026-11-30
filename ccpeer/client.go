package ccpeer

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"time"
)

// Send dials the Unix socket at socketPath and writes f, preceded by an
// auth line carrying token unless token is empty, then closes the
// connection. The receiver writes nothing back on the connection;
// delivery receipts, if any, arrive later as control frames sent to the
// address in the frame's from field.
//
// Send refuses a socket path that is a symbolic link.
func Send(ctx context.Context, socketPath string, token Token, f Frame) error {
	if _, ok := f.(*AuthFrame); ok {
		return errors.New("send: auth frames are written by Send itself")
	}
	body, err := EncodeFrame(f)
	if err != nil {
		return fmt.Errorf("send: %w", err)
	}
	var buf []byte
	if token != "" {
		auth, err := EncodeFrame(&AuthFrame{Token: token})
		if err != nil {
			return fmt.Errorf("send: %w", err)
		}
		buf = append(auth, '\n')
	}
	buf = append(buf, body...)
	buf = append(buf, '\n')
	if len(buf) > MaxLine {
		return fmt.Errorf("send: message is %d bytes, limit %d", len(buf), MaxLine)
	}
	fi, err := os.Lstat(socketPath)
	if err != nil {
		return fmt.Errorf("send: %w", err)
	}
	if fi.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("send: %s is a symbolic link", socketPath)
	}
	var d net.Dialer
	c, err := d.DialContext(ctx, "unix", socketPath)
	if err != nil {
		return fmt.Errorf("send: %w", err)
	}
	defer c.Close()
	deadline := time.Now().Add(5 * time.Second)
	if dl, ok := ctx.Deadline(); ok && dl.Before(deadline) {
		deadline = dl
	}
	c.SetWriteDeadline(deadline)
	if _, err := c.Write(buf); err != nil {
		return fmt.Errorf("send: %w", err)
	}
	if err := c.(*net.UnixConn).CloseWrite(); err != nil {
		return fmt.Errorf("send: %w", err)
	}
	return nil
}

// SendEnvelope sends env as a user frame to the session whose socket is
// socketPath, authenticating with the key registered for that socket in
// the sessions directory dir. The frame's from field is env.From. It
// returns the frame's msg_id.
func SendEnvelope(ctx context.Context, dir, socketPath string, env *Envelope) (string, error) {
	content, err := env.Encode()
	if err != nil {
		return "", err
	}
	k, err := ReadKey(dir, socketPath)
	if err != nil {
		return "", err
	}
	f := &UserFrame{
		MsgID:    NewMsgID(),
		Message:  UserMessage{Role: "user", Content: content},
		Priority: "next",
		From:     env.From,
	}
	if err := Send(ctx, socketPath, k.PeerToken, f); err != nil {
		return "", err
	}
	return f.MsgID, nil
}
