package ccmodel

import (
	"cmp"
	"encoding/json"
	"strings"
)

// InputPath returns the file targeted by a read, write or edit. It
// leaves relative paths relative to the recorded working directory.
func (b ContentBlock) InputPath() string {
	var in struct {
		FilePath                       string `json:"file_path"`
		OpenCodePath                   string `json:"filePath"`
		NotebookPath                   string `json:"notebook_path"`
		TargetFile, AbsolutePath, Path string
	}
	if len(b.Input) == 0 || json.Unmarshal(b.Input, &in) != nil {
		return ""
	}
	for _, p := range []string{in.FilePath, in.OpenCodePath, in.NotebookPath, in.TargetFile, in.AbsolutePath, in.Path} {
		if strings.TrimSpace(p) != "" {
			return p
		}
	}
	return ""
}

// WriteContent returns the file contents from a write tool invocation.
func (b ContentBlock) WriteContent() string {
	var in struct{ Content, CodeContent, Text string }
	if json.Unmarshal(b.Input, &in) != nil {
		return ""
	}
	return cmp.Or(in.Content, in.CodeContent, in.Text)
}

// TextEdit is one replacement requested by an editor tool.
type TextEdit struct {
	Old string `json:"old"`
	New string `json:"new"`
}

// TextEdits returns requested replacements in tool order. A replacement
// may insert, delete, or change text. The tool result records success.
func (b ContentBlock) TextEdits() []TextEdit {
	type change struct {
		Old                               string `json:"old_string"`
		New                               string `json:"new_string"`
		OldString, NewString              string
		OldText, NewText                  string
		Target, Replacement               string
		TargetContent, ReplacementContent string
	}
	var in struct {
		change
		Edits             []change
		ReplacementChunks []change
	}
	if json.Unmarshal(b.Input, &in) != nil {
		return nil
	}
	changes := in.Edits
	if len(changes) == 0 {
		changes = in.ReplacementChunks
	}
	if len(changes) == 0 {
		changes = []change{in.change}
	}
	var edits []TextEdit
	for _, c := range changes {
		old := cmp.Or(c.Old, c.OldString, c.OldText, c.Target, c.TargetContent)
		newText := cmp.Or(c.New, c.NewString, c.NewText, c.Replacement, c.ReplacementContent)
		if old != "" || newText != "" {
			edits = append(edits, TextEdit{old, newText})
		}
	}
	return edits
}

// PatchText returns the text of a Codex patch or custom tool call.
// The input can be a JSON string or an object with an input field.
func (b ContentBlock) PatchText() string {
	var wrapped struct{ Input string }
	if json.Unmarshal(b.Input, &wrapped) == nil && wrapped.Input != "" {
		return wrapped.Input
	}
	var text string
	if json.Unmarshal(b.Input, &text) == nil {
		return text
	}
	return string(b.Input)
}
