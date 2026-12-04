// Package ccobject provides conditional writes to an object store.
//
// Open checks a file store's conditional writes before returning it.
// Its keys are slash-separated file names relative to the store directory.
// The host filesystem determines case sensitivity and name length. A key
// cannot also be a directory. Names ending in .tmp or .~lock are reserved.
//
// Writers use per-key file locks on a single host. Each owner must use one
// writer implementation, since other programs may use a different lock.
package ccobject
