package transcript

import (
	"strings"
	"unicode/utf8"

	"github.com/tmc/cc/internal/ccmodel"
	"github.com/tmc/cc/internal/toolresult"
)

// A Turn is one human prompt and the agent's work in reply: the structured
// form of what [Render] prints, for front ends that draw their own views.
type Turn struct {
	User       string `json:"user,omitempty"`        // the prompt; "" for work before the first prompt
	Command    string `json:"command,omitempty"`     // a slash command, in place of a prompt
	Steps      []Step `json:"steps"`                 // the agent's work, in order
	DurationMs int64  `json:"duration_ms,omitempty"` // "Worked for" time, when recorded
}

// A Step is one item of agent work. Kind is "text", "thinking", "tool",
// "explore" (a group of read-only shell calls), "questions", "notice" (a
// compaction or harness message), "image" or "error" (an API error reply).
type Step struct {
	Kind      string   `json:"kind"`
	Text      string   `json:"text,omitempty"`
	Tool      string   `json:"tool,omitempty"`    // tool name, for "tool"
	Title     string   `json:"title,omitempty"`   // the call line Render shows, e.g. "Read(go.mod)"
	Command   string   `json:"command,omitempty"` // the shell command, for shell tools
	Output    string   `json:"output,omitempty"`  // result text or structured summary
	More      int      `json:"more,omitempty"`    // result lines cut from Output
	Failed    bool     `json:"failed,omitempty"`  // the tool reported an error
	Pending   bool     `json:"pending,omitempty"` // no result recorded yet
	Model     string   `json:"model,omitempty"`   // response model
	Agent     string   `json:"agent,omitempty"`   // subagent ID for sidechain work
	Items     []string `json:"items,omitempty"`   // explored items or question lines
	ToolUseID string   `json:"tool_use_id,omitempty"`
}

// TurnsOptions controls [Turns].
type TurnsOptions struct {
	Style       Style // harness conventions; zero value falls back to ClaudeStyle
	OutputLines int   // result lines kept per tool call; 0 keeps all
}

// Turns groups entries into turns, making the same choices as [Render]:
// meta entries and harness preambles are dropped, slash commands show as
// the bare command, compactions become notices, and code-mode script errors
// fold under the REPL call that ran the script.
func Turns(entries []ccmodel.Entry, opts TurnsOptions) []Turn {
	st := opts.Style
	if st.User == "" {
		st = ClaudeStyle
	}
	entries = FoldScriptErrors(PlaceRequestPrompts(entries))

	var turns []Turn
	cur := func() *Turn {
		if len(turns) == 0 {
			turns = append(turns, Turn{Steps: []Step{}})
		}
		return &turns[len(turns)-1]
	}
	add := func(s Step) { t := cur(); t.Steps = append(t.Steps, s) }
	pending := make(toolresult.Pending[[2]int]) // tool_use ID → turn, step index
	explore := -1                               // step index of the open Explored group in the current turn
	closeExplore := func() { explore = -1 }
	prompts := make(map[string]bool) // prompt texts already turned into turns

	for _, e := range entries {
		if e.Type == "system" {
			if notice := systemNotice(e); notice != "" {
				closeExplore()
				add(Step{Kind: "notice", Agent: e.AgentID, Text: notice})
				continue
			}
			switch e.Subtype {
			case "compact_boundary":
				closeExplore()
				msg := e.Content
				if msg == "" {
					msg = "Conversation compacted"
				}
				add(Step{Kind: "notice", Text: msg})
			case "turn_duration":
				if e.DurationMs >= 1000 {
					cur().DurationMs = int64(e.DurationMs)
				}
			}
			continue
		}
		if e.IsMeta || e.Message == nil {
			continue
		}
		blob := e.Type == "api-request-blob"
		switch e.Message.Role {
		case "user":
			// A user entry can carry tool results and text together (a
			// message typed mid-turn, or harness reminders): attach the
			// results, then treat only the text blocks as a prompt.
			{
				for _, tr := range e.Message.ToolResults() {
					at, ok := pending.Take(e, tr.ToolUseID)
					if !ok {
						continue
					}
					s := &turns[at[0]].Steps[at[1]]
					s.Pending = false
					s.Failed = tr.IsError
					s.Output, s.More = resultBody(tr, e.ToolUseResult, st, opts.OutputLines)
				}
			}
			if e.Message.IsToolResultOnly() {
				continue
			}
			closeExplore()
			txt := userText(PromptText(e.Message))
			if e.IsSidechain && e.AgentID != "" {
				if txt != "" {
					add(Step{Kind: "text", Agent: e.AgentID, Text: "Prompt: " + txt})
				}
				continue
			}
			if txt == "" && hasImage(e.Message.ContentBlocks()) {
				turns = append(turns, Turn{User: "[image]", Steps: []Step{}})
				continue
			}
			if txt == "" || txt == "Tool loaded." || ccmodel.IsHarnessPreamble(txt) {
				continue
			}
			// A compaction summary is recorded twice (entry and blob), and the
			// blob copy lacks the flag.
			if e.IsCompactSummary || strings.HasPrefix(txt, compactPreamble) {
				if !prompts[txt] {
					prompts[txt] = true
					add(Step{Kind: "notice", Text: "Conversation compacted"})
				}
				continue
			}
			if name := tagText(txt, "command-name"); name != "" {
				if args := tagText(txt, "command-args"); args != "" {
					name += " " + args
				}
				turns = append(turns, Turn{Command: name, Steps: []Step{}})
				continue
			}
			if strings.Contains(txt, "<local-command-stdout>") {
				if out := tagText(txt, "local-command-stdout"); out != "" {
					add(Step{Kind: "notice", Text: out})
				}
				continue
			}
			// A prompt can reach the file twice, as a user entry and as a
			// blob, and a retried request repeats its blob.
			if blob && prompts[txt] {
				continue
			}
			prompts[txt] = true
			turns = append(turns, Turn{User: txt, Steps: []Step{}})
		case "assistant":
			agent := ""
			if e.IsSidechain {
				agent = e.AgentID
			}
			model := responseModel(e)
			if explore >= 0 {
				last := cur().Steps[explore]
				if last.Agent != agent || last.Model != model {
					closeExplore()
				}
			}
			for _, blk := range assistantBlocks(e.Message) {
				switch blk.Type {
				case "text":
					if blk.Text == "" {
						continue
					}
					closeExplore()
					kind := "text"
					if e.IsAPIErrorMessage {
						kind = "error"
					}
					add(Step{Kind: kind, Text: blk.Text, Agent: agent, Model: model})
				case "thinking":
					txt := blk.Thinking
					if txt == "" {
						txt = blk.Text
					}
					if txt == "" || st.Thinking == "" {
						continue
					}
					closeExplore()
					add(Step{Kind: "thinking", Text: txt, Agent: agent, Model: model})
				case "tool_use":
					if IsScriptError(blk.ID) {
						closeExplore()
						add(Step{Kind: "error", Text: "REPL script error", Agent: agent, Model: model})
						continue
					}
					if blk.Name == "AskUserQuestion" || blk.Name == "ask_question" {
						closeExplore()
						var items []string
						for _, q := range parseQuestions(blk.Input) {
							items = append(items, q.question)
						}
						add(Step{Kind: "questions", Items: items, Agent: agent, Model: model, ToolUseID: blk.ID})
						pending.Add(e, blk.ID, [2]int{len(turns) - 1, len(cur().Steps) - 1})
						continue
					}
					cmd := blk.BashCommand()
					if cmd == "" {
						cmd = codexCommand(blk.Input)
					}
					if st.Explore && cmd != "" {
						if items, ok := exploreItems(cmd); ok {
							if explore < 0 {
								add(Step{Kind: "explore", Agent: agent, Model: model})
								explore = len(cur().Steps) - 1
							}
							t := cur()
							t.Steps[explore].Items = append(t.Steps[explore].Items, items...)
							continue
						}
					}
					closeExplore()
					line, name := callLine(blk, cmd, st)
					add(Step{Kind: "tool", Tool: name, Title: line, Command: cmd, Pending: true,
						Agent: agent, Model: model, ToolUseID: blk.ID})
					pending.Add(e, blk.ID, [2]int{len(turns) - 1, len(cur().Steps) - 1})
				case "image":
					closeExplore()
					add(Step{Kind: "image", Agent: agent, Model: model})
				}
			}
		}
	}
	return turns
}

// resultBody is the text a tool result displays, keeping at most max
// content-bearing lines (0 keeps all) and counting the rest.
func resultBody(tr ccmodel.ContentBlock, tur *ccmodel.ToolUseResult, st Style, max int) (string, int) {
	txt := resultSummary(tur)
	if txt == "" {
		txt = strings.TrimRight(resultText(tr), "\n")
		if st.StripExec {
			txt = stripExecPreamble(txt)
		}
	}
	if strings.TrimSpace(txt) == "" {
		return st.Empty, 0
	}
	lines := strings.Split(txt, "\n")
	more := 0
	if max > 0 && len(lines) > max {
		lines, more = lines[:max], len(lines)-max
	}
	// Clip long lines: image results and minified payloads arrive as one
	// enormous line that no transcript view can show.
	for i, l := range lines {
		lines[i] = clipRunes(l, maxResultLineRunes)
	}
	return strings.Join(lines, "\n"), more
}

// compactPreamble opens the summary Claude Code writes when it compacts a
// conversation.
const compactPreamble = "This session is being continued from a previous conversation"

// maxResultLineRunes bounds each result line [Turns] returns.
const maxResultLineRunes = 400

// clipRunes shortens s to at most n runes, ending in "…" when cut.
// Unlike clip it never splits a multi-byte character.
func clipRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n-1]) + "…"
}

// PromptText is the text a user entry contributes as a prompt: the message
// itself when it is a string, else its text blocks, with harness
// <system-reminder> blocks removed.
func PromptText(m *ccmodel.Message) string {
	txt := m.TextContent()
	if blocks := m.ContentBlocks(); blocks != nil {
		var parts []string
		for _, b := range blocks {
			if b.Type == "text" {
				parts = append(parts, b.Text)
			}
		}
		txt = strings.Join(parts, "\n\n")
	}
	txt = strings.TrimSpace(stripTag(txt, "system-reminder"))
	// Claude Code wraps a message typed mid-turn in a fixed preamble and
	// trailer; the prompt is what the person typed.
	txt = strings.TrimPrefix(txt, "The user sent a new message while you were working:\n")
	if i := strings.Index(txt, "\n\nThis is how Claude Code surfaces messages the user sends mid-turn"); i >= 0 {
		txt = txt[:i]
	}
	return strings.TrimSpace(txt)
}

// stripTag removes every <tag>...</tag> span from s.
func stripTag(s, tag string) string {
	open, close := "<"+tag+">", "</"+tag+">"
	var b strings.Builder
	for {
		before, rest, ok := strings.Cut(s, open)
		b.WriteString(before)
		if !ok {
			return b.String()
		}
		_, after, ok := strings.Cut(rest, close)
		if !ok {
			return b.String()
		}
		s = after
	}
}

// PlaceRequestPrompts returns entries with request blobs moved into
// conversation order. Recent Claude Code versions record a person's prompt
// only as an api-request-blob, written wherever the harness flushed it;
// the api-request entry that sent it lists its hash in Tail at the right
// point in the session. Blobs holding prompts the session lacks take the
// place of that api-request entry; all other blobs repeat entries the
// session already has and are dropped.
func PlaceRequestPrompts(entries []ccmodel.Entry) []ccmodel.Entry {
	have := make(map[string]bool) // prompts the session records as entries
	for _, e := range entries {
		if e.Type == "user" && e.Message != nil && !e.Message.IsToolResultOnly() {
			have[PromptText(e.Message)] = true
		}
	}
	hasBlobs := false
	blobs := make(map[string]ccmodel.Entry)
	for _, e := range entries {
		if e.Type != "api-request-blob" {
			continue
		}
		hasBlobs = true
		if e.Hash != "" && e.Message != nil &&
			e.Message.Role == "user" && !e.Message.IsToolResultOnly() {
			blobs[e.Hash] = e
		}
	}
	if !hasBlobs {
		return entries
	}
	out := make([]ccmodel.Entry, 0, len(entries))
	for _, e := range entries {
		switch e.Type {
		case "api-request-blob":
			continue
		case "api-request":
			for _, h := range e.Tail {
				if b, ok := blobs[h]; ok && !have[PromptText(b.Message)] {
					delete(blobs, h) // a retried request lists the blob again
					b.Timestamp = e.Timestamp
					out = append(out, b)
				}
			}
			continue
		}
		out = append(out, e)
	}
	return out
}
