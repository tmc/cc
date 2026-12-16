package ccswarm

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/tmc/cc"
	"github.com/tmc/cc/internal/antigravityread"
)

// An Action pairs a member's coordination call with its result, or
// records a board reminder delivered without a tool call. Head and
// Returned describe the board at read time. A nil ResultStep means that
// the transcript has no result. Posted is set only on an acknowledged post.
// A direct send can be acknowledged even when the recipient is outside
// this swarm, in which case no inbox record is available here.
type Action struct {
	Member         string    `json:"member"`
	ConversationID string    `json:"conversation_id"`
	Time           time.Time `json:"time,omitzero"`
	Step           int       `json:"step"`
	CompactOnly    bool      `json:"compact_only,omitempty"`
	ToolUseID      string    `json:"tool_use_id,omitempty"`
	Tool           string    `json:"tool,omitempty"`
	Model          string    `json:"model,omitempty"`
	Since          *int      `json:"since,omitempty"`
	Seqs           []int     `json:"seqs,omitempty"`
	Limit          int       `json:"limit,omitempty"`
	MentionsOnly   bool      `json:"mentions_only,omitempty"`
	StatusOnly     bool      `json:"status_only,omitempty"`
	ResultStep     *int      `json:"result_step,omitempty"`
	ResultTime     time.Time `json:"result_time,omitzero"`
	Status         string    `json:"status,omitempty"`
	Head           *int      `json:"head,omitempty"`
	Returned       []int     `json:"returned,omitzero"`
	Posted         int       `json:"posted,omitempty"`
	BoardSeq       int       `json:"board_seq,omitempty"`
	MatchedBy      string    `json:"matched_by,omitempty"` // sequence, brief or text
	RequestID      string    `json:"request_id,omitempty"`
	Warnings       []string  `json:"warnings,omitempty"`
	Note           string    `json:"note,omitempty"`
	Error          string    `json:"error,omitempty"`

	// A reminder has a board position but no tool use, result or read.
	Reminder    bool `json:"reminder,omitempty"`
	LastReadSeq *int `json:"last_read_seq,omitempty"`

	// Roster operations. Model identifies the caller's response.
	Operation      string `json:"operation,omitempty"`
	RequestedModel string `json:"requested_model,omitempty"`
	AssignedModel  string `json:"assigned_model,omitempty"`
	Fork           string `json:"fork,omitempty"`
	Workspace      string `json:"workspace,omitempty"`

	// Board posts and direct sends.
	Text          string `json:"text,omitempty"`
	Recipient     string `json:"recipient,omitempty"`
	To            string `json:"to,omitempty"`
	Sent          bool   `json:"sent,omitempty"`
	MessageID     string `json:"message_id,omitempty"`
	ToolCallID    string `json:"tool_call_id,omitempty"`
	RecipientStep *int   `json:"recipient_step,omitempty"`

	// Status queries and writes to the coordinator's plan.
	Board       string          `json:"board,omitempty"`
	Title       string          `json:"title,omitempty"`
	OpenBoard   string          `json:"open_board,omitempty"`
	TailFromSeq *int            `json:"tail_from_seq,omitempty"`
	Members     []MemberStatus  `json:"members,omitempty"`
	Plan        json.RawMessage `json:"plan,omitempty"`
	Target      string          `json:"target,omitempty"`
	Replacement string          `json:"replacement,omitempty"`
	Edits       []cc.TextEdit   `json:"edits,omitempty"`
}

// MemberStatus records what a status query reported at a particular step.
// Model is the reported assignment. See Member.ModelRuns for actual responses.
type MemberStatus struct {
	Name             string `json:"name"`
	Role             string `json:"role,omitempty"`
	Model            string `json:"model,omitempty"`
	ModelDisplayName string `json:"model_display_name,omitempty"`
	State            string `json:"state"`
	Workspace        string `json:"workspace,omitempty"`
	Killed           *bool  `json:"killed,omitempty"`
	ParkedOn         string `json:"parked_on,omitempty"`
	ParkBlocked      string `json:"park_blocked,omitempty"`
	LastReadSeq      int    `json:"last_read_seq"`
	LastPostSeq      int    `json:"last_post_seq,omitempty"`
	LastPostTime     string `json:"last_post_time,omitempty"`
}

// A brief starts with its addressee. The rest is an assignment and
// often contains examples of messages to other members.
var boardTags = regexp.MustCompile(`(?:^|[^[:alnum:]_])@([[:alnum:]_-]+)|\[([[:alpha:]][[:alnum:]_-]*)\]|#([0-9]+)\b`)

func (m *Message) parseTags() {
	text := m.Text
	if m.Kind == "brief" {
		text, _, _ = strings.Cut(strings.TrimSpace(text), " ")
	}
	for _, match := range boardTags.FindAllStringSubmatch(text, -1) {
		switch {
		case match[1] != "":
			if !slices.Contains(m.Mentions, match[1]) {
				m.Mentions = append(m.Mentions, match[1])
			}
		case match[2] != "":
			if !slices.Contains(m.Tags, match[2]) {
				m.Tags = append(m.Tags, match[2])
			}
		case match[3] != "":
			if n, err := strconv.Atoi(match[3]); err == nil {
				m.SeqTags = append(m.SeqTags, n)
			}
		}
	}
}

func actionsFor(m *Member, entries []cc.Entry) []Action {
	var actions []Action
	pending := make(map[string]int)
	for _, e := range entries {
		if e.Antigravity == nil {
			continue
		}
		if e.Subtype == "board_reminder" {
			actions = append(actions, Action{Member: m.Name, ConversationID: m.ConversationID,
				Time: e.Timestamp, Step: e.Antigravity.StepIndex, Reminder: true,
				Head: e.Antigravity.BoardHead, LastReadSeq: e.Antigravity.LastReadSeq})
		}
		if e.Message == nil {
			continue
		}
		for _, b := range e.Message.ContentBlocks() {
			switch b.Type {
			case "tool_use":
				a := Action{Member: m.Name, ConversationID: m.ConversationID,
					Step: e.Antigravity.StepIndex, Time: e.Timestamp, Tool: b.Name, ToolUseID: b.ID, Model: e.Message.Model, CompactOnly: e.Antigravity.CompactOnly}
				if !a.request(b.Input) {
					continue
				}
				pending[b.ID] = len(actions)
				actions = append(actions, a)
			case "tool_result":
				if i, ok := pending[b.ToolUseID]; ok {
					delete(pending, b.ToolUseID)
					actions[i].result(e, b)
				}
			}
		}
	}
	return actions
}

func (a *Action) request(input json.RawMessage) bool {
	switch a.Tool {
	case "read_board", "post_message", "swarm_wait":
		var args struct {
			Since        *int
			Seqs         []int
			Limit        int
			Status       bool
			Text         string
			MentionsOnly bool `json:"mentions_only"`
		}
		// Keep a failed call even when the arguments were invalid.
		_ = json.Unmarshal(input, &args)
		a.Since, a.Seqs, a.Limit = args.Since, args.Seqs, args.Limit
		a.StatusOnly, a.Text, a.MentionsOnly = args.Status, args.Text, args.MentionsOnly
	case "swarm":
		var args struct{ Action, Name, Workspace, Model, Brief, Title, Fork string }
		if json.Unmarshal(input, &args) != nil {
			return false
		}
		a.Operation = args.Action
		switch args.Action {
		case "status":
			a.StatusOnly = true
		case "add", "kill":
			a.To, a.Workspace, a.Fork = args.Name, args.Workspace, args.Fork
			a.RequestedModel, a.Text = args.Model, args.Brief
		case "title":
			a.Text = args.Title
		default:
			// Model queries and changes have their own event stream.
			return false
		}
	case "Task":
		var args struct{ Role, TypeName, Prompt string }
		if json.Unmarshal(input, &args) != nil || args.TypeName == "" {
			return false
		}
		a.Tool, a.Operation, a.To, a.Text = "invoke_subagent", args.TypeName, args.Role, args.Prompt
	case "send_message":
		var args struct{ Message, Recipient string }
		_ = json.Unmarshal(input, &args)
		a.Text, a.Recipient = args.Message, args.Recipient
	case "Write", "Edit":
		// A complete plan revision is often written in the same turn
		// as the messages coordinating the change. Never follow Path.
		b := cc.ContentBlock{Input: input}
		if !strings.HasSuffix(filepath.ToSlash(b.InputPath()), "/"+a.ConversationID+"/.system_generated/swarm/plan.json") {
			return false
		}
		if a.Tool == "Edit" {
			edits := b.TextEdits()
			if len(edits) == 1 {
				a.Target, a.Replacement = edits[0].Old, edits[0].New
			} else {
				a.Edits = edits
			}
			break
		}
		if text := b.WriteContent(); json.Valid([]byte(text)) {
			a.Plan = json.RawMessage(text)
		} else {
			a.Text = text
		}
	default:
		return false
	}
	return true
}

func (a *Action) result(e cc.Entry, b cc.ContentBlock) {
	a.ResultStep, a.ResultTime, a.Status = &e.Antigravity.StepIndex, e.Timestamp, b.Status
	body := antigravityread.ResultBody(b.Content)
	if b.IsError {
		a.Error = e.Antigravity.Error
		if a.Error == "" {
			a.Error = body
		}
		return
	}
	switch a.Tool {
	case "Write", "Edit":
		return
	case "invoke_subagent":
		a.Recipient = b.AgentID
		return
	case "send_message":
		a.Sent = a.Recipient != "" && body == fmt.Sprintf("Message sent to %q.", a.Recipient)
		if !a.Sent {
			a.Note = body
		}
		return
	case "swarm_wait":
		a.Note = body
		return
	}
	if a.StatusOnly && strings.HasPrefix(body, "head: #") {
		a.parseStatusTable(body)
		return
	}
	var result struct {
		Title, Board        string
		OpenBoard           string `json:"open_board"`
		Messages            []struct{ Seq int }
		Head                *int
		TailFromSeq         *int `json:"tail_from_seq"`
		Members             []MemberStatus
		Seq                 int
		Status, Note, Error string
		Name, Model         string
		ConversationID      string `json:"conversation_id"`
		Warnings            []string
	}
	if json.Unmarshal([]byte(body), &result) != nil {
		a.Note = body
		return
	}
	a.Head, a.Note, a.Error = result.Head, result.Note, result.Error
	a.Title, a.Board, a.OpenBoard = result.Title, result.Board, result.OpenBoard
	a.TailFromSeq, a.Members, a.Warnings = result.TailFromSeq, result.Members, result.Warnings
	if result.Status != "" {
		a.Status = result.Status
	}
	if a.Operation == "add" || a.Operation == "kill" {
		if a.To == "" {
			a.To = result.Name
		}
		a.Recipient, a.AssignedModel = result.ConversationID, result.Model
	}
	if a.Tool == "post_message" && result.Status == "posted" {
		a.Posted = result.Seq
	}
	if result.Messages != nil {
		a.Returned = make([]int, len(result.Messages))
		for i, msg := range result.Messages {
			a.Returned[i] = msg.Seq
		}
	}
}

// read_board(status=true) can return a Markdown table. Newer tables add
// a final "park blocked" column. Unlike the JSON snapshot these rows do
// not specify the model, so leave it unknown even if the roster has one.
func (a *Action) parseStatusTable(body string) {
	var head, tail int
	if n, _ := fmt.Sscanf(body, "head: #%d (tail_from_seq: #%d)", &head, &tail); n > 0 {
		a.Head = &head
		if n == 2 {
			a.TailFromSeq = &tail
		}
	}
	for line := range strings.Lines(body) {
		if !strings.HasPrefix(line, "|") {
			continue
		}
		fields := strings.Split(strings.Trim(strings.TrimSpace(line), "|"), "|")
		if len(fields) < 5 {
			continue
		}
		for i := range fields {
			fields[i] = strings.TrimSpace(fields[i])
			if fields[i] == "—" {
				fields[i] = ""
			}
		}
		if fields[0] == "member" || strings.HasPrefix(fields[0], "---") {
			continue
		}
		m := MemberStatus{Name: fields[0], State: fields[1], ParkedOn: fields[2]}
		m.LastReadSeq, _ = strconv.Atoi(strings.TrimPrefix(fields[3], "#"))
		seq, stamp, _ := strings.Cut(fields[4], " ")
		m.LastPostSeq, _ = strconv.Atoi(strings.TrimPrefix(seq, "#"))
		m.LastPostTime = stamp
		if len(fields) > 5 {
			m.ParkBlocked = fields[5]
		}
		a.Members = append(a.Members, m)
	}
}

// linkBoard relates confirmed posts and successful member additions to
// their board rows. Without a result, retain a unique exact match by author
// and text as weaker evidence. Never turn it into an acknowledgment.
func (s *Swarm) linkBoard() {
	if s.Backend != "antigravity" {
		return
	}
	type key struct{ author, text string }
	briefs := make(map[key]*Message)
	texts := make(map[key]*Message)
	posts := make(map[int]*Message)
	for i := range s.Messages {
		m := &s.Messages[i]
		index := texts
		if m.Kind == "brief" {
			index = briefs
		} else if _, seen := posts[m.Seq]; seen {
			posts[m.Seq] = nil
		} else {
			posts[m.Seq] = m
		}
		k := key{m.Agent, m.Text}
		if _, seen := index[k]; seen {
			index[k] = nil
		} else {
			index[k] = m
		}
	}
	attempts := make(map[key]int)
	for _, a := range s.Activity {
		if a.Tool == "post_message" {
			attempts[key{a.Member, a.Text}]++
		}
	}
	matches := make(map[*Message]*Action)
	for i := range s.Activity {
		a := &s.Activity[i]
		if a.Error != "" {
			continue
		}
		var m *Message
		switch {
		case a.Tool == "post_message" && a.ResultStep != nil && a.Posted > 0:
			m = posts[a.Posted]
			if m == nil || m.Agent != a.Member || m.Text != a.Text {
				continue
			}
		case a.Tool == "post_message" && a.ResultStep == nil && a.Text != "":
			k := key{a.Member, a.Text}
			m = texts[k]
			if attempts[k] != 1 || m == nil || posts[m.Seq] != m || (!m.Time.IsZero() && a.Time.Truncate(time.Second).After(m.Time)) {
				continue
			}
		case a.Operation == "add" && a.ResultStep != nil && a.Status == "added" && a.To != "":
			m = briefs[key{a.Member, "@" + a.To + " " + a.Text}]
			if m == nil {
				continue
			}
		default:
			continue
		}
		if _, seen := matches[m]; seen {
			matches[m] = nil
		} else {
			matches[m] = a
		}
	}
	for m, a := range matches {
		if a == nil {
			continue
		}
		a.BoardSeq = m.Seq
		switch {
		case a.ResultStep == nil:
			a.MatchedBy = "text"
		case m.Kind == "brief":
			a.MatchedBy = "brief"
		default:
			a.MatchedBy = "sequence"
		}
		if a.ResultStep != nil {
			a.RequestID = m.RequestID
		}
		m.MatchedBy = a.MatchedBy
		m.Model, m.Step, m.ResultStep, m.ToolUseID = a.Model, &a.Step, a.ResultStep, a.ToolUseID
	}
}
