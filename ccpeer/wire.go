package ccpeer

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

// MsgVersion is the only msgV value this package understands.
const MsgVersion = 1

// MaxLine is the longest line, in bytes including its newline, that a
// receiver accepts. A sender's auth line and frame together must fit.
const MaxLine = 1 << 20

// A Frame is one line on the wire: an [*AuthFrame], [*UserFrame] or
// [*ControlFrame].
type Frame interface {
	frameType() string
}

// An AuthFrame is the first line a sender writes. It carries the token
// from the receiver's key file.
type AuthFrame struct {
	Type  string `json:"type"` // "auth"
	Token Token  `json:"token"`
}

// A UserFrame delivers a message to the receiving session's prompt queue.
// Its Message.Content is normally an [Envelope].
type UserFrame struct {
	MsgV            int             `json:"msgV"`
	MsgID           string          `json:"msg_id"`
	Type            string          `json:"type"` // "user"
	Message         UserMessage     `json:"message"`
	Priority        string          `json:"priority,omitempty"`
	From            string          `json:"from,omitempty"`
	FromPlugin      string          `json:"from_plugin,omitempty"`
	LocalChain      string          `json:"local_chain,omitempty"`
	FileAttachments json.RawMessage `json:"file_attachments,omitempty"` // not interpreted
	SessionID       string          `json:"session_id,omitempty"`
	UUID            string          `json:"uuid,omitempty"`
}

// A UserMessage is the message carried by a [UserFrame].
type UserMessage struct {
	Role    string `json:"role"` // "user"
	Content string `json:"content"`
}

// A ControlFrame carries a control action. Which fields are set depends on
// Action; see the Action constants.
type ControlFrame struct {
	Type          string          `json:"type"` // "control"
	Action        string          `json:"action"`
	Name          string          `json:"name,omitempty"`
	Status        string          `json:"status,omitempty"`
	StatusDetail  string          `json:"status_detail,omitempty"`
	Reason        string          `json:"reason,omitempty"`
	OrigMsgID     string          `json:"orig_msg_id,omitempty"`
	State         string          `json:"state,omitempty"`
	FinishedAt    json.RawMessage `json:"finished_at,omitempty"` // not interpreted
	Detail        string          `json:"detail,omitempty"`
	From          string          `json:"from,omitempty"`
	FromMode      string          `json:"from_mode,omitempty"`
	DropReason    string          `json:"drop_reason,omitempty"`
	DroppedMsgIDs []string        `json:"dropped_msg_ids,omitempty"`
	SessionID     string          `json:"session_id,omitempty"`
	MsgV          int             `json:"msgV"`
	MsgID         string          `json:"msg_id"`
}

// Control actions this package encodes and decodes.
const (
	ActionRename            = "rename"              // Name
	ActionPeerMessageStatus = "peer_message_status" // Status, OrigMsgID, receipt fields
	ActionNotifyWhenIdle    = "notify_when_idle"    // From, FromMode
	ActionPeerIdleNotice    = "peer_idle_notice"    // OrigMsgID, State, FinishedAt, Detail
)

// Statuses a peer_message_status frame may carry.
var messageStatuses = map[string]bool{
	"held": true, "denied": true, "expired": true,
	"delivered": true, "refused": true, "dropped": true,
}

func (*AuthFrame) frameType() string    { return "auth" }
func (*UserFrame) frameType() string    { return "user" }
func (*ControlFrame) frameType() string { return "control" }

// ErrUnsupported reports a frame type, control action or version this
// package does not understand.
var ErrUnsupported = errors.New("unsupported")

// NewMsgID returns a random version 4 UUID for a frame's msg_id.
func NewMsgID() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

var uuidRE = regexp.MustCompile(`^(?i)[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// EncodeFrame validates f and returns its line, without the trailing
// newline. It fills in the type, and for user and control frames msgV.
func EncodeFrame(f Frame) ([]byte, error) {
	switch f := f.(type) {
	case *AuthFrame:
		f.Type = "auth"
	case *UserFrame:
		f.Type = "user"
		f.MsgV = MsgVersion
	case *ControlFrame:
		f.Type = "control"
		f.MsgV = MsgVersion
	default:
		return nil, fmt.Errorf("encode frame: %w frame %T", ErrUnsupported, f)
	}
	if err := validate(f); err != nil {
		return nil, fmt.Errorf("encode frame: %w", err)
	}
	return marshal(f)
}

// DecodeFrame decodes one line. It is strict: an unknown field, an unknown
// frame type or control action, a msgV other than [MsgVersion], or a
// missing required field is an error.
func DecodeFrame(line []byte) (Frame, error) {
	var head struct {
		Type   string `json:"type"`
		Action string `json:"action"`
	}
	if err := json.Unmarshal(line, &head); err != nil {
		return nil, fmt.Errorf("decode frame: %w", err)
	}
	var f Frame
	switch head.Type {
	case "auth":
		f = new(AuthFrame)
	case "user":
		f = new(UserFrame)
	case "control":
		f = new(ControlFrame)
	case "":
		return nil, errors.New("decode frame: missing type")
	default:
		return nil, fmt.Errorf("decode frame: %w type %q", ErrUnsupported, head.Type)
	}
	if err := decodeStrict(line, f); err != nil {
		return nil, fmt.Errorf("decode %s frame: %w", head.Type, err)
	}
	if err := validate(f); err != nil {
		return nil, fmt.Errorf("decode %s frame: %w", head.Type, err)
	}
	return f, nil
}

func validate(f Frame) error {
	switch f := f.(type) {
	case *AuthFrame:
		if !f.Token.Valid() {
			return errors.New("auth token is not 32 hex digits")
		}
	case *UserFrame:
		if err := checkMsg(f.MsgV, f.MsgID); err != nil {
			return err
		}
		if f.Message.Role != "user" {
			return fmt.Errorf("message role %q, want user", f.Message.Role)
		}
		if f.Message.Content == "" {
			return errors.New("empty message content")
		}
		if f.From != "" && !validAddress(f.From) {
			return fmt.Errorf("invalid from address %q", f.From)
		}
	case *ControlFrame:
		if err := checkMsg(f.MsgV, f.MsgID); err != nil {
			return err
		}
		return validateControl(f)
	}
	return nil
}

func checkMsg(v int, id string) error {
	if v != MsgVersion {
		return fmt.Errorf("%w msgV %d (want %d)", ErrUnsupported, v, MsgVersion)
	}
	if !uuidRE.MatchString(id) {
		return fmt.Errorf("msg_id %q is not a UUID", id)
	}
	return nil
}

func validateControl(f *ControlFrame) error {
	if f.FromMode != "" && f.FromMode != ModeBypass && f.FromMode != ModePrompting {
		return fmt.Errorf("invalid from_mode %q", f.FromMode)
	}
	if f.From != "" && !validAddress(f.From) {
		return fmt.Errorf("invalid from address %q", f.From)
	}
	switch f.Action {
	case ActionRename:
		if f.Name == "" {
			return errors.New("rename without name")
		}
	case ActionPeerMessageStatus:
		if !messageStatuses[f.Status] {
			return fmt.Errorf("unknown peer_message_status status %q", f.Status)
		}
	case ActionNotifyWhenIdle:
		if f.From == "" {
			return errors.New("notify_when_idle without from")
		}
	case ActionPeerIdleNotice:
		if f.OrigMsgID == "" || f.State == "" {
			return errors.New("peer_idle_notice without orig_msg_id and state")
		}
	case "":
		return errors.New("control frame without action")
	default:
		return fmt.Errorf("%w control action %q", ErrUnsupported, f.Action)
	}
	return nil
}

var addressRE = regexp.MustCompile(`^(?:uds|bridge|did):[` + addrChars + `]{1,200}$`)

func validAddress(s string) bool { return addressRE.MatchString(s) }

// Address returns the peer address of a Unix socket path: "uds:" followed
// by the path with every byte outside [A-Za-z0-9:_/.\-] percent-encoded.
func Address(socketPath string) string {
	var b strings.Builder
	b.WriteString("uds:")
	for i := 0; i < len(socketPath); i++ {
		c := socketPath[i]
		if 'A' <= c && c <= 'Z' || 'a' <= c && c <= 'z' || '0' <= c && c <= '9' || strings.IndexByte(`:_/.\-`, c) >= 0 {
			b.WriteByte(c)
			continue
		}
		fmt.Fprintf(&b, "%%%02X", c)
	}
	return b.String()
}

// SocketPath returns the Unix socket path named by a "uds:" address.
func SocketPath(addr string) (string, error) {
	rest, ok := strings.CutPrefix(addr, "uds:")
	if !ok || !validAddress(addr) {
		return "", fmt.Errorf("not a uds address: %q", addr)
	}
	p, err := url.PathUnescape(rest)
	if err != nil {
		return "", fmt.Errorf("uds address %q: %w", addr, err)
	}
	return p, nil
}
