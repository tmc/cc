package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/tmc/cc"
	"github.com/tmc/cc/ccpaths"
	"github.com/tmc/cc/internal/mcpusage"
)

func (o options) usageReport() ([]row, bool, error) {
	since, err := ccpaths.ParseDuration(o.since)
	if err != nil || since <= 0 {
		return nil, false, errors.New("expected a positive -since interval")
	}
	ctx := context.Background()
	paths := o.names
	if len(paths) == 0 {
		paths, err = cc.FindSessionFiles(ctx, since, "")
		if err != nil {
			return nil, false, err
		}
	}
	r, err := mcpusage.Read(ctx, paths, time.Now().Add(-since))
	if err != nil {
		return nil, false, err
	}
	rows := []row{{Name: "coverage", State: "observed", Metrics: object{"files": r.Files, "entries": r.Entries, "undated": r.Undated, "since": o.since}}}
	if r.Entries == 0 {
		rows[0].State = "no evidence"
		return rows, true, nil
	}
	used := map[string]bool{}
	for _, key := range sortedKeys(r.Calls) {
		server, tool, _ := mcpusage.Split(key)
		used[server] = true
		if o.action == "usage" || o.action == "recommend" && r.Failed[key] > 0 {
			state := "observed"
			if o.action == "recommend" {
				state = "review failures"
			}
			rows = append(rows, row{Name: server, State: state, Fields: []string{tool}, Metrics: object{"calls": r.Calls[key], "observed_failures": r.Failed[key]}})
		}
	}
	if o.action != "usage" {
		ds, err := o.declarations()
		if err != nil {
			return nil, false, err
		}
		for _, d := range ds {
			if used[d.Name] || d.State == "disabled" {
				continue
			}
			d.State = "unobserved"
			if o.action == "recommend" {
				d.Fields = []string{"review before disabling"}
			}
			rows = append(rows, d.row)
		}
	}
	return rows, false, nil
}

// observe consumes ccobserve's stream without retaining inputs or responses.
func observe(in io.Reader, out, stderr io.Writer) int {
	dec := json.NewDecoder(in)
	enc := json.NewEncoder(out)
	for {
		var e struct {
			Tool      string `json:"tool_name"`
			Event     string `json:"hook_event_name"`
			Agent     string `json:"agent"`
			Timestamp string `json:"timestamp"`
		}
		err := dec.Decode(&e)
		if err == io.EOF {
			return 0
		}
		if err != nil {
			fmt.Fprintln(stderr, "ccmcp: invalid observer event")
			return 2
		}
		server, tool, ok := mcpusage.Split(e.Tool)
		if !ok || e.Event != "PostToolUse" && e.Event != "PostToolUseFailure" {
			continue
		}
		if err := enc.Encode(object{"server": server, "tool": tool, "event": e.Event, "agent": e.Agent, "timestamp": e.Timestamp}); err != nil {
			fmt.Fprintln(stderr, err)
			return 2
		}
	}
}
