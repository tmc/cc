package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"text/tabwriter"

	"github.com/tmc/cc/cass"
	"github.com/tmc/cc/cass/service"
	"github.com/tmc/cc/ccfriction"
)

var (
	outcomeSignals = []string{"ok", "failed", "denied", "interrupted", "unanswered"}
	callSignals    = []string{"retry", "recovery"}
	entrySignals   = []string{"interrupt", "compaction", "api_error", "correction_heuristic"}
)

type frictionLabel struct {
	SessionID string   `json:"session_id"`
	ToolUseID string   `json:"tool_use_id"`
	EntryUUID string   `json:"entry_uuid"`
	Signals   []string `json:"signals"`
}

// Each sampled session has exhaustive labels. A missing positive label
// therefore counts as a false positive if the extractor emitted that signal.
type frictionLabels map[string]map[frictionUnit][]string

type frictionUnit struct {
	toolUseID string
	entryUUID string
}

func readFrictionLabels(r io.Reader) (frictionLabels, error) {
	sessions := make(frictionLabels)
	s := bufio.NewScanner(r)
	for line := 1; s.Scan(); line++ {
		var label frictionLabel
		d := json.NewDecoder(bytes.NewReader(s.Bytes()))
		d.DisallowUnknownFields()
		if err := d.Decode(&label); err != nil {
			return nil, fmt.Errorf("label line %d: %w", line, err)
		}
		if len(bytes.TrimSpace(s.Bytes()[d.InputOffset():])) > 0 {
			return nil, fmt.Errorf("label line %d: extra data after object", line)
		}
		if err := sessions.add(label); err != nil {
			return nil, fmt.Errorf("label line %d: %w", line, err)
		}
	}
	if err := s.Err(); err != nil {
		return nil, fmt.Errorf("read labels: %w", err)
	}
	if len(sessions) == 0 {
		return nil, fmt.Errorf("empty labels file")
	}
	return sessions, nil
}

func (sessions frictionLabels) add(l frictionLabel) error {
	if l.SessionID == "" || l.Signals == nil {
		return fmt.Errorf("session_id and signals array required")
	}
	if l.ToolUseID != "" && l.EntryUUID != "" {
		return fmt.Errorf("supply only one of tool_use_id and entry_uuid")
	}
	unit := frictionUnit{l.ToolUseID, l.EntryUUID}
	if unit == (frictionUnit{}) && len(l.Signals) > 0 {
		return fmt.Errorf("positive labels require tool_use_id or entry_uuid")
	}

	outcomes := 0
	for i, signal := range l.Signals {
		if slices.Contains(l.Signals[:i], signal) {
			return fmt.Errorf("duplicate signal %q", signal)
		}
		switch {
		case l.ToolUseID != "" && slices.Contains(outcomeSignals, signal):
			outcomes++
		case l.ToolUseID != "" && slices.Contains(callSignals, signal):
		case l.EntryUUID != "" && slices.Contains(entrySignals, signal):
		default:
			return fmt.Errorf("invalid signal %q for this label", signal)
		}
	}
	if l.ToolUseID != "" && outcomes != 1 {
		return fmt.Errorf("tool label requires exactly one outcome")
	}

	units := sessions[l.SessionID]
	if units == nil {
		units = make(map[frictionUnit][]string)
		sessions[l.SessionID] = units
	}
	if _, ok := units[unit]; ok {
		return fmt.Errorf("duplicate label for session %q and unit %+v", l.SessionID, unit)
	}
	_, empty := units[frictionUnit{}]
	if empty || unit == (frictionUnit{}) && len(units) > 0 {
		return fmt.Errorf("empty-session label must stand alone")
	}
	units[unit] = l.Signals
	return nil
}

type validationScore struct {
	Harness   string          `json:"harness"`
	Signal    string          `json:"signal"`
	Positives int             `json:"labelled_positives"`
	TP        int             `json:"tp"`
	FP        int             `json:"fp"`
	FN        int             `json:"fn"`
	Precision ccfriction.Rate `json:"precision"`
	Recall    ccfriction.Rate `json:"recall"`
	Status    string          `json:"status"`
}

func scoreFrictionSession(scores map[string]*validationScore, session cass.FrictionSession, labels map[frictionUnit][]string) error {
	// Count every labelled positive as missed until matched.
	for _, signals := range labels {
		for _, signal := range signals {
			scores[signal].FN++
		}
	}
	seen := make(map[frictionUnit][]string)
	for _, e := range session.Events {
		var unit frictionUnit
		switch {
		case slices.Contains(outcomeSignals, e.Kind), slices.Contains(callSignals, e.Kind):
			unit.toolUseID = e.ToolUseID
		case slices.Contains(entrySignals, e.Kind):
			unit.entryUUID = e.EntryUUID
		default:
			continue // denominators are not predictions
		}
		if unit == (frictionUnit{}) {
			return fmt.Errorf("session %q: missing label identifier for %q prediction", session.SessionID, e.Kind)
		}
		previous := seen[unit]
		if slices.Contains(previous, e.Kind) || slices.Contains(outcomeSignals, e.Kind) &&
			slices.ContainsFunc(previous, func(k string) bool { return slices.Contains(outcomeSignals, k) }) {
			return fmt.Errorf("session %q: ambiguous identifier %+v for %q", session.SessionID, unit, e.Kind)
		}
		seen[unit] = append(seen[unit], e.Kind)
		row := scores[e.Kind]
		if slices.Contains(labels[unit], e.Kind) {
			row.TP++
			row.FN--
		} else {
			row.FP++
		}
	}
	return nil
}

func validateFriction(ctx context.Context, svc *service.Service, labelsPath string, jsonOut bool, out io.Writer) error {
	f, err := os.Open(labelsPath)
	if err != nil {
		return err
	}
	defer f.Close()
	sessions, err := readFrictionLabels(f)
	if err != nil {
		return err
	}
	signals := slices.Concat(outcomeSignals, callSignals, entrySignals)
	byHarness := make(map[string]map[string]*validationScore)
	for _, id := range slices.Sorted(maps.Keys(sessions)) {
		found := false
		err := svc.Friction(ctx, id, func(session cass.FrictionSession) error {
			found = true
			scores := byHarness[session.Agent]
			if scores == nil {
				scores = make(map[string]*validationScore)
				for _, signal := range signals {
					scores[signal] = &validationScore{Harness: session.Agent, Signal: signal}
				}
				byHarness[session.Agent] = scores
			}
			return scoreFrictionSession(scores, session, sessions[id])
		})
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("no indexed friction data for session %q; check the exact cass ID and run cass index -friction", id)
		}
	}

	tw := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	if !jsonOut {
		fmt.Fprintln(tw, "HARNESS\tSIGNAL\tPOSITIVES\tTP\tFP\tFN\tPRECISION\tRECALL\tSTATUS")
	}
	enc := json.NewEncoder(out)
	for _, harness := range slices.Sorted(maps.Keys(byHarness)) {
		for _, signal := range signals {
			s := byHarness[harness][signal]
			s.Positives = s.TP + s.FN
			s.Precision = ccfriction.Rate{Numerator: s.TP, Denominator: s.TP + s.FP}
			s.Recall = ccfriction.Rate{Numerator: s.TP, Denominator: s.Positives}
			s.Status = "not validated"
			if s.Positives >= 20 {
				s.Status = "scored"
			}
			if jsonOut {
				if err := enc.Encode(s); err != nil {
					return err
				}
				continue
			}
			fmt.Fprintf(tw, "%s\t%s\t%d\t%d\t%d\t%d\t%d/%d\t%d/%d\t%s\n",
				harness, signal, s.Positives, s.TP, s.FP, s.FN, s.Precision.Numerator,
				s.Precision.Denominator, s.Recall.Numerator, s.Recall.Denominator, s.Status)
		}
	}
	return tw.Flush()
}
