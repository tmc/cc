package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/tmc/cc"
	"github.com/tmc/cc/internal/sessionargs"
)

var (
	keepNativeFlag = flag.Bool("keep-native", false, "Retain original JSON records for ccfmt -format native")
	typeFlag       = flag.String("type", "", "Filter by entry type (user, assistant, system, summary, progress)")
	roleFlag       = flag.String("role", "", "Filter by message role (user, assistant, developer)")
	toolFlag       = flag.String("tool", "", "Filter tool_use blocks by tool name")
	textFlag       = flag.Bool("text", false, "Output only text content (no JSON)")
	toolNamesFlag  = flag.Bool("tool-names", false, "Output only tool names used")
	formatFlag     = flag.String("format", "", "Output format: json, jsonl, text (default: auto)")
	grepFlag       = flag.String("grep", "", "Filter entries containing substring")
	countFlag      = flag.Bool("c", false, "Output count of matching entries")
)

func main() {
	flag.Parse()
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "cccat: %v\n", err)
		os.Exit(1)
	}
}

func run() error {
	switch *formatFlag {
	case "", "json", "jsonl":
	case "text":
		*textFlag = true
	default:
		return fmt.Errorf("unknown format %q", *formatFlag)
	}
	if *keepNativeFlag {
		if flag.NArg() != 1 || *textFlag || *toolNamesFlag || *countFlag || *formatFlag == "json" ||
			*typeFlag != "" || *roleFlag != "" || *toolFlag != "" || *grepFlag != "" {
			return fmt.Errorf("-keep-native requires one file and unfiltered JSONL output")
		}
		entries, err := cc.ReadFileWithNative(context.Background(), flag.Arg(0))
		if err != nil {
			return err
		}
		enc := json.NewEncoder(os.Stdout)
		for _, e := range entries {
			if err := enc.Encode(e); err != nil {
				return err
			}
		}
		return nil
	}

	readers, closers, err := sessionargs.Open(context.Background(), flag.Args(), "")
	if err != nil {
		return err
	}
	defer func() {
		for _, c := range closers {
			c.Close()
		}
	}()

	var count int
	for _, r := range readers {
		// A later usage record can complete an earlier assistant message.
		// Resolve these associations before serializing either input form.
		entries, err := sessionargs.ReadAll(context.Background(), r)
		if err != nil {
			return err
		}
		for _, e := range entries {
			if !match(e) {
				continue
			}
			count++
			if *countFlag {
				continue
			}
			if err := output(e); err != nil {
				return err
			}
		}
	}

	if *countFlag {
		fmt.Println(count)
	}
	return nil
}

func match(e cc.Entry) bool {
	if *typeFlag != "" && e.Type != *typeFlag {
		return false
	}
	// Claude replay blobs copy previous messages. Retain the blobs for
	// JSON export, but don't report them as new tool calls or dialogue.
	if e.Type == "api-request-blob" && *typeFlag == "" && (*roleFlag != "" || *toolFlag != "" || *textFlag || *toolNamesFlag) {
		return false
	}
	if *roleFlag != "" {
		if e.Message == nil || e.Message.Role != *roleFlag {
			return false
		}
	}
	if *toolFlag != "" {
		if e.Message == nil {
			return false
		}
		found := false
		for _, tu := range e.Message.ToolUses() {
			if strings.EqualFold(tu.Name, *toolFlag) {
				found = true
				break
			}
		}
		if !found {
			return false
		}
	}
	if *grepFlag != "" {
		text := entryText(e)
		if !strings.Contains(strings.ToLower(text), strings.ToLower(*grepFlag)) {
			return false
		}
	}
	return true
}

func entryText(e cc.Entry) string {
	if e.Message != nil {
		return e.Message.TextContent()
	}
	if e.Content != "" {
		return e.Content
	}
	if e.Summary != "" {
		return e.Summary
	}
	return ""
}

func output(e cc.Entry) error {
	if *toolNamesFlag {
		if e.Message == nil {
			return nil
		}
		for _, tu := range e.Message.ToolUses() {
			fmt.Println(tu.Name)
		}
		return nil
	}

	if *textFlag {
		// Label compact entries distinctly.
		if e.Type == "system" && e.Subtype == "compact_boundary" {
			trigger := ""
			if e.CompactMetadata != nil {
				trigger = fmt.Sprintf(" (%s, %d tokens)", e.CompactMetadata.Trigger, e.CompactMetadata.PreTokens)
			}
			fmt.Printf("[compacted]%s\n", trigger)
			return nil
		}
		if e.IsCompactSummary {
			text := entryText(e)
			if text != "" {
				fmt.Printf("[compact-summary] %s\n", text)
			}
			return nil
		}

		text := entryText(e)
		if text != "" {
			if e.Message != nil {
				fmt.Printf("[%s] %s\n", e.Message.Role, text)
			} else {
				fmt.Printf("[%s] %s\n", e.Type, text)
			}
		}
		return nil
	}

	format := *formatFlag
	if format == "" {
		format = "jsonl"
	}

	switch format {
	case "json":
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(e)
	default: // jsonl
		enc := json.NewEncoder(os.Stdout)
		return enc.Encode(e)
	}
}
