package generative

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"

	"github.com/taichu-lang/raven-agents/generative/underlying"
)

// DefaultMediaBudget is how many of the most recent images are sent to a model as pixels; older ones are
// described in text, which bounds the cost of a long image session.
const DefaultMediaBudget = 4

// DefaultDocumentBudget is how many of the most recent pdf attachments are sent to a model that reads pdf;
// older ones are named in text only, as a pdf weighs many pages of tokens.
const DefaultDocumentBudget = 2

// MediaBudget bounds the media sent to a model as content. The zero value sends none, ex: for a model without
// image or pdf input, or a compaction call that only needs the text.
type MediaBudget struct {
	// Images is the count of the most recent images sent as pixels.
	Images int
	// PDFs is the count of the most recent pdf attachments sent as documents.
	PDFs int
}

// MediaResolver loads media library references into bytes. It caches each resolved media by id for its lifetime
// (one agent, so one request), so the same media is loaded at most once.
type MediaResolver struct {
	media  underlying.MediaStore
	logger *slog.Logger

	mu       sync.Mutex
	resolved map[string]*underlying.MediaContent
}

// NewMediaResolver builds a resolver backed by media.
func NewMediaResolver(media underlying.MediaStore) *MediaResolver {
	return &MediaResolver{
		media:    media,
		logger:   slog.With("middleware", "media"),
		resolved: make(map[string]*underlying.MediaContent),
	}
}

// Resolve returns the media with its bytes loaded. Inline media and references without a media library id are
// returned as is. A reference that no longer exists returns an error.
//
// The returned media is read-only: it is shared through the resolver cache, so callers must not modify it.
// Callers that need to change a field copy it first. If reads and writes ever need to run concurrently, the
// copy should be provided by a unified Copy method on MediaContent or MessageContent instead of per caller.
func (r *MediaResolver) Resolve(
	ctx context.Context,
	media *underlying.MediaContent,
) (*underlying.MediaContent, error) {
	if media == nil {
		return nil, errors.New("media is nil")
	}

	id, ok := media.MediaID()
	if !ok {
		return media, nil
	}

	if r.media == nil {
		return nil, errors.New("media store is not configured")
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	if resolved, ok := r.resolved[id]; ok {
		return resolved, nil
	}

	resolved, err := r.media.Load(ctx, id)
	if err != nil {
		r.logger.Warn("failed to resolve media", "id", id, "err", err)
		return nil, err
	}

	if resolved == nil {
		return nil, fmt.Errorf("%s not found", id)
	}

	// Load returns a media owned by the caller, so it is prepared in place before being cached.
	prepared := resolved
	prepared.URI = ""
	if prepared.MediaType == "" {
		prepared.MediaType = media.MediaType
	}

	if prepared.Alt == "" {
		prepared.Alt = media.Alt
	}

	if prepared.Name == "" {
		prepared.Name = media.Name
	}

	if prepared.Metadata == nil {
		prepared.Metadata = media.Metadata
	}

	r.resolved[id] = prepared
	return prepared, nil
}

// MediaMiddleware prepares the media of the conversation for a text model, on the request only (the stored
// history is never touched):
//
//   - Media library references are resolved into bytes, as the providers cannot reach the media library.
//   - Images of assistant messages and tool results are lifted into a user message inserted right after them:
//     providers reject images in assistant messages, and most only take text in tool results. The original
//     message keeps a text stub with the media id, so the model can reference the image (ex: to edit it).
//   - Only the budget most recent images are sent as pixels; the others, and all of them for a model without
//     image input, are replaced by a text placeholder carrying the media description.
//   - Documents attached by the user are sent as their content: a markdown file as text, a pdf as a document
//     within the pdf budget. A pdf the model does not get is named in a text placeholder.
type MediaMiddleware struct {
	budget   MediaBudget
	resolver *MediaResolver
}

// NewMediaMiddleware builds the media middleware; budget bounds the images and pdfs sent as content.
func NewMediaMiddleware(media underlying.MediaStore, budget MediaBudget) *MediaMiddleware {
	return &MediaMiddleware{
		budget:   MediaBudget{Images: max(budget.Images, 0), PDFs: max(budget.PDFs, 0)},
		resolver: NewMediaResolver(media),
	}
}

func (m *MediaMiddleware) Run(
	next RunFunc,
	ctx context.Context,
	input *underlying.GenerateRequest,
) underlying.ResponseStream {
	input.Messages = m.rewrite(ctx, input.Messages)
	return next(ctx, input)
}

// rewrite returns the messages prepared for the model. Messages without media are passed through as they are.
func (m *MediaMiddleware) rewrite(ctx context.Context, messages []*underlying.Message) []*underlying.Message {
	pixels := m.pickPixels(messages)
	documents := m.pickDocuments(messages)
	if len(pixels) == 0 && !hasMedia(messages) && !hasDocuments(messages) {
		return messages
	}

	rewritten := make([]*underlying.Message, 0, len(messages)+1)
	for _, message := range messages {
		switch message.Role {
		case underlying.RoleUser:
			rewritten = append(rewritten, m.rewriteUser(ctx, message, pixels, documents))

		case underlying.RoleAssistant:
			stubbed, lifted := m.rewriteAssistant(ctx, message, pixels)
			rewritten = append(rewritten, stubbed)
			if lifted != nil {
				rewritten = append(rewritten, lifted)
			}

		case underlying.RoleTool:
			rewritten = append(rewritten, message)
			if lifted := m.liftToolMedia(ctx, message, pixels); lifted != nil {
				rewritten = append(rewritten, lifted)
			}

		default:
			rewritten = append(rewritten, message)
		}
	}

	return rewritten
}

// pickPixels selects the budget most recent images, newest first.
func (m *MediaMiddleware) pickPixels(messages []*underlying.Message) map[*underlying.MediaContent]struct{} {
	pixels := make(map[*underlying.MediaContent]struct{})
	for i := len(messages) - 1; i >= 0 && len(pixels) < m.budget.Images; i-- {
		images := mediaOf(messages[i])
		for j := len(images) - 1; j >= 0 && len(pixels) < m.budget.Images; j-- {
			pixels[images[j]] = struct{}{}
		}
	}

	return pixels
}

// pickDocuments selects the pdf budget most recent pdf attachments, newest first.
func (m *MediaMiddleware) pickDocuments(messages []*underlying.Message) map[*underlying.MediaContent]struct{} {
	documents := make(map[*underlying.MediaContent]struct{})
	for i := len(messages) - 1; i >= 0 && len(documents) < m.budget.PDFs; i-- {
		attached := documentsOf(messages[i])
		for j := len(attached) - 1; j >= 0 && len(documents) < m.budget.PDFs; j-- {
			if attached[j].MediaType == underlying.MediaTypePDF {
				documents[attached[j]] = struct{}{}
			}
		}
	}

	return documents
}

func (m *MediaMiddleware) rewriteUser(
	ctx context.Context,
	message *underlying.Message,
	pixels map[*underlying.MediaContent]struct{},
	documents map[*underlying.MediaContent]struct{},
) *underlying.Message {
	if len(mediaOf(message)) == 0 && len(documentsOf(message)) == 0 {
		return message
	}

	contents := make(underlying.MessageContents, 0, len(message.Contents))
	for _, content := range message.Contents {
		media, ok := content.(*underlying.MediaContent)
		switch {
		case ok && media.MediaType.Image():
			contents = append(contents, m.render(ctx, media, pixels, "attached by the user")...)
		case ok && media.MediaType.Document():
			contents = append(contents, m.renderDocument(ctx, media, documents))
		default:
			contents = append(contents, content)
		}
	}

	return &underlying.Message{ID: message.ID, Role: message.Role, Contents: contents}
}

func (m *MediaMiddleware) rewriteAssistant(
	ctx context.Context,
	message *underlying.Message,
	pixels map[*underlying.MediaContent]struct{},
) (*underlying.Message, *underlying.Message) {
	if len(mediaOf(message)) == 0 {
		return message, nil
	}

	stubbed := make(underlying.MessageContents, 0, len(message.Contents))
	lifted := make(underlying.MessageContents, 0)
	for _, content := range message.Contents {
		media, ok := content.(*underlying.MediaContent)
		if !ok || !media.MediaType.Image() {
			stubbed = append(stubbed, content)
			continue
		}

		if _, ok := pixels[media]; ok {
			stubbed = append(
				stubbed,
				underlying.NewTextContent(fmt.Sprintf("[image id=%s]", mediaLabel(media))),
			)
			lifted = append(lifted, m.render(ctx, media, pixels, "generated by the assistant above")...)
			continue
		}

		stubbed = append(stubbed, m.placeholder(media))
	}

	stubbedMessage := &underlying.Message{ID: message.ID, Role: message.Role, Contents: stubbed}
	if len(lifted) == 0 {
		return stubbedMessage, nil
	}

	return stubbedMessage, &underlying.Message{
		ID:       message.ID + "-media",
		Role:     underlying.RoleUser,
		Contents: lifted,
	}
}

// liftToolMedia renders the images of the tool results as a user message; the tool result text already names
// the media ids, so images outside the budget are left out.
func (m *MediaMiddleware) liftToolMedia(
	ctx context.Context,
	message *underlying.Message,
	pixels map[*underlying.MediaContent]struct{},
) *underlying.Message {
	lifted := make(underlying.MessageContents, 0)
	for _, content := range message.Contents {
		result, ok := content.(*underlying.ToolResultContent)
		if !ok {
			continue
		}

		for _, media := range result.Media {
			if _, ok := pixels[media]; ok {
				origin := fmt.Sprintf("generated by the %s tool", result.Name)
				lifted = append(lifted, m.render(ctx, media, pixels, origin)...)
			}
		}
	}

	if len(lifted) == 0 {
		return nil
	}

	return &underlying.Message{ID: message.ID + "-media", Role: underlying.RoleUser, Contents: lifted}
}

// render returns a label and the resolved image when the image is in the budget, a placeholder otherwise.
func (m *MediaMiddleware) render(
	ctx context.Context,
	media *underlying.MediaContent,
	pixels map[*underlying.MediaContent]struct{},
	origin string,
) underlying.MessageContents {
	if _, ok := pixels[media]; !ok {
		return underlying.MessageContents{m.placeholder(media)}
	}

	resolved, err := m.resolver.Resolve(ctx, media)
	if err != nil || resolved == nil {
		return underlying.MessageContents{
			underlying.NewTextContent(fmt.Sprintf("[image id=%s: no longer available]", mediaLabel(media))),
		}
	}

	return underlying.MessageContents{
		underlying.NewTextContent(fmt.Sprintf("[image id=%s, %s]", mediaLabel(media), origin)),
		resolved,
	}
}

// renderDocument returns the content of a document attachment: a markdown file as text, a pdf in the budget as
// the resolved document. Unlike an image, no id label goes with it, as no tool takes a document; the file name
// is carried by the content itself. A document the model does not get is named in a text placeholder.
func (m *MediaMiddleware) renderDocument(
	ctx context.Context,
	media *underlying.MediaContent,
	documents map[*underlying.MediaContent]struct{},
) underlying.MessageContent {
	name := documentName(media)
	if media.MediaType == underlying.MediaTypePDF {
		if _, ok := documents[media]; !ok {
			return underlying.NewTextContent(fmt.Sprintf("[document: %s]", name))
		}
	}

	resolved, err := m.resolver.Resolve(ctx, media)
	if err != nil || resolved == nil || len(resolved.Data) == 0 {
		return underlying.NewTextContent(fmt.Sprintf("[document: %s, no longer available]", name))
	}

	if media.MediaType == underlying.MediaTypeMarkdown {
		return underlying.NewTextContent(
			fmt.Sprintf("<document name=%q>\n%s\n</document>", name, resolved.Data),
		)
	}

	return resolved
}

func documentName(media *underlying.MediaContent) string {
	if media.Name != "" {
		return media.Name
	}

	return mediaLabel(media)
}

func (m *MediaMiddleware) placeholder(media *underlying.MediaContent) underlying.MessageContent {
	if media.Alt == "" {
		return underlying.NewTextContent(fmt.Sprintf("[image id=%s]", mediaLabel(media)))
	}

	return underlying.NewTextContent(fmt.Sprintf("[image id=%s: %s]", mediaLabel(media), media.Alt))
}

func mediaLabel(media *underlying.MediaContent) string {
	if id, ok := media.MediaID(); ok {
		return id
	}

	return "inline"
}

func hasDocuments(messages []*underlying.Message) bool {
	for _, message := range messages {
		if len(documentsOf(message)) > 0 {
			return true
		}
	}

	return false
}

func hasMedia(messages []*underlying.Message) bool {
	for _, message := range messages {
		if len(mediaOf(message)) > 0 {
			return true
		}
	}

	return false
}
