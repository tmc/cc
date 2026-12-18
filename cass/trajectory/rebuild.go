package trajectory

import (
	"fmt"
	"strconv"
	"strings"
)

// Rebuild reassembles a body from its references and the items they name,
// keyed by hash. For a call's input it returns the canonical form of the
// request body; for its output, a {"content": [...]} object, with any
// stream events it could not assemble under "events".
func Rebuild(refs []Ref, items map[string][]byte) ([]byte, error) {
	var top map[string]any
	var system, tools, content, events []any
	var systemWhole any
	hasSystemWhole := false
	var msgs []map[string]any
	var whole []any // whole messages, by index
	for _, r := range refs {
		body, ok := items[r.Hash]
		if !ok {
			return nil, fmt.Errorf("rebuild: missing item %s at %q", r.Hash, r.Path)
		}
		v, err := decode(body)
		if err != nil {
			return nil, fmt.Errorf("rebuild %q: %w", r.Path, err)
		}
		if r.Cache != nil {
			m, ok := v.(map[string]any)
			if !ok {
				return nil, fmt.Errorf("rebuild %q: cache_control on a non-object", r.Path)
			}
			cc, err := decode(r.Cache)
			if err != nil {
				return nil, fmt.Errorf("rebuild %q: %w", r.Path, err)
			}
			m["cache_control"] = cc
		}
		seg := strings.Split(r.Path, "/")
		bad := fmt.Errorf("rebuild: unexpected path %q", r.Path)
		switch {
		case r.Path == "":
			if r.Kind != Other {
				return nil, bad
			}
			m, ok := v.(map[string]any)
			if !ok {
				if len(refs) != 1 {
					return nil, bad
				}
				return encode(v)
			}
			if top != nil {
				return nil, bad
			}
			top = m
		case r.Path == "system":
			systemWhole, hasSystemWhole = v, true
		case seg[0] == "system" && len(seg) == 2:
			if !next(seg[1], len(system)) {
				return nil, bad
			}
			system = append(system, v)
		case seg[0] == "tools" && len(seg) == 2:
			if !next(seg[1], len(tools)) {
				return nil, bad
			}
			tools = append(tools, v)
		case seg[0] == "content" && len(seg) == 2:
			if !next(seg[1], len(content)) {
				return nil, bad
			}
			content = append(content, v)
		case seg[0] == "events" && len(seg) == 2:
			if !next(seg[1], len(events)) {
				return nil, bad
			}
			events = append(events, v)
		case seg[0] == "messages" && len(seg) >= 2:
			i, err := strconv.Atoi(seg[1])
			if err != nil || i < len(msgs)-1 || i > len(msgs) {
				return nil, bad
			}
			if i == len(msgs) {
				msgs = append(msgs, nil)
				whole = append(whole, nil)
			}
			switch len(seg) {
			case 2:
				if msgs[i] != nil || whole[i] != nil {
					return nil, bad
				}
				whole[i] = v
			case 3:
				if seg[2] != "content" || msgs[i] != nil || whole[i] != nil {
					return nil, bad
				}
				msgs[i] = map[string]any{"role": r.Role, "content": v}
			case 4:
				if seg[2] != "content" || whole[i] != nil {
					return nil, bad
				}
				if msgs[i] == nil {
					msgs[i] = map[string]any{"role": r.Role, "content": []any{}}
				}
				blocks, ok := msgs[i]["content"].([]any)
				if !ok || !next(seg[3], len(blocks)) {
					return nil, bad
				}
				msgs[i]["content"] = append(blocks, v)
			default:
				return nil, bad
			}
		default:
			return nil, bad
		}
	}
	if top == nil {
		top = map[string]any{}
	}
	if hasSystemWhole {
		top["system"] = systemWhole
	}
	if system != nil {
		top["system"] = system
	}
	if tools != nil {
		top["tools"] = tools
	}
	if content != nil {
		top["content"] = content
	}
	if events != nil {
		top["events"] = events
	}
	if msgs != nil {
		out := make([]any, len(msgs))
		for i := range msgs {
			if whole[i] != nil {
				out[i] = whole[i]
			} else {
				out[i] = msgs[i]
			}
		}
		top["messages"] = out
	}
	return encode(top)
}

// next reports whether s is the decimal integer n.
func next(s string, n int) bool {
	return s == strconv.Itoa(n)
}

// Diff compares two reference lists by item hash, counting repeats. It
// returns the references of a missing from b, in a's order, and those of b
// missing from a, in b's order. A cache_control marker that moved is not a
// difference.
func Diff(a, b []Ref) (removed, added []Ref) {
	count := make(map[string]int)
	for _, r := range b {
		count[r.Hash]++
	}
	for _, r := range a {
		if count[r.Hash] > 0 {
			count[r.Hash]--
			continue
		}
		removed = append(removed, r)
	}
	count = make(map[string]int)
	for _, r := range a {
		count[r.Hash]++
	}
	for _, r := range b {
		if count[r.Hash] > 0 {
			count[r.Hash]--
			continue
		}
		added = append(added, r)
	}
	return removed, added
}
