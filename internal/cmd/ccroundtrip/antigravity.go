package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/tmc/cc"
	"github.com/tmc/cc/ccswarm"
	"github.com/tmc/cc/internal/antigravityread"
)

// checkSwarm round-trips the roster, board and inboxes separately from
// the transcripts. Board reads and notifications must not count as posts.
func checkSwarm(ctx context.Context, target string, strict, native bool) []report {
	fail := func(err error) []report { return []report{{Path: target, Error: err.Error()}} }
	s, err := ccswarm.Read(ctx, target, ccswarm.Options{Inbox: true, Activity: true, Models: true})
	if err != nil {
		return fail(err)
	}
	if len(s.Members) == 0 {
		return fail(fmt.Errorf("swarm %s has no members", s.ID))
	}
	data, err := json.Marshal(s)
	if err != nil {
		return fail(err)
	}
	var got ccswarm.Swarm
	if err := json.Unmarshal(data, &got); err != nil {
		return fail(err)
	}
	again, err := json.Marshal(got)
	if err != nil {
		return fail(err)
	}
	if !equalJSON(data, again) {
		return fail(fmt.Errorf("normalized swarm %s changed", s.ID))
	}
	var reports []report
	seen := make(map[string]bool)
	for m := range s.Participants() {
		r := report{Path: m.SessionPath, Harness: s.Backend}
		switch {
		case m.TraceError != "":
			r.Error = m.TraceError
			if r.Path == "" {
				r.Path = m.ConversationID
			}
		case seen[m.SessionPath]:
			r.Error = "duplicate member transcript"
		default:
			r = checkFile(ctx, m.SessionPath, strict, native)
			seen[m.SessionPath] = true
		}
		r.Member = m.Name
		for _, msg := range s.Messages {
			if msg.Agent == m.Name {
				r.BoardPosts++
			}
		}
		for _, d := range s.Inbox {
			if d.To == m.Name {
				if d.Inherited {
					r.InheritedDeliveries++
				} else {
					r.Deliveries++
				}
			}
		}
		for _, a := range s.Activity {
			if a.Member == m.Name {
				switch a.Tool {
				case "":
					if a.Reminder {
						r.BoardReminders++
					}
				case "swarm":
					if a.StatusOnly {
						r.StatusQueries++
					} else {
						r.RosterActions++
					}
				case "invoke_subagent":
					r.SubagentCalls++
				case "send_message":
					r.DirectSends++
				case "Write", "Edit":
					r.PlanWrites++
				default:
					r.BoardActions++
				}
			}
		}
		for _, e := range s.ModelEvents {
			if e.Member == m.Name {
				r.ModelEvents++
			}
		}
		reports = append(reports, r)
	}
	return reports
}

// checkChunks compares native bytes before parsing. The two streams can
// disagree even when the compact and full aggregate logs agree.
func checkChunks(ctx context.Context, path string) (int, string) {
	logs := filepath.Join(antigravityread.SessionDir(path), ".system_generated", "logs")
	n := 0
	var problems []string
	for _, name := range []string{"transcript_full", "transcript"} {
		dir := filepath.Join(logs, "chunks", name)
		if _, err := os.Stat(dir); os.IsNotExist(err) {
			continue
		}
		if err := ctx.Err(); err != nil {
			return n, err.Error()
		}
		chunks, err := transcriptHash(dir)
		if err != nil {
			problems = append(problems, err.Error())
			continue
		}
		single, err := transcriptHash(filepath.Join(logs, name+".jsonl"))
		if os.IsNotExist(err) {
			continue
		}
		n++
		if err != nil {
			problems = append(problems, err.Error())
		} else if chunks != single {
			problems = append(problems, name+" chunks differ from aggregate")
		}
	}
	return n, strings.Join(problems, ", ")
}

func transcriptHash(path string) (string, error) {
	f, err := antigravityread.OpenTranscript(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return string(h.Sum(nil)), nil
}

// checkAntigravity tests the native rows as well as normalized JSONL.
// A companion can be an older snapshot. Report that disagreement separately
// so it is clear which file was read and whether its own round trip worked.
func checkAntigravity(ctx context.Context, path string, entries []cc.Entry) (truncated int, companion string, err error) {
	base := filepath.Base(path)
	if dir := antigravityread.ChunkDir(path); dir != "" {
		base = filepath.Base(dir) + ".jsonl"
	}
	if base != "transcript_full.jsonl" && base != "transcript.jsonl" {
		return 0, "", nil
	}
	n, err := checkSteps(ctx, path, entries)
	if err != nil {
		return n, "", err
	}
	other := "transcript.jsonl"
	if base == other {
		other = "transcript_full.jsonl"
	}
	logs := filepath.Join(antigravityread.SessionDir(path), ".system_generated", "logs")
	other = filepath.Join(logs, other)
	if _, err := os.Stat(other); os.IsNotExist(err) {
		other = filepath.Join(logs, "chunks", strings.TrimSuffix(filepath.Base(other), ".jsonl"))
	}
	if _, err := os.Stat(other); os.IsNotExist(err) {
		if n != 0 {
			return n, "truncated fields without a full transcript", nil
		}
		return n, "", nil
	}
	mate, err := cc.ReadFile(ctx, other)
	if err != nil {
		return n, err.Error(), nil
	}
	m, err := checkSteps(ctx, other, mate)
	if err != nil {
		return n, err.Error(), nil
	}
	if len(entries) != len(mate) {
		return n + m, fmt.Sprintf("entry counts differ (%d vs %d)", len(entries), len(mate)), nil
	}
	for i := range entries {
		entry := entries[i]
		entry.Native = nil // the two source encodings intentionally differ
		if !equalNormalized(entry, mate[i]) {
			return n + m, fmt.Sprintf("entry %d differs", i), nil
		}
	}
	return n + m, "", nil
}

func checkSteps(ctx context.Context, path string, entries []cc.Entry) (int, error) {
	f, err := antigravityread.OpenTranscript(path)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 256<<10), cc.MaxLineSize)
	n, truncated := 0, 0
	for sc.Scan() {
		if err := ctx.Err(); err != nil {
			return truncated, err
		}
		if len(bytes.TrimSpace(sc.Bytes())) == 0 {
			continue
		}
		var step struct {
			StepIndex                   *int `json:"step_index"`
			Type, Source, Status, Model string
			Input                       int               `json:"input_tokens"`
			CacheRead                   int               `json:"cache_read_tokens"`
			Output                      int               `json:"output_tokens"`
			ToolCalls                   []json.RawMessage `json:"tool_calls"`
			Truncated                   []string          `json:"truncated_fields"`
		}
		n++
		if err := json.Unmarshal(sc.Bytes(), &step); err != nil {
			return truncated, fmt.Errorf("native row %d: %w", n, err)
		}
		if step.StepIndex == nil || step.Type == "" || n >= len(entries) {
			return truncated, fmt.Errorf("missing native step at row %d", n)
		}
		truncated += len(step.Truncated)
		e := entries[n] // the first entry is synthesized session metadata
		a := e.Antigravity
		if a == nil || a.StepIndex != *step.StepIndex || a.Type != step.Type || a.Source != step.Source || a.Status != step.Status {
			return truncated, fmt.Errorf("native row %d: step metadata changed", n)
		}
		usage := e.Usage
		if step.Type == "PLANNER_RESPONSE" {
			if e.Message == nil || e.Message.Model != step.Model {
				return truncated, fmt.Errorf("step %d: model changed", a.StepIndex)
			}
			if !slices.Contains(step.Truncated, "tool_calls") && len(e.Message.ToolUses()) != len(step.ToolCalls) {
				return truncated, fmt.Errorf("step %d: tool count changed", a.StepIndex)
			}
			usage = e.Message.Usage
		}
		if usage == nil {
			usage = &cc.Usage{}
		}
		if step.Input != usage.InputTokens || step.CacheRead != usage.CacheReadInputTokens || step.Output != usage.OutputTokens {
			return truncated, fmt.Errorf("step %d: token counts changed", a.StepIndex)
		}
	}
	if err := sc.Err(); err != nil {
		return truncated, err
	}
	if n+1 != len(entries) {
		return truncated, fmt.Errorf("got %d entries for %d native steps", len(entries), n)
	}
	return truncated, nil
}
