package ccstore_test

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/tmc/cc/ccstore"
)

func TestArchiveID(t *testing.T) {
	for _, tt := range []struct{ owner, format, nativeID, want string }{
		// seshi's spec/testdata/objects/metadata.stored.json.
		{"alice", "claude-code", "0b1c7e9a-5f2d-4b8e-9a61-3c0f5e2d7a14", "22e85bf4ed59ee51d9b2f7937ae00e91ef0e9c433f524c847402ea459d2d4779"},
		{"svc:my-source", "codex", "session-A", "c6db176e20117d380b04c1b4b7498361fb99fe538d8a87d3b137a6aab3cddb43"},
	} {
		if got := ccstore.ArchiveID(tt.owner, tt.format, tt.nativeID); got != tt.want {
			t.Errorf("ArchiveID(%q, %q, %q) = %q, want %q", tt.owner, tt.format, tt.nativeID, got, tt.want)
		}
	}
}

func TestStamp(t *testing.T) {
	for _, tt := range []struct{ input, want string }{
		{"2026-10-21T21:04:05.123456789Z", "20261021T210405.123Z"},
		{"2027-01-01T01:00:00+02:00", "20261231T230000.000Z"},
	} {
		at, err := time.Parse(time.RFC3339Nano, tt.input)
		if err != nil {
			t.Fatal(err)
		}
		if got := ccstore.Stamp(at); got != tt.want {
			t.Errorf("Stamp(%v) = %q, want %q", at, got, tt.want)
		}
	}
}

func TestSessionKeys(t *testing.T) {
	archive := strings.Repeat("0", 64)
	hash := strings.Repeat("f", 64)
	for _, owner := range []string{"a", "A.B_2+-@example.com", strings.Repeat("a", 128), "svc:batch-7"} {
		dir := "owners/" + owner + "/sessions/" + archive + "/"
		got, err := ccstore.MetadataKey(owner, archive)
		if err != nil || got != dir+"metadata.json" {
			t.Errorf("MetadataKey(%q, ...) = %q, %v", owner, got, err)
		}
		got, err = ccstore.TraceKey(owner, archive, hash)
		if err != nil || got != dir+"trace."+hash+".json.gz" {
			t.Errorf("TraceKey(%q, ...) = %q, %v", owner, got, err)
		}
	}
	for _, owner := range []string{"", "..", "a/b", "a\\b", "@abc", "svc:", "svc:x--y", strings.Repeat("a", 129)} {
		if _, err := ccstore.MetadataKey(owner, archive); err == nil {
			t.Errorf("MetadataKey accepted owner %q", owner)
		}
	}
	for _, hash := range []string{archive[:63], archive + "f", strings.Repeat("F", 64), "../" + archive} {
		if _, err := ccstore.MetadataKey("alice", hash); err == nil {
			t.Errorf("MetadataKey accepted archive ID %q", hash)
		}
		if _, err := ccstore.TraceKey("alice", archive, hash); err == nil {
			t.Errorf("TraceKey accepted content hash %q", hash)
		}
	}
}

func TestChangeKey(t *testing.T) {
	at := time.Date(2026, 10, 21, 21, 4, 5, 123456789, time.UTC)
	archive := strings.Repeat("1", 64)
	for _, target := range []string{strings.Repeat("f", 64), "tombstone", "visibility"} {
		pattern := regexp.MustCompile("^owners/alice/changes/20261021T210405\\.123Z-" + archive + "-[a-f0-9]{8}-" + target + "\\.json$")
		keys := map[string]bool{}
		for range 4 {
			key, err := ccstore.ChangeKey("alice", archive, at, target)
			if err != nil || !pattern.MatchString(key) {
				t.Fatalf("ChangeKey(..., %q) = %q, %v", target, key, err)
			}
			keys[key] = true
		}
		if len(keys) == 1 {
			t.Errorf("all four %s changes produced the same key", target)
		}
	}
	for _, tt := range []struct{ owner, archive, target string }{
		{"../x", archive, "tombstone"}, {"alice", "ffff", "visibility"}, {"alice", archive, "../other"}, {"alice", archive, "published"},
	} {
		if _, err := ccstore.ChangeKey(tt.owner, tt.archive, at, tt.target); err == nil {
			t.Errorf("ChangeKey(%q, %q, ..., %q) succeeded", tt.owner, tt.archive, tt.target)
		}
	}
	if _, err := ccstore.ChangeKey("alice", archive, at.AddDate(10000, 0, 0), "visibility"); err == nil {
		t.Error("ChangeKey accepted a five-digit year")
	}
}

func ExampleArchiveID() {
	fmt.Println(ccstore.ArchiveID("alice", "codex", "session-1"))
	// Output: f581a5de9ba32f18642606aec8ad336e071273248e28dd21c7167c57c60ab7d3
}

func ExampleValidHash() {
	fmt.Println(ccstore.ValidHash(strings.Repeat("a", 64)))
	// Output: true
}

func ExampleStamp() {
	fmt.Println(ccstore.Stamp(time.Unix(0, 0)))
	// Output: 19700101T000000.000Z
}

func ExampleMetadataKey() {
	key, _ := ccstore.MetadataKey("alice", ccstore.ArchiveID("alice", "codex", "session-1"))
	fmt.Println(key)
	// Output: owners/alice/sessions/f581a5de9ba32f18642606aec8ad336e071273248e28dd21c7167c57c60ab7d3/metadata.json
}

func ExampleTraceKey() {
	key, _ := ccstore.TraceKey("alice", strings.Repeat("0", 64), strings.Repeat("a", 64))
	fmt.Println(key)
	// Output: owners/alice/sessions/0000000000000000000000000000000000000000000000000000000000000000/trace.aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa.json.gz
}

func ExampleChangeKey() {
	key, _ := ccstore.ChangeKey("alice", strings.Repeat("0", 64), time.Unix(0, 0), "tombstone")
	fmt.Println(strings.HasPrefix(key, "owners/alice/changes/19700101T000000.000Z-"))
	fmt.Println(strings.HasSuffix(key, "-tombstone.json"))
	// Output:
	// true
	// true
}
