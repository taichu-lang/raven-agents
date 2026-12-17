package domain

import (
	"github.com/taichu-lang/raven-agents/agent/skill"
	"github.com/taichu-lang/raven-agents/generative/underlying"
)

// TextParams are the params of a text turn: the chat model reads them, the image model takes none.
type TextParams struct {
	Skills []skill.Skill `json:"skills,omitzero"`
	// Selections is the text picked from earlier assistant messages, as extra context for this message.
	Selections []string `json:"selections,omitzero"`
}

// ImageParams are the params of an image turn.
type ImageParams struct {
	// AspectRatio is one of "1:1", "3:2", "2:3", "4:3", "3:4", "16:9" or "9:16". Empty is "1:1" for a new
	// image, and lets the model pick for an edit.
	AspectRatio string `json:"aspect_ratio,omitzero"`

	// Quality is one of "low" (the fastest, about 1K), "medium" or "high" (the slowest); empty uses the default
	// of the model.
	Quality underlying.ImageQuality `json:"quality,omitzero"`

	// Primary is the media id of the image to edit. The mask applies to it, which is why it is kept apart from
	// the request's attachments (the reference images of the edit).
	Primary string `json:"primary,omitzero"`

	// Mask is the media id of a png of Primary's size, whose fully transparent pixels mark the region to edit.
	// Without it the whole image is edited.
	Mask string `json:"mask,omitzero"`
}

type Resumption struct {
	ID      string            `json:"id"`
	Name    string            `json:"name"`
	Answers map[string]string `json:"answers"`
}

// ChatRequest is one message of the user. The prompt, the model and the attachments are common to both kinds;
// TextParams is read only in a text turn and ImageParams only in an image turn.
type ChatRequest struct {
	ConversationID string               `json:"-"`
	Kind           underlying.ModelKind `json:"kind"`

	// Prompt might be none in resumption.
	Prompt string `json:"prompt,omitzero"`

	// Model is the main model of the turn: a chat model in a text turn, an image model in an image turn.
	Model string `json:"model"`

	// Attachments are the ids of the media of the user's library attached to the message; the reference images
	// in an image turn.
	Attachments []string `json:"attachments,omitzero"`

	TextParams  TextParams  `json:"text_params,omitzero"`
	ImageParams ImageParams `json:"image_params,omitzero"`

	// Resume answers the question a paused text turn asked, in place of a new message.
	Resume *Resumption `json:"resume,omitzero"`
}

// ChatEvent is one frame of the chat stream. It is the only shape the client sees, the internal
// runtime events are translated into it before they leave the application layer.
type ChatEvent struct {
	ID    string `json:"id"`
	Name  string `json:"name"`
	Delta string `json:"delta,omitempty"`
	Error string `json:"error,omitempty"`
}
