package cass

import "time"

// MemoryFile is a Markdown document in a Claude Code project's memory directory.
type MemoryFile struct {
	Project     string    `json:"project"` // encoded project directory
	Path        string    `json:"path"`    // absolute path
	Name        string    `json:"name,omitempty"`
	Description string    `json:"description,omitempty"`
	Type        string    `json:"type,omitempty"`
	ModifiedAt  time.Time `json:"modified_at"`
	Body        string    `json:"-"` // Markdown body for indexing
}

// MemoryRead summarizes the Read tool calls for one memory file in a session.
type MemoryRead struct {
	Path     string    `json:"path"`
	Count    int       `json:"count"`
	LastRead time.Time `json:"last_read,omitzero"`
}
