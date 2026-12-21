// Package resumetui implements the interactive terminal UI for ccresume -i.
//
// The TUI renders to stderr inside an alternate screen buffer so stdout stays
// pipe-clean for shell wrappers (such as eval "$(ccresume -i -print-cmd)").
// All data discovery, enrichment, preview rendering, and deep search flow
// through the narrow [Backend] interface so the UI can be tested in isolation
// with synthetic Bubble Tea key sequences.
package resumetui
