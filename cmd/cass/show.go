package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"
	"github.com/tmc/cc"
	"github.com/tmc/cc/cass/service"
	"github.com/tmc/cc/ccredact"
	"github.com/tmc/cc/internal/codexread"
	"github.com/tmc/cc/internal/transcript"
)

const (
	showDefaultContext = 3
	showDefaultChars   = 12000
	showMaxChars       = 65536
)

type showOptions struct {
	Around, From *int
	EntryUUID    string
	Sidechain    string
	Context      int
	MaxChars     int
	Full, Redact bool
}

func runShow(ctx context.Context, svc *service.Service, args []string, w io.Writer) error {
	var opts showOptions
	fs := flag.NewFlagSet("show", flag.ContinueOnError)
	around := fs.Int("around", 0, "center the range on this entry (zero-based)")
	from := fs.Int("from", 0, "start at this entry (zero-based)")
	fs.StringVar(&opts.Sidechain, "sidechain", "", "relative child transcript from the indexed decision")
	fs.Func("entry", "center the range on the entry with this UUID", func(id string) error {
		if strings.TrimSpace(id) == "" {
			return errors.New("empty entry UUID")
		}
		opts.EntryUUID = id
		return nil
	})
	fs.IntVar(&opts.Context, "context", showDefaultContext, "entries on each side of -around or -entry")
	fs.IntVar(&opts.MaxChars, "max-chars", showDefaultChars, "maximum transcript characters per page")
	fs.BoolVar(&opts.Full, "full", false, "expand folded tool results")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "usage: cass show <id> [-around seq | -entry uuid | -from seq] [-sidechain child] [-context n] [-full] [-max-chars n]")
		fs.PrintDefaults()
	}
	var ids []string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		ids = append(ids, args[0])
		args = args[1:]
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	ids = append(ids, fs.Args()...)
	if len(ids) != 1 {
		return errors.New("show requires one indexed session ID")
	}
	hasContext := false
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "around":
			opts.Around = around
		case "from":
			opts.From = from
		case "context":
			hasContext = true
		}
	})
	if hasContext && opts.Around == nil && opts.EntryUUID == "" {
		return errors.New("-context requires -around or -entry")
	}
	page, err := readSession(ctx, svc, ids[0], opts)
	if err != nil {
		return err
	}
	_, err = io.WriteString(w, page)
	return err
}

// readSession opens the source named by the index. A sequence number refers
// to one source record in that file, independent of adjacent sidechain files.
func readSession(ctx context.Context, svc *service.Service, id string, opts showOptions) (string, error) {
	switch {
	case opts.From != nil && opts.Around != nil:
		return "", errors.New("around and from are mutually exclusive")
	case opts.EntryUUID != "" && (opts.From != nil || opts.Around != nil):
		return "", errors.New("entry UUID cannot be combined with around or from")
	case opts.Context < 0:
		return "", errors.New("context must be non-negative")
	case opts.MaxChars < 1 || opts.MaxChars > showMaxChars:
		return "", fmt.Errorf("max-chars must be between 1 and %d", showMaxChars)
	case opts.Around != nil && *opts.Around < 0:
		return "", errors.New("around must be non-negative")
	case opts.From != nil && *opts.From < 0:
		return "", errors.New("from must be non-negative")
	}

	path, err := svc.SourcePath(ctx, id)
	if err != nil {
		return "", fmt.Errorf("look up session: %w", err)
	}
	if path == "" {
		return "", errors.New("session has no transcript path")
	}

	var f *os.File
	if opts.Sidechain != "" {
		found, err := svc.HasDecisionSource(ctx, id, opts.Sidechain, opts.EntryUUID)
		if err != nil {
			return "", fmt.Errorf("look up decision source: %w", err)
		}
		if !found {
			return "", errors.New("no indexed decision at that sidechain and entry UUID")
		}
		f, err = openSidechain(path, opts.Sidechain)
		if err != nil {
			return "", err
		}
	} else {
		f, err = openShowFile(path)
		if err != nil {
			return "", err
		}
	}
	defer f.Close()
	if opts.EntryUUID != "" {
		seq, err := showEntrySequence(ctx, f, opts.EntryUUID)
		if err != nil {
			return "", err
		}
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return "", err
		}
		opts.Around = &seq
	}
	first, last := 0, math.MaxInt
	if opts.Around != nil {
		n := *opts.Around
		first = max(0, n-opts.Context)
		last = n + min(opts.Context, math.MaxInt-n)
	} else if opts.From != nil {
		first = *opts.From
	}

	var page strings.Builder
	remaining := opts.MaxChars
	var renderErr error
	want := func(seq int) bool {
		if seq > last || remaining == 0 {
			fmt.Fprintf(&page, "next: %d\n", seq)
			return false
		}
		return true
	}
	visit := func(seq int, entries []cc.Entry) bool {
		text, err := showRecord(entries, opts)
		if err != nil {
			renderErr = err
			return false
		}
		line := fmt.Sprintf("%d\t%s\n", seq, strings.ReplaceAll(text, "\n", "\n\t"))
		n := utf8.RuneCountInString(line)
		if n <= remaining {
			page.WriteString(line)
			remaining -= n
			return true
		}
		if page.Len() > 0 {
			fmt.Fprintf(&page, "next: %d\n", seq)
			return false
		}
		// A single record can exceed an entire page. Keep its complete
		// lines, report the omission, and advance past it. Clients can
		// retry this same seq with a larger budget.
		for l := range strings.SplitAfterSeq(line, "\n") {
			n := utf8.RuneCountInString(l)
			if n > remaining {
				break
			}
			page.WriteString(l)
			remaining -= n
		}
		fmt.Fprintf(&page, "truncated: %d\nnext: %d\n", seq, seq+1)
		return false
	}
	err = walkShowFile(ctx, f, first, want, visit)
	if err != nil {
		return "", err
	}
	return page.String(), renderErr
}

// showEntrySequence resolves the UUID in the source file itself. A normalized
// transcript can omit records, so its slice offsets cannot identify a range.
func showEntrySequence(ctx context.Context, f *os.File, uuid string) (int, error) {
	found := -1
	err := walkShowFile(ctx, f, 0, func(int) bool { return true }, func(seq int, entries []cc.Entry) bool {
		for _, e := range entries {
			if e.UUID == uuid {
				found = seq
				return false
			}
		}
		return true
	})
	if err != nil {
		return 0, err
	}
	if found < 0 {
		return 0, fmt.Errorf("entry UUID %q not found in session", uuid)
	}
	return found, nil
}

// Decode only inline data: cc.ReadFile expands tool output from file paths
// supplied by the recorded session. Preserve even envelopes that the normal
// reader drops so they keep their position in the source.
func decodeShowJSONL(_ int, line []byte) (cc.Entry, error) {
	var record struct {
		cc.Entry
		Payload json.RawMessage `json:"payload"`
	}
	if err := json.Unmarshal(line, &record); err != nil {
		return cc.Entry{}, err
	}
	e := record.Entry
	if decoded, codex, ok := codexread.DecodePayload(e.Type, e.Timestamp, record.Payload); codex {
		if ok {
			e = decoded
		}
		e.Source = "codex"
	}
	return e, nil
}

func showRecord(entries []cc.Entry, opts showOptions) (string, error) {
	if len(entries) == 0 {
		return "(metadata)", nil
	}
	if opts.Redact {
		// Redact before rendering. Folding a long tool result can drop the
		// end of a PEM block, after which the multiline rule cannot match.
		raw, err := json.Marshal(entries)
		if err != nil {
			return "", err
		}
		home, _ := os.UserHomeDir()
		if clean, n := (ccredact.Redactor{Home: home}).JSON(raw); n.Total() > 0 {
			var redacted []cc.Entry
			if err := json.Unmarshal(clean, &redacted); err != nil {
				return "", err
			}
			entries = redacted
		}
	}
	if opts.Full {
		for i := range entries {
			e := &entries[i]
			if e.Message != nil && len(e.Message.ToolResults()) > 0 {
				// A structured "Read N lines" summary otherwise takes
				// precedence over the result body even in expanded mode.
				e.ToolUseResult = nil
			}
		}
	}
	text := transcript.Render(entries, transcript.Options{
		Style: transcript.StyleFor(entries[0].Source), Expand: opts.Full,
	})
	text = strings.TrimRight(text, "\n")
	if text == "" {
		text = entries[0].Type
		if sub := entries[0].Subtype; sub != "" && sub != text {
			text += " " + sub
		}
		if text == "" {
			text = "(metadata)"
		}
	}
	// Strip terminal controls from recorded text before printing the page.
	text = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, ansi.Strip(text))
	if opts.Redact {
		home, _ := os.UserHomeDir()
		text, _ = (ccredact.Redactor{Home: home}).String(text)
	}
	return text, nil
}
