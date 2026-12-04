package collector

import (
	"encoding/json"
	"strings"

	"github.com/tmc/cc"
	"github.com/tmc/cc/cass"
	"github.com/tmc/cc/internal/toolresult"
)

// decisionGates tracks whether a Codex transcript contains a goal. Gate reports
// use ordinary Markdown headings that also occur in conversations without goals.
type decisionGates struct {
	hasGoal bool
	pending toolresult.Pending[bool]
}

func (g *decisionGates) observe(e cc.Entry) []cass.Decision {
	if a := e.Attachment; a != nil && a.Type == "goal_status" && a.Condition != "" {
		status := "missing"
		switch {
		case a.Met:
			status = "complete"
		case a.Sentinel:
			status = "required"
		}
		return []cass.Decision{{
			Kind: "gate", EntryUUID: e.UUID, Time: e.Timestamp, Author: "harness",
			Text: a.Condition, Answer: status, Notes: a.Reason,
		}}
	}

	m := e.Message
	if m == nil || m.Role == "user" && len(g.pending) == 0 {
		return nil
	}
	blocks := m.ContentBlocks()
	var parts []string
	for _, b := range blocks {
		switch b.Type {
		case "text":
			if m.Role == "developer" || m.Role == "assistant" && g.hasGoal {
				parts = append(parts, b.Text)
			}
		case "tool_use":
			if m.Role != "assistant" {
				continue
			}
			g.pending.Take(e, b.ID)
			switch b.Name {
			case "create_goal", "get_goal", "update_goal":
				if g.pending == nil {
					g.pending = make(toolresult.Pending[bool])
				}
				g.pending.Add(e, b.ID, true)
			}
		case "tool_result":
			if m.Role == "user" {
				if _, ok := g.pending.Take(e, b.ToolUseID); ok && !b.IsError {
					if _, ok := parseCodexGoalToolOutput(b.Content); ok {
						g.hasGoal = true
					}
				}
			}
		}
	}
	text := strings.Join(parts, "\n")
	if blocks == nil {
		// Messages may also store plain text as a JSON string.
		json.Unmarshal(m.Content, &text)
	}
	var gates []cass.GoalGate
	switch m.Role {
	case "developer":
		objective := goalObjectiveRe.FindStringSubmatch(text)
		if len(objective) > 1 && strings.TrimSpace(objective[1]) != "" {
			g.hasGoal = true
			gates = parseGoalPromptGates(text, e.Timestamp)
		}
	case "assistant":
		if g.hasGoal {
			gates = parseAssistantGoalGates(text, e.Timestamp)
		}
	}

	var decisions []cass.Decision
	for _, gate := range gates {
		decisions = append(decisions, cass.Decision{
			Kind: "gate", EntryUUID: e.UUID, Time: e.Timestamp, Author: gate.Source,
			Text: gate.Name, Answer: gate.Status, Notes: gate.Evidence,
		})
	}
	return decisions
}
