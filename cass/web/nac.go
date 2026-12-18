package web

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"time"

	"github.com/tmc/cc"
)

// NAC rewrites snapshots, including earlier messages and usage. Follow emits
// a replace event containing the full entry array when the snapshot changes.
func (s *Server) tailNACSession(ctx context.Context, w http.ResponseWriter, flusher http.Flusher, path string, entries []cc.Entry) {
	previous, err := json.Marshal(entries)
	if err != nil {
		return
	}
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	keepalive := time.NewTicker(15 * time.Second)
	defer keepalive.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-keepalive.C:
			fmt.Fprint(w, ": keepalive\n\n")
			flusher.Flush()
		case <-ticker.C:
			entries, err := cc.ReadFileWithSubagents(ctx, path)
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				fmt.Fprintf(w, "event: error\ndata: %q\n\n", err.Error())
				flusher.Flush()
				return
			}
			data, err := json.Marshal(entries)
			if err != nil {
				return
			}
			if bytes.Equal(previous, data) {
				continue
			}
			fmt.Fprintf(w, "event: replace\ndata: %s\n\n", data)
			flusher.Flush()
			previous = data
		}
	}
}
