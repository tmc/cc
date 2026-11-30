package ccpeer

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

// A Token is a session's 128-bit inbox secret, as 32 lowercase hex digits.
// Its String method redacts it, so printing a Token or a value holding one
// with the fmt package does not reveal it.
type Token string

// String returns "[redacted]".
func (Token) String() string { return "[redacted]" }

// GoString returns "[redacted]".
func (Token) GoString() string { return "[redacted]" }

// NewToken returns a fresh random token.
func NewToken() (Token, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", fmt.Errorf("new token: %w", err)
	}
	return Token(hex.EncodeToString(b[:])), nil
}

var tokenRE = regexp.MustCompile(`^[0-9a-f]{32}$`)

// Valid reports whether t has the form Claude Code accepts.
func (t Token) Valid() bool { return tokenRE.MatchString(string(t)) }

// Equal reports whether t and u are the same token, in constant time.
// An invalid token equals nothing.
func (t Token) Equal(u Token) bool {
	if !t.Valid() || !u.Valid() {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(t), []byte(u)) == 1
}

// A Key is the content of a session's key file,
// <pid>.<sha256 of socket path>.key in the sessions directory, mode 0600.
// A sender reads the key of the socket it dials and presents PeerToken in
// its auth line.
type Key struct {
	PeerToken   Token  `json:"peerToken"`
	ProcStart   string `json:"procStart,omitempty"`
	ProcStartFt string `json:"procStartFt,omitempty"`
	PIDDomain   string `json:"pidDomain,omitempty"`
}

// KeyFileName returns the key file name for the session with the given pid
// and socket path.
func KeyFileName(pid int, socketPath string) string {
	return fmt.Sprintf("%d.%s.key", pid, socketHash(socketPath))
}

func socketHash(socketPath string) string {
	sum := sha256.Sum256([]byte(filepath.Clean(socketPath)))
	return hex.EncodeToString(sum[:])
}

// DecodeKey strictly decodes a key file. Errors never include the token.
func DecodeKey(data []byte) (*Key, error) {
	var k Key
	if err := decodeStrict(data, &k); err != nil {
		return nil, errors.New("malformed key file")
	}
	if !k.PeerToken.Valid() {
		return nil, errors.New("key file has no valid peerToken")
	}
	return &k, nil
}

// WriteKey writes k for the session with the given pid and socket path to
// dir with mode 0600 and returns the file's path.
func WriteKey(dir string, pid int, socketPath string, k *Key) (string, error) {
	if dir == "" {
		return "", errors.New("write key: empty dir")
	}
	if !k.PeerToken.Valid() {
		return "", errors.New("write key: invalid peerToken")
	}
	data, err := marshal(k)
	if err != nil {
		return "", fmt.Errorf("write key: %w", err)
	}
	name := KeyFileName(pid, socketPath)
	if err := writeAtomic(dir, name, data, 0o600); err != nil {
		return "", err
	}
	return filepath.Join(dir, name), nil
}

var keyName = regexp.MustCompile(`^(\d+)\.[0-9a-f]{64}\.key$`)

// ReadKey returns the key registered in dir for socketPath. If keys from
// more than one pid name the socket, ReadKey prefers the one whose owner
// is alive with a matching start time and reports an error if that does
// not settle it.
func ReadKey(dir, socketPath string) (*Key, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read key: %w", err)
	}
	suffix := "." + socketHash(socketPath) + ".key"
	var found []*Key
	for _, e := range ents {
		m := keyName.FindStringSubmatch(e.Name())
		if m == nil || !strings.HasSuffix(e.Name(), suffix) {
			continue
		}
		info, err := e.Info()
		if err != nil || info.Size() > 4096 {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			continue
		}
		k, err := DecodeKey(data)
		if err != nil {
			return nil, fmt.Errorf("read key %s: %w", e.Name(), err)
		}
		pid, _ := strconv.Atoi(m[1])
		if Alive(&Record{PID: pid, ProcStart: k.ProcStart}) {
			return k, nil
		}
		found = append(found, k)
	}
	switch len(found) {
	case 0:
		return nil, fmt.Errorf("read key: no key registered for %s", socketPath)
	case 1:
		return found[0], nil
	}
	return nil, fmt.Errorf("read key: %d keys name %s and none has a live owner", len(found), socketPath)
}
