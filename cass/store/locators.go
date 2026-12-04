package store

import (
	"os"
	"strings"

	"github.com/tmc/cc/cass"
	"github.com/tmc/cc/ccredact"
	"github.com/tmc/cc/internal/indexredact"
)

// storedSourcePath retains a usable filename when only the home prefix changes.
// A secret in a filename cannot be recovered after redaction. Keep a fingerprint
// so two archives with otherwise identical redacted names retract independently.
func storedSourcePath(r *ccredact.Redactor, path string) string {
	// These two prefixes have a special meaning on read. A leading "./"
	// gives a literal relative filename an equivalent unambiguous spelling.
	literal := path
	if hasHomeMarker(path) || strings.HasPrefix(path, indexredact.SourceKeyPrefix) {
		literal = "." + string(os.PathSeparator) + path
	}
	if r == nil || path == "" {
		return literal
	}
	short, hits := r.String(path)
	if len(hits) == 0 {
		return literal
	}
	home := strings.TrimRight(r.Home, `/\`)
	if home != "" && hasHomeMarker(short) && home+short[1:] == path && hits.Total() == hits["home"] {
		return short
	}
	return indexredact.SourceKey(path)
}

func hasHomeMarker(path string) bool {
	return path == "~" || len(path) > 1 && path[0] == '~' && os.IsPathSeparator(path[1])
}

func expandIndexPath(path string) string {
	if !hasHomeMarker(path) {
		return path
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return path
	}
	if path == "~" {
		return home
	}
	return strings.TrimRight(home, `/\`) + path[1:]
}

// sourceFilename returns the on-disk filename when the index retained one.
func sourceFilename(path string) string {
	if strings.HasPrefix(path, indexredact.SourceKeyPrefix) {
		return ""
	}
	return expandIndexPath(path)
}

func expandHitPaths(h *cass.Hit) {
	h.SourcePath = sourceFilename(h.SourcePath)
	h.Workspace = expandIndexPath(h.Workspace)
	h.GitCommonDir = expandIndexPath(h.GitCommonDir)
}

// pathFilter also finds rows written before home prefixes were abbreviated.
// column is an SQL identifier from the calling query.
func pathFilter(column, path string, substring bool) (string, []any) {
	abs := expandIndexPath(path)
	short := abs
	if home, err := os.UserHomeDir(); err == nil {
		home = strings.TrimRight(home, `/\`)
		if rest, ok := strings.CutPrefix(abs, home); ok && home != "" &&
			(rest == "" || os.IsPathSeparator(rest[0])) {
			short = "~" + rest
		}
	}
	if substring {
		test := column + " LIKE ?"
		if short == abs {
			return test, []any{"%" + abs + "%"}
		}
		return "(" + test + " OR " + test + ")", []any{"%" + short + "%", "%" + abs + "%"}
	}
	if short == abs {
		return column + " = ?", []any{abs}
	}
	return column + " IN (?, ?)", []any{short, abs}
}
