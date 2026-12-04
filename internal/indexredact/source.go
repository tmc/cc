package indexredact

import (
	"crypto/sha256"
	"encoding/hex"
)

// SourceKeyPrefix distinguishes a source fingerprint from a filesystem path.
const SourceKeyPrefix = "cass-redacted:"

// SourceKey identifies the exact source path without retaining its name.
func SourceKey(path string) string {
	sum := sha256.Sum256([]byte(path))
	return SourceKeyPrefix + hex.EncodeToString(sum[:])
}
