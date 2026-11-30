package ccpeer

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestMailbox(t *testing.T) {
	mb, err := OpenMailbox(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		if err := mb.Deliver(&Mail{Kind: "user", Body: fmt.Sprint(i)}); err != nil {
			t.Fatal(err)
		}
	}
	if n, _ := mb.Unread(); n != 3 {
		t.Fatalf("Unread = %d, want 3", n)
	}
	got, err := mb.Read(2)
	if err != nil || len(got) != 2 || got[0].Body != "0" || got[1].Body != "1" {
		t.Fatalf("Read(2) = %v, %v", got, err)
	}
	got, _ = mb.Read(0)
	if len(got) != 1 || got[0].Body != "2" {
		t.Fatalf("Read(0) = %v", got)
	}
	if n, _ := mb.Unread(); n != 0 {
		t.Errorf("Unread after reading = %d", n)
	}
	if tmp, _ := os.ReadDir(filepath.Join(mb.Dir(), "tmp")); len(tmp) != 0 {
		t.Errorf("tmp/ not empty: %v", tmp)
	}
}

func TestMailboxTrim(t *testing.T) {
	mb, _ := OpenMailbox(t.TempDir())
	for i := range MaxMailboxMessages - 2 {
		mb.Deliver(&Mail{Body: fmt.Sprint("old", i)})
	}
	mb.Read(0) // all read
	for i := range 5 {
		mb.Deliver(&Mail{Body: fmt.Sprint("new", i)})
	}
	cur, _ := mb.list("cur")
	unread, _ := mb.list("new")
	if len(cur)+len(unread) != MaxMailboxMessages || len(unread) != 5 {
		t.Errorf("after trim: %d read, %d unread; want %d total with 5 unread", len(cur), len(unread), MaxMailboxMessages)
	}
}

func TestMailboxConcurrent(t *testing.T) {
	mb, _ := OpenMailbox(t.TempDir())
	var wg sync.WaitGroup
	seen := make(chan string, 100)
	for i := range 50 {
		wg.Add(1)
		go func() { defer wg.Done(); mb.Deliver(&Mail{Body: fmt.Sprint(i)}) }()
	}
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ms, _ := mb.Read(0)
			for _, m := range ms {
				seen <- m.Body
			}
		}()
	}
	wg.Wait()
	ms, _ := mb.Read(0)
	for _, m := range ms {
		seen <- m.Body
	}
	close(seen)
	got := map[string]int{}
	for b := range seen {
		got[b]++
	}
	if len(got) != 50 {
		t.Errorf("read %d distinct messages, want 50", len(got))
	}
	for b, n := range got {
		if n != 1 {
			t.Errorf("message %s read %d times", b, n)
		}
	}
}

func TestMailFromReceipt(t *testing.T) {
	m := &Message{Role: RolePeer, Frame: &ControlFrame{
		Action:    ActionPeerMessageStatus,
		Status:    "delivered",
		OrigMsgID: "e180473e-b12c-49d5-87fc-2297bf62ee81",
		MsgID:     "03adc201-3f44-42a9-885d-962c937387bc",
		From:      "uds:/tmp/cc-socks/1.sock",
	}}
	got := MailFromMessage(m)
	if got.Kind != "control:peer_message_status" || got.Status != "delivered" || got.OrigMsgID != "e180473e-b12c-49d5-87fc-2297bf62ee81" {
		t.Errorf("MailFromMessage = %+v", got)
	}
}
