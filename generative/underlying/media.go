package underlying

import (
	"context"
)

// MediaMeta describes a media being saved.
type MediaMeta struct {
	// Prompt is the prompt a generated image was made from.
	Prompt string `json:"prompt,omitzero"`
	// MessageID is the message that carries the media.
	MessageID string `json:"message_id,omitzero"`
}

// MediaStore is the media library as seen by one generation: it is bound to the user (and the conversation) of
// the request, so a reference can only resolve to a media of that user.
type MediaStore interface {
	// Load resolves the media id into a MediaContent holding the bytes, or returns nil when there is no such
	// media: it does not exist, was deleted, or belongs to another user. The returned media is owned by the
	// caller: if the store shares or caches the media internally, it copies it before returning.
	Load(ctx context.Context, id string) (*MediaContent, error)

	// Save stores a generated media holding bytes and returns its reference (see NewMediaReference).
	Save(ctx context.Context, media *MediaContent, meta *MediaMeta) (*MediaContent, error)
}
