package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"text/tabwriter"
	"time"

	"github.com/tmc/cc/cass/service"
	"github.com/tmc/cc/cass/store"
)

func runMemory(ctx context.Context, svc *service.Service, args []string, jsonOut bool, out io.Writer) error {
	fs := flag.NewFlagSet("memory", flag.ContinueOnError)
	var q store.MemoryQuery
	fs.StringVar(&q.Project, "project", "", "exact encoded Claude project directory name")
	fs.IntVar(&q.Limit, "n", 0, "maximum memory files to list (0 for all)")
	format := fs.String("format", "", "output format: table or ndjson")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("memory: unexpected argument %q", fs.Arg(0))
	}
	if q.Limit < 0 {
		return fmt.Errorf("-n must be non-negative")
	}
	jsonOut, err := rowFormat(*format, jsonOut)
	if err != nil {
		return err
	}
	return listMemory(ctx, svc, q, jsonOut, out)
}

func listMemory(ctx context.Context, svc *service.Service, q store.MemoryQuery, jsonOut bool, out io.Writer) error {
	rows, err := svc.Memory(ctx, q)
	if err != nil {
		return err
	}
	if jsonOut {
		enc := json.NewEncoder(out)
		for _, m := range rows {
			if err := enc.Encode(m); err != nil {
				return err
			}
		}
		return nil
	}
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "PROJECT\tPATH\tNAME\tDESCRIPTION\tTYPE\tREADS\tSESSIONS\tPROJECT READ RATE\tMODIFIED\tLAST READ\tSTALENESS")
	for _, m := range rows {
		lastRead := "-"
		if m.LastRead != nil {
			lastRead = recordTime(*m.LastRead)
		}
		rate := "-"
		if m.ProjectSessions > 0 {
			rate = fmt.Sprintf("%d/%d", m.ProjectReadSessions, m.ProjectSessions)
		}
		fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\t%d\t%d\t%s\t%s\t%s\t%s\n",
			tableField(m.Project), tableField(m.Path), tableField(m.Name), tableField(m.Description), tableField(m.Type),
			m.ReadCount, m.SessionCount, rate, recordTime(m.ModifiedAt), lastRead, m.Staleness)
	}
	return w.Flush()
}

func recordTime(t time.Time) string {
	if t.IsZero() {
		return "-"
	}
	return t.UTC().Format(time.RFC3339Nano)
}
