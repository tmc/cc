package collector

import "github.com/tmc/cc/internal/indexredact"

// indexText protects derived fields that a collector abbreviates.
func indexText(text string) string {
	r, err := indexredact.New()
	if err != nil {
		return ""
	}
	if r == nil {
		return text
	}
	out, _ := r.String(text)
	return out
}
