package ccswarm

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/tmc/cc"
)

func TestStepPayload(t *testing.T) {
	// Each embedded step was created at second 1 and sent at second 2.
	for _, tt := range []struct {
		kind, wire, source, tag string
	}{
		{"USER_INPUT", "\x08\x0e\x20\x03\x2a\x04\x0a\x02\x08\x01\x9a\x01\x04\x12\x02hi", "USER_EXPLICIT", "USER_REQUEST"},
		{"SYSTEM_MESSAGE", "\x08\x65\x20\x03\x2a\x04\x0a\x02\x08\x01\x92\x07\x04\x0a\x02hi", "SYSTEM", "SYSTEM_MESSAGE"},
	} {
		t.Run(tt.kind, func(t *testing.T) {
			raw, _ := json.Marshal([]byte(tt.wire))
			d := Delivery{StepPayload: raw, Sender: "lead", Recipient: "w", Timestamp: time.Unix(2, 0)}
			d.describe(nil)
			if d.PayloadType != tt.kind || d.PayloadText != "hi" || d.PayloadTime.Unix() != 1 || d.Content != "" || d.Kind != "step" {
				t.Fatalf("step: %+v", d)
			}
			body := "<" + tt.tag + ">\nhi\n</" + tt.tag + ">"
			e := cc.Entry{Timestamp: time.Unix(1, 0), Antigravity: &cc.AntigravityStep{StepIndex: 0, Type: tt.kind, Source: tt.source}}
			if tt.kind == "USER_INPUT" {
				content, _ := json.Marshal(body + "\n<ADDITIONAL_METADATA>\nmore\n</ADDITIONAL_METADATA>")
				e.Message = &cc.Message{Role: "user", Content: content}
			} else {
				e.Content = body
			}
			s := Swarm{Inbox: []Delivery{d}}
			s.linkReceipts("w", []cc.Entry{e})
			if step := s.Inbox[0].RecipientStep; step == nil || *step != 0 {
				t.Fatalf("receipt: %+v", s.Inbox)
			}
			s.Inbox = []Delivery{d}
			other := e
			step := *e.Antigravity
			step.StepIndex = 7
			other.Antigravity = &step
			s.linkReceipts("w", []cc.Entry{e, other})
			if got := s.Inbox[0]; got.RecipientStep != nil || !slices.Equal(got.CandidateSteps, []int{0, 7}) {
				t.Fatalf("ambiguous receipt: %+v", got)
			}
			for _, bad := range []string{tt.wire[:len(tt.wire)-1], tt.wire + "\x08\x0e", tt.wire + "\x12\xff", tt.wire + "\x12\x7f", tt.wire + "\x03"} {
				raw, _ := json.Marshal([]byte(bad))
				d := Delivery{StepPayload: raw}
				d.describeStep()
				if d.PayloadText != "" || d.PayloadType != "" {
					t.Errorf("decoded malformed step %x", bad)
				}
			}
		})
	}
}

func TestInheritedReceipt(t *testing.T) {
	const body = "<SYSTEM_MESSAGE>\n[Message] timestamp=1970-01-01T00:00:01Z sender=lead priority=HIGH content=hi\n</SYSTEM_MESSAGE>"
	d := Delivery{Recipient: "worker", Sender: "lead", Content: "hi", Timestamp: time.Unix(1, 0), Priority: "HIGH"}
	e := cc.Entry{Content: body, Inherited: true, Antigravity: &cc.AntigravityStep{Type: "SYSTEM_MESSAGE", Source: "SYSTEM", StepIndex: 3}}
	s := Swarm{Inbox: []Delivery{d}}
	s.linkReceipts("worker", []cc.Entry{e})
	if got := s.Inbox[0]; !got.Inherited || got.RecipientStep == nil || *got.RecipientStep != 3 {
		t.Fatalf("receipt: %+v", got)
	}
	s.Inbox = []Delivery{d, d}
	s.linkReceipts("worker", []cc.Entry{e})
	if s.Inbox[0].Inherited || s.Inbox[1].Inherited {
		t.Fatal("ambiguous inbox records")
	}
}
