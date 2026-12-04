// Package ccstore reads and writes seshi's published session store layout.
// Its object types use [encoding/json]. Trace and change objects refer to
// sessions by archive ID and to their contents by hash.
//
// The [layout specification] and its conformance fixtures are MIT licensed.
//
// [layout specification]: https://github.com/dosu-ai/seshi/blob/b015b22246c8bac4cdfc6bbd9cf30bf7e5037f17/spec/layout.md
package ccstore
