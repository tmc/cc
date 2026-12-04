// Package toolresult matches tool calls and interprets their result markers.
package toolresult

import (
	"strings"

	"github.com/tmc/cc/internal/ccmodel"
)

// Pending pairs an outstanding call with the first result for its ID in the
// same agent's transcript. A new call reusing an outstanding ID supersedes it.
type Pending[T any] map[key]T

type key struct {
	agent string
	side  bool
	id    string
}

func (p Pending[T]) Add(e ccmodel.Entry, id string, v T) {
	if id != "" {
		p[key{e.AgentID, e.IsSidechain, id}] = v
	}
}

func (p Pending[T]) Take(e ccmodel.Entry, id string) (T, bool) {
	k := key{e.AgentID, e.IsSidechain, id}
	v, ok := p[k]
	delete(p, k)
	return v, ok
}

// TakeOnly removes the sole outstanding call, if there is exactly one.
// Callers interpreting an ID-less result must use a separate table per agent.
func (p Pending[T]) TakeOnly() (T, bool) {
	if len(p) == 1 {
		for k, v := range p {
			delete(p, k)
			return v, true
		}
	}
	var zero T
	return zero, false
}

// Notice describes an error as printed by ccerr. It preserves the harness's
// diagnostic, including standalone notices that cannot be paired with a call.
type Notice struct {
	Kind, Message string
}

// Detail reads the structured or bare-string toolUseResult field.
func Detail(r *ccmodel.ToolUseResult) Notice {
	if r != nil {
		switch {
		case r.Text == "User rejected tool use":
			return Notice{"user-reject", r.Text}
		case r.Error != "":
			return Notice{"tool-error", r.Error}
		}
	}
	return Notice{}
}

// Block resolves a tool_result's error message. Pass nil for detail if the
// entry carries multiple results: the one shared detail has no call ID.
func Block(b ccmodel.ContentBlock, detail *ccmodel.ToolUseResult) Notice {
	n := Detail(detail)
	if b.IsError {
		if u := UserNotice(b.Content); u.Kind != "" {
			return u
		}
		if n.Kind == "" {
			return Notice{"tool-error", summary(b.Content)}
		}
	}
	return n
}

// UserNotice recognizes the notices historically printed by ccerr.
func UserNotice(s string) Notice {
	switch {
	case strings.Contains(s, "tool use was rejected"), strings.HasPrefix(s, "The user doesn't want to proceed with this tool use"):
		return Notice{"user-reject", summary(s)}
	case strings.Contains(s, "Request interrupted"):
		return Notice{"interrupted", summary(s)}
	}
	return Notice{}
}

func summary(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	if len(s) > 200 {
		return s[:200] + "..."
	}
	return s
}
