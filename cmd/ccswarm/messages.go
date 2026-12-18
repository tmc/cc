package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/tmc/cc/ccswarm"
)

func cmdMessages(ctx context.Context, args []string, opts ccswarm.Options, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("messages", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "print deliveries and native message metadata")
	member := fs.String("member", "", "filter by sender, recipient, or source member")
	kind := fs.String("kind", "", "filter by delivery kind")
	full := fs.Bool("full", false, "include complete message bodies")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return &exitError{code: 2}
	}
	if len(pos) != 1 {
		return &exitError{code: 2, msg: "usage: ccswarm messages <swarm> [-member NAME] [-kind KIND] [-full] [-json]"}
	}
	opts.Inbox = true
	opts.Activity = true
	s, err := ccswarm.Read(ctx, pos[0], opts)
	if err != nil {
		return err
	}
	msgs := make([]ccswarm.Delivery, 0)
	for _, m := range s.Inbox {
		if *member != "" && *member != m.From && *member != m.To && *member != m.Sender && *member != m.Recipient &&
			*member != m.SourceMember && *member != m.SourceID {
			continue
		}
		if *kind != "" && m.Kind != *kind {
			continue
		}
		msgs = append(msgs, m)
	}
	if *asJSON {
		return writeJSON(stdout, msgs)
	}
	for _, m := range msgs {
		label := m.Kind
		text := m.Content
		if m.PayloadType != "" {
			label += " " + m.PayloadType
			if text == "" {
				text = m.PayloadText
			}
		}
		if m.Inherited {
			label += " inherited"
		}
		if m.TaskStatus != "" {
			label += " " + m.TaskStatus
		}
		if m.BoardSeq != 0 {
			label += fmt.Sprintf(" #%d", m.BoardSeq)
		}
		if m.Model != "" {
			label += " " + m.Model
		}
		if m.Kind == "direct" || m.Kind == "invocation" {
			if m.SendStep != nil {
				label += fmt.Sprintf(" send=%d", *m.SendStep)
			}
			if m.ToolStep != nil {
				label += fmt.Sprintf(" result=%d", *m.ToolStep)
			}
			if m.RecipientStep != nil {
				label += fmt.Sprintf(" received=%d", *m.RecipientStep)
			}
		}
		if m.Undelivered {
			label += " undelivered"
		} else if m.Read != nil && !*m.Read {
			label += " unread"
		}
		title := m.Title
		if title == "" && !*full {
			title, _, _ = strings.Cut(strings.TrimSpace(text), "\n")
			if r := []rune(title); len(r) > 160 {
				title = string(r[:159]) + "…"
			}
		}
		fmt.Fprintf(stdout, "%s %s → %s [%s] %s\n", m.Timestamp.UTC().Format(time.RFC3339), m.From, m.To, label, title)
		if *full {
			fmt.Fprintln(stdout, text)
		}
	}
	return nil
}

func cmdActivity(ctx context.Context, args []string, opts ccswarm.Options, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("activity", flag.ContinueOnError)
	fs.SetOutput(stderr)
	asJSON := fs.Bool("json", false, "output JSON")
	member := fs.String("member", "", "filter by member")
	pos, err := parseInterspersed(fs, args)
	if err != nil {
		return &exitError{code: 2}
	}
	if len(pos) != 1 {
		return &exitError{code: 2, msg: "usage: ccswarm activity <swarm> [-member NAME] [-json]"}
	}
	opts.Activity = true
	s, err := ccswarm.Read(ctx, pos[0], opts)
	if err != nil {
		return err
	}
	if s.Backend != "antigravity" {
		return fmt.Errorf("no Antigravity board for %s", s.ID)
	}
	actions := make([]ccswarm.Action, 0)
	for m := range s.Participants() {
		if m.TraceError != "" && (*member == "" || *member == m.Name) {
			fmt.Fprintf(stderr, "%s: %s\n", m.Name, m.TraceError)
		}
	}
	for _, a := range s.Activity {
		if *member == "" || a.Member == *member || a.ConversationID == *member || a.To == *member || a.Recipient == *member {
			actions = append(actions, a)
		}
	}
	if *asJSON {
		return writeJSON(stdout, actions)
	}
	w := tabwriter.NewWriter(stdout, 0, 2, 2, ' ', 0)
	fmt.Fprintln(w, "TIME (UTC)\tMEMBER\tSTEP\tTOOL\tREQUEST\tRESULT")
	for _, a := range actions {
		tool := a.Tool
		var req []string
		if a.Reminder {
			tool = "board reminder"
		}
		if a.Operation != "" && !a.StatusOnly {
			req = append(req, a.Operation)
			if a.To != "" {
				req = append(req, a.To)
			}
			if a.Fork != "" {
				req = append(req, "fork="+a.Fork)
			}
			if a.RequestedModel != "" {
				req = append(req, "model="+a.RequestedModel)
			}
		}
		if a.Since != nil {
			req = append(req, fmt.Sprintf("since=%d", *a.Since))
		}
		if a.Limit != 0 {
			req = append(req, fmt.Sprintf("limit=%d", a.Limit))
		}
		if a.Seqs != nil {
			req = append(req, fmt.Sprintf("seqs=%v", a.Seqs))
		}
		if a.MentionsOnly {
			req = append(req, "mentions_only")
		}
		if a.StatusOnly {
			req = append(req, "status")
		}
		switch a.Tool {
		case "send_message":
			to := a.To
			if to == "" {
				to = a.Recipient
			}
			req = append(req, "to="+to)
		case "Write", "Edit":
			req = append(req, "plan.json")
		}
		result := a.Status
		switch {
		case a.Reminder && a.Head != nil:
			result = fmt.Sprintf("head #%d", *a.Head)
			if a.LastReadSeq != nil {
				result += fmt.Sprintf(", read through #%d", *a.LastReadSeq)
			}
		case a.MatchedBy == "text":
			result = fmt.Sprintf("text match #%d, no acknowledgment", a.BoardSeq)
		case a.ResultStep == nil:
			result = "no result"
		case a.Error != "":
			result = a.Error
		case a.Posted > 0:
			result = fmt.Sprintf("posted #%d", a.Posted)
		case a.Sent:
			result = fmt.Sprintf("sent at step %d", *a.ResultStep)
			if a.RecipientStep != nil {
				result += fmt.Sprintf(", received at step %d", *a.RecipientStep)
			}
		case a.Head != nil:
			result = fmt.Sprintf("head #%d", *a.Head)
			if a.Returned != nil {
				result += fmt.Sprintf(" returned %v", a.Returned)
			}
			if len(a.Members) > 0 {
				result += fmt.Sprintf(", %d members", len(a.Members))
			}
		}
		if a.Operation == "add" && a.BoardSeq > 0 {
			result += fmt.Sprintf(", brief #%d", a.BoardSeq)
		}
		if a.AssignedModel != "" {
			result += " " + a.AssignedModel
		}
		if a.Note != "" && a.Operation != "add" {
			result += " " + a.Note
		}
		for _, warning := range a.Warnings {
			result += " " + warning
		}
		fmt.Fprintf(w, "%s\t%s\t%d\t%s\t%s\t%s\n", a.Time.UTC().Format(time.DateTime), a.Member, a.Step, tool, strings.Join(req, " "), strings.Join(strings.Fields(result), " "))
	}
	return w.Flush()
}
