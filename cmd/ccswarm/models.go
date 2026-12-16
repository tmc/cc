package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/tmc/cc/ccswarm"
	"github.com/tmc/cc/ccusage"
)

type modelReport struct {
	SwarmID       string               `json:"swarm_id"`
	Backend       string               `json:"backend"`
	CoordinatorID string               `json:"coordinator_id,omitempty"`
	Members       []modelMember        `json:"members"`
	Events        []ccswarm.ModelEvent `json:"events"`
}

type modelMember struct {
	SubagentType   string             `json:"subagent_type,omitempty"`
	ForkedFromID   string             `json:"forked_from_id,omitempty"`
	InheritedSteps int                `json:"inherited_steps,omitempty"`
	Name           string             `json:"name"`
	Role           string             `json:"role,omitempty"`
	ConversationID string             `json:"conversation_id,omitempty"`
	Model          string             `json:"model,omitempty"`
	DesiredModel   string             `json:"desired_model,omitempty"`
	AppliedModel   string             `json:"applied_model,omitempty"`
	ModelRuns      []ccusage.ModelRun `json:"model_runs,omitempty"`
	TraceError     string             `json:"trace_error,omitempty"`
}

func cmdModels(ctx context.Context, args []string, opts ccswarm.Options, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("models", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "output JSON")
	member := fs.String("member", "", "show one member and model changes involving it")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return &exitError{code: 2}
	}
	if len(pos) != 1 {
		return &exitError{code: 2, msg: "usage: ccswarm models <swarm> [-member NAME] [-json]"}
	}
	opts.Models = true
	s, err := ccswarm.Read(ctx, pos[0], opts)
	if err != nil {
		return err
	}
	report := modelReport{SwarmID: s.ID, Backend: s.Backend, CoordinatorID: s.CoordinatorID}
	name := *member
	for m := range s.Participants() {
		if *member != "" && *member != m.Name && *member != m.ConversationID {
			continue
		}
		if *member != "" {
			name = m.Name
		}
		report.Members = append(report.Members, modelMember{
			Name: m.Name, Role: m.Role, ConversationID: m.ConversationID, Model: m.Model, SubagentType: m.SubagentType,
			ForkedFromID: m.ForkedFromID, InheritedSteps: m.InheritedSteps,
			DesiredModel: m.DesiredModel, AppliedModel: m.AppliedModel,
			ModelRuns: m.ModelRuns, TraceError: m.TraceError,
		})
	}
	report.Events = memberModelEvents(s.ModelEvents, name)
	if *member != "" && len(report.Members) == 0 && len(report.Events) == 0 {
		return fmt.Errorf("unknown swarm member %q", *member)
	}
	if *asJSON {
		return writeJSON(stdout, report)
	}

	fmt.Fprintf(stdout, "Swarm %s (%s)\n\n", s.ID, s.Backend)
	w := tabwriter.NewWriter(stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(w, "MEMBER\tSTEPS\tMODEL\tMESSAGES\tREQUESTS\tTOKENS")
	for _, m := range report.Members {
		if m.TraceError != "" {
			fmt.Fprintf(w, "%s\t-\t%s\n", m.Name, m.TraceError)
		} else if len(m.ModelRuns) == 0 {
			fmt.Fprintf(w, "%s\t-\tno responses\n", m.Name)
		}
		for _, r := range m.ModelRuns {
			steps := "-"
			if r.FirstStep != nil && r.LastStep != nil {
				steps = fmt.Sprintf("%d-%d", *r.FirstStep, *r.LastStep)
			}
			model := r.Model
			if model == "" {
				model = "(unknown)"
			}
			tokens := "-"
			if r.Requests > 0 {
				tokens = strconv.Itoa(r.TotalTokens)
				if r.OutputEstimated {
					tokens = "~" + tokens
				}
			}
			fmt.Fprintf(w, "%s\t%s\t%s\t%d\t%d\t%s\n", m.Name, steps, model, r.Messages, r.Requests, tokens)
		}
	}
	if err := w.Flush(); err != nil || len(report.Events) == 0 {
		return err
	}

	fmt.Fprintln(w, "\nTIME (UTC)\tMEMBER\tEVENT\tSTEP OWNER\tSTEP\tMODEL\tDETAIL")
	for _, e := range report.Events {
		step, when := "-", "-"
		if e.Step != nil {
			step = strconv.Itoa(*e.Step)
		}
		if !e.Time.IsZero() {
			when = e.Time.UTC().Format(time.DateTime)
		}
		detail := strings.Join(strings.Fields(e.Status+" "+e.Error), " ")
		if e.RequestedModel != "" && e.RequestedModel != e.Model {
			detail = "requested " + e.RequestedModel + " " + detail
		}
		if quota, ok := e.Quotas[e.Model]; ok {
			detail = fmt.Sprintf("%s remaining, resets %s", quota.Remaining, quota.Resets)
		}
		if e.Kind == "catalog" && len(e.Models) > 0 {
			detail = fmt.Sprintf("%d models, %d with quotas", len(e.Models), len(e.Quotas))
		}
		owner := e.Member
		if e.Caller != "" {
			owner = e.Caller
		}
		if len(e.Names) > 0 {
			detail += " " + strings.Join(e.Names, ", ")
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%s\t%s\n", when, e.Member, e.Kind, owner, step, e.Model, detail)
	}
	return w.Flush()
}

// A group switch may name its targets only in the result. Keep both
// halves of a matching call without treating it as several switches.
func memberModelEvents(events []ccswarm.ModelEvent, member string) []ccswarm.ModelEvent {
	if member == "" {
		return events
	}
	calls := make(map[string]bool)
	for _, e := range events {
		if e.ToolUseID != "" && (e.Member == member || e.Caller == member || slices.Contains(e.Names, member)) {
			calls[e.ToolUseID] = true
		}
	}
	var out []ccswarm.ModelEvent
	for _, e := range events {
		if e.Member == member || e.Caller == member || calls[e.ToolUseID] {
			out = append(out, e)
		}
	}
	return out
}

func responseModels(runs []ccusage.ModelRun, traceError string) string {
	if traceError != "" {
		return "unavailable"
	}
	var names []string
	for _, r := range runs {
		if r.Messages > 0 && r.Model != "" && (len(names) == 0 || names[len(names)-1] != r.Model) {
			names = append(names, r.Model)
		}
	}
	if len(names) == 0 {
		return "-"
	}
	return strings.Join(names, " → ")
}
