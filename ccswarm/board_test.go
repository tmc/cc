package ccswarm

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
)

const boardFixture = "../testdata/antigravity-switch/brain/lead/.system_generated/swarm/board.jsonl"

func ExampleAction() {
	s, err := Read(context.Background(), boardFixture, Options{Activity: true})
	if err != nil {
		fmt.Println(err)
		return
	}
	for _, a := range s.Activity {
		if a.Posted > 0 {
			fmt.Println(a.Member, a.Model, a.Posted)
		}
	}
	// Output:
	// monitor a 2
}

func ExampleDelivery() {
	s, err := Read(context.Background(), boardFixture, Options{Inbox: true})
	if err != nil {
		fmt.Println(err)
		return
	}
	for _, d := range s.Inbox {
		if d.Kind == "notification" {
			fmt.Println(d.To, d.BoardSeq)
		}
	}
	// Output:
	// audit 2
}

func TestBoardAndDeliveries(t *testing.T) {
	s, err := Read(t.Context(), boardFixture, Options{Inbox: true, Activity: true, Models: true})
	if err != nil {
		t.Fatal(err)
	}
	if s.BoardHead != 2 || len(s.Messages) != 2 || len(s.Inbox) != 5 || len(s.Activity) != 6 {
		t.Fatalf("head %d, posts %d, inbox %d, actions %d", s.BoardHead, len(s.Messages), len(s.Inbox), len(s.Activity))
	}
	if m := s.Messages[0]; !slices.Equal(m.Mentions, []string{"monitor"}) || len(m.Tags)+len(m.SeqTags) != 0 {
		t.Errorf("brief body included in addressing: %+v", m)
	}
	m := s.Messages[1]
	if m.Model != "a" || m.Step == nil || *m.Step != 7 || m.ResultStep == nil || *m.ResultStep != 9 ||
		m.ToolUseID != s.Activity[4].ToolUseID || s.Activity[4].RequestID != "post-req" || s.Activity[4].BoardSeq != 2 {
		t.Errorf("post linkage = %+v", m)
	}
	if m.Seq != 2 || !slices.Equal(m.Mentions, []string{"audit", "coordinator"}) || !slices.Equal(m.SeqTags, []int{1}) || !slices.Equal(m.Tags, []string{"done"}) || m.RequestID != "post-req" {
		t.Errorf("post = %+v", m)
	}
	if d := s.Inbox[0]; d.From != "coordinator" || d.To != "monitor" || d.Kind != "brief" || d.BoardSeq != 1 || d.Read != nil {
		t.Errorf("brief = %+v", d)
	}
	if d := s.Inbox[3]; d.Kind != "notification" || d.BoardSeq != 2 || d.Read == nil || !*d.Read || !d.HideFromUser || d.To != "audit" {
		t.Errorf("notification = %+v", d)
	}
	if d := s.Inbox[4]; d.Kind != "task" || d.Step == nil || *d.Step != 2 || d.Read == nil || *d.Read {
		t.Errorf("task = %+v", d)
	}
	if a := s.Activity[0]; !a.StatusOnly || a.Head == nil || *a.Head != 1 || a.Returned != nil {
		t.Errorf("status = %+v", a)
	}
	if a := s.Activity[1]; a.Since == nil || *a.Since != 0 || a.Limit != 2 || a.Head == nil || *a.Head != 2 || !slices.Equal(a.Returned, []int{1}) || a.Note == "" {
		t.Errorf("partial read = %+v", a)
	}
	if a := s.Activity[2]; !slices.Equal(a.Seqs, []int{2}) || !slices.Equal(a.Returned, []int{2}) {
		t.Errorf("targeted read = %+v", a)
	}
	if a := s.Activity[3]; a.Head == nil || *a.Head != 1 || a.Returned == nil || len(a.Returned) != 0 {
		t.Errorf("empty read = %+v", a)
	}
	if a := s.Activity[4]; a.Posted != 2 || a.Model != "a" || a.Step != 7 || a.ResultStep == nil || *a.ResultStep != 9 {
		t.Errorf("post = %+v", a)
	}
	if a := s.Activity[5]; !a.MentionsOnly || a.Since == nil || *a.Since != 1 {
		t.Errorf("wait = %+v", a)
	}

	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	var copy Swarm
	if err := json.Unmarshal(b, &copy); err != nil {
		t.Fatal(err)
	}
	again, err := json.Marshal(copy)
	if err != nil || !reflect.DeepEqual(b, again) {
		t.Fatalf("swarm JSON round trip changed: %v", err)
	}
	if copy.Activity[3].Returned == nil {
		t.Error("empty read was lost")
	}
}

func TestBadBoard(t *testing.T) {
	path := filepath.Join(t.TempDir(), "board.jsonl")
	for _, line := range []string{`{`, `null`, `{"seq":1,"agent":""}`} {
		writeTextFile(t, path, line)
		if _, err := readAntigravityBoard(path); err == nil {
			t.Errorf("accepted invalid row %s", line)
		}
	}
}

func TestPendingDelivery(t *testing.T) {
	s := Swarm{Directory: filepath.Join(t.TempDir(), "lead"), Members: []Member{
		{Name: "coordinator", ConversationID: "lead"},
		{Name: "monitor", ConversationID: "worker"},
	}}
	dir := filepath.Join(s.Directory, ".system_generated", "messages")
	writeTextFile(t, filepath.Join(dir, "m.json"), `{"id":"m","sender":"system","recipient":"lead","sourceMetadata":{"conversationId":"worker","stepIndex":0}}`)
	writeTextFile(t, filepath.Join(dir, "read.json"), "{}")
	writeTextFile(t, filepath.Join(dir, "undelivered", "m"), "")
	if err := s.readInbox(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(s.Inbox) != 1 {
		t.Fatalf("got %d records, want one", len(s.Inbox))
	}
	m := s.Inbox[0]
	if m.From != "system" || m.SourceMember != "monitor" || !m.Undelivered || m.Read == nil || *m.Read || m.Step == nil || *m.Step != 0 {
		t.Errorf("delivery = %+v", m)
	}
}

func TestStatusTable(t *testing.T) {
	var a Action
	a.parseStatusTable(`head: #14 (tail_from_seq: #1)
| member | state | parked on | read | last post | park blocked |
|---|---|---|---|---|---|
| coordinator | waiting | mentions after #14 | #14 | #9 2026-12-06 11:21:32 | — |
| monitor | working | — | #10 | — | #12 |
`)
	if a.Head == nil || *a.Head != 14 || a.TailFromSeq == nil || *a.TailFromSeq != 1 || len(a.Members) != 2 {
		t.Fatalf("snapshot = %+v", a)
	}
	m, n := a.Members[0], a.Members[1]
	if m.Name != "coordinator" || m.ParkedOn != "mentions after #14" || m.LastReadSeq != 14 || m.LastPostSeq != 9 ||
		m.LastPostTime != "2026-12-06 11:21:32" || m.Killed != nil || m.Model != "" || n.ParkBlocked != "#12" || n.LastPostSeq != 0 {
		t.Errorf("members = %+v", a.Members)
	}
}

func TestDeliveryKinds(t *testing.T) {
	const alert = "[swarm] new board message #7"
	old := Delivery{Sender: "worker", Content: alert, HideFromUser: true,
		DeliveryStrategy: json.RawMessage(`"MESSAGE_DELIVERY_STRATEGY_NEXT_INVOCATION"`)}
	direct := old
	direct.SourceMetadata = json.RawMessage(`{"tool":{"conversationId":"worker","toolCall":{"name":"send_message"}}}`)
	for _, tt := range []struct {
		name   string
		msg    Delivery
		kind   string
		seq    int
		status string
	}{
		{"old", old, "notification", 7, ""},
		{"current", Delivery{Sender: "system", Content: alert}, "notification", 7, ""},
		{"direct", direct, "direct", 0, ""},
		{"quote", Delivery{Sender: "worker", Content: alert}, "message", 0, ""},
		{"extra", Delivery{Sender: "system", Content: alert + " and more"}, "system", 0, ""},
		{"restart", Delivery{Sender: "system", Content: "[Notice] All your subagents and background tasks have been stopped due to server restart. More text."}, "restart", 0, ""},
		{"finished", Delivery{Sender: "worker/task-3", Content: `Task id "worker/task-3" finished with result: OK`}, "task", 0, "finished"},
		{"canceled", Delivery{Sender: "worker/task-3", Content: `Task id "worker/task-3" was canceled with reason: stop`}, "task", 0, "canceled"},
		{"other task", Delivery{Sender: "worker/task-3", Content: `Task id "worker/task-4" finished with result: OK`}, "task", 0, ""},
	} {
		tt.msg.describe(nil)
		if tt.msg.Kind != tt.kind || tt.msg.BoardSeq != tt.seq || tt.msg.TaskStatus != tt.status {
			t.Errorf("%s: got kind %q, seq %d, task status %q", tt.name, tt.msg.Kind, tt.msg.BoardSeq, tt.msg.TaskStatus)
		}
	}
}

func TestLinkBoardAmbiguous(t *testing.T) {
	result := 3
	post := Message{Agent: "worker", Text: "done", Seq: 7}
	brief := Message{Agent: "lead", Text: "@worker begin", Seq: 1, Kind: "brief"}
	send := Action{Member: "worker", Tool: "post_message", Text: "done", Posted: 7, ResultStep: &result}
	add := Action{Member: "lead", Tool: "swarm", Operation: "add", Status: "added", To: "worker", Text: "begin", ResultStep: &result}
	for _, tt := range []struct {
		name    string
		rows    []Message
		actions []Action
	}{
		{"repeated sequence", []Message{post, post}, []Action{send}},
		{"repeated post", []Message{post}, []Action{send, send}},
		{"wrong sender", []Message{{Agent: "other", Text: "done", Seq: 7}}, []Action{send}},
		{"wrong text", []Message{{Agent: "worker", Text: "new", Seq: 7}}, []Action{send}},
		{"repeated brief", []Message{brief, brief}, []Action{add}},
		{"repeated add", []Message{brief}, []Action{add, add}},
	} {
		s := Swarm{Backend: "antigravity", Messages: tt.rows, Activity: tt.actions}
		s.linkBoard()
		for _, m := range s.Messages {
			if m.Step != nil {
				t.Errorf("%s: linked message: %+v", tt.name, m)
			}
		}
		for _, a := range s.Activity {
			if a.BoardSeq != 0 {
				t.Errorf("%s: linked action: %+v", tt.name, a)
			}
		}
	}
}

func TestBoardWithoutResult(t *testing.T) {
	post := Message{Seq: 139, Agent: "worker", Text: "done", RequestID: "r"}
	call := Action{Member: "worker", Tool: "post_message", Text: "done", Step: 50, Model: "a", CompactOnly: true}
	s := Swarm{Backend: "antigravity", Messages: []Message{post}, Activity: []Action{call}}
	s.linkBoard()
	a, m := s.Activity[0], s.Messages[0]
	if m.Step == nil || *m.Step != 50 || m.MatchedBy != "text" || m.ResultStep != nil || a.MatchedBy != "text" || a.BoardSeq != 139 || a.RequestID != "" || a.Posted != 0 {
		t.Fatalf("call without acknowledgment: %+v %+v", m, a)
	}
	other := post
	other.Seq++
	failed := call
	failed.Error = "rejected"
	for _, tt := range []struct {
		name  string
		posts []Message
		calls []Action
	}{
		{"retry", []Message{post}, []Action{call, call}},
		{"same text", []Message{post, other}, []Action{call}},
		{"error", []Message{post}, []Action{failed}},
		{"wrong author", []Message{{Seq: 139, Agent: "lead", Text: "done"}}, []Action{call}},
		{"wrong text", []Message{{Seq: 139, Agent: "worker", Text: "done!"}}, []Action{call}},
	} {
		s := Swarm{Backend: "antigravity", Messages: tt.posts, Activity: tt.calls}
		s.linkBoard()
		if s.Messages[0].Step != nil || s.Activity[0].BoardSeq != 0 {
			t.Errorf("%s: unexpected match", tt.name)
		}
	}
}
