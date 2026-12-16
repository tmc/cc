package ccswarm

import (
	"context"
	"encoding/json"
	"fmt"
	"path/filepath"
	"testing"
)

const boardFixture = "../testdata/antigravity-switch/brain/lead/.system_generated/swarm/board.jsonl"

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
