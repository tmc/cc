package ccpeer_test

import (
	"context"
	"fmt"
	"log"
	"os"
	"path/filepath"

	"github.com/tmc/cc/ccpeer"
)

// This example runs an inbox and sends it a message, both in a temporary
// directory. It never touches a real session.
func Example() {
	dir, _ := os.MkdirTemp("", "ccp")
	defer os.RemoveAll(dir)
	sessions := filepath.Join(dir, "sessions")
	sock := filepath.Join(dir, "1.sock")

	tok, _ := ccpeer.NewToken()
	srv, err := ccpeer.Listen(sock, ccpeer.ServerConfig{PeerToken: tok})
	if err != nil {
		log.Fatal(err)
	}
	defer srv.Close()
	if _, err := ccpeer.WriteKey(sessions, os.Getpid(), sock, &ccpeer.Key{PeerToken: tok}); err != nil {
		log.Fatal(err)
	}

	ctx := context.Background()
	env := &ccpeer.Envelope{From: "uds:/tmp/me.sock", FromName: "lead", Body: "tests pass"}
	if _, err := ccpeer.SendEnvelope(ctx, sessions, sock, env); err != nil {
		log.Fatal(err)
	}
	m, err := srv.Receive(ctx)
	if err != nil {
		log.Fatal(err)
	}
	if m.Envelope == nil {
		fmt.Println("content is not an envelope")
		return
	}
	fmt.Printf("role=%s from=%s name=%s\n%s\n", m.Role, m.Envelope.From, m.Envelope.FromName, m.Envelope.Body)
	// Output:
	// role=peer from=uds:/tmp/me.sock name=lead
	// tests pass
}

func ExampleEnvelope_Encode() {
	env := &ccpeer.Envelope{
		From:     ccpeer.Address("/tmp/cc-socks/42.sock"),
		FromName: "lead",
		Body:     "done",
	}
	s, err := env.Encode()
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(s)
	// Output:
	// <cross-session-message from="uds:/tmp/cc-socks/42.sock" from-name="lead">
	// done
	// </cross-session-message>
}

func ExampleParseEnvelope() {
	env, err := ccpeer.ParseEnvelope("<cross-session-message from=\"uds:/tmp/a.sock\" from-mode=\"bypass\">\nhi\n</cross-session-message>")
	if err != nil {
		log.Fatal(err)
	}
	// FromMode is the sender's claim about itself, not a verified fact.
	fmt.Println(env.From, env.FromMode, env.Body)
	// Output:
	// uds:/tmp/a.sock bypass hi
}

func ExampleDecodeFrame() {
	_, err := ccpeer.DecodeFrame([]byte(`{"type":"user","msgV":2}`))
	fmt.Println(err)
	// Output:
	// decode user frame: unsupported msgV 2 (want 1)
}

func ExampleKeyFileName() {
	fmt.Println(ccpeer.KeyFileName(42, "/tmp/cc-socks/42.sock"))
	// Output:
	// 42.33a33b3c23884646d957b147ed74328e46edc4678e1317e2995672ecff90f1da.key
}
