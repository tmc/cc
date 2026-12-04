package otelread

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/tmc/cc/internal/ccmodel"
)

// IsSessionPath recognizes OTLP/JSON traces by filename, including the
// spans.ndjson file written by ccexport.
func IsSessionPath(path string) bool {
	name := filepath.Base(path)
	return name == "spans.ndjson" || strings.HasSuffix(name, ".spans.ndjson") ||
		strings.HasSuffix(name, ".otlp.json") || strings.HasSuffix(name, ".otlp.jsonl") ||
		strings.HasSuffix(name, ".otlp.ndjson")
}

// ReadFile reads all conversations from a trace file. Linked exports keep
// their entries in items.ndjson beside spans.ndjson.
func ReadFile(ctx context.Context, path string) ([]ccmodel.Entry, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var d Decoder
	if _, err := d.Add(contextReader{ctx, f}); err != nil {
		return nil, err
	}
	if d.NeedsItems() {
		name := "items.ndjson"
		if base := filepath.Base(path); strings.HasSuffix(base, ".spans.ndjson") {
			name = strings.TrimSuffix(base, ".spans.ndjson") + ".items.ndjson"
		}
		items, err := os.Open(filepath.Join(filepath.Dir(path), name))
		if err != nil {
			return nil, err
		}
		defer items.Close()
		if err := d.SetItems(contextReader{ctx, items}); err != nil {
			return nil, err
		}
	}
	entries, err := d.Entries()
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return entries, nil
}

// Check cancellation while reading large batches and item dictionaries.
type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (r contextReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.r.Read(p)
}
