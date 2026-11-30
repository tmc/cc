package ccpeer

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// MaxMailboxMessages is the most messages a [Mailbox] keeps. When a
// delivery would exceed it, the oldest read messages are deleted, then,
// if still needed, the oldest unread ones.
const MaxMailboxMessages = 500

// A Mailbox stores received messages on disk, one JSON file per message,
// in the layout of a maildir: a message is written under tmp/ and renamed
// into new/, so a reader never sees a partial file. Reading moves it to
// cur/.
type Mailbox struct {
	dir string
}

// A Mail is one stored message. Everything except Role and ReceivedAt is
// what the sender claimed and must be treated as untrusted input.
type Mail struct {
	ID          string    `json:"id"`
	ReceivedAt  time.Time `json:"received_at"`
	Role        Role      `json:"auth_role"`
	Kind        string    `json:"kind"`
	MsgID       string    `json:"msg_id,omitempty"`
	ClaimedFrom string    `json:"claimed_from,omitempty"`
	ClaimedName string    `json:"claimed_name,omitempty"`
	ClaimedMode string    `json:"claimed_mode,omitempty"`

	// Status, StatusDetail and OrigMsgID are set for a
	// peer_message_status receipt: the status of the message whose
	// msg_id is OrigMsgID.
	Status       string `json:"status,omitempty"`
	StatusDetail string `json:"status_detail,omitempty"`
	OrigMsgID    string `json:"orig_msg_id,omitempty"`

	Body string `json:"body,omitempty"`
}

// MailFromMessage converts a received message to a Mail.
func MailFromMessage(m *Message) *Mail {
	mail := &Mail{Role: m.Role}
	switch f := m.Frame.(type) {
	case *UserFrame:
		mail.Kind, mail.MsgID, mail.ClaimedFrom, mail.Body = "user", f.MsgID, f.From, f.Message.Content
	case *ControlFrame:
		mail.Kind, mail.MsgID, mail.ClaimedFrom = "control:"+f.Action, f.MsgID, f.From
		mail.Status, mail.StatusDetail, mail.OrigMsgID = f.Status, f.StatusDetail, f.OrigMsgID
	}
	if e := m.Envelope; e != nil {
		mail.ClaimedFrom, mail.ClaimedName, mail.ClaimedMode, mail.Body = e.From, e.FromName, e.FromMode, e.Body
	}
	return mail
}

// OpenMailbox opens the mailbox in dir, creating it with mode 0700.
func OpenMailbox(dir string) (*Mailbox, error) {
	for _, sub := range []string{"tmp", "new", "cur"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o700); err != nil {
			return nil, fmt.Errorf("open mailbox: %w", err)
		}
	}
	return &Mailbox{dir: dir}, nil
}

// Dir returns the mailbox directory.
func (mb *Mailbox) Dir() string { return mb.dir }

// Deliver stores m as unread, filling in its ID and ReceivedAt, and trims
// the mailbox to [MaxMailboxMessages].
func (mb *Mailbox) Deliver(m *Mail) error {
	var b [6]byte
	rand.Read(b[:])
	now := time.Now().UTC()
	m.ID = fmt.Sprintf("%020d.%s", now.UnixNano(), hex.EncodeToString(b[:]))
	m.ReceivedAt = now
	data, err := json.Marshal(m)
	if err != nil {
		return fmt.Errorf("deliver: %w", err)
	}
	tmp := filepath.Join(mb.dir, "tmp", m.ID+".json")
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return fmt.Errorf("deliver: %w", err)
	}
	if err := os.Rename(tmp, filepath.Join(mb.dir, "new", m.ID+".json")); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("deliver: %w", err)
	}
	return mb.trim()
}

// Unread reports the number of unread messages.
func (mb *Mailbox) Unread() (int, error) {
	names, err := mb.list("new")
	return len(names), err
}

// Read returns up to max unread messages, oldest first, and marks them
// read. A max of zero or less means all.
func (mb *Mailbox) Read(max int) ([]*Mail, error) {
	names, err := mb.list("new")
	if err != nil {
		return nil, err
	}
	if max > 0 && len(names) > max {
		names = names[:max]
	}
	var out []*Mail
	for _, n := range names {
		src := filepath.Join(mb.dir, "new", n)
		data, err := os.ReadFile(src)
		if errors.Is(err, os.ErrNotExist) {
			continue // trimmed or read concurrently
		}
		if err != nil {
			return out, fmt.Errorf("read mail: %w", err)
		}
		var m Mail
		if err := json.Unmarshal(data, &m); err != nil {
			return out, fmt.Errorf("read mail %s: %w", n, err)
		}
		if err := os.Rename(src, filepath.Join(mb.dir, "cur", n)); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			return out, fmt.Errorf("read mail: %w", err)
		}
		out = append(out, &m)
	}
	return out, nil
}

// list returns the message file names in sub, oldest first.
func (mb *Mailbox) list(sub string) ([]string, error) {
	ents, err := os.ReadDir(filepath.Join(mb.dir, sub))
	if err != nil {
		return nil, fmt.Errorf("list mailbox: %w", err)
	}
	var names []string
	for _, e := range ents {
		if strings.HasSuffix(e.Name(), ".json") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	return names, nil
}

// trim deletes the oldest messages until at most MaxMailboxMessages
// remain, read messages first.
func (mb *Mailbox) trim() error {
	cur, err := mb.list("cur")
	if err != nil {
		return err
	}
	unread, err := mb.list("new")
	if err != nil {
		return err
	}
	excess := len(cur) + len(unread) - MaxMailboxMessages
	for _, group := range []struct {
		sub   string
		names []string
	}{{"cur", cur}, {"new", unread}} {
		for _, n := range group.names {
			if excess <= 0 {
				return nil
			}
			os.Remove(filepath.Join(mb.dir, group.sub, n))
			excess--
		}
	}
	return nil
}
