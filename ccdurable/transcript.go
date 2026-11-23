package ccdurable

import (
	"encoding/json"
	"sort"
)

// A Transcript is a watcher's copy of a conversation: every entry it has
// seen, the gaps it has not filled, and the newest documents.
//
// Merge each View from a Watch; resume a dropped watch from Cursor; and
// fill a gap with Log.Entries(gap.After, n) and Fill. Entries never change
// once committed, so merging only adds.
type Transcript struct {
	entries []Entry // sorted by Seq
	gaps    []Gap   // sorted, disjoint
	docs    map[string]json.RawMessage
}

// Merge adds a view's entries, gap, and documents.
func (t *Transcript) Merge(v View) {
	if v.Gap != nil && v.Gap.Before-v.Gap.After > 1 {
		t.gaps = append(t.gaps, *v.Gap)
	}
	t.add(v.Entries)
	for name, d := range v.Docs {
		if t.docs == nil {
			t.docs = make(map[string]json.RawMessage)
		}
		t.docs[name] = d
	}
}

// Fill adds entries fetched to fill a gap.
func (t *Transcript) Fill(es []Entry) { t.add(es) }

func (t *Transcript) add(es []Entry) {
	have := make(map[int64]bool, len(t.entries))
	for _, e := range t.entries {
		have[e.Seq] = true
	}
	for _, e := range es {
		if !have[e.Seq] {
			t.entries = append(t.entries, e)
			have[e.Seq] = true
		}
	}
	sort.Slice(t.entries, func(i, j int) bool { return t.entries[i].Seq < t.entries[j].Seq })

	// Recompute gaps against what is now present.
	var gaps []Gap
	for _, g := range t.gaps {
		lo := g.After
		for _, e := range t.entries {
			if e.Seq <= g.After || e.Seq >= g.Before {
				continue
			}
			if e.Seq-lo > 1 {
				gaps = append(gaps, Gap{After: lo, Before: e.Seq})
			}
			lo = e.Seq
		}
		if g.Before-lo > 1 {
			gaps = append(gaps, Gap{After: lo, Before: g.Before})
		}
	}
	t.gaps = gaps
}

// Entries returns the entries seen, oldest first.
func (t *Transcript) Entries() []Entry { return append([]Entry(nil), t.entries...) }

// Gaps returns the runs of entries not yet seen, oldest first.
func (t *Transcript) Gaps() []Gap { return append([]Gap(nil), t.gaps...) }

// Doc decodes the newest value of the named document into v.
func (t *Transcript) Doc(name string, v any) (bool, error) {
	d, ok := t.docs[name]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(d, v)
}

// Cursor returns the newest sequence number seen, the from argument for
// resuming a watch.
func (t *Transcript) Cursor() int64 {
	if len(t.entries) == 0 {
		return 0
	}
	return t.entries[len(t.entries)-1].Seq
}
