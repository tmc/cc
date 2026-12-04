package cass

import "time"

// Decision is a question, plan approval, or goal gate recorded in a session.
// Time and EntryUUID identify the answer or gate observation. An unanswered
// question or plan points at the call and has an empty Answer and Author.
// Repo is the session's Git common directory.
type Decision struct {
	SessionID string           `json:"session_id,omitempty"`
	Repo      string           `json:"repo,omitempty"`
	Sidechain string           `json:"sidechain,omitempty"` // relative transcript locator, empty for the main transcript
	EntryUUID string           `json:"entry_uuid,omitempty"`
	Time      time.Time        `json:"time,omitzero"`
	Kind      string           `json:"kind"` // question, plan, or gate
	Text      string           `json:"text"`
	Options   []DecisionOption `json:"options,omitempty"`
	Answer    string           `json:"answer,omitempty"`
	Notes     string           `json:"notes,omitempty"`
	Author    string           `json:"author,omitempty"`
}

// DecisionOption is a choice presented by a question dialog.
type DecisionOption struct {
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

// DecisionQuery selects indexed decisions. Repo matches an exact git common
// directory and SessionID an exact index key. The time interval includes
// Since and excludes Until. A zero bound leaves that end open. Decisions
// without a timestamp match only an unbounded interval.
type DecisionQuery struct {
	Repo      string
	SessionID string
	Since     time.Time
	Until     time.Time
	Limit     int // maximum number of decisions to return; zero means all
	Offset    int // number of matching decisions to skip
}
