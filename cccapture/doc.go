// Package cccapture decides whether to capture a session and queues hook
// notifications for later processing. By default capture is off.
//
// Use [OpenState] to read session and directory toggles. Pass that snapshot,
// the scoped [Config], and the session's [Place] to [Decide].
package cccapture
