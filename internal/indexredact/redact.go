// Package indexredact configures redaction for the on-disk indexes written by cc.
package indexredact

import (
	"fmt"
	"os"
	"strconv"

	"github.com/tmc/cc/ccredact"
)

// New returns the redactor for an index writer. CC_INDEX_REDACT=false opts out.
func New() (*ccredact.Redactor, error) {
	if value := os.Getenv("CC_INDEX_REDACT"); value != "" {
		on, err := strconv.ParseBool(value)
		if err != nil {
			return nil, fmt.Errorf("CC_INDEX_REDACT: %w", err)
		}
		if !on {
			return nil, nil
		}
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, fmt.Errorf("index redaction home: %w", err)
	}
	return &ccredact.Redactor{Home: home}, nil
}
