package ccswarm

import (
	"context"
	"encoding/json"
	"sort"
	"strings"
	"time"

	"github.com/tmc/cc"
	"github.com/tmc/cc/ccusage"
	"github.com/tmc/cc/internal/antigravityread"
)

// ModelQuota reports availability at the time of a model listing or
// low-quota warning. A remaining percentage is not a usage measurement.
type ModelQuota struct {
	Remaining string `json:"quota_remaining,omitempty"`
	Resets    string `json:"quota_resets,omitempty"`
}

// ModelEvent is one piece of evidence about a swarm member's model.
// Request and result steps belong to the caller, which may be a worker.
// Notice, response and error steps belong to the affected member.
// A catalog is the result of a models query. Only a response proves execution.
type ModelEvent struct {
	Time           time.Time             `json:"time,omitzero"`
	Kind           string                `json:"kind"` // request, result, notice, response, error, catalog_request, catalog, quota
	Member         string                `json:"member"`
	Caller         string                `json:"caller,omitempty"`
	Names          []string              `json:"names,omitempty"` // individual targets of a group result
	ConversationID string                `json:"conversation_id,omitempty"`
	Step           *int                  `json:"step,omitempty"`
	CompactOnly    bool                  `json:"compact_only,omitempty"`
	RequestedModel string                `json:"requested_model,omitempty"`
	Model          string                `json:"model,omitempty"`
	ToolUseID      string                `json:"tool_use_id,omitempty"`
	MessageID      string                `json:"message_id,omitempty"`
	Status         string                `json:"status,omitempty"`
	Error          string                `json:"error,omitempty"`
	All            bool                  `json:"all,omitempty"`
	Models         []string              `json:"models,omitempty"`
	DisplayNames   map[string]string     `json:"display_names,omitempty"`
	Quotas         map[string]ModelQuota `json:"quotas,omitempty"`
}

// readTranscripts reads each member independently. A switch acknowledged by
// swarm can fail before the worker produces a single planner response.
func (s *Swarm) readTranscripts(ctx context.Context, opts Options) error {
	for m := range s.Participants() {
		if err := ctx.Err(); err != nil {
			return err
		}
		if m.TraceError != "" {
			continue
		}
		if m.SessionPath == "" {
			m.TraceError = "no transcript"
			continue
		}
		entries, err := cc.ReadFile(ctx, antigravityread.SessionDir(m.SessionPath))
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			m.TraceError = err.Error()
			continue
		}
		if len(entries) == 0 {
			m.TraceError = "empty transcript"
			continue
		}
		if opts.Inbox && s.Backend == "antigravity" {
			s.linkReceipts(m.ConversationID, entries)
		}
		if s.Backend == "antigravity" && entries[0].ForkedFromID != "" {
			m.ForkedFromID = strings.TrimPrefix(entries[0].ForkedFromID, "ag-")
			n := len(entries)
			entries = cc.OwnEntries(entries)
			m.InheritedSteps = n - len(entries)
		}
		if opts.Activity {
			s.Activity = append(s.Activity, actionsFor(m, entries)...)
		}
		if !opts.Models {
			continue
		}
		m.ModelRuns = ccusage.ModelRuns(s.Backend, entries)
		if s.Backend == "antigravity" {
			calls := switchCalls(m.ConversationID, entries)
			for i := range calls {
				calls[i].Caller = m.Name
				if calls[i].Kind == "catalog" || calls[i].Kind == "catalog_request" {
					calls[i].Member = m.Name
				}
			}
			s.ModelEvents = append(s.ModelEvents, calls...)
		}
		s.ModelEvents = append(s.ModelEvents, modelResponses(m, entries)...)
	}
	sort.SliceStable(s.Activity, func(i, j int) bool { return s.Activity[i].Time.Before(s.Activity[j].Time) })
	if opts.Activity {
		s.linkSends()
		s.linkBoard()
	}
	if opts.Models && s.Backend == "antigravity" {
		inbox := s.Inbox
		if !opts.Inbox {
			var err error
			inbox, err = s.memberInbox(ctx, s.CoordinatorID, s.CoordinatorPath)
			if err != nil {
				return err
			}
		}
		s.workerErrors(inbox)
	}
	sort.SliceStable(s.ModelEvents, func(i, j int) bool {
		return s.ModelEvents[i].Time.Before(s.ModelEvents[j].Time)
	})
	return nil
}

func modelResponses(m *Member, entries []cc.Entry) []ModelEvent {
	var events []ModelEvent
	var last string
	for _, e := range entries {
		event := ModelEvent{Member: m.Name, ConversationID: m.ConversationID, Time: e.Timestamp}
		if e.Antigravity != nil {
			event.Step = &e.Antigravity.StepIndex
			event.CompactOnly = e.Antigravity.CompactOnly
		}
		switch {
		case e.Subtype == "quota_warning" && e.Antigravity != nil && e.TurnModel != "":
			event.Kind, event.Model = "quota", e.TurnModel
			event.Quotas = map[string]ModelQuota{event.Model: {Remaining: e.Antigravity.QuotaRemaining, Resets: e.Antigravity.QuotaResets}}
		case e.Subtype == "model_switch" && e.TurnModel != "":
			event.Kind, event.Model = "notice", e.TurnModel
			last = "" // also report the first response after switching back
		case e.Message != nil && e.Message.Role == "assistant" && !e.IsAPIErrorMessage &&
			!e.IsVirtual && !e.IsCompactSummary && e.Type != "api-request-blob":
			model := e.Message.Model
			if model == "" || model == "<synthetic>" || model == last {
				continue
			}
			event.Kind, event.Model = "response", model
			last = model
		default:
			continue
		}
		events = append(events, event)
	}
	return events
}

func switchCalls(id string, entries []cc.Entry) []ModelEvent {
	var events []ModelEvent
	pending := make(map[string]int)
	for _, e := range entries {
		if e.Message == nil || e.Antigravity == nil {
			continue
		}
		for _, b := range e.Message.ContentBlocks() {
			event := ModelEvent{Time: e.Timestamp, ConversationID: id, Step: &e.Antigravity.StepIndex, CompactOnly: e.Antigravity.CompactOnly}
			switch b.Type {
			case "tool_use":
				var args struct {
					Action, Name, Model string
					All                 bool
				}
				if b.Name != "swarm" || json.Unmarshal(b.Input, &args) != nil || (args.Action != "model" && args.Action != "models") {
					continue
				}
				event.Kind, event.Member, event.Model = "request", args.Name, args.Model
				if args.Action == "models" {
					event.Kind, event.All = "catalog_request", args.All
				}
				event.ToolUseID = b.ID
				pending[b.ID] = len(events)
			case "tool_result":
				i, ok := pending[b.ToolUseID]
				if !ok {
					continue
				}
				request := &events[i]
				delete(pending, b.ToolUseID)
				event.Kind, event.Member, event.ToolUseID = "result", request.Member, b.ToolUseID
				event.RequestedModel = request.Model
				if request.Kind == "catalog_request" {
					event.Kind, event.All = "catalog", request.All
				}
				event.Status = b.Status
				if b.IsError {
					event.Error = e.Antigravity.Error
					if event.Error == "" {
						event.Error = b.Content
					}
				}
				body := antigravityread.ResultBody(b.Content)
				var result struct {
					Status, Name, Model, Error string
					Names                      []string
					Models                     []string
					DisplayNames               map[string]string `json:"display_names"`
					Quotas                     map[string]ModelQuota
				}
				if json.Unmarshal([]byte(body), &result) == nil {
					if result.Name != "" {
						event.Member = result.Name
						if request.Member == "" {
							request.Member = result.Name
						}
					}
					if result.Status != "" {
						event.Status = result.Status
					}
					event.Model = result.Model
					event.Names = result.Names
					event.Models, event.DisplayNames, event.Quotas = result.Models, result.DisplayNames, result.Quotas
					if result.Error != "" {
						event.Error = result.Error
					}
				}
			default:
				continue
			}
			events = append(events, event)
		}
	}
	return events
}

// Some worker failures leave a gap in the worker log. The system's message
// to the coordinator identifies the worker and the missing native step.
// The same message may be quoted later in the coordinator transcript.
func (s *Swarm) workerErrors(inbox []Delivery) {
	names := make(map[string]string)
	for m := range s.Participants() {
		names[m.ConversationID] = m.Name
	}
	for _, msg := range inbox {
		if msg.Kind != "worker_error" || msg.Recipient != s.CoordinatorID || msg.RootID != "" && msg.RootID != s.CoordinatorID {
			continue
		}
		detail := msg.Content
		if _, reason, ok := strings.Cut(detail, "execution: "); ok {
			detail = reason
		}
		s.ModelEvents = append(s.ModelEvents, ModelEvent{Kind: "error", Member: names[msg.SourceID], ConversationID: msg.SourceID,
			Step: msg.Step, Time: msg.Timestamp, MessageID: msg.ID, Error: detail})
	}
}
