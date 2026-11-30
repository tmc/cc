package ccpeer

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"

	"github.com/tmc/cc/ccgit"
	"github.com/tmc/cc/ccpaths"
)

// ProtocolVersion is the only peerProtocol value this package understands.
const ProtocolVersion = 1

// A Record is one session's registry entry, stored as <pid>.json in the
// sessions directory. Claude Code adds fields over time; every field it is
// known to write is listed here so that decoding can reject the rest.
type Record struct {
	PID                    int          `json:"pid"`
	SessionID              string       `json:"sessionId"`
	CWD                    string       `json:"cwd"`
	StartedAt              int64        `json:"startedAt"`
	ProcStart              string       `json:"procStart,omitempty"`
	ProcStartFt            string       `json:"procStartFt,omitempty"`
	Version                string       `json:"version,omitempty"`
	PeerProtocol           int          `json:"peerProtocol,omitempty"`
	PeerFeatures           []string     `json:"peerFeatures,omitempty"`
	Kind                   string       `json:"kind,omitempty"`
	Entrypoint             string       `json:"entrypoint,omitempty"`
	HostSessionID          string       `json:"hostSessionId,omitempty"`
	PIDDomain              string       `json:"pidDomain,omitempty"`
	AsksForConvertedSkills *bool        `json:"asksForConvertedSkills,omitempty"`
	Tmux                   string       `json:"tmux,omitempty"`
	MessagingSocketPath    string       `json:"messagingSocketPath,omitempty"`
	Name                   string       `json:"name,omitempty"`
	NameSource             string       `json:"nameSource,omitempty"`
	NameSince              int64        `json:"nameSince,omitempty"`
	FormerNames            []FormerName `json:"formerNames,omitempty"`
	LogPath                string       `json:"logPath,omitempty"`
	Agent                  string       `json:"agent,omitempty"`
	JobID                  *string      `json:"jobId,omitempty"`
	ParkedJobID            string       `json:"parkedJobId,omitempty"`
	Spare                  bool         `json:"spare,omitempty"`
	BridgeSessionID        *string      `json:"bridgeSessionId,omitempty"`
	Status                 string       `json:"status,omitempty"`
	WaitingFor             string       `json:"waitingFor,omitempty"`
	State                  string       `json:"state,omitempty"`
	Detail                 string       `json:"detail,omitempty"`
	Tempo                  string       `json:"tempo,omitempty"`
	Needs                  string       `json:"needs,omitempty"`
	UpdatedAt              int64        `json:"updatedAt,omitempty"`
	StatusUpdatedAt        int64        `json:"statusUpdatedAt,omitempty"`
}

// A FormerName is a name a session used before its current one.
type FormerName struct {
	Name      string `json:"name"`
	Until     int64  `json:"until"`
	SessionID string `json:"sessionId,omitempty"`
}

// Address returns the record's peer address: "uds:" followed by its
// percent-encoded socket path. It returns "" if the record has no socket.
func (r *Record) Address() string {
	if r.MessagingSocketPath == "" {
		return ""
	}
	return Address(r.MessagingSocketPath)
}

// DefaultDir returns the sessions directory Claude Code uses:
// $CLAUDE_CONFIG_DIR/sessions, or ~/.claude/sessions. CC_SESSIONS_DIR
// overrides it.
func DefaultDir() (string, error) {
	if dir := os.Getenv("CC_SESSIONS_DIR"); dir != "" {
		return dir, nil
	}
	return LiveRegistryDir()
}

// LiveRegistryDir returns the directory live Claude Code sessions register
// in: $CLAUDE_CONFIG_DIR/sessions, or ~/.claude/sessions. Unlike
// [DefaultDir] it ignores CC_SESSIONS_DIR.
func LiveRegistryDir() (string, error) {
	if dir := os.Getenv("CLAUDE_CONFIG_DIR"); dir != "" {
		return filepath.Join(dir, "sessions"), nil
	}
	home, err := ccpaths.ClaudeHome()
	if err != nil {
		return "", fmt.Errorf("sessions dir: %w", err)
	}
	return filepath.Join(home, "sessions"), nil
}

// IsLiveRegistry reports whether dir is the registry live Claude Code
// sessions use, [LiveRegistryDir] or ~/.claude/sessions, after resolving
// symbolic links. Callers that write to a
// registry, or send to the sessions in one, use it to refuse the live one.
func IsLiveRegistry(dir string) (bool, error) {
	live, err := LiveRegistryDir()
	if err != nil {
		return false, err
	}
	cands := []string{live}
	if home, err := os.UserHomeDir(); err == nil {
		cands = append(cands, filepath.Join(home, ".claude", "sessions"))
	}
	for _, c := range cands {
		same, err := samePath(dir, c)
		if err != nil || same {
			return same, err
		}
	}
	return false, nil
}

// samePath reports whether a and b name the same directory. A path that
// does not exist is compared by its cleaned absolute form.
func samePath(a, b string) (bool, error) {
	ra, err := resolve(a)
	if err != nil {
		return false, err
	}
	rb, err := resolve(b)
	if err != nil {
		return false, err
	}
	return ra == rb, nil
}

func resolve(p string) (string, error) {
	abs, err := filepath.Abs(p)
	if err != nil {
		return "", err
	}
	if r, err := filepath.EvalSymlinks(abs); err == nil {
		return r, nil
	}
	return filepath.Clean(abs), nil
}

var recordName = regexp.MustCompile(`^(\d+)\.json$`)

// ReadRecord reads and strictly decodes one record file. A field this
// package does not know, or a peerProtocol other than [ProtocolVersion],
// is an error.
func ReadRecord(path string) (*Record, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read record: %w", err)
	}
	r, err := DecodeRecord(data)
	if err != nil {
		return nil, fmt.Errorf("record %s: %w", filepath.Base(path), err)
	}
	if m := recordName.FindStringSubmatch(filepath.Base(path)); m != nil {
		if pid, _ := strconv.Atoi(m[1]); pid != r.PID {
			return nil, fmt.Errorf("record %s: pid %d does not match file name", filepath.Base(path), r.PID)
		}
	}
	return r, nil
}

// DecodeRecord strictly decodes a record.
func DecodeRecord(data []byte) (*Record, error) {
	var r Record
	if err := decodeStrict(data, &r); err != nil {
		return nil, err
	}
	if r.PID <= 0 {
		return nil, errors.New("missing pid")
	}
	if r.PeerProtocol != 0 && r.PeerProtocol != ProtocolVersion {
		return nil, fmt.Errorf("unsupported peerProtocol %d (want %d)", r.PeerProtocol, ProtocolVersion)
	}
	return &r, nil
}

// ReadDir reads every <pid>.json record in dir, sorted by pid. Records that
// fail to decode are skipped and their errors joined into the returned
// error, so one bad record does not hide the rest.
func ReadDir(dir string) ([]*Record, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("read sessions dir: %w", err)
	}
	var recs []*Record
	var errs []error
	for _, e := range ents {
		if !recordName.MatchString(e.Name()) {
			continue
		}
		r, err := ReadRecord(filepath.Join(dir, e.Name()))
		if err != nil {
			errs = append(errs, err)
			continue
		}
		recs = append(recs, r)
	}
	sort.Slice(recs, func(i, j int) bool { return recs[i].PID < recs[j].PID })
	return recs, errors.Join(errs...)
}

// WriteRecord writes r to dir/<pid>.json, creating dir with mode 0700.
// The write is atomic: a reader sees the old record or the new one.
func WriteRecord(dir string, r *Record) error {
	if dir == "" {
		return errors.New("write record: empty dir")
	}
	if r.PID <= 0 {
		return errors.New("write record: missing pid")
	}
	data, err := marshal(r)
	if err != nil {
		return fmt.Errorf("write record: %w", err)
	}
	return writeAtomic(dir, fmt.Sprintf("%d.json", r.PID), data, 0o644)
}

// RemoveRecord removes dir/<pid>.json.
func RemoveRecord(dir string, pid int) error {
	err := os.Remove(filepath.Join(dir, fmt.Sprintf("%d.json", pid)))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove record: %w", err)
	}
	return nil
}

// Alive reports whether the process that wrote r is still running: its pid
// exists and its start time matches r.ProcStart. A record without a
// ProcStart is never alive, because a bare pid may have been reused.
func Alive(r *Record) bool {
	if r.PID <= 0 || r.ProcStart == "" {
		return false
	}
	if err := syscall.Kill(r.PID, 0); err != nil && !errors.Is(err, syscall.EPERM) {
		return false
	}
	start, err := procStart(r.PID)
	if err != nil {
		return false
	}
	return normalizeSpace(start) == normalizeSpace(r.ProcStart)
}

// ProcStart returns the start time of process pid in the form Claude Code
// records: ps's lstart column, in UTC.
func ProcStart(pid int) (string, error) {
	return procStart(pid)
}

// procStart is a variable so tests can fake process start times.
var procStart = func(pid int) (string, error) {
	cmd := exec.Command("ps", "-o", "lstart=", "-p", strconv.Itoa(pid))
	cmd.Env = append(os.Environ(), "TZ=UTC", "LC_ALL=C")
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("ps %d: %w", pid, err)
	}
	s := normalizeSpace(string(out))
	if s == "" {
		return "", fmt.Errorf("ps %d: no start time", pid)
	}
	return s, nil
}

func normalizeSpace(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// GroupByRepo groups records by the git common directory of their working
// directory, so that sessions in different worktrees of one repository land
// in one group. A record whose directory is not in a git repository is
// grouped by the directory itself.
func GroupByRepo(recs []*Record) map[string][]*Record {
	groups := make(map[string][]*Record)
	cache := make(map[string]string)
	for _, r := range recs {
		key, ok := cache[r.CWD]
		if !ok {
			key = r.CWD
			if gc, err := ccgit.ResolveGitContext(r.CWD); err == nil && gc.GitCommonDir != "" {
				key = gc.GitCommonDir
			}
			if r, err := resolve(key); err == nil {
				key = r
			}
			cache[r.CWD] = key
		}
		groups[key] = append(groups[key], r)
	}
	return groups
}

// decodeStrict decodes one JSON value into v, rejecting unknown fields,
// field names that match only case-insensitively, and trailing data.
func decodeStrict(data []byte, v any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return err
	}
	if dec.More() {
		return errors.New("trailing data after JSON value")
	}
	return checkKeys(data, reflect.TypeOf(v))
}

// checkKeys reports an object key in data that is not spelled exactly as
// a json tag of t, looking into nested structs and slices of structs.
func checkKeys(data []byte, t reflect.Type) error {
	for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice {
		if t == reflect.TypeFor[json.RawMessage]() {
			return nil
		}
		if t.Kind() == reflect.Slice {
			var elems []json.RawMessage
			if json.Unmarshal(data, &elems) != nil {
				return nil
			}
			for _, e := range elems {
				if err := checkKeys(e, t.Elem()); err != nil {
					return err
				}
			}
			return nil
		}
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return nil
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(data, &obj) != nil {
		return nil
	}
	fields := make(map[string]reflect.Type)
	for i := 0; i < t.NumField(); i++ {
		f := t.Field(i)
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name != "" && name != "-" {
			fields[name] = f.Type
		}
	}
	for k, raw := range obj {
		ft, ok := fields[k]
		if !ok {
			return fmt.Errorf("json: unknown field %q", k)
		}
		if err := checkKeys(raw, ft); err != nil {
			return err
		}
	}
	return nil
}

// marshal encodes v without HTML escaping, as Claude Code's JSON.stringify
// does, and without a trailing newline.
func marshal(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// writeAtomic writes data to dir/name through a temporary file and rename.
func writeAtomic(dir, name string, data []byte, perm os.FileMode) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("write %s: %w", name, err)
	}
	f, err := os.CreateTemp(dir, name+".tmp.*")
	if err != nil {
		return fmt.Errorf("write %s: %w", name, err)
	}
	tmp := f.Name()
	defer os.Remove(tmp)
	if err := f.Chmod(perm); err != nil {
		f.Close()
		return fmt.Errorf("write %s: %w", name, err)
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return fmt.Errorf("write %s: %w", name, err)
	}
	if err := f.Close(); err != nil {
		return fmt.Errorf("write %s: %w", name, err)
	}
	if err := os.Rename(tmp, filepath.Join(dir, name)); err != nil {
		return fmt.Errorf("write %s: %w", name, err)
	}
	return nil
}
