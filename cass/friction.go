package cass

import (
	"time"

	"github.com/tmc/cc/ccfriction"
)

// FrictionSession holds the indexed events from one measured session.
// SessionID is the cass ID. Events retain the source harness's identifiers.
type FrictionSession struct {
	SessionID    string
	Agent        string
	Workspace    string
	GitCommonDir string
	StartedAt    time.Time
	Events       []ccfriction.Event
}
