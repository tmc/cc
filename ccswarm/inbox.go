package ccswarm

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/tmc/cc"
	"github.com/tmc/cc/internal/antigravityread"
)

// A Delivery is one inbox record. A board notification points at a post.
// It is neither another post nor evidence that the recipient read the post.
// Sender and Recipient retain native IDs. From and To are roster names
// when known. Read is nil when no read-state file is available.
// Undelivered records the presence of a separate pending-delivery marker.
type Delivery struct {
	ID               string          `json:"id,omitempty"`
	Sender           string          `json:"sender"`
	Model            string          `json:"model,omitempty"` // the sending response, when matched
	Recipient        string          `json:"recipient"`
	Priority         string          `json:"priority,omitempty"`
	Timestamp        time.Time       `json:"timestamp,omitzero"`
	Content          string          `json:"content,omitempty"`
	HideFromUser     bool            `json:"hideFromUser,omitempty"`
	DeliveryStrategy json.RawMessage `json:"deliveryStrategy,omitempty"`
	StepPayload      json.RawMessage `json:"stepPayload,omitempty"`
	RenderDetails    json.RawMessage `json:"renderDetails,omitempty"`
	SourceMetadata   json.RawMessage `json:"sourceMetadata,omitempty"`

	PayloadType    string    `json:"payload_type,omitempty"`
	PayloadText    string    `json:"payload_text,omitempty"`
	PayloadTime    time.Time `json:"payload_time,omitzero"`
	Inherited      bool      `json:"inherited,omitempty"` // receipt copied when a worker forked
	Kind           string    `json:"kind"`
	From           string    `json:"from"`
	To             string    `json:"to"`
	Title          string    `json:"title,omitempty"`
	TaskStatus     string    `json:"task_status,omitempty"` // finished or canceled when explicitly reported
	Read           *bool     `json:"read,omitempty"`
	Undelivered    bool      `json:"undelivered,omitempty"`
	BoardSeq       int       `json:"board_seq,omitempty"`
	SourceID       string    `json:"source_id,omitempty"`
	SourceMember   string    `json:"source_member,omitempty"`
	RootID         string    `json:"root_id,omitempty"`
	Step           *int      `json:"step,omitempty"`
	Tool           string    `json:"tool,omitempty"`
	ToolCallID     string    `json:"tool_call_id,omitempty"`
	ToolStep       *int      `json:"tool_step,omitempty"`
	ToolUseID      string    `json:"tool_use_id,omitempty"`
	SendStep       *int      `json:"send_step,omitempty"`
	RecipientStep  *int      `json:"recipient_step,omitempty"`
	CandidateSteps []int     `json:"candidate_steps,omitempty"` // possible receipts when no unique pairing exists
}

func (s *Swarm) readInbox(ctx context.Context) error {
	if s.Backend == "claude" {
		for _, m := range s.Messages {
			s.Inbox = append(s.Inbox, Delivery{ID: m.ID, Sender: m.Agent, Recipient: m.To, Timestamp: m.Time, Content: m.Text, Kind: m.Kind, From: m.Agent, To: m.To, Read: m.Read, Title: m.Summary})
		}
		return nil
	}
	seen := make(map[string]bool)
	for m := range s.Participants() {
		if seen[m.ConversationID] {
			continue
		}
		seen[m.ConversationID] = true
		inbox, err := s.memberInbox(ctx, m.ConversationID, m.SessionPath)
		if err != nil {
			return err
		}
		s.Inbox = append(s.Inbox, inbox...)
	}
	sort.SliceStable(s.Inbox, func(i, j int) bool {
		if s.Inbox[i].Timestamp.Equal(s.Inbox[j].Timestamp) {
			return s.Inbox[i].ID < s.Inbox[j].ID
		}
		return s.Inbox[i].Timestamp.Before(s.Inbox[j].Timestamp)
	})
	return nil
}

func (s *Swarm) memberInbox(ctx context.Context, id, transcript string) ([]Delivery, error) {
	if id == "" || id == "." || id == ".." || filepath.Base(id) != id {
		return nil, nil
	}
	var dir string
	if transcript != "" {
		dir = filepath.Join(antigravityread.SessionDir(transcript), ".system_generated", "messages")
	} else if s.Directory != "" {
		dir = filepath.Join(filepath.Dir(s.Directory), id, ".system_generated", "messages")
	} else {
		return nil, nil
	}
	files, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read inbox %s: %w", id, err)
	}
	var read map[string]bool
	if data, err := os.ReadFile(filepath.Join(dir, "read.json")); err == nil {
		if err := json.Unmarshal(data, &read); err != nil {
			return nil, fmt.Errorf("read inbox state %s: %w", id, err)
		}
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	pending, err := os.ReadDir(filepath.Join(dir, "undelivered"))
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	undelivered := make(map[string]bool)
	for _, f := range pending {
		if !f.IsDir() {
			undelivered[f.Name()] = true
		}
	}
	names := make(map[string]string)
	for m := range s.Participants() {
		names[m.ConversationID] = m.Name
	}
	var inbox []Delivery
	for _, f := range files {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if f.IsDir() || filepath.Ext(f.Name()) != ".json" || f.Name() == "read.json" {
			continue
		}
		path := filepath.Join(dir, f.Name())
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		var m Delivery
		if err := json.Unmarshal(data, &m); err != nil {
			return nil, fmt.Errorf("read message %s: %w", path, err)
		}
		if m.Recipient != id {
			continue
		}
		if m.ID == "" {
			m.ID = strings.TrimSuffix(f.Name(), ".json")
		}
		if read != nil {
			v := read[m.ID]
			m.Read = &v
		}
		m.Undelivered = undelivered[m.ID]
		m.describe(names)
		inbox = append(inbox, m)
	}
	return inbox, nil
}

func (m *Delivery) describe(names map[string]string) {
	m.From, m.To = names[m.Sender], names[m.Recipient]
	if m.From == "" {
		m.From = m.Sender
	}
	if m.To == "" {
		m.To = m.Recipient
	}
	if len(m.StepPayload) > 0 {
		m.describeStep()
	}
	var details struct{ MessageTitle string }
	if json.Unmarshal(m.RenderDetails, &details) == nil {
		m.Title = details.MessageTitle
	}
	var src struct {
		ConversationID, RootConversationID string
		StepIndex                          *int
		Tool                               struct {
			ConversationID string
			StepIndex      *int
			ToolCall       struct{ ID, Name string }
		}
	}
	if json.Unmarshal(m.SourceMetadata, &src) == nil {
		m.SourceID, m.RootID, m.Step = src.ConversationID, src.RootConversationID, src.StepIndex
		m.SourceMember = names[m.SourceID]
		m.Tool, m.ToolCallID, m.ToolStep = src.Tool.ToolCall.Name, src.Tool.ToolCall.ID, src.Tool.StepIndex
	}
	// Early board notifications use the author's conversation ID. The
	// harness hides them and queues them for the next invocation. A
	// send_message quoting that text still has its own source metadata.
	if m.Sender == "system" || m.HideFromUser && len(m.SourceMetadata) == 0 &&
		string(m.DeliveryStrategy) == `"MESSAGE_DELIVERY_STRATEGY_NEXT_INVOCATION"` {
		if n, ok := strings.CutPrefix(m.Content, "[swarm] new board message #"); ok {
			if seq, err := strconv.Atoi(strings.TrimSpace(n)); err == nil && seq > 0 {
				m.Kind, m.BoardSeq = "notification", seq
				return
			}
		}
	}
	switch {
	case m.Sender == "system":
		m.Kind = "system"
		if strings.HasPrefix(m.Title, "Error from ") && names[m.SourceID] != "" {
			m.Kind = "worker_error"
		} else if strings.HasPrefix(m.Content, "[Notice] All your subagents and background tasks have been stopped due to server restart.") {
			m.Kind = "restart"
		}
	case m.Tool == "invoke_subagent" && src.Tool.ConversationID == m.Sender:
		m.Kind = "invocation"
	case m.Tool == "send_message" && src.Tool.ConversationID == m.Sender:
		m.Kind = "direct"
	case strings.Contains(m.Sender, "/task-"):
		m.Kind = "task"
		if tail, ok := strings.CutPrefix(m.Content, `Task id "`+m.Sender+`" `); ok {
			switch {
			case strings.HasPrefix(tail, "finished with result:"):
				m.TaskStatus = "finished"
			case strings.HasPrefix(tail, "was canceled "):
				m.TaskStatus = "canceled"
			}
		}
	case len(m.StepPayload) > 0:
		m.Kind = "step"
	default:
		m.Kind = "message"
		if tail, ok := strings.CutPrefix(m.Content, "You have just started. Your assignment (recorded on the board as #"); ok {
			n, _, _ := strings.Cut(tail, " ")
			if seq, err := strconv.Atoi(n); err == nil && seq > 0 {
				m.Kind, m.BoardSeq = "brief", seq
			}
		}
	}
}

// A direct message appears in the sender's transcript, the recipient's
// inbox and a system step in the recipient's transcript. The tool step
// recorded in the inbox is the result, not the planner step that sent it.
// The outer source step may refer to an entirely different conversation.
func (s *Swarm) linkSends() {
	type key struct {
		from, to string
		step     int
	}
	byResult := make(map[key]*Delivery)
	for i := range s.Inbox {
		d := &s.Inbox[i]
		if (d.Kind == "direct" || d.Kind == "invocation") && d.ToolStep != nil && !d.Inherited {
			k := key{d.Sender, d.Recipient, *d.ToolStep}
			if _, seen := byResult[k]; seen {
				byResult[k] = nil
			} else {
				byResult[k] = d
			}
		}
	}
	names := make(map[string]string)
	for m := range s.Participants() {
		names[m.ConversationID] = m.Name
	}
	for i := range s.Activity {
		a := &s.Activity[i]
		if a.Tool != "send_message" && a.Tool != "invoke_subagent" {
			continue
		}
		if to := names[a.Recipient]; to != "" {
			a.To = to
		}
		if a.ResultStep == nil || a.Tool == "send_message" && !a.Sent {
			continue
		}
		d := byResult[key{a.ConversationID, a.Recipient, *a.ResultStep}]
		if d == nil || d.Tool != a.Tool || d.Content != a.Text {
			continue
		}
		a.MessageID, a.ToolCallID, a.RecipientStep = d.ID, d.ToolCallID, d.RecipientStep
		d.SendStep, d.ToolUseID, d.Model = &a.Step, a.ToolUseID, a.Model
	}
}

// Inbox IDs are absent from the system envelope. Compare the entire
// envelope, including the sender and timestamp, before linking a copy.
func (s *Swarm) linkReceipts(id string, entries []cc.Entry) {
	type key struct {
		kind   string
		second int64
		text   string
	}
	pending := make(map[key][]*Delivery)
	for i := range s.Inbox {
		d := &s.Inbox[i]
		if d.Recipient != id || d.Undelivered {
			continue
		}
		var k key
		switch {
		case d.PayloadText != "" && !d.PayloadTime.IsZero():
			k = key{d.PayloadType, d.PayloadTime.Unix(), d.PayloadText}
		case d.Content != "" && !d.Timestamp.IsZero():
			k.text = fmt.Sprintf("[Message] timestamp=%s sender=%s priority=%s content=%s",
				d.Timestamp.UTC().Format(time.RFC3339), d.Sender, d.Priority, d.Content)
		default:
			continue
		}
		pending[k] = append(pending[k], d)
	}
	match := func(k key, e *cc.Entry) {
		deliveries := pending[k]
		for _, d := range deliveries {
			if len(deliveries) == 1 && d.RecipientStep == nil && len(d.CandidateSteps) == 0 {
				d.RecipientStep, d.Inherited = &e.Antigravity.StepIndex, e.Inherited
				continue
			}
			if d.RecipientStep != nil {
				d.CandidateSteps = append(d.CandidateSteps, *d.RecipientStep)
				d.RecipientStep, d.Inherited = nil, false
			}
			d.CandidateSteps = append(d.CandidateSteps, e.Antigravity.StepIndex)
		}
	}
	for i := range entries {
		e := &entries[i]
		if e.Antigravity == nil {
			continue
		}
		var text, tag string
		switch e.Antigravity.Type {
		case "SYSTEM_MESSAGE":
			if e.Antigravity.Source != "SYSTEM" {
				continue
			}
			text, tag = e.Content, "SYSTEM_MESSAGE"
		case "USER_INPUT":
			if e.Message == nil {
				continue
			}
			text, tag = e.Message.TextContent(), "USER_REQUEST"
		default:
			continue
		}
		_, body, ok := strings.Cut(text, "<"+tag+">\n")
		if !ok {
			continue
		}
		body, _, ok = strings.Cut(body, "\n</"+tag+">")
		if !ok {
			continue
		}
		if tag == "SYSTEM_MESSAGE" {
			match(key{text: body}, e)
		}
		match(key{e.Antigravity.Type, e.Timestamp.Unix(), body}, e)
	}
}
