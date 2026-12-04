package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"slices"
	"unicode/utf8"

	"github.com/tmc/cc/ccredact"
)

func main() {
	if err := run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		fmt.Fprintln(os.Stderr, "ccredact:", err)
		os.Exit(1)
	}
}

func run(args []string, in io.Reader, out, stderr io.Writer) error {
	fs := flag.NewFlagSet("ccredact", flag.ContinueOnError)
	fs.SetOutput(stderr)
	file := fs.String("rules", "", "add rules from FILE")
	check := fs.Bool("check", false, "report matches and exit 1 if any are found")
	test := fs.Bool("test", false, "validate rules and examples without reading input")
	fs.Usage = func() {
		fmt.Fprintln(stderr, "usage: ccredact [-rules FILE] [-check | -test]")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 || (*check && *test) {
		return errors.New("usage: ccredact [-rules FILE] [-check | -test]")
	}

	rules := ccredact.Builtin()
	if *file != "" {
		f, err := os.Open(*file)
		if err != nil {
			return err
		}
		defer f.Close()
		extra, err := ccredact.Parse(f)
		if err != nil {
			return fmt.Errorf("%s: %w", *file, err)
		}
		rules, err = rules.Merge(extra)
		if err != nil {
			return fmt.Errorf("%s: %w", *file, err)
		}
	}
	if *test {
		return nil
	}

	home, _ := os.UserHomeDir()
	x := ccredact.Transcript{Redactor: ccredact.Redactor{Rules: rules, Home: home}}
	counts := make(ccredact.Counts)
	r := bufio.NewReader(in)
	for n := 1; ; n++ {
		line, err := r.ReadBytes('\n')
		if err != nil && err != io.EOF {
			return fmt.Errorf("read line %d: %w", n, err)
		}
		if len(line) == 0 {
			break
		}
		line = bytes.TrimRight(line, "\r\n")
		if !utf8.Valid(line) || !json.Valid(line) {
			return fmt.Errorf("line %d: invalid JSON", n)
		}
		dec := json.NewDecoder(bytes.NewReader(line))
		dec.UseNumber()
		if !uniqueKeys(dec) {
			return fmt.Errorf("line %d: duplicate object key", n)
		}
		raw, hits := x.JSON(line)
		for id, count := range hits {
			counts[id] += count
		}
		if !*check {
			if _, err := out.Write(append(raw, '\n')); err != nil {
				return fmt.Errorf("write line %d: %w", n, err)
			}
		}
	}
	for _, id := range slices.Sorted(maps.Keys(counts)) {
		if _, err := fmt.Fprintf(stderr, "%s\t%d\n", id, counts[id]); err != nil {
			return err
		}
	}
	if *check && counts.Total() > 0 {
		return errors.New("input contains matches")
	}
	return nil
}

// uniqueKeys consumes one syntactically valid JSON value. Decoding key tokens
// also compares escaped spellings by their actual names. Reject duplicates
// before the redactor decodes objects into maps and loses earlier values.
func uniqueKeys(d *json.Decoder) bool {
	tok, _ := d.Token()
	switch tok {
	case json.Delim('{'):
		names := make(map[string]bool)
		for d.More() {
			key, _ := d.Token()
			name := key.(string)
			if names[name] {
				return false
			}
			names[name] = true
			if !uniqueKeys(d) {
				return false
			}
		}
		d.Token() // }
	case json.Delim('['):
		for d.More() {
			if !uniqueKeys(d) {
				return false
			}
		}
		d.Token() // ]
	}
	return true
}
