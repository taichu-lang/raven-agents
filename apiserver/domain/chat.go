package domain

import (
	"github.com/taichu-lang/raven-agents/agent/skill"
	"github.com/taichu-lang/raven-agents/generative/underlying"
)

type ChatRequestMeta struct {
	Skills     []skill.Skill `json:"skills,omitzero"`
	Selections []string      `json:"selections,omitzero"`
	// AspectRatio is one of "1:1", "3:2" or "2:3"; empty lets the model pick.
	AspectRatio string `json:"aspect_ratio,omitzero"`
}

type Resumption struct {
	ID      string            `json:"id"`
	Name    string            `json:"name"`
	Answers map[string]string `json:"answers"`
}

// Attachment attaches a media of the user's media library to the message.
type Attachment struct {
	MediaID string `json:"media_id"`
}

type ChatRequest struct {
	ConversationID string               `json:"-"`
	Kind           underlying.ModelKind `json:"kind"`

	// Text might be none in resumption.
	Text string `json:"text,omitzero"`

	// Model is the main model of the turn: a chat model in chat mode, an image model in image mode.
	Model       string       `json:"model"`
	Attachments []Attachment `json:"attachments,omitzero"`

	// PrimaryImage is the media id of the image to edit in image mode. The mask applies to it, which is why it
	// is kept apart from Attachments (the reference images of the edit).
	PrimaryImage string `json:"primary_image,omitzero"`

	// MaskImage is the media id of a png of PrimaryImage's size, whose fully transparent pixels mark the region
	// to edit. Without it the whole image is edited.
	MaskImage string `json:"mask_image,omitzero"`

	Metadata ChatRequestMeta `json:"metadata,omitzero"`
	Resume   *Resumption     `json:"resume,omitzero"`
}

// ChatEvent is one frame of the chat stream. It is the only shape the client sees, the internal
// runtime events are translated into it before they leave the application layer.
type ChatEvent struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Delta string `json:"delta,omitempty"`
	Error string `json:"error,omitempty"`
}
