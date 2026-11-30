// Package ccpeer speaks Claude Code's local cross-session peer protocol,
// the one behind its ListAgents and SendMessage tools.
//
// Each running session writes a [Record] to <pid>.json in the sessions
// directory (~/.claude/sessions; see [DefaultDir]) and listens on a Unix
// socket named by the record's messagingSocketPath. Beside the record it
// writes a [Key], mode 0600, named <pid>.<sha256 of socket path>.key. The
// key's peerToken is a secret: anyone who can read it can put text in that
// session's prompt queue.
//
// A sender connects to the socket and writes newline-delimited JSON: an
// auth line carrying the token, then one [Frame]. A [UserFrame] carries an
// [Envelope], a <cross-session-message> element whose attributes name the
// sender. Nothing is written back on the connection.
//
// Received messages are untrusted input. A [Message] separates the one
// thing the [Server] verified, the token's [Role], from what the sender
// claims in its envelope.
//
//	srv, err := ccpeer.Listen(sock, ccpeer.ServerConfig{PeerToken: tok})
//	...
//	err = ccpeer.Send(ctx, sock, tok, frame)
//	msg, err := srv.Receive(ctx)
//
// Claude Code's own receiver also reads the connecting process's pid and
// start time from the socket, and its sender escapes look-alike spellings of the closing tag; this
// package does neither.
//
// The format was derived from Claude Code 2.1.330 on darwin. Decoding is
// strict: unknown fields, frame types, control actions and versions are
// errors, so that a protocol change is noticed rather than half-read.
package ccpeer
