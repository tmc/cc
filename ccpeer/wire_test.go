package ccpeer

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite golden files")

// fakeToken is a syntactically valid token used only in tests.
const fakeToken Token = "0123456789abcdef0123456789abcdef"

const fakeMsgID = "11111111-2222-4333-8444-555555555555"

func goldenFrames() map[string]Frame {
	env := &Envelope{
		From:     "uds:/tmp/cc-socks/4242.sock",
		FromName: "lead",
		Body:     "build is green\nsee </cross-session-message> above",
	}
	content, err := env.Encode()
	if err != nil {
		panic(err)
	}
	return map[string]Frame{
		"auth": &AuthFrame{Token: fakeToken},
		"user": &UserFrame{
			MsgID:    fakeMsgID,
			Message:  UserMessage{Role: "user", Content: content},
			Priority: "next",
			From:     "uds:/tmp/cc-socks/4242.sock",
		},
		"control_status": &ControlFrame{
			Action:    ActionPeerMessageStatus,
			Status:    "delivered",
			Reason:    "delivered",
			From:      "uds:/tmp/cc-socks/4343.sock",
			OrigMsgID: fakeMsgID,
			MsgID:     "66666666-7777-4888-9999-aaaaaaaaaaaa",
		},
		"control_notify_idle": &ControlFrame{
			Action: ActionNotifyWhenIdle,
			From:   "uds:/tmp/cc-socks/4242.sock",
			MsgID:  "66666666-7777-4888-9999-bbbbbbbbbbbb",
		},
	}
}

func TestFrameGolden(t *testing.T) {
	for name, f := range goldenFrames() {
		t.Run(name, func(t *testing.T) {
			got, err := EncodeFrame(f)
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join("testdata", "frames", name+".golden")
			if *update {
				if err := os.WriteFile(path, append(got, '\n'), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(append(got, '\n'), want) {
				t.Errorf("EncodeFrame mismatch\n got: %s\nwant: %s", got, want)
			}
			back, err := DecodeFrame(bytes.TrimSuffix(want, []byte("\n")))
			if err != nil {
				t.Fatalf("DecodeFrame(golden): %v", err)
			}
			if !reflect.DeepEqual(back, f) {
				t.Errorf("round trip mismatch\n got: %#v\nwant: %#v", back, f)
			}
		})
	}
}

func TestDecodeFrameStrict(t *testing.T) {
	tests := []struct {
		name        string
		line        string
		want        string // substring of the error
		unsupported bool
	}{
		{"unknown field", `{"msgV":1,"msg_id":"` + fakeMsgID + `","type":"user","message":{"role":"user","content":"hi"},"extra":1}`, `unknown field "extra"`, false},
		{"unknown nested field", `{"msgV":1,"msg_id":"` + fakeMsgID + `","type":"user","message":{"role":"user","content":"hi","x":1}}`, `unknown field "x"`, false},
		{"new msgV", `{"msgV":2,"msg_id":"` + fakeMsgID + `","type":"user","message":{"role":"user","content":"hi"}}`, "msgV 2", true},
		{"missing msgV", `{"msg_id":"` + fakeMsgID + `","type":"user","message":{"role":"user","content":"hi"}}`, "msgV 0", true},
		{"unknown type", `{"type":"telepathy"}`, `type "telepathy"`, true},
		{"unknown action", `{"type":"control","action":"yield_artifact_replies","msgV":1,"msg_id":"` + fakeMsgID + `"}`, `action "yield_artifact_replies"`, true},
		{"field case", `{"MSGV":1,"msg_id":"` + fakeMsgID + `","type":"user","message":{"role":"user","content":"hi"}}`, `unknown field "MSGV"`, false},
		{"nested field case", `{"msgV":1,"msg_id":"` + fakeMsgID + `","type":"user","message":{"Role":"user","content":"hi"}}`, `unknown field "Role"`, false},
		{"missing type", `{"msgV":1}`, "missing type", false},
		{"bad msg_id", `{"msgV":1,"msg_id":"x","type":"user","message":{"role":"user","content":"hi"}}`, "not a UUID", false},
		{"empty content", `{"msgV":1,"msg_id":"` + fakeMsgID + `","type":"user","message":{"role":"user","content":""}}`, "empty message content", false},
		{"bad status", `{"type":"control","action":"peer_message_status","status":"lost","msgV":1,"msg_id":"` + fakeMsgID + `"}`, `status "lost"`, false},
		{"bad from_mode", `{"type":"control","action":"notify_when_idle","from":"uds:/a.sock","from_mode":"root","msgV":1,"msg_id":"` + fakeMsgID + `"}`, `from_mode "root"`, false},
		{"bad auth token", `{"type":"auth","token":"nope"}`, "not 32 hex", false},
		{"trailing data", `{"type":"auth","token":"` + string(fakeToken) + `"} {}`, "after top-level value", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := DecodeFrame([]byte(tt.line))
			if err == nil {
				t.Fatalf("DecodeFrame succeeded, want error containing %q", tt.want)
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error %q does not contain %q", err, tt.want)
			}
			if got := errors.Is(err, ErrUnsupported); got != tt.unsupported {
				t.Errorf("errors.Is(err, ErrUnsupported) = %v, want %v", got, tt.unsupported)
			}
		})
	}
}

func TestEncodeFrameNoHTMLEscape(t *testing.T) {
	line, err := EncodeFrame(goldenFrames()["user"])
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(line, []byte(`\u003c`)) {
		t.Errorf("EncodeFrame escaped '<': %s", line)
	}
}

func TestAddress(t *testing.T) {
	tests := []struct {
		path, want string
	}{
		{"/tmp/cc-socks/1.sock", "uds:/tmp/cc-socks/1.sock"},
		{"/Users/a b/c.sock", "uds:/Users/a%20b/c.sock"},
		{"/tmp/é.sock", "uds:/tmp/%C3%A9.sock"},
		{"/tmp/100%.sock", "uds:/tmp/100%25.sock"},
	}
	for _, tt := range tests {
		got := Address(tt.path)
		if got != tt.want {
			t.Errorf("Address(%q) = %q, want %q", tt.path, got, tt.want)
		}
		back, err := SocketPath(got)
		if err != nil || back != tt.path {
			t.Errorf("SocketPath(%q) = %q, %v; want %q", got, back, err, tt.path)
		}
	}
	if _, err := SocketPath("bridge:x"); err == nil {
		t.Error("SocketPath(bridge:x) succeeded")
	}
}

func TestTokenRedacted(t *testing.T) {
	k := Key{PeerToken: fakeToken}
	for _, verb := range []string{"%v", "%+v", "%#v", "%s"} {
		if s := fmt.Sprintf(verb, k); strings.Contains(s, string(fakeToken)) {
			t.Errorf("fmt %s leaked the token: %s", verb, s)
		}
	}
	if s := fmt.Sprintf("%v", &AuthFrame{Token: fakeToken}); strings.Contains(s, string(fakeToken)) {
		t.Errorf("fmt leaked the token in an AuthFrame: %s", s)
	}
}
