package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/tmc/cc"
	"github.com/tmc/cc/internal/sessionargs"
	"github.com/tmc/cc/internal/toolresult"
)

var (
	sinceFlag   = flag.String("since", "", "Find sessions modified within duration")
	verboseFlag = flag.Bool("v", false, "Show message summaries beyond 120 bytes")
	countFlag   = flag.Bool("c", false, "Show counts by kind and the total")
	formatFlag  = flag.String("format", "text", "Output format: text, json")
)

// ErrRecord holds one detected error.
type ErrRecord struct {
	Time      string `json:"time,omitempty"`
	SessionID string `json:"session_id,omitempty"`
	Kind      string `json:"kind"` // tool-error, bash-fail, api-error, user-reject, interrupted
	Tool      string `json:"tool,omitempty"`
	Message   string `json:"message"`
}

func main() {
	flag.Parse()
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "ccerr: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	readers, closers, err := sessionargs.Open(context.Background(), flag.Args(), *sinceFlag)
	if err != nil {
		return err
	}
	defer func() {
		for _, c := range closers {
			c.Close()
		}
	}()

	var errs []ErrRecord
	for _, r := range readers {
		entries, err := entriesFromReader(r)
		if err != nil {
			fmt.Fprintf(os.Stderr, "warning: %v\n", err)
			continue
		}
		errs = append(errs, findErrors(entries)...)
	}

	if *countFlag {
		// Count by kind.
		counts := make(map[string]int)
		for _, e := range errs {
			counts[e.Kind]++
		}
		total := 0
		for k, v := range counts {
			fmt.Printf("  %5d  %s\n", v, k)
			total += v
		}
		fmt.Printf("  %5d  total\n", total)
		return nil
	}

	if *formatFlag == "json" {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(errs)
	}

	for _, e := range errs {
		msg := e.Message
		if !*verboseFlag && len(msg) > 120 {
			msg = msg[:120] + "..."
		}
		tool := ""
		if e.Tool != "" {
			tool = fmt.Sprintf(" (%s)", e.Tool)
		}
		fmt.Printf("\033[31m%s\033[0m  \033[1m%-15s\033[0m%s  %s\n", e.Time, e.Kind, tool, msg)
	}
	return nil
}

// findErrors matches tool results to calls in one session file.
func findErrors(entries []cc.Entry) []ErrRecord {
	var errs []ErrRecord
	tools := make(map[string]string)
	var sessionID, ts string
	for _, e := range entries {
		if nativeControl(e) {
			continue
		}
		if e.SessionID != "" {
			sessionID = e.SessionID
		}
		if !e.Timestamp.IsZero() {
			ts = e.Timestamp.Local().Format("15:04:05")
		}

		var found []ErrRecord
		switch e.Type {
		case "assistant":
			if e.Message != nil {
				for _, b := range e.Message.ToolUses() {
					if b.ID != "" {
						tools[b.ID] = b.Name
					}
				}
			}
			if e.IsAPIErrorMessage {
				msg := e.Content
				if e.Message != nil {
					msg = e.Message.TextContent()
				}
				found = append(found, ErrRecord{Kind: "api-error", Message: truncate(msg, 200)})
			}
		case "user":
			found = userErrors(e, tools)
		}
		for i := range found {
			found[i].SessionID = sessionID
			found[i].Time = ts
		}
		errs = append(errs, found...)
	}
	return errs
}

// Native control records carry no diagnostic. Keep the preceding transcript
// time for a later diagnostic whose timestamp was omitted.
func nativeControl(e cc.Entry) bool {
	switch e.Source {
	case "codex":
		return e.Type == "system" && e.Subtype == "turn_aborted"
	case "pi":
		if e.Type == "system" {
			return e.Subtype == "compact_boundary"
		}
		if e.Type == "assistant" && !e.IsAPIErrorMessage && e.Message != nil {
			switch e.Message.StopReason {
			case "error", "aborted":
				return len(e.Message.ContentBlocks()) == 0
			}
		}
	}
	return false
}

func userErrors(e cc.Entry, tools map[string]string) []ErrRecord {
	var results []cc.ContentBlock
	var text []string
	if e.Message != nil {
		blocks := e.Message.ContentBlocks()
		if len(blocks) == 0 {
			text = append(text, e.Message.TextContent())
		}
		for _, b := range blocks {
			switch b.Type {
			case "tool_result":
				results = append(results, b)
			case "text":
				text = append(text, b.Text)
			}
		}
	}
	var errs []ErrRecord
	for _, b := range results {
		tool := tools[b.ToolUseID]
		delete(tools, b.ToolUseID)
		// A single result can also have entry-level error details.
		var detail *cc.ToolUseResult
		if len(results) == 1 {
			detail = e.ToolUseResult
		}
		n := toolresult.Block(b, detail)
		if n.Kind != "" {
			if n.Kind == "tool-error" && strings.EqualFold(tool, "Bash") {
				n.Kind = "bash-fail"
			}
			errs = append(errs, ErrRecord{Kind: n.Kind, Message: n.Message, Tool: tool})
		}
	}
	if len(errs) == 0 {
		if n := toolresult.Detail(e.ToolUseResult); n.Kind != "" {
			errs = append(errs, ErrRecord{Kind: n.Kind, Message: n.Message})
		}
	}

	// Text alongside a tool result can report a separate interruption or
	// repeat the rejection already recorded for that tool.
	toolErrors := errs
	for _, s := range text {
		n := toolresult.UserNotice(s)
		if n.Kind != "" && !slices.ContainsFunc(toolErrors, func(r ErrRecord) bool { return r.Kind == n.Kind }) {
			errs = append(errs, ErrRecord{Kind: n.Kind, Message: n.Message})
		}
	}
	return errs
}

func truncate(s string, n int) string {
	s = strings.TrimSpace(s)
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > n {
		return s[:n] + "..."
	}
	return s
}

func entriesFromReader(r io.Reader) ([]cc.Entry, error) {
	if f, ok := r.(*os.File); ok && f != os.Stdin {
		return cc.ReadFile(context.Background(), f.Name())
	}
	rd := cc.NewReader(context.Background(), r)
	var entries []cc.Entry
	for rd.Next() {
		entries = append(entries, rd.Entry())
	}
	return entries, rd.Err()
}
