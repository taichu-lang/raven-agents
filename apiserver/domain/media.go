package domain

import (
	"encoding/json"

	"github.com/taichu-lang/raven-agents/generative/underlying"
)

// Media is one media of the user's media library, as clients see it.
type Media struct {
	ID        string `json:"id"`
	Source    string `json:"source"`
	MediaType string `json:"media_type"`
	Size      int64  `json:"size"`
	Width     int    `json:"width,omitzero"`
	Height    int    `json:"height,omitzero"`
	// Name is the file name of an uploaded media.
	Name   string `json:"name,omitzero"`
	Prompt string `json:"prompt,omitzero"`

	// OriginConversationID is the conversation a generated media was made in.
	OriginConversationID string `json:"origin_conversation_id,omitzero"`

	// URL is a signed url of the content, valid for a limited time.
	URL       string `json:"url"`
	CreatedAt int64  `json:"created_at"`
}

// MediaPurposeMask uploads the mask of an image edit: a png kept out of the media library listing.
const MediaPurposeMask = "mask"

type MediaPageRequest struct {
	Source string `form:"source"`
	// Kind filters by the kinds of media, comma separated, ex: "image,pdf"; empty lists every kind. The kinds
	// are named as the input modalities of the models: image, pdf, text.
	Kind  string `form:"kind"`
	From  int64  `form:"from"`
	Limit int64  `form:"limit"`
}

// MediaPage is one cursor page of the media library; Next is the from of the following page, 0 at the end.
type MediaPage struct {
	Items []*Media `json:"items"`
	Next  int64    `json:"next,omitzero"`
}

// MediaContent is a media of a message as clients see it: URL is where they load a media library reference
// from, next to the stable uri. It is made for a response, and never stored nor sent to a model.
//
// The media is a named field rather than embedded: a promoted marshal method would silently drop the url.
type MediaContent struct {
	Media *underlying.MediaContent
	URL   string
}

func (m *MediaContent) Kind() underlying.ContentKind {
	return m.Media.Kind()
}

func (m *MediaContent) MarshalJSON() ([]byte, error) {
	type alias underlying.MediaContent
	return json.Marshal(struct {
		*alias
		Type underlying.ContentKind `json:"type"`
		URL  string                 `json:"url,omitzero"`
	}{
		alias: (*alias)(m.Media),
		Type:  m.Kind(),
		URL:   m.URL,
	})
}

// ToolResultContent is a tool result as clients see it: Media replaces the media of the result.
type ToolResultContent struct {
	Result *underlying.ToolResultContent
	Media  []*MediaContent
}

func (t *ToolResultContent) Kind() underlying.ContentKind {
	return t.Result.Kind()
}

func (t *ToolResultContent) MarshalJSON() ([]byte, error) {
	type alias underlying.ToolResultContent
	return json.Marshal(struct {
		*alias
		Type underlying.ContentKind `json:"type"`
		// Media shadows the media of the embedded result.
		Media []*MediaContent `json:"media,omitzero"`
	}{
		alias: (*alias)(t.Result),
		Type:  t.Kind(),
		Media: t.Media,
	})
}
