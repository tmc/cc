//go:build ignore

// Genprices turns the pinned provider extracts in prices into prices.json.
package main

import (
	"cmp"
	"encoding/csv"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

type sheet struct {
	Provider  string                      `json:"provider"`
	Source    string                      `json:"source"`
	Retrieved string                      `json:"retrieved"`
	From      string                      `json:"from"`
	Models    map[string][]map[string]any `json:"usd_per_million_tokens"`
}

func main() {
	output := flag.String("o", "prices.json", "output file")
	flag.Parse()
	names, err := filepath.Glob("prices/*.tsv")
	if err != nil || len(names) == 0 {
		log.Fatal("missing prices/*.tsv")
	}
	var sheets []sheet
	for _, name := range names {
		s, err := readSheet(name)
		if err != nil {
			log.Fatalf("%s: %v", name, err)
		}
		sheets = append(sheets, s)
	}
	// A lookup takes the newest price on or before the request's UTC day.
	slices.SortStableFunc(sheets, func(a, b sheet) int { return cmp.Compare(b.From, a.From) })
	data, err := json.MarshalIndent(sheets, "", "  ")
	if err != nil {
		log.Fatal(err)
	}
	if err := os.WriteFile(*output, append(data, '\n'), 0666); err != nil {
		log.Fatal(err)
	}
}

func readSheet(name string) (sheet, error) {
	var s sheet
	data, err := os.ReadFile(name)
	if err != nil {
		return s, err
	}
	lines := strings.SplitN(string(data), "\n", 3)
	if len(lines) != 3 || !strings.HasPrefix(lines[0], "https://") {
		return s, fmt.Errorf("missing source URL")
	}
	meta := strings.Fields(lines[1])
	if len(meta) != 3 {
		return s, fmt.Errorf("want provider, effective date and retrieval date")
	}
	s.Source, s.Provider, s.From, s.Retrieved = lines[0], meta[0], meta[1], meta[2]
	for _, d := range meta[1:] {
		if _, err := time.Parse(time.DateOnly, d); err != nil {
			return s, err
		}
	}
	reader := csv.NewReader(strings.NewReader(lines[2]))
	reader.Comma = '\t'
	rows, err := reader.ReadAll()
	if err != nil {
		return s, err
	}
	if len(rows) < 2 || len(rows[0]) < 4 || rows[0][0] != "model" || rows[0][1] != "max_context" {
		return s, fmt.Errorf("missing model table")
	}
	s.Models = make(map[string][]map[string]any)
	for _, row := range rows[1:] {
		rates := map[string]any{}
		if row[1] != "-" {
			n, err := strconv.Atoi(row[1])
			if err != nil || n <= 0 {
				return s, fmt.Errorf("%s: invalid max_context %q", row[0], row[1])
			}
			rates["max_context"] = n
		}
		for col, label := range rows[0][2:] {
			switch label {
			case "input", "output", "cache_read", "cache_write_5m", "cache_write_1h":
			default:
				return s, fmt.Errorf("unknown column %q", label)
			}
			cell := row[col+2]
			if cell == "-" {
				continue
			}
			dollars, ok := strings.CutPrefix(cell, "$")
			p, err := strconv.ParseFloat(dollars, 64)
			if !ok || err != nil || p < 0 {
				return s, fmt.Errorf("%s: invalid price %q", row[0], cell)
			}
			rates[label] = p
		}
		for _, model := range strings.Split(row[0], ",") {
			if tiers := s.Models[model]; len(tiers) > 0 {
				last, bounded := tiers[len(tiers)-1]["max_context"].(int)
				maximum, boundedNow := rates["max_context"].(int)
				if !bounded || boundedNow && maximum <= last {
					return s, fmt.Errorf("%s: overlapping context tiers", model)
				}
			}
			s.Models[model] = append(s.Models[model], rates)
		}
	}
	return s, nil
}
