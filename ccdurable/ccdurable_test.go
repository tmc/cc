package ccdurable

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

func openTest(t *testing.T) (*Log, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "log.jsonl")
	l, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return l, path
}

func kinds(es []Entry) []string {
	var ks []string
	for _, e := range es {
		ks = append(ks, e.Kind)
	}
	return ks
}

func TestLogReopen(t *testing.T) {
	l, path := openTest(t)
	if _, err := l.Commit([]Entry{{Kind: "a"}, {Kind: "b"}}, map[string]any{"d": 1}); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Commit([]Entry{{Kind: "c"}}, map[string]any{"d": 2}); err != nil {
		t.Fatal(err)
	}
	l.Close()

	tests := []struct {
		name  string
		tail  string
		kinds []string
	}{
		{"clean", "", []string{"a", "b", "c"}},
		{"torn without newline", `{"commit":3,"entries":[{"seq":4,"ki`, []string{"a", "b", "c"}},
		{"torn with newline", "{\"commit\":3,\n", []string{"a", "b", "c"}},
	}
	clean, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := filepath.Join(t.TempDir(), "log.jsonl")
			os.WriteFile(p, append(append([]byte(nil), clean...), tt.tail...), 0o600)
			l, err := Open(p)
			if err != nil {
				t.Fatal(err)
			}
			defer l.Close()
			if got := kinds(l.Entries(0, 0)); !reflect.DeepEqual(got, tt.kinds) {
				t.Errorf("entries = %v, want %v", got, tt.kinds)
			}
			var d int
			if _, err := l.Doc("d", &d); err != nil || d != 2 {
				t.Errorf("doc d = %d, %v; want 2", d, err)
			}
			// The torn tail is gone, so the next commit is readable.
			if _, err := l.Commit([]Entry{{Kind: "e"}}, nil); err != nil {
				t.Fatal(err)
			}
			l.Close()
			l2, err := Open(p)
			if err != nil {
				t.Fatal(err)
			}
			defer l2.Close()
			if got := l2.Head(); got != 4 {
				t.Errorf("head after reopen = %d, want 4", got)
			}
		})
	}
}

func TestLogCorruptMiddle(t *testing.T) {
	p := filepath.Join(t.TempDir(), "log.jsonl")
	os.WriteFile(p, []byte("garbage\n{\"commit\":1}\n"), 0o600)
	if _, err := Open(p); err == nil {
		t.Fatal("Open succeeded on a corrupt log")
	}
}

func TestWatchWindow(t *testing.T) {
	tests := []struct {
		name    string
		n       int // entries committed before watching
		from    int64
		window  int
		first   int64 // first entry seq in the first view, 0 if none
		gap     *Gap
		entries int
	}{
		{"empty", 0, 0, 3, 0, nil, 0},
		{"fits", 2, 0, 3, 1, nil, 2},
		{"newest window", 10, 0, 3, 8, &Gap{0, 8}, 3},
		{"resume fits", 10, 7, 5, 8, nil, 3},
		{"resume too far", 10, 2, 3, 8, &Gap{2, 8}, 3},
		{"resume at head", 10, 10, 3, 0, nil, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l, _ := openTest(t)
			for range tt.n {
				l.Commit([]Entry{{Kind: "x"}}, nil)
			}
			v, err := l.Watch(tt.from, tt.window).Next(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if len(v.Entries) != tt.entries {
				t.Fatalf("got %d entries, want %d", len(v.Entries), tt.entries)
			}
			if tt.entries > 0 && v.Entries[0].Seq != tt.first {
				t.Errorf("first seq = %d, want %d", v.Entries[0].Seq, tt.first)
			}
			if !reflect.DeepEqual(v.Gap, tt.gap) {
				t.Errorf("gap = %+v, want %+v", v.Gap, tt.gap)
			}
		})
	}
}

func TestWatchFollows(t *testing.T) {
	l, _ := openTest(t)
	w := l.Watch(0, 50)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := w.Next(ctx); err != nil {
		t.Fatal(err)
	}
	go func() {
		l.Commit([]Entry{{Kind: "a"}}, map[string]any{"d": "x"})
		l.Commit([]Entry{{Kind: "b"}}, nil)
	}()
	var got []string
	for len(got) < 2 {
		v, err := w.Next(ctx)
		if err != nil {
			t.Fatal(err)
		}
		got = append(got, kinds(v.Entries)...)
	}
	if !reflect.DeepEqual(got, []string{"a", "b"}) {
		t.Errorf("followed %v, want [a b]", got)
	}
}

func TestTranscriptGaps(t *testing.T) {
	l, _ := openTest(t)
	for range 10 {
		l.Commit([]Entry{{Kind: "x"}}, nil)
	}
	var tr Transcript
	v, _ := l.Watch(0, 3).Next(context.Background())
	tr.Merge(v)
	if got, want := tr.Gaps(), []Gap{{0, 8}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("gaps = %v, want %v", got, want)
	}
	tr.Fill(l.Entries(0, 4))
	if got, want := tr.Gaps(), []Gap{{4, 8}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after fill, gaps = %v, want %v", got, want)
	}
	tr.Fill(l.Entries(4, 0))
	if len(tr.Gaps()) != 0 || len(tr.Entries()) != 10 || tr.Cursor() != 10 {
		t.Errorf("after full fill: gaps %v, %d entries, cursor %d", tr.Gaps(), len(tr.Entries()), tr.Cursor())
	}
}

func TestSubmit(t *testing.T) {
	type step struct {
		sub    Submission
		status string
		inputs []string // delivered inputs, by ID
		err    error
	}
	tests := []struct {
		name  string
		steps []step
		inbox []string
	}{
		{"idle input runs", []step{
			{Submission{ID: "1", Text: "hi"}, Placed, []string{"1"}, nil},
		}, nil},
		{"busy follow-up queues", []step{
			{Submission{ID: "1", Text: "hi"}, Placed, []string{"1"}, nil},
			{Submission{ID: "2", Text: "more"}, Queued, nil, nil},
			{Submission{ID: "3", Mode: Steer, Text: "steer"}, Queued, nil, nil},
		}, []string{"2", "3"}},
		{"write is immediate while busy", []step{
			{Submission{ID: "1", Text: "hi"}, Placed, []string{"1"}, nil},
			{Submission{ID: "2", Mode: Write, Text: "note"}, Done, nil, nil},
		}, nil},
		{"reject when busy", []step{
			{Submission{ID: "1", Text: "hi"}, Placed, []string{"1"}, nil},
			{Submission{ID: "2", Text: "x", RejectIfBusy: true}, "", nil, ErrBusy},
		}, nil},
		{"duplicate id", []step{
			{Submission{ID: "1", Text: "hi"}, Placed, []string{"1"}, nil},
			{Submission{ID: "1", Text: "hi again"}, Placed, nil, nil},
		}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			l, _ := openTest(t)
			c := &Conversation{Log: l}
			for i, s := range tt.steps {
				st, d, err := c.Submit(s.sub)
				if !errors.Is(err, s.err) {
					t.Fatalf("step %d: err = %v, want %v", i, err, s.err)
				}
				if st.Status != s.status {
					t.Errorf("step %d: status = %q, want %q", i, st.Status, s.status)
				}
				var ids []string
				for _, in := range d.Inputs {
					ids = append(ids, in.ID)
				}
				if !reflect.DeepEqual(ids, s.inputs) {
					t.Errorf("step %d: delivered %v, want %v", i, ids, s.inputs)
				}
			}
			var inbox Inbox
			l.Doc(DocInbox, &inbox)
			var ids []string
			for _, it := range inbox.Items {
				ids = append(ids, it.ID)
			}
			if !reflect.DeepEqual(ids, tt.inbox) {
				t.Errorf("inbox = %v, want %v", ids, tt.inbox)
			}
		})
	}
}

func TestBoundaries(t *testing.T) {
	l, _ := openTest(t)
	c := &Conversation{Log: l}
	c.Submit(Submission{ID: "1", Text: "first"})
	c.Submit(Submission{ID: "2", Text: "follow"})
	c.Submit(Submission{ID: "3", Mode: Steer, Text: "steer"})

	d, err := c.PostTools()
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Inputs) != 1 || d.Inputs[0].ID != "3" {
		t.Fatalf("post-tools delivered %+v, want steer 3", d.Inputs)
	}
	live, _ := c.Live()
	if !reflect.DeepEqual(live.Run.Inputs, []string{"1", "3"}) {
		t.Fatalf("run inputs = %v, want [1 3]", live.Run.Inputs)
	}

	d, err = c.Answer(Entry{Kind: "claude.result", Text: "ok"}, Usage{CostUSD: 0.5})
	if err != nil {
		t.Fatal(err)
	}
	if len(d.Inputs) != 1 || d.Inputs[0].ID != "2" {
		t.Fatalf("final boundary delivered %+v, want follow-up 2", d.Inputs)
	}
	for _, id := range []string{"1", "3"} {
		st, _, _ := c.State(id)
		if st.Status != Done || st.Answer == 0 {
			t.Errorf("submission %s = %+v, want done with answer", id, st)
		}
	}
	var u Usage
	l.Doc(DocUsage, &u)
	if u.Runs != 1 || u.CostUSD != 0.5 {
		t.Errorf("usage = %+v", u)
	}
}

func TestResetAndContext(t *testing.T) {
	l, _ := openTest(t)
	c := &Conversation{Log: l}
	c.Submit(Submission{ID: "1", Text: "old work"})
	c.Answer(Entry{Kind: "claude.result", Text: "done"}, Usage{})
	c.SetSession("s1")
	_, d, err := c.Submit(Submission{ID: "2", Mode: Reset, Text: "We were fixing the login test. Continue."})
	if err != nil {
		t.Fatal(err)
	}
	if !d.NewSession || len(d.Inputs) != 1 {
		t.Fatalf("reset delivery = %+v, want new session with the note", d)
	}
	live, _ := c.Live()
	if live.Session != "" {
		t.Errorf("session after reset = %q, want empty", live.Session)
	}
	c.Submit(Submission{ID: "3", Mode: Write, Text: "side chat"})
	if got, want := kinds(c.Context()), []string{KindReset}; !reflect.DeepEqual(got, want) {
		t.Errorf("context kinds = %v, want %v", got, want)
	}
}

func TestRecover(t *testing.T) {
	l, path := openTest(t)
	c := &Conversation{Log: l}
	c.Submit(Submission{ID: "1", Text: "a"})
	c.Delivered("1")
	c.Submit(Submission{ID: "2", Mode: Steer, Text: "b"})
	c.PostTools() // places 2, not yet delivered
	l.Close()

	l, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	c = &Conversation{Log: l}
	d, resume, err := c.Recover(2)
	if err != nil {
		t.Fatal(err)
	}
	if len(resume) != 1 || resume[0].ID != "1" || len(d.Inputs) != 1 || d.Inputs[0].ID != "2" {
		t.Fatalf("recover: resume %+v, deliver %+v", resume, d.Inputs)
	}
	c.Recover(2)
	if _, _, err := c.Recover(2); err != nil {
		t.Fatal(err)
	}
	st, _, _ := c.State("1")
	if st.Status != Unanswered || st.Reason != "restart_limit" {
		t.Errorf("after 3 restarts, submission 1 = %+v, want unanswered restart_limit", st)
	}
}

func TestParseClaudeLine(t *testing.T) {
	tests := []struct {
		line       string
		kind, text string
		toolResult bool
	}{
		{`{"type":"system","subtype":"init","session_id":"s"}`, "claude.system", "init", false},
		{`{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"hi"},{"type":"tool_use","id":"t","name":"Bash","input":{}}]}}`, "claude.assistant", "hi\n[Bash]", false},
		{`{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t","content":"ok"}]}}`, "claude.user", "[result] ok", true},
		{`{"type":"result","subtype":"success","result":"done","total_cost_usd":0.25}`, "claude.result", "done", false},
	}
	for _, tt := range tests {
		l, err := ParseClaudeLine([]byte(tt.line))
		if err != nil {
			t.Fatal(err)
		}
		e := l.Entry()
		if e.Kind != tt.kind || e.Text != tt.text || l.IsToolResult() != tt.toolResult {
			t.Errorf("%s: got kind %q text %q toolResult %v", tt.line, e.Kind, e.Text, l.IsToolResult())
		}
	}
	if _, err := ParseClaudeLine([]byte(`{}`)); err == nil {
		t.Error("ParseClaudeLine accepted a line with no type")
	}
}
