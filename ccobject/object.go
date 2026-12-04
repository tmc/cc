package ccobject

import (
	"context"
	"errors"
	"iter"
)

// Store holds objects identified by key. Get returns an error matching
// [io/fs.ErrNotExist] for a missing key. An ETag identifies the bytes returned
// by Get and may be passed unchanged to Put or Delete.
type Store interface {
	Get(ctx context.Context, key string) (body []byte, etag string, err error)
	Put(ctx context.Context, key string, body []byte, cond Cond) (etag string, err error)
	// Delete succeeds if the key is already absent.
	Delete(ctx context.Context, key string, cond Cond) error
	// List yields keys with the given prefix, in bytewise order,
	// strictly after startAfter. Empty strings list the whole store.
	List(ctx context.Context, prefix, startAfter string) iter.Seq2[Object, error]
}

// Cond is a condition on a write. The zero value is unconditional.
// Set IfMatch to the ETag to replace or delete, or set IfNoneMatch to
// create an absent key. The two conditions are mutually exclusive.
type Cond struct {
	IfMatch     string
	IfNoneMatch bool
}

// ErrPrecondition means that a conditional write did not take effect.
var ErrPrecondition = errors.New("precondition failed")

// Object is a key returned by List.
type Object struct {
	Key string
}
