package ccpeer

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// fakeProcStart replaces the process start-time lookup for one test.
func fakeProcStart(t *testing.T, starts map[int]string) {
	t.Helper()
	old := procStart
	procStart = func(pid int) (string, error) {
		s, ok := starts[pid]
		if !ok {
			return "", errors.New("no such process")
		}
		return s, nil
	}
	t.Cleanup(func() { procStart = old })
}

func TestReadDirFixture(t *testing.T) {
	recs, err := ReadDir(filepath.Join("testdata", "sessions"))
	if err != nil {
		t.Fatal(err)
	}
	if len(recs) != 2 {
		t.Fatalf("ReadDir returned %d records, want 2", len(recs))
	}
	r := recs[0]
	if r.PID != 4242 || r.Version != "2.1.330" || r.PeerProtocol != 1 || r.MessagingSocketPath != "/tmp/cc-socks/4242.sock" {
		t.Errorf("record 0 = %+v", r)
	}
	if got, want := r.Address(), "uds:/tmp/cc-socks/4242.sock"; got != want {
		t.Errorf("Address = %q, want %q", got, want)
	}
	if recs[1].JobID == nil || *recs[1].JobID != "job-example" || recs[1].BridgeSessionID != nil {
		t.Errorf("record 1 nullable fields: jobId=%v bridgeSessionId=%v", recs[1].JobID, recs[1].BridgeSessionID)
	}
}

func TestReadDirRejectsUnknown(t *testing.T) {
	recs, err := ReadDir(filepath.Join("testdata", "sessions-bad"))
	if len(recs) != 1 || recs[0].PID != 5003 {
		t.Errorf("ReadDir kept %d records, want only 5003", len(recs))
	}
	if err == nil {
		t.Fatal("ReadDir reported no error for bad records")
	}
	for _, want := range []string{`5001.json: json: unknown field "telepathy"`, "5002.json: unsupported peerProtocol 2"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q does not mention %q", err, want)
		}
	}
}

func TestRecordRoundTrip(t *testing.T) {
	for _, name := range []string{"4242.json", "4343.json"} {
		data, err := os.ReadFile(filepath.Join("testdata", "sessions", name))
		if err != nil {
			t.Fatal(err)
		}
		r, err := DecodeRecord(data)
		if err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		if err := WriteRecord(dir, r); err != nil {
			t.Fatal(err)
		}
		back, err := ReadRecord(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		again, _ := marshal(back)
		first, _ := marshal(r)
		if string(again) != string(first) {
			t.Errorf("%s changed in round trip:\n%s\n%s", name, first, again)
		}
	}
}

func TestReadRecordPIDMismatch(t *testing.T) {
	dir := t.TempDir()
	data, _ := os.ReadFile(filepath.Join("testdata", "sessions", "4242.json"))
	os.WriteFile(filepath.Join(dir, "9.json"), data, 0o644)
	if _, err := ReadRecord(filepath.Join(dir, "9.json")); err == nil {
		t.Error("ReadRecord accepted a record whose pid does not match its file name")
	}
}

func TestAlive(t *testing.T) {
	self := os.Getpid()
	fakeProcStart(t, map[int]string{self: "Mon Nov  2 04:02:50 2026"})
	tests := []struct {
		name string
		r    Record
		want bool
	}{
		{"match, padded day", Record{PID: self, ProcStart: "Mon Nov 2 04:02:50 2026"}, true},
		{"recycled pid", Record{PID: self, ProcStart: "Tue Nov 3 04:02:50 2026"}, false},
		{"no procStart", Record{PID: self}, false},
		{"no process", Record{PID: 1 << 30, ProcStart: "Mon Nov 2 04:02:50 2026"}, false},
	}
	for _, tt := range tests {
		if got := Alive(&tt.r); got != tt.want {
			t.Errorf("%s: Alive = %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestProcStartSelf(t *testing.T) {
	s, err := ProcStart(os.Getpid())
	if err != nil {
		t.Skipf("ps unavailable: %v", err)
	}
	if !Alive(&Record{PID: os.Getpid(), ProcStart: s}) {
		t.Errorf("Alive(self with ProcStart %q) = false", s)
	}
}

func TestGroupByRepo(t *testing.T) {
	git := func(dir string, args ...string) {
		t.Helper()
		out, err := exec.Command("git", append([]string{"-C", dir}, args...)...).CombinedOutput()
		if err != nil {
			t.Skipf("git %v: %v: %s", args, err, out)
		}
	}
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	wt := filepath.Join(root, "wt")
	other := filepath.Join(root, "plain")
	os.MkdirAll(repo, 0o755)
	os.MkdirAll(other, 0o755)
	git(repo, "init", "-q")
	git(repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "commit", "-q", "--allow-empty", "-m", "x")
	git(repo, "worktree", "add", "-q", wt)

	recs := []*Record{
		{PID: 1, CWD: repo},
		{PID: 2, CWD: wt},
		{PID: 3, CWD: filepath.Join(repo)},
		{PID: 4, CWD: other},
	}
	groups := GroupByRepo(recs)
	if len(groups) != 2 {
		t.Fatalf("GroupByRepo made %d groups, want 2: %v", len(groups), groups)
	}
	for key, g := range groups {
		switch len(g) {
		case 3:
			if !strings.HasSuffix(key, ".git") {
				t.Errorf("repo group key %q is not a git dir", key)
			}
		case 1:
			if want, _ := filepath.EvalSymlinks(other); key != want {
				t.Errorf("non-repo group key = %q, want %q", key, want)
			}
		default:
			t.Errorf("group %q has %d records", key, len(g))
		}
	}
}

func TestIsLiveRegistry(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", home)
	t.Setenv("CC_SESSIONS_DIR", "")
	live := filepath.Join(home, "sessions")
	os.MkdirAll(live, 0o700)
	link := filepath.Join(t.TempDir(), "link")
	os.Symlink(live, link)
	for _, tt := range []struct {
		dir  string
		want bool
	}{
		{live, true},
		{live + "/", true},
		{link, true},
		{t.TempDir(), false},
	} {
		got, err := IsLiveRegistry(tt.dir)
		if err != nil || got != tt.want {
			t.Errorf("IsLiveRegistry(%q) = %v, %v; want %v", tt.dir, got, err, tt.want)
		}
	}
	// CC_SESSIONS_DIR moves the default but not the live registry.
	t.Setenv("CC_SESSIONS_DIR", t.TempDir())
	if got, _ := IsLiveRegistry(live); !got {
		t.Error("CC_SESSIONS_DIR hid the live registry")
	}
}
