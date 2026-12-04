package ccstore

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"time"
)

// ArchiveID returns the SHA-256 identifier for a session in its owner's archive.
func ArchiveID(owner, format, nativeID string) string {
	sum := sha256.Sum256([]byte(owner + "\n" + format + "\n" + nativeID))
	return hex.EncodeToString(sum[:])
}

var (
	ownerPattern = regexp.MustCompile(`^([A-Za-z0-9][A-Za-z0-9._@+-]{0,127}|svc:[a-z0-9]+(-[a-z0-9]+)*)$`)
	hashPattern  = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// ValidHash reports whether s is a lowercase hexadecimal SHA-256 digest.
func ValidHash(s string) bool { return hashPattern.MatchString(s) }

// Stamp formats an RFC 3339 time for use in a change key.
// It uses UTC and drops precision below the millisecond.
func Stamp(t time.Time) string {
	return t.UTC().Format("20060102T150405.000Z")
}

func checkArchive(owner, archiveID string) error {
	if !ownerPattern.MatchString(owner) {
		return errors.New("invalid owner")
	}
	if !ValidHash(archiveID) {
		return errors.New("invalid archive ID")
	}
	return nil
}

// MetadataKey returns the key of a session's metadata object.
func MetadataKey(owner, archiveID string) (string, error) {
	if err := checkArchive(owner, archiveID); err != nil {
		return "", err
	}
	return "owners/" + owner + "/sessions/" + archiveID + "/metadata.json", nil
}

// TraceKey returns the key of a session's compressed trace for contentHash.
func TraceKey(owner, archiveID, contentHash string) (string, error) {
	if err := checkArchive(owner, archiveID); err != nil {
		return "", err
	}
	if !ValidHash(contentHash) {
		return "", errors.New("invalid content hash")
	}
	return "owners/" + owner + "/sessions/" + archiveID + "/trace." + contentHash + ".json.gz", nil
}

// ChangeKey returns a fresh change-feed key with a random eight-digit hex suffix.
// The target is the published content hash, "tombstone", or "visibility".
func ChangeKey(owner, archiveID string, at time.Time, target string) (string, error) {
	if err := checkArchive(owner, archiveID); err != nil {
		return "", err
	}
	if year := at.UTC().Year(); year < 0 || year > 9999 {
		return "", errors.New("change time outside RFC 3339 range")
	}
	if target != "tombstone" && target != "visibility" && !ValidHash(target) {
		return "", errors.New("invalid change target")
	}
	var suffix [4]byte
	rand.Read(suffix[:])
	return fmt.Sprintf("owners/%s/changes/%s-%s-%x-%s.json", owner, Stamp(at), archiveID, suffix, target), nil
}
