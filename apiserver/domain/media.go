package domain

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
