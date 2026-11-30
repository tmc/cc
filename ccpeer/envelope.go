package ccpeer

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"
)

// EnvelopeTag is the element name that wraps a peer message's text.
const EnvelopeTag = "cross-session-message"

// An Envelope is the text a sender puts in a user frame's content:
//
//	<cross-session-message from="uds:/path/1234.sock" from-name="lead">
//	body
//	</cross-session-message>
//
// Every attribute is a claim made by the sender, not something the
// receiver verified. In particular FromMode "bypass" means only that the
// sender says it runs with permissions bypassed.
type Envelope struct {
	From        string   // sender's reply address, as from [Address]
	FromSession string   // sender's session id
	HopChain    []string // relay hop digests, 24 hex digits each
	FromName    string   // sender's display name
	FromMode    string   // "bypass" or "prompting"; empty unless set explicitly
	FromPlugin  string   // plugin the sender acted for
	Body        string   // message text, with closing tags escaped
}

// From modes Claude Code defines.
const (
	ModeBypass    = "bypass"
	ModePrompting = "prompting"
)

const (
	addrChars   = `A-Za-z0-9%:_/.\\-`
	hopDigest   = `[0-9a-f]{24}`
	maxHops     = 32
	maxNameRune = 64
)

var (
	sessionRE  = regexp.MustCompile(`^[A-Za-z0-9_-]{1,80}$`)
	hopChainRE = regexp.MustCompile(`^` + hopDigest + `(?:,` + hopDigest + `){0,31}$`)
	envelopeRE = regexp.MustCompile(`^<` + EnvelopeTag +
		`(?: from="([` + addrChars + `]+)")?` +
		`(?: from-session="([A-Za-z0-9_-]{1,80})")?` +
		`(?: hop-chain="(` + hopDigest + `(?:,` + hopDigest + `){0,31})")?` +
		`(?: from-name="([^"<>\n\r]+)")?` +
		`(?: from-mode="(bypass|prompting)")?` +
		`(?: from-plugin="([^"<>\n\r]+)")?` +
		`>\n([\s\S]*)\n</` + EnvelopeTag + `>$`)
)

// Encode returns the envelope's text. Attributes are written in a fixed
// order and omitted when empty. FromSession and HopChain values that do
// not have the required shape are dropped; quotes and angle brackets are
// removed from FromName and FromPlugin. Encode reports an error for a
// FromMode other than "", [ModeBypass] or [ModePrompting], or a From that
// is not a valid address.
func (e *Envelope) Encode() (string, error) {
	if e.From != "" && !validAddress(e.From) {
		return "", fmt.Errorf("envelope: invalid from address %q", e.From)
	}
	if e.FromMode != "" && e.FromMode != ModeBypass && e.FromMode != ModePrompting {
		return "", fmt.Errorf("envelope: invalid from-mode %q", e.FromMode)
	}
	var b strings.Builder
	b.WriteString("<" + EnvelopeTag)
	if e.From != "" {
		fmt.Fprintf(&b, ` from="%s"`, e.From)
	}
	if sessionRE.MatchString(e.FromSession) {
		fmt.Fprintf(&b, ` from-session="%s"`, e.FromSession)
	}
	if hc := strings.Join(e.HopChain, ","); len(e.HopChain) > 0 && hopChainRE.MatchString(hc) {
		fmt.Fprintf(&b, ` hop-chain="%s"`, hc)
	}
	if n := sanitizeName(e.FromName); n != "" {
		fmt.Fprintf(&b, ` from-name="%s"`, n)
	}
	if e.FromMode != "" {
		fmt.Fprintf(&b, ` from-mode="%s"`, e.FromMode)
	}
	if p := sanitizeName(e.FromPlugin); p != "" {
		fmt.Fprintf(&b, ` from-plugin="%s"`, p)
	}
	b.WriteString(">\n")
	b.WriteString(EscapeBody(e.Body))
	b.WriteString("\n</" + EnvelopeTag + ">")
	return b.String(), nil
}

// EscapeBody escapes every closing envelope tag in s by inserting a
// backslash after its '<', so a body cannot end the envelope early.
// Claude Code also escapes look-alike spellings built from Unicode
// homoglyphs and filler characters; EscapeBody handles only the ASCII
// spelling, case-insensitively.
func EscapeBody(s string) string {
	const closeTag = "</" + EnvelopeTag
	var b strings.Builder
	last := 0
	for i := 0; i+len(closeTag) <= len(s); i++ {
		if s[i] != '<' || !strings.EqualFold(s[i:i+len(closeTag)], closeTag) {
			continue
		}
		if j := i + len(closeTag); j < len(s) && isNameByte(s[j]) {
			continue
		}
		b.WriteString(s[last : i+1])
		b.WriteByte('\\')
		last = i + 1
	}
	if last == 0 {
		return s
	}
	b.WriteString(s[last:])
	return b.String()
}

func isNameByte(c byte) bool {
	return 'A' <= c && c <= 'Z' || 'a' <= c && c <= 'z' || '0' <= c && c <= '9' || c == '_' || c == '-'
}

// ErrNotEnvelope reports content that is not a well-formed envelope.
var ErrNotEnvelope = errors.New("not a cross-session-message envelope")

// ParseEnvelope parses s as an envelope. It is strict: s must be exactly
// what [Envelope.Encode] would produce for the parsed fields, or
// ParseEnvelope returns an error wrapping [ErrNotEnvelope]. The body is
// returned as sent, closing-tag escapes included.
func ParseEnvelope(s string) (*Envelope, error) {
	m := envelopeRE.FindStringSubmatch(s)
	if m == nil {
		return nil, ErrNotEnvelope
	}
	e := &Envelope{
		From:        m[1],
		FromSession: m[2],
		FromName:    m[4],
		FromMode:    m[5],
		FromPlugin:  m[6],
		Body:        m[7],
	}
	if m[3] != "" {
		e.HopChain = strings.Split(m[3], ",")
	}
	enc, err := e.Encode()
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrNotEnvelope, err)
	}
	if enc != s {
		return nil, fmt.Errorf("%w: does not re-encode identically", ErrNotEnvelope)
	}
	return e, nil
}

// sanitizeName removes quotes, angle brackets, and control, format,
// surrogate and line or paragraph separator characters from s, trims
// space, and truncates it to 64 runes plus an ellipsis.
func sanitizeName(s string) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '"' || r == '<' || r == '>':
			return -1
		case unicode.In(r, unicode.Cc, unicode.Cf, unicode.Cs, unicode.Zl, unicode.Zp):
			return -1
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) > maxNameRune {
		s = string([]rune(s)[:maxNameRune]) + "…"
	}
	return s
}
