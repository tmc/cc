package otelread

import (
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math"
	"slices"

	"github.com/tmc/cc/internal/ccmodel"
)

// A history holds the previous request and response for one agent. Compare
// positions as well as hashes: "yes" twice in a conversation is two turns.
type history struct {
	messages [][sha256.Size]byte
	system   json.RawMessage
}

type genAIMessage struct {
	role   string
	parts  any
	finish string
	hash   [sha256.Size]byte
}

func messages(attrs map[string]any, key string) ([]genAIMessage, error) {
	v, ok := attrs[key]
	if !ok {
		return nil, nil
	}
	array, ok := v.([]any)
	if !ok {
		return nil, fmt.Errorf("%s: expected structured message array", key)
	}
	out := make([]genAIMessage, 0, len(array))
	for i, v := range array {
		m, ok := v.(map[string]any)
		if !ok || str(m["role"]) == "" {
			return nil, fmt.Errorf("%s[%d]: missing message role", key, i)
		}
		// A replayed assistant output appears as an input message without
		// its finish_reason. Compare the role, name and parts in both forms.
		b, err := json.Marshal([]any{m["role"], m["name"], m["parts"]})
		if err != nil {
			return nil, fmt.Errorf("%s[%d]: %w", key, i, err)
		}
		out = append(out, genAIMessage{str(m["role"]), m["parts"], str(m["finish_reason"]), sha256.Sum256(b)})
	}
	return out, nil
}

// repeated counts the common prefix for growing conversations. If the old
// prompt was trimmed to a context window, match its trailing messages to the
// new prefix. The prefix table keeps this linear even for repeated messages.
func repeated(old [][sha256.Size]byte, next []genAIMessage) int {
	i := 0
	for i < len(old) && i < len(next) && old[i] == next[i].hash {
		i++
	}
	if i == len(old) || i == len(next) {
		return i
	}
	prefix := make([]int, len(next))
	for i := 1; i < len(next); i++ {
		j := prefix[i-1]
		for j > 0 && next[j].hash != next[i].hash {
			j = prefix[j-1]
		}
		if next[j].hash == next[i].hash {
			j++
		}
		prefix[i] = j
	}
	n := 0
	for _, hash := range old[max(0, len(old)-len(next)):] {
		for n > 0 && next[n].hash != hash {
			n = prefix[n-1]
		}
		if next[n].hash == hash {
			n++
		}
	}
	return max(i, n)
}

func (h *history) chat(r *projectedSpan, inputTokens string) error {
	a := r.attrs
	if v, ok := a["gen_ai.system_instructions"]; ok {
		blocks, err := messageParts(v)
		if err != nil {
			return fmt.Errorf("system instructions: %w", err)
		}
		e := makeMessage("system", blocks)
		if !slices.Equal(h.system, e.Message.Content) {
			r.entries = append(r.entries, e)
			h.system = e.Message.Content
		}
	}
	if compacted, _ := a["gen_ai.conversation.compacted"].(bool); compacted {
		boundary := ccmodel.Entry{Type: "system", Subtype: "compact_boundary"}
		if n, ok := a["cc.compaction.pre_tokens"].(int64); ok && n >= 0 && n <= math.MaxInt {
			boundary.CompactMetadata = &ccmodel.CompactMetadata{PreTokens: int(n)}
		}
		r.entries = append(r.entries, boundary)
	}
	in, err := messages(a, "gen_ai.input.messages")
	if err != nil {
		return err
	}
	if in != nil {
		for _, m := range in[repeated(h.messages, in):] {
			blocks, err := messageParts(m.parts)
			if err != nil {
				return fmt.Errorf("input message: %w", err)
			}
			e := makeMessage(m.role, blocks)
			if e.Type == "user" {
				e.IsMeta, _ = a["cc.synthetic"].(bool)
				for _, part := range m.parts.([]any) { // checked by messageParts
					p := part.(map[string]any)
					if str(p["type"]) == "compaction" {
						e.IsCompactSummary = true
						break
					}
				}
			}
			r.entries = append(r.entries, e)
		}
		h.messages = h.messages[:0]
		for _, m := range in {
			h.messages = append(h.messages, m.hash)
		}
	}

	out, err := messages(a, "gen_ai.output.messages")
	if err != nil {
		return err
	}
	if inputTokens != "" {
		a["cc.usage.input_inclusive"] = inputTokens == "inclusive"
	}
	usage, err := spanUsage(a, r.resource)
	if err != nil {
		return err
	}
	reasons, _ := a["gen_ai.response.finish_reasons"].([]any)
	model := cmp.Or(str(a["gen_ai.response.model"]), str(a["gen_ai.request.model"]))
	responseID := str(a["gen_ai.response.id"])
	first := len(r.entries)
	assistant := func(blocks []json.RawMessage, finish string) {
		e := makeMessage("assistant", blocks)
		e.Message.Model = model
		e.Message.ID = responseID
		e.Message.StopReason = cmp.Or(str(a["cc.stop_reason"]), stopReason(finish))
		e.IsAPIErrorMessage = r.span.Status != nil && r.span.Status.Code == 2
		e.PermissionMode = str(a["cc.permission_mode"])
		r.entries = append(r.entries, e)
	}
	for i, m := range out {
		blocks, err := messageParts(m.parts)
		if err != nil {
			return fmt.Errorf("output message: %w", err)
		}
		finish := m.finish
		if finish == "" && i < len(reasons) {
			finish = str(reasons[i])
		}
		if len(blocks) == 0 {
			assistant(nil, finish)
		}
		for j := range blocks {
			assistant(blocks[j:j+1], finish)
		}
		h.messages = append(h.messages, m.hash)
	}
	if len(r.entries) == first {
		var finish string
		if len(reasons) > 0 {
			finish = str(reasons[0])
		}
		assistant(nil, finish)
	}
	// One span represents one request, even when the response was split
	// into multiple parts or contains no opt-in content.
	r.entries[first].Message.Usage = usage
	r.entries[first].Data, err = spanData(r)
	return err
}

func stopReason(s string) string {
	switch s {
	case "stop":
		return "end_turn"
	case "length":
		return "max_tokens"
	case "content_filter":
		return "refusal"
	case "tool_call":
		return "tool_use"
	}
	return s
}
