package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"strconv"
	"strings"
	"text/tabwriter"

	"github.com/tmc/cc/cass/service"
	"github.com/tmc/cc/cass/trajectory"
)

const trajectoryUsage = `usage:
  cass trajectory import <capture file or dir>...
  cass trajectory list <session>
  cass trajectory show [-body] <session> <n>
  cass trajectory diff <session> <a> <b>
  cass trajectory search [-n limit] <query>
  cass trajectory stats`

func runTrajectory(ctx context.Context, svc *service.Service, args []string, jsonOut bool, out io.Writer) error {
	if len(args) == 0 {
		return fmt.Errorf("trajectory: missing subcommand\n%s", trajectoryUsage)
	}
	sub, args := args[0], args[1:]
	switch sub {
	case "import":
		if len(args) == 0 {
			return fmt.Errorf("trajectory import: missing capture path")
		}
		n, err := svc.IndexTrajectories(ctx, args...)
		if err != nil {
			return err
		}
		fmt.Fprintf(out, "read %d calls\n", n)
		return nil
	case "list":
		if len(args) != 1 {
			return fmt.Errorf("trajectory list: want <session>")
		}
		return listTrajectory(ctx, svc, args[0], jsonOut, out)
	case "show":
		fs := flag.NewFlagSet("trajectory show", flag.ContinueOnError)
		body := fs.Bool("body", false, "print the request body rebuilt from its items")
		if err := fs.Parse(args); err != nil {
			return err
		}
		if fs.NArg() != 2 {
			return fmt.Errorf("trajectory show: want <session> <n>")
		}
		return showTrajectory(ctx, svc, fs.Arg(0), fs.Arg(1), *body, jsonOut, out)
	case "diff":
		if len(args) != 3 {
			return fmt.Errorf("trajectory diff: want <session> <a> <b>")
		}
		return diffTrajectory(ctx, svc, args[0], args[1], args[2], jsonOut, out)
	case "search":
		fs := flag.NewFlagSet("trajectory search", flag.ContinueOnError)
		limit := fs.Int("n", 20, "maximum items")
		if err := fs.Parse(args); err != nil {
			return err
		}
		if fs.NArg() == 0 {
			return fmt.Errorf("trajectory search: missing query")
		}
		return searchTrajectory(ctx, svc, strings.Join(fs.Args(), " "), *limit, jsonOut, out)
	case "stats":
		st, err := svc.TrajectoryStats(ctx)
		if err != nil {
			return err
		}
		if jsonOut {
			return json.NewEncoder(out).Encode(st)
		}
		fmt.Fprintf(out, "calls %d\nrefs %d\nitems %d\nitem bytes %d\nrequest bytes %d\n",
			st.Calls, st.Refs, st.Items, st.ItemBytes, st.RequestBytes)
		if st.ItemBytes > 0 {
			fmt.Fprintf(out, "request/item ratio %.1f\n", float64(st.RequestBytes)/float64(st.ItemBytes))
		}
		return nil
	}
	return fmt.Errorf("trajectory: unknown subcommand %q\n%s", sub, trajectoryUsage)
}

func listTrajectory(ctx context.Context, svc *service.Service, session string, jsonOut bool, out io.Writer) error {
	calls, err := svc.TrajectoryCalls(ctx, session)
	if err != nil {
		return err
	}
	if len(calls) == 0 {
		return fmt.Errorf("trajectory: no calls recorded for session %s", session)
	}
	if jsonOut {
		return json.NewEncoder(out).Encode(calls)
	}
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	fmt.Fprintln(w, "N\tTIME\tMODEL\tPURPOSE\tREQUEST BYTES\tID")
	for i, c := range calls {
		fmt.Fprintf(w, "%d\t%s\t%s\t%s\t%d\t%s\n", i+1, c.Time.Format("2006-01-02 15:04:05.000"), c.Model, c.Purpose, c.RequestBytes, c.ID)
	}
	return w.Flush()
}

// nthCall returns call n (1-based, as listed) of a session, with its lists.
func nthCall(ctx context.Context, svc *service.Service, session, n string) (trajectory.Call, int, error) {
	i, err := strconv.Atoi(n)
	if err != nil {
		return trajectory.Call{}, 0, fmt.Errorf("trajectory: call number %q: %w", n, err)
	}
	calls, err := svc.TrajectoryCalls(ctx, session)
	if err != nil {
		return trajectory.Call{}, 0, err
	}
	if i < 1 || i > len(calls) {
		return trajectory.Call{}, 0, fmt.Errorf("trajectory: session %s has %d calls, not %d", session, len(calls), i)
	}
	c, err := svc.TrajectoryCall(ctx, calls[i-1].ID)
	return c, len(calls), err
}

func callItems(ctx context.Context, svc *service.Service, refs ...[]trajectory.Ref) (map[string][]byte, error) {
	var hashes []string
	for _, rs := range refs {
		for _, r := range rs {
			hashes = append(hashes, r.Hash)
		}
	}
	return svc.TrajectoryItems(ctx, hashes)
}

func showTrajectory(ctx context.Context, svc *service.Service, session, n string, body, jsonOut bool, out io.Writer) error {
	c, total, err := nthCall(ctx, svc, session, n)
	if err != nil {
		return err
	}
	items, err := callItems(ctx, svc, c.Input, c.Output)
	if err != nil {
		return err
	}
	if body {
		b, err := trajectory.Rebuild(c.Input, items)
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(out, "%s\n", b)
		return err
	}
	if jsonOut {
		return json.NewEncoder(out).Encode(c)
	}
	fmt.Fprintf(out, "call %s of %d  %s  %s  %s  %s\n", n, total, c.ID, c.Time.Format("2006-01-02 15:04:05.000"), c.Model, c.Purpose)
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	for _, side := range []struct {
		name string
		refs []trajectory.Ref
	}{{"input", c.Input}, {"output", c.Output}} {
		fmt.Fprintf(w, "%s (%d)\n", side.name, len(side.refs))
		for i, r := range side.refs {
			writeRef(w, strconv.Itoa(i), r, items[r.Hash])
		}
	}
	return w.Flush()
}

func writeRef(w io.Writer, mark string, r trajectory.Ref, body []byte) {
	cache := ""
	if r.Cache != nil {
		cache = "cached"
	}
	fmt.Fprintf(w, "  %s\t%s\t%s\t%s\t%.12s\t%d\t%s\t%s\n", mark, r.Kind, r.Role, r.Path, r.Hash, len(body), cache, preview(body))
}

func preview(body []byte) string {
	s := strings.Join(strings.Fields(trajectory.Text(body)), " ")
	if r := []rune(s); len(r) > 60 {
		s = string(r[:60]) + "..."
	}
	return s
}

func diffTrajectory(ctx context.Context, svc *service.Service, session, a, b string, jsonOut bool, out io.Writer) error {
	ca, _, err := nthCall(ctx, svc, session, a)
	if err != nil {
		return err
	}
	cb, _, err := nthCall(ctx, svc, session, b)
	if err != nil {
		return err
	}
	removed, added := trajectory.Diff(ca.Input, cb.Input)
	if jsonOut {
		return json.NewEncoder(out).Encode(struct {
			Removed []trajectory.Ref `json:"removed"`
			Added   []trajectory.Ref `json:"added"`
		}{removed, added})
	}
	items, err := callItems(ctx, svc, removed, added)
	if err != nil {
		return err
	}
	fmt.Fprintf(out, "call %s: %d input items; call %s: %d input items; %d removed, %d added\n",
		a, len(ca.Input), b, len(cb.Input), len(removed), len(added))
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	for _, r := range removed {
		writeRef(w, "-", r, items[r.Hash])
	}
	for _, r := range added {
		writeRef(w, "+", r, items[r.Hash])
	}
	return w.Flush()
}

func searchTrajectory(ctx context.Context, svc *service.Service, query string, limit int, jsonOut bool, out io.Writer) error {
	items, err := svc.SearchTrajectoryItems(ctx, query, limit)
	if err != nil {
		return err
	}
	if jsonOut {
		enc := json.NewEncoder(out)
		for _, it := range items {
			if err := enc.Encode(struct {
				Hash string          `json:"hash"`
				Kind trajectory.Kind `json:"kind"`
				Body json.RawMessage `json:"body"`
			}{it.Hash, it.Kind, it.Body}); err != nil {
				return err
			}
		}
		return nil
	}
	w := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
	for _, it := range items {
		fmt.Fprintf(w, "%.12s\t%s\t%d\t%s\n", it.Hash, it.Kind, len(it.Body), preview(it.Body))
	}
	return w.Flush()
}
