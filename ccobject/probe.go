package ccobject

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"time"
)

// ErrConditionalDelete is the warning Probe returns when a store honors
// conditional puts but deletes an object despite a stale If-Match.
// Such a store cannot safely delete objects based on a previous read.
var ErrConditionalDelete = errors.New("store ignores If-Match on delete")

// Probe tests conditional writes and deletes on a fresh key under prefix.
// An empty prefix tests the store root. Probe names the first failing step.
// If only the stale delete fails, Probe returns an [ErrConditionalDelete]
// warning after verifying that a delete with the current ETag succeeds.
func Probe(ctx context.Context, s Store, prefix string) error {
	key := ".probe-" + rand.Text()
	if prefix != "" {
		prefix = strings.TrimSuffix(prefix, "/")
		if !fs.ValidPath(prefix) || prefix == "." {
			return fmt.Errorf("invalid probe prefix %q", prefix)
		}
		key = prefix + "/" + key
	}
	absent := Cond{IfNoneMatch: true}
	first, err := s.Put(ctx, key, []byte("1"), absent)
	if err != nil {
		return fmt.Errorf("probe step 1: create with If-None-Match: %w", err)
	}
	// We own this fresh key. Clean it up even if a later step is canceled.
	removed := false
	defer func() {
		if !removed {
			cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			defer cancel()
			s.Delete(cleanup, key, Cond{})
		}
	}()
	if err := probeVersion(ctx, s, key, "1", first); err != nil {
		return fmt.Errorf("probe step 1: %w", err)
	}

	// A refused write must leave both the value and its ETag intact.
	wrong := "1234567890123456789"
	if wrong == first {
		wrong = "1234567890123456788"
	}
	for i, attempt := range []struct {
		name string
		cond Cond
	}{
		{"If-None-Match", absent},
		{"If-Match", Cond{IfMatch: wrong}},
	} {
		step := i + 2
		_, err := s.Put(ctx, key, []byte("2"), attempt.cond)
		if err == nil {
			return fmt.Errorf("probe step %d: ignored %s on put", step, attempt.name)
		}
		if !errors.Is(err, ErrPrecondition) {
			return fmt.Errorf("probe step %d: put with %s: %w", step, attempt.name, err)
		}
		if err := probeVersion(ctx, s, key, "1", first); err != nil {
			return fmt.Errorf("probe step %d: %w", step, err)
		}
	}

	current, err := s.Put(ctx, key, []byte("4"), Cond{IfMatch: first})
	if err != nil {
		return fmt.Errorf("probe step 4: replace with If-Match: %w", err)
	}
	if current == first {
		return errors.New("probe step 4: replacement did not change ETag")
	}
	if err := probeVersion(ctx, s, key, "4", current); err != nil {
		return fmt.Errorf("probe step 4: %w", err)
	}

	// Use the first version's ETag, now known to be stale.
	err = s.Delete(ctx, key, Cond{IfMatch: first})
	if err != nil && !errors.Is(err, ErrPrecondition) {
		return fmt.Errorf("probe step 5: delete with stale If-Match: %w", err)
	}
	err = probeVersion(ctx, s, key, "4", current)
	lost := errors.Is(err, fs.ErrNotExist)
	if err != nil && !lost {
		return fmt.Errorf("probe step 5: %w", err)
	}

	if err := probeDelete(ctx, s, key, current, lost); err != nil {
		if lost {
			// Report both failures. Only an isolated step 5 failure is a warning.
			return fmt.Errorf("probe step 5: %v; step 6: %w", ErrConditionalDelete, err)
		}
		return fmt.Errorf("probe step 6: %w", err)
	}
	removed = true
	if lost {
		return fmt.Errorf("probe step 5: %w", ErrConditionalDelete)
	}
	return nil
}

func probeDelete(ctx context.Context, s Store, key, current string, lost bool) error {
	if lost {
		// Restore the lost object so step 6 tests an actual delete in this case too.
		var err error
		current, err = s.Put(ctx, key, []byte("4"), Cond{IfNoneMatch: true})
		if err != nil {
			return fmt.Errorf("recreate after stale delete: %w", err)
		}
		if err := probeVersion(ctx, s, key, "4", current); err != nil {
			return fmt.Errorf("verify recreated object: %w", err)
		}
	}
	if err := s.Delete(ctx, key, Cond{IfMatch: current}); err != nil {
		return fmt.Errorf("delete with current If-Match: %w", err)
	}
	_, _, err := s.Get(ctx, key)
	if err == nil {
		return errors.New("delete left the object in place")
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("check for deleted object: %w", err)
	}
	return nil
}

func probeVersion(ctx context.Context, s Store, key, body, etag string) error {
	got, tag, err := s.Get(ctx, key)
	if err != nil {
		return err
	}
	if etag == "" || tag != etag {
		return errors.New("missing or inconsistent ETag")
	}
	if string(got) != body {
		return errors.New("unexpected object contents")
	}
	return nil
}
