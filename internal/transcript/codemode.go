package transcript

import (
	"encoding/json"
	"regexp"
	"strconv"
	"strings"

	"github.com/tmc/cc/internal/ccmodel"
)

// IsScriptError reports whether a tool-use ID names the virtual record
// Claude Code writes when a code-mode REPL script throws, rather than a
// tool call.
func IsScriptError(id string) bool {
	return strings.HasPrefix(id, "repl-error-")
}

var (
	dispatchRe = regexp.MustCompile(`^\(dispatched #(\d+)\)$`)
	eventRe    = regexp.MustCompile(`(?s)<event\b([^>]*)>(.*?)</event>`)
	evalAttrRe = regexp.MustCompile(`\beval="(\d+)"`)
	errorRe    = regexp.MustCompile(`(?s)<error>(.*?)</error>`)
)

// FoldScriptErrors returns entries with each code-mode script error moved
// under the REPL call that ran the script: the error is appended to that
// call's result, which is marked as an error, and the virtual error records
// are dropped. Errors it cannot attribute stay where they are. The entries
// passed in are not modified.
//
// When a script throws, Claude Code writes a virtual tool_use/tool_result
// pair with a "repl-error-" ID and an empty input at the time the script
// ends. Scripts run asynchronously, so the pair often lands after later
// REPL calls. Its parentUuid chain leads, through the script's other
// virtual entries, to the entry that delivered the script's result event,
//
//	<event kind="repl-eval" eval="N">…<error>…</error></event>
//
// and N is the number in the REPL call's "(dispatched #N)" result.
func FoldScriptErrors(entries []ccmodel.Entry) []ccmodel.Entry {
	type dispatchKey struct {
		session string
		eval    int
	}
	type dispatchCandidate struct {
		key       dispatchKey
		toolUseID string
	}
	byUUID := make(map[string]int)
	isREPL := make(map[string]bool)              // REPL tool-use IDs
	dispatched := make(map[dispatchKey]string)   // (session, eval) → REPL tool-use ID
	var candidates []dispatchCandidate
	errs := make(map[string][]string)            // REPL tool-use ID → error texts
	folded := make(map[string]bool)              // script-error IDs attributed in errs
	// Readers order entries by time, which can put an error record
	// before the entry it descends from, so index everything first.
	for i, e := range entries {
		if e.UUID != "" {
			byUUID[e.UUID] = i
		}
		if e.Message == nil {
			continue
		}
		for _, blk := range e.Message.ContentBlocks() {
			switch {
			case blk.Type == "tool_use" && blk.Name == "REPL" && !e.IsVirtual:
				isREPL[blk.ID] = true
			case blk.Type == "tool_result":
				if m := dispatchRe.FindStringSubmatch(strings.TrimSpace(blk.Content)); m != nil {
					n, _ := strconv.Atoi(m[1])
					candidates = append(candidates, dispatchCandidate{
						key:       dispatchKey{session: e.SessionID, eval: n},
						toolUseID: blk.ToolUseID,
					})
				}
			}
		}
	}
	for _, c := range candidates {
		if isREPL[c.toolUseID] {
			dispatched[c.key] = c.toolUseID
		}
	}
	for _, e := range entries {
		if !e.IsVirtual || e.Message == nil {
			continue
		}
		for _, tr := range e.Message.ToolResults() {
			if !IsScriptError(tr.ToolUseID) {
				continue
			}
			n, ok := scriptEval(entries, byUUID, e, tr.Content)
			if call := dispatched[dispatchKey{session: e.SessionID, eval: n}]; ok && call != "" {
				errs[call] = append(errs[call], strings.TrimSpace(tr.Content))
				folded[tr.ToolUseID] = true
			}
		}
	}
	if len(folded) == 0 {
		return entries
	}
	out := make([]ccmodel.Entry, 0, len(entries))
	for _, e := range entries {
		if e.Message == nil {
			out = append(out, e)
			continue
		}
		if e.IsVirtual && onlyFolded(e.Message, folded) {
			continue
		}
		if msg, ok := appendScriptErrors(e.Message, errs); ok {
			e.Message = msg
		}
		out = append(out, e)
	}
	return out
}

// scriptEval returns the eval number of the script whose error record is e,
// read from the repl-eval error events in e's first non-virtual ancestor.
// When that entry carries several, the one whose error begins with the
// first line of text is chosen.
func scriptEval(entries []ccmodel.Entry, byUUID map[string]int, e ccmodel.Entry, text string) (int, bool) {
	seenUUID := make(map[string]bool)
	for e.IsVirtual {
		if e.UUID != "" {
			if seenUUID[e.UUID] {
				return 0, false
			}
			seenUUID[e.UUID] = true
		}
		if e.ParentUUID == "" || seenUUID[e.ParentUUID] {
			return 0, false
		}
		i, ok := byUUID[e.ParentUUID]
		if !ok {
			return 0, false
		}
		e = entries[i]
	}
	if e.Message == nil {
		return 0, false
	}
	body := e.Message.TextContent()
	for _, tr := range e.Message.ToolResults() {
		body += tr.Content
	}
	type event struct {
		eval int
		err  string
	}
	var evs []event
	seen := make(map[int]bool) // body can hold a result's text twice
	for _, m := range eventRe.FindAllStringSubmatch(body, -1) {
		attrs, inner := m[1], m[2]
		em := errorRe.FindStringSubmatch(inner)
		am := evalAttrRe.FindStringSubmatch(attrs)
		if !strings.Contains(attrs, `kind="repl-eval"`) || em == nil || am == nil {
			continue
		}
		n, _ := strconv.Atoi(am[1])
		if !seen[n] {
			seen[n] = true
			evs = append(evs, event{n, strings.TrimSpace(em[1])})
		}
	}
	if len(evs) == 1 {
		return evs[0].eval, true
	}
	first, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	for _, ev := range evs {
		if first != "" && strings.HasPrefix(ev.err, first) {
			return ev.eval, true
		}
	}
	return 0, false
}

// onlyFolded reports whether msg holds tool blocks and all of them belong
// to folded script errors.
func onlyFolded(msg *ccmodel.Message, folded map[string]bool) bool {
	blocks := msg.ContentBlocks()
	for _, blk := range blocks {
		id := blk.ID
		if blk.Type == "tool_result" {
			id = blk.ToolUseID
		}
		if !folded[id] {
			return false
		}
	}
	return len(blocks) > 0
}

// appendScriptErrors returns a copy of msg in which the result of each
// REPL call in errs carries that call's script errors.
func appendScriptErrors(msg *ccmodel.Message, errs map[string][]string) (*ccmodel.Message, bool) {
	if msg.Role != "user" {
		return nil, false
	}
	var blocks []map[string]json.RawMessage
	if json.Unmarshal(msg.Content, &blocks) != nil {
		return nil, false
	}
	changed := false
	for _, b := range blocks {
		var id string
		if json.Unmarshal(b["tool_use_id"], &id) != nil || len(errs[id]) == 0 {
			continue
		}
		var content string
		if json.Unmarshal(b["content"], &content) == nil {
			for _, text := range errs[id] {
				content += "\nScript error: " + text
			}
			b["content"], _ = json.Marshal(content)
			b["is_error"] = json.RawMessage("true")
			changed = true
			continue
		}
		var parts []json.RawMessage
		if json.Unmarshal(b["content"], &parts) == nil {
			for _, text := range errs[id] {
				raw, _ := json.Marshal(map[string]string{
					"type": "text",
					"text": "\nScript error: " + text,
				})
				parts = append(parts, raw)
			}
			b["content"], _ = json.Marshal(parts)
			b["is_error"] = json.RawMessage("true")
			changed = true
		}
	}
	if !changed {
		return nil, false
	}
	data, err := json.Marshal(blocks)
	if err != nil {
		return nil, false
	}
	cp := *msg
	cp.Content = data
	return &cp, true
}
