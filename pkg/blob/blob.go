// Package blob abstracts the object store holding binary content, ex: the images of the media library. MinIO is
// the only implementation for now; other stores plug in through ObjectStore.
package blob

import (
	"context"
	"errors"
	"io"
)

// ErrNotFound is returned when no object is stored under the key.
var ErrNotFound = errors.New("object not found")

// Object is an object read from the store. The caller owns closing Body.
type Object struct {
	Body        io.ReadCloser
	Size        int64
	ContentType string
}

type ObjectStore interface {
	// Put stores size bytes read from body under key, replacing any object stored there.
	Put(ctx context.Context, key string, body io.Reader, size int64, contentType string) error

	// Get opens the object stored under key, or returns ErrNotFound.
	Get(ctx context.Context, key string) (*Object, error)

	// Delete removes the object stored under key; a missing object is not an error.
	Delete(ctx context.Context, key string) error
}
