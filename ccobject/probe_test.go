package ccobject

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
)

// probeFault changes one part of a working store's behavior.
type probeFault struct {
	Store
	fault   string
	puts    int
	deletes int
	key     string
}

func (f *probeFault) Put(ctx context.Context, key string, body []byte, c Cond) (string, error) {
	f.puts++
	f.key = key
	switch f.fault {
	case "reject create":
		return "", ErrPrecondition
	case "ignore If-None-Match":
		c.IfNoneMatch = false
	case "ignore If-Match":
		c.IfMatch = ""
	case "replace on refusal":
		if f.puts == 2 {
			if _, err := f.Store.Put(ctx, key, body, Cond{}); err != nil {
				return "", err
			}
			return "", ErrPrecondition
		}
	case "reject replacement":
		if f.puts == 4 {
			return "", ErrPrecondition
		}
	case "wrong replacement ETag":
		if f.puts == 4 {
			_, err := f.Store.Put(ctx, key, body, c)
			return "different", err
		}
	}
	return f.Store.Put(ctx, key, body, c)
}

func (f *probeFault) Delete(ctx context.Context, key string, c Cond) error {
	f.deletes++
	if c.IfMatch != "" {
		switch f.fault {
		case "ignore delete If-Match", "ignore stale and keep current":
			if f.fault == "ignore stale and keep current" && f.deletes == 2 {
				return nil
			}
			c.IfMatch = ""
		case "deny delete":
			return fs.ErrPermission
		case "no-op delete":
			return nil
		}
	}
	return f.Store.Delete(ctx, key, c)
}

func TestProbe(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	store, err := Open(ctx, (&url.URL{Scheme: "file", Path: dir}).String())
	if err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		fault   string
		step    int
		warning bool
	}{
		{"healthy", 0, false},
		{"reject create", 1, false},
		{"ignore If-None-Match", 2, false},
		{"replace on refusal", 2, false},
		{"ignore If-Match", 3, false},
		{"reject replacement", 4, false},
		{"wrong replacement ETag", 4, false},
		{"ignore delete If-Match", 5, true},
		{"deny delete", 5, false},
		{"no-op delete", 6, false},
		{"ignore stale and keep current", 6, false},
	} {
		t.Run(tt.fault, func(t *testing.T) {
			f := &probeFault{Store: store, fault: tt.fault}
			err := Probe(ctx, f, "owners/example/")
			if tt.step == 0 {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || !strings.Contains(err.Error(), fmt.Sprintf("step %d:", tt.step)) {
				t.Fatalf("Probe = %v, want step %d", err, tt.step)
			}
			if tt.fault == "ignore stale and keep current" && !strings.Contains(err.Error(), "step 5:") {
				t.Errorf("Probe = %v, want both failed steps", err)
			}
			if errors.Is(err, ErrConditionalDelete) != tt.warning {
				t.Fatalf("Probe = %v, want conditional delete warning %t", err, tt.warning)
			}
			if !strings.HasPrefix(f.key, "owners/example/.probe-") {
				t.Fatalf("probe key = %q", f.key)
			}
			if tt.step == 1 && f.deletes != 0 {
				t.Fatal("probe deleted a key after its initial create failed")
			}
			if tt.warning && f.deletes != 2 {
				t.Fatal("probe did not try a matching delete after a stale delete")
			}
			if _, _, err := store.Get(ctx, f.key); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("Get after probe = %v, want not found", err)
			}
		})
	}
}

func TestProbePrefixes(t *testing.T) {
	ctx := t.Context()
	store, err := Open(ctx, (&url.URL{Scheme: "file", Path: t.TempDir()}).String())
	if err != nil {
		t.Fatal(err)
	}
	for _, prefix := range []string{".", "..", "../other", "owners/../other", "/", "/owners/example"} {
		f := &probeFault{Store: store}
		if err := Probe(ctx, f, prefix); err == nil || f.puts != 0 {
			t.Errorf("Probe(%q) = %v, puts = %d", prefix, err, f.puts)
		}
	}
	// Multiple probes sharing an owner must never modify each other's key.
	type result struct {
		key string
		err error
	}
	results := make(chan result, 8)
	for i := 0; i < cap(results); i++ {
		go func() {
			f := &probeFault{Store: store}
			err := Probe(ctx, f, "owners/example")
			results <- result{f.key, err}
		}()
	}
	var keys []string
	for i := 0; i < cap(results); i++ {
		r := <-results
		if r.err != nil || slices.Contains(keys, r.key) {
			t.Errorf("probe key %q, err = %v", r.key, r.err)
		}
		keys = append(keys, r.key)
	}
}

func ExampleProbe() {
	dir, err := os.MkdirTemp("", "store")
	if err != nil {
		panic(err)
	}
	defer os.RemoveAll(dir)

	ctx := context.Background()
	s, err := Open(ctx, (&url.URL{Scheme: "file", Path: dir}).String())
	if err != nil {
		panic(err)
	}
	fmt.Println(Probe(ctx, s, "owners/example"))
	// Output: <nil>
}
