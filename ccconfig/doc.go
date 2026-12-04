// Package ccconfig reads and writes the scoped INI files used by ccconfig.
// The enabled key in the capture section is read as capture.enabled.
// The last value for a key in a file wins. [Scopes] returns the files separately
// so callers can inspect the origin of each setting.
package ccconfig
