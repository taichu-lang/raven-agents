package underlying

import (
	"context"
	"errors"
)

// ErrMediaNotFound is returned for a reference to a media that does not exist, was deleted, or belongs to
// another user.
var ErrMediaNotFound = errors.New("media not found")

// MediaMeta describes a media being saved.
type MediaMeta struct {
	// Prompt is the prompt a generated image was made from.
	Prompt string
	// MessageID is the message that carries the media.
	MessageID string
}

// MediaStore is the media library as seen by one generation: it is bound to the user (and the conversation) of
// the request, so a reference can only resolve to a media of that user.
type MediaStore interface {
	// Load resolves the media id into a MediaContent holding the bytes.
	Load(ctx context.Context, id string) (*MediaContent, error)

	// Save stores a generated media holding bytes and returns its reference (see NewMediaReference).
	Save(ctx context.Context, media *MediaContent, meta *MediaMeta) (*MediaContent, error)
}
