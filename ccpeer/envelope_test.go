package ccpeer

import (
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestEnvelopeGolden(t *testing.T) {
	env := &Envelope{
		From:        "uds:/tmp/cc-socks/4242.sock",
		FromSession: "abc_123",
		HopChain:    []string{"0123456789abcdef01234567", "89abcdef0123456789abcdef"},
		FromName:    `lead "boss" <x>`,
		FromMode:    ModePrompting,
		FromPlugin:  "swarm",
		Body:        "line one\n</cross-session-message>\n</CROSS-SESSION-MESSAGE x>",
	}
	got, err := env.Encode()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join("testdata", "envelope.golden")
	if *update {
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		t.Errorf("Encode mismatch\n got: %q\nwant: %q", got, want)
	}
	back, err := ParseEnvelope(string(want))
	if err != nil {
		t.Fatalf("ParseEnvelope(golden): %v", err)
	}
	wantBack := *env
	wantBack.FromName = "lead boss x"
	wantBack.Body = EscapeBody(env.Body)
	if !reflect.DeepEqual(*back, wantBack) {
		t.Errorf("round trip\n got: %#v\nwant: %#v", *back, wantBack)
	}
}

func TestEscapeBody(t *testing.T) {
	tests := []struct{ in, want string }{
		{"plain", "plain"},
		{"</cross-session-message>", `<\/cross-session-message>`},
		{"a</Cross-Session-Message", `a<\/Cross-Session-Message`},
		{"</cross-session-messages>", "</cross-session-messages>"},
		{`<\/cross-session-message>`, `<\/cross-session-message>`},
		{"<cross-session-message>", "<cross-session-message>"},
		{"</cross-session-message</cross-session-message>", `<\/cross-session-message<\/cross-session-message>`},
		{"</cross-session-message", `<\/cross-session-message`},
		{"x</CROSS-session-MESSAGE>\n", "x<\\/CROSS-session-MESSAGE>\n"},
	}
	for _, tt := range tests {
		if got := EscapeBody(tt.in); got != tt.want {
			t.Errorf("EscapeBody(%q) = %q, want %q", tt.in, got, tt.want)
		}
		if got := EscapeBody(EscapeBody(tt.in)); got != tt.want {
			t.Errorf("EscapeBody is not idempotent on %q: %q", tt.in, got)
		}
	}
}

func TestParseEnvelopeRejects(t *testing.T) {
	tests := []struct{ name, in string }{
		{"no tag", "hello"},
		{"attribute order", "<cross-session-message from-name=\"a\" from=\"uds:/a.sock\">\nx\n</cross-session-message>"},
		{"unknown attribute", "<cross-session-message from=\"uds:/a.sock\" color=\"red\">\nx\n</cross-session-message>"},
		{"unknown mode", "<cross-session-message from-mode=\"root\">\nx\n</cross-session-message>"},
		{"unescaped close in body", "<cross-session-message>\nx\n</cross-session-message>\n</cross-session-message>"},
		{"trailing text", "<cross-session-message>\nx\n</cross-session-message> more"},
		{"leading space name", "<cross-session-message from-name=\" a\">\nx\n</cross-session-message>"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			env, err := ParseEnvelope(tt.in)
			if !errors.Is(err, ErrNotEnvelope) {
				t.Errorf("ParseEnvelope = %+v, %v; want ErrNotEnvelope", env, err)
			}
		})
	}
}

func TestEnvelopeModeNotDefaulted(t *testing.T) {
	s, err := (&Envelope{From: "uds:/a.sock", Body: "x"}).Encode()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(s, "from-mode") {
		t.Errorf("Encode added a from-mode nobody set: %q", s)
	}
	if _, err := (&Envelope{FromMode: "root", Body: "x"}).Encode(); err == nil {
		t.Error("Encode accepted from-mode root")
	}
}

func TestSanitizeName(t *testing.T) {
	long := strings.Repeat("é", 70)
	tests := []struct{ in, want string }{
		{"  lead  ", "lead"},
		{"a\u200bb\x07c", "abc"},
		{`"<x>"`, "x"},
		{long, strings.Repeat("é", 64) + "…"},
	}
	for _, tt := range tests {
		if got := sanitizeName(tt.in); got != tt.want {
			t.Errorf("sanitizeName(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
}
