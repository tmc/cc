package ccdurable

import (
	"errors"
	"fmt"
)

// Entry kinds written by a Conversation.
const (
	KindInput   = "input"   // a placed user input; Text is its content
	KindWrite   = "write"   // a display-only record; the model never sees it
	KindReset   = "reset"   // a new context; Text is the handoff note
	KindFailure = "failure" // a run ended without an answer; Text is the reason
)

// Document names used by a Conversation.
const (
	DocLive        = "live"
	DocInbox       = "inbox"
	DocSubmissions = "submissions"
	DocUsage       = "usage"
)

// A Mode says how a submission is handled.
type Mode string

const (
	// Write appends a display-only entry at once, busy or idle.
	Write Mode = "write"
	// FollowUp queues an input while busy; it starts the next run.
	FollowUp Mode = "followUp"
	// Steer queues an input while busy; it joins the current run after
	// the current tool round.
	Steer Mode = "steer"
	// Reset starts a new context, seeded with the submission's text.
	Reset Mode = "reset"
)

// A Submission is something handed to a conversation.
type Submission struct {
	// ID identifies the submission. Resubmitting an ID returns the
	// original submission's state and changes nothing.
	ID   string `json:"id"`
	Mode Mode   `json:"mode"`
	Text string `json:"text"`
	// Author optionally names who sent it.
	Author string `json:"author,omitempty"`
	// RejectIfBusy makes a FollowUp or Steer fail with ErrBusy instead
	// of queueing when the conversation is busy.
	RejectIfBusy bool `json:"rejectIfBusy,omitempty"`
}

// Submission statuses.
const (
	Queued     = "queued"
	Placed     = "placed"
	Done       = "done"
	Unanswered = "unanswered"
)

// SubmissionState is a submission's progress.
type SubmissionState struct {
	Status string `json:"status"`
	// Reason says why an unanswered submission was not answered.
	Reason string `json:"reason,omitempty"`
	// Entry is the sequence number of the entry that placed it, and
	// Answer that of the entry that answered it.
	Entry  int64 `json:"entry,omitempty"`
	Answer int64 `json:"answer,omitempty"`
}

// Live is the conversation's run state, stored as the DocLive document.
type Live struct {
	// Session is the harness session the conversation runs in. An empty
	// Session means the next run starts a new harness session.
	Session string `json:"session,omitempty"`
	// Run is the current run; nil means the conversation is idle.
	Run *Run `json:"run,omitempty"`
	// Failure says why the last run ended without an answer.
	Failure string `json:"failure,omitempty"`
}

// A Run is the work from a placed input to its answer.
type Run struct {
	// Inputs are the placed submissions this run answers.
	Inputs []string `json:"inputs"`
	// Delivered are the inputs already handed to the harness.
	Delivered []string `json:"delivered,omitempty"`
	// Attempt counts restarts of this run after a crash.
	Attempt int `json:"attempt,omitempty"`
}

// Inbox holds queued submissions, oldest first.
type Inbox struct {
	Items []Submission `json:"items"`
}

// Usage accumulates model spend.
type Usage struct {
	Runs         int     `json:"runs"`
	InputTokens  int64   `json:"inputTokens"`
	OutputTokens int64   `json:"outputTokens"`
	CostUSD      float64 `json:"costUSD"`
}

// ErrBusy is returned by Submit for a RejectIfBusy submission while the
// conversation is busy.
var ErrBusy = errors.New("ccdurable: conversation busy")

// A Conversation applies inbox and run rules to a Log.
// Every method commits atomically; a Conversation is safe for concurrent use.
type Conversation struct {
	Log *Log
}

type state struct {
	live  Live
	inbox Inbox
	subs  map[string]SubmissionState
	usage Usage
	next  int64   // sequence number of the first new entry
	es    []Entry // entries to commit
}

func (c *Conversation) load() (state, error) {
	s := state{subs: make(map[string]SubmissionState), next: c.Log.head() + 1}
	for name, v := range map[string]any{DocLive: &s.live, DocInbox: &s.inbox, DocSubmissions: &s.subs, DocUsage: &s.usage} {
		if _, err := c.Log.docLocked(name, v); err != nil {
			return s, fmt.Errorf("load %s: %w", name, err)
		}
	}
	return s, nil
}

// add queues e for the commit and returns the sequence number it will get.
func (s *state) add(e Entry) int64 {
	s.es = append(s.es, e)
	return s.next + int64(len(s.es)) - 1
}

// update loads the state, lets f change it and add entries, and commits
// entries and documents together.
func (c *Conversation) update(f func(s *state) error) error {
	c.Log.mu.Lock()
	defer c.Log.mu.Unlock()
	s, err := c.load()
	if err != nil {
		return err
	}
	if err := f(&s); err != nil {
		return err
	}
	_, err = c.Log.commitLocked(s.es, map[string]any{
		DocLive: s.live, DocInbox: s.inbox, DocSubmissions: s.subs, DocUsage: s.usage,
	})
	return err
}

// Live returns the run state.
func (c *Conversation) Live() (Live, error) {
	var l Live
	_, err := c.Log.Doc(DocLive, &l)
	return l, err
}

// State returns the state of the submission with the given ID.
func (c *Conversation) State(id string) (SubmissionState, bool, error) {
	var subs map[string]SubmissionState
	if _, err := c.Log.Doc(DocSubmissions, &subs); err != nil {
		return SubmissionState{}, false, err
	}
	st, ok := subs[id]
	return st, ok, nil
}

// A Delivery is input the harness must be given: placed inputs in order,
// and whether a reset requires a new harness session first.
type Delivery struct {
	// NewSession is set when a reset was placed: the harness must start
	// a new session before taking Inputs.
	NewSession bool
	Inputs     []Submission
}

// Submit admits a submission and returns its state and any input to
// deliver now.
func (c *Conversation) Submit(sub Submission) (SubmissionState, Delivery, error) {
	if sub.ID == "" {
		return SubmissionState{}, Delivery{}, errors.New("submission has no id")
	}
	if sub.Mode == "" {
		sub.Mode = FollowUp
	}
	switch sub.Mode {
	case Write, FollowUp, Steer, Reset:
	default:
		return SubmissionState{}, Delivery{}, fmt.Errorf("unknown mode %q", sub.Mode)
	}
	var st SubmissionState
	var d Delivery
	err := c.update(func(s *state) error {
		if old, ok := s.subs[sub.ID]; ok {
			st = old
			return nil
		}
		busy := s.live.Run != nil
		switch {
		case sub.Mode == Write:
			// Display-only: appended at once, even mid-run.
			place(s, []Submission{sub}, &d)
		case busy && sub.RejectIfBusy:
			return ErrBusy
		case busy || len(s.inbox.Items) > 0:
			s.inbox.Items = append(s.inbox.Items, sub)
			s.subs[sub.ID] = SubmissionState{Status: Queued}
		default:
			place(s, []Submission{sub}, &d)
		}
		st = s.subs[sub.ID]
		return nil
	})
	if err != nil {
		return SubmissionState{}, Delivery{}, err
	}
	return st, d, nil
}

// place appends entries for subs, starting a run or joining the current
// one, and records what the harness must be given in d.
func place(s *state, subs []Submission, d *Delivery) {
	for _, sub := range subs {
		switch sub.Mode {
		case Write:
			seq := s.add(Entry{Kind: KindWrite, Request: sub.ID, Text: sub.Text})
			s.subs[sub.ID] = SubmissionState{Status: Done, Entry: seq}
			continue
		case Reset:
			seq := s.add(Entry{Kind: KindReset, Request: sub.ID, Text: sub.Text})
			s.live.Session = ""
			d.NewSession = true
			if sub.Text == "" {
				s.subs[sub.ID] = SubmissionState{Status: Done, Entry: seq}
				continue
			}
			s.subs[sub.ID] = SubmissionState{Status: Placed, Entry: seq}
		default:
			seq := s.add(Entry{Kind: KindInput, Request: sub.ID, Text: sub.Text})
			s.subs[sub.ID] = SubmissionState{Status: Placed, Entry: seq}
		}
		if s.live.Run == nil {
			s.live.Run = &Run{}
			s.live.Failure = ""
		}
		s.live.Run.Inputs = append(s.live.Run.Inputs, sub.ID)
		d.Inputs = append(d.Inputs, sub)
	}
}

// take removes and returns the inbox items a boundary selects: every
// write, then the first steer, and at the final boundary the first
// follow-up or reset. A reset ends selection, so items behind it run in
// the new context.
func take(s *state, final bool) []Submission {
	var picked []Submission
	var keep []Submission
	steered, followed := false, false
	for _, it := range s.inbox.Items {
		switch {
		case it.Mode == Write && !followed:
			picked = append(picked, it)
		case it.Mode == Steer && !steered && !followed:
			picked = append(picked, it)
			steered = true
		case final && !followed && (it.Mode == FollowUp || it.Mode == Reset):
			picked = append(picked, it)
			followed = true
		default:
			keep = append(keep, it)
		}
	}
	s.inbox.Items = keep
	return picked
}

// PostTools applies the boundary after a tool round: queued writes are
// appended and the first queued steer joins the current run.
func (c *Conversation) PostTools() (Delivery, error) {
	var d Delivery
	err := c.update(func(s *state) error {
		if s.live.Run != nil {
			place(s, take(s, false), &d)
		}
		return nil
	})
	return d, err
}

// Record appends harness entries, such as ClaudeEntry results, to the
// transcript without changing run state.
func (c *Conversation) Record(es ...Entry) error {
	return c.update(func(s *state) error {
		for _, e := range es {
			s.add(e)
		}
		return nil
	})
}

// Delivered marks inputs as handed to the harness.
func (c *Conversation) Delivered(ids ...string) error {
	return c.update(func(s *state) error {
		if s.live.Run != nil {
			s.live.Run.Delivered = append(s.live.Run.Delivered, ids...)
		}
		return nil
	})
}

// SetSession records the harness session the conversation runs in.
func (c *Conversation) SetSession(id string) error {
	return c.update(func(s *state) error {
		s.live.Session = id
		return nil
	})
}

// Answer appends the run's answer entry, settles the run's inputs done,
// adds u to the usage document, and applies the final boundary, which may
// start the next run.
func (c *Conversation) Answer(answer Entry, u Usage) (Delivery, error) {
	var d Delivery
	err := c.update(func(s *state) error {
		seq := s.add(answer)
		if r := s.live.Run; r != nil {
			for _, id := range r.Inputs {
				st := s.subs[id]
				st.Status, st.Answer = Done, seq
				s.subs[id] = st
			}
			s.live.Run = nil
		}
		s.usage.Runs++
		s.usage.InputTokens += u.InputTokens
		s.usage.OutputTokens += u.OutputTokens
		s.usage.CostUSD += u.CostUSD
		place(s, take(s, true), &d)
		return nil
	})
	return d, err
}

// Fail ends the current run without an answer, settling its inputs
// unanswered with reason. Queued items stay queued.
func (c *Conversation) Fail(reason string) error {
	return c.update(func(s *state) error {
		failRun(s, reason)
		return nil
	})
}

func failRun(s *state, reason string) {
	if s.live.Run == nil {
		return
	}
	for _, id := range s.live.Run.Inputs {
		st := s.subs[id]
		st.Status, st.Reason = Unanswered, reason
		s.subs[id] = st
	}
	s.live.Run = nil
	s.live.Failure = reason
	s.add(Entry{Kind: KindFailure, Text: reason})
}

// Recover prepares an interrupted run for a restarted harness. It counts
// the restart and returns what the harness must be given again: inputs
// never delivered are returned in d to be sent as they were, and
// delivered ones in resume, so the caller can ask the harness to continue
// rather than repeat them. After limit restarts the run fails with reason
// "restart_limit" and nothing is returned.
func (c *Conversation) Recover(limit int) (d Delivery, resume []Submission, err error) {
	err = c.update(func(s *state) error {
		r := s.live.Run
		if r == nil {
			return nil
		}
		r.Attempt++
		if r.Attempt > limit {
			failRun(s, "restart_limit")
			return nil
		}
		subs, err := c.submissions(r.Inputs)
		if err != nil {
			return err
		}
		delivered := make(map[string]bool)
		for _, id := range r.Delivered {
			delivered[id] = true
		}
		for _, sub := range subs {
			if delivered[sub.ID] {
				resume = append(resume, sub)
			} else {
				d.Inputs = append(d.Inputs, sub)
			}
		}
		d.NewSession = s.live.Session == ""
		return nil
	})
	return d, resume, err
}

// submissions recovers placed submissions from the entries that placed
// them. The caller holds the log's lock.
func (c *Conversation) submissions(ids []string) ([]Submission, error) {
	want := make(map[string]bool, len(ids))
	for _, id := range ids {
		want[id] = true
	}
	found := make(map[string]Submission)
	for _, e := range c.Log.entries {
		if want[e.Request] && (e.Kind == KindInput || e.Kind == KindReset) {
			mode := FollowUp
			if e.Kind == KindReset {
				mode = Reset
			}
			found[e.Request] = Submission{ID: e.Request, Mode: mode, Text: e.Text}
		}
	}
	var subs []Submission
	for _, id := range ids {
		sub, ok := found[id]
		if !ok {
			return nil, fmt.Errorf("placed submission %s has no entry", id)
		}
		subs = append(subs, sub)
	}
	return subs, nil
}

// Context returns the entries the model sees: those from the newest
// reset onward, without display-only writes.
func (c *Conversation) Context() []Entry {
	c.Log.mu.Lock()
	defer c.Log.mu.Unlock()
	start := 0
	for i := len(c.Log.entries) - 1; i >= 0; i-- {
		if c.Log.entries[i].Kind == KindReset {
			start = i
			break
		}
	}
	var es []Entry
	for _, e := range c.Log.entries[start:] {
		if e.Kind != KindWrite {
			es = append(es, e)
		}
	}
	return es
}
