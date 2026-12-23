package agent

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/taichu-lang/raven-agents/generative"
	"github.com/taichu-lang/raven-agents/generative/underlying"
	"github.com/taichu-lang/raven-agents/pkg/database"
	"github.com/taichu-lang/raven-agents/pkg/event"
	"github.com/taichu-lang/raven-agents/tool"
	"github.com/taichu-lang/raven-agents/tool/functool"
)

const ToolNameImageGeneration string = "image_generation"

// maxToolSourceImages bounds the images one call of the image tool may reference.
const maxToolSourceImages = 4

// Aspect ratios accepted by image generation. They map onto the standard sizes of the image providers.
const (
	ImageAspectRatioSquare    = "1:1"
	ImageAspectRatioLandscape = "3:2"
	ImageAspectRatioPortrait  = "2:3"
)

var imageAspectRatios = []string{ImageAspectRatioSquare, ImageAspectRatioLandscape, ImageAspectRatioPortrait}

// ValidImageAspectRatio reports whether ratio is one of the supported aspect ratios.
func ValidImageAspectRatio(ratio string) bool {
	return slices.Contains(imageAspectRatios, ratio)
}

// ImageOptions configures image generation.
type ImageOptions struct {
	// Model is the image model of the image generation tool in chat mode; nil leaves the tool out. In image
	// mode the image model is AgentOptions.LLM.
	Model *underlying.ProviderOptions

	// Middlewares wrap the calls of the tool's image model, ex: metering priced for the image model. The
	// AgentOptions middlewares belong to the main model.
	Middlewares []generative.Middleware

	// AspectRatio is the aspect ratio picked by the user in image mode; empty lets the model decide.
	AspectRatio string
}

// MediaOutput is implemented by tool outputs carrying media: the agent attaches them to the tool result.
type MediaOutput interface {
	ToolMedia() []*underlying.MediaContent
}

// newRunner builds the runner of the agent with the middleware chain of the model's modality. Text models use
// the conversation media middleware and structured output validation; image models use the image media
// middleware, which resolves the source references and saves the generated images.
func newRunner(options *AgentOptions) *generative.Runner {
	middlewares := make([]generative.Middleware, 0, len(options.Middlewares)+2)
	if options.Generator.Catalog.Kind() == underlying.ModelKindImage {
		middlewares = append(middlewares, options.Middlewares...)
		middlewares = append(middlewares, generative.NewImageMediaMiddleware(options.Media))
		return generative.NewRunner(options.Generator, middlewares...)
	}

	middlewares = append(middlewares, generative.NewStructuredOutputMiddleware())
	if options.Media != nil {
		budget := generative.MediaBudget{}
		if options.Generator.Catalog.AcceptsImage() {
			budget.Images = generative.DefaultMediaBudget
		}

		if options.Generator.Catalog.AcceptsPDF() {
			budget.PDFs = generative.DefaultDocumentBudget
		}

		middlewares = append(middlewares, generative.NewMediaMiddleware(options.Media, budget))
	}

	middlewares = append(middlewares, options.Middlewares...)
	return generative.NewRunner(options.Generator, middlewares...)
}

// compactionMiddlewares are the middlewares of the compaction call: the summary only needs the text, so the
// media are replaced by their placeholders.
func compactionMiddlewares(options *AgentOptions) []generative.Middleware {
	if options.Media == nil {
		return options.Middlewares
	}

	media := generative.NewMediaMiddleware(options.Media, generative.MediaBudget{})
	return append([]generative.Middleware{media}, options.Middlewares...)
}

// Definition of builtin `image_generation` tool.

type ImageGenerationInput struct {
	Prompt      string   `json:"prompt"                jsonschema:"Detailed description of the image to create, or of the changes to make when editing. Write it self-contained: the image model does not see the conversation."`
	AspectRatio string   `json:"aspect_ratio,omitzero" jsonschema:"Aspect ratio of the image: '1:1' (square), '3:2' (landscape) or '2:3' (portrait). Defaults to '1:1'."`
	SourceMedia []string `json:"source_media,omitzero" jsonschema:"Ids of images to edit or use as references, ex: med_... as shown next to the images. Omit to create a new image."`
}

type ImageGenerationOutput struct {
	Images []string `json:"images"`
	Prompt string   `json:"prompt"`

	media []*underlying.MediaContent
}

func (o *ImageGenerationOutput) ToolMedia() []*underlying.MediaContent {
	return o.media
}

// NewImageGenerationTool creates the builtin `image_generation` tool of chat mode. It runs the image model
// through the same image runner as image mode.
func NewImageGenerationTool(media underlying.MediaStore, options *ImageOptions) tool.FuncTool {
	middlewares := append([]generative.Middleware{}, options.Middlewares...)
	middlewares = append(middlewares, generative.NewImageMediaMiddleware(media))
	runner := generative.NewRunner(options.Model, middlewares...)

	imageTool, err := functool.New(functool.Config{
		Name:        ToolNameImageGeneration,
		Description: prompts[ToolNameImageGeneration],
	}, func(ctx context.Context, input ImageGenerationInput) (*ImageGenerationOutput, error) {
		if input.AspectRatio != "" && !ValidImageAspectRatio(input.AspectRatio) {
			return nil, fmt.Errorf(
				"unsupported aspect ratio %q, use one of %v", input.AspectRatio, imageAspectRatios)
		}

		if len(input.SourceMedia) > maxToolSourceImages {
			return nil, fmt.Errorf(
				"at most %d source images, got %d", maxToolSourceImages, len(input.SourceMedia))
		}

		contents := underlying.MessageContents{underlying.NewTextContent(input.Prompt)}
		for _, id := range input.SourceMedia {
			// Loaded here rather than by the middleware: it checks the id belongs to the user, and gives the
			// media type.
			source, err := media.Load(ctx, id)
			if err != nil {
				return nil, fmt.Errorf("source image %s: %w", id, err)
			}

			if source == nil {
				return nil, fmt.Errorf("source image %s not found", id)
			}

			contents = append(contents, source)
		}

		request := &underlying.GenerateRequest{
			Messages: []*underlying.Message{underlying.NewMessage(underlying.RoleUser, contents)},
			ResponseFormat: []*underlying.ResponseFormat{{
				Type:        underlying.ResponseFormatImage,
				AspectRatio: input.AspectRatio,
			}},
		}

		output := &ImageGenerationOutput{
			Prompt: input.Prompt,
			Images: make([]string, 0),
		}
		for chunk, err := range runner.Run(ctx, request) {
			if err != nil {
				return nil, err
			}

			if chunk.Type != underlying.ResponseChunkTypeFinal {
				continue
			}

			for _, content := range chunk.Contents {
				if reference, ok := content.(*underlying.MediaContent); ok {
					id, _ := reference.MediaID()
					output.Images = append(output.Images, id)
					output.media = append(output.media, reference)
				}
			}
		}

		if len(output.Images) == 0 {
			return nil, errors.New("the image model returned no image")
		}

		return output, nil
	})
	if err != nil {
		panic(err)
	}

	return imageTool
}

// --- image generation ---

// RunImage runs an image turn: a single call of the image model, without tools, skills or compaction. The
// request carries the prompt, the source images and the optional mask in its user message, and the output
// options in its image response format. The media middleware resolves its references in place, so the caller
// must not reuse it.
//
// The conversation records the messages of the request without the mask, and the generated images as the
// assistant message.
func (a *Agent) RunImage(ctx context.Context, request *underlying.GenerateRequest) error {
	if len(request.Messages) == 0 {
		return errors.New("image request: a user message is required")
	}

	messages := make([]*underlying.Message, 0, len(request.Messages))
	for _, message := range request.Messages {
		messages = append(messages, withoutMask(message))
	}

	return a.runTurn(ctx, messages, func(ctx context.Context) error {
		if err := a.generateImage(ctx, request); err != nil {
			a.State.Status = database.TurnStatusFailed
			return err
		}

		a.State.Status = database.TurnStatusDone
		return nil
	})
}

// withoutMask copies the message without the mask, which is a guide of one request only. The contents are never
// shared with the message: the image media middleware replaces the references of the request with their bytes
// in place, and those must not reach the conversation.
func withoutMask(message *underlying.Message) *underlying.Message {
	contents := make(underlying.MessageContents, 0, len(message.Contents))
	for _, content := range message.Contents {
		if media, ok := content.(*underlying.MediaContent); ok && media.IsMask() {
			continue
		}

		contents = append(contents, content)
	}

	return &underlying.Message{ID: message.ID, Role: message.Role, Contents: contents}
}

func (a *Agent) generateImage(ctx context.Context, request *underlying.GenerateRequest) error {
	a.State.Iterations++
	a.onEvent(ctx, event.SourceTypeAgent, event.EventIterationStart, a.State.Iterations)
	a.onEvent(ctx, event.SourceTypeAgent, event.EventLLMStart, a.contextManager.Messages)

	var assistant *underlying.Message
	for chunk, err := range a.runner.Run(ctx, request) {
		if err != nil {
			a.onEvent(ctx, event.SourceTypeAgent, event.EventLLMError, err)
			return err
		}

		switch chunk.Type {
		case underlying.ResponseChunkTypeUsage:
			usage, _ := chunk.Contents[0].(*underlying.UsageContent)
			if usage != nil {
				a.State.TokenUsage += usage.Total
				a.onEvent(ctx, event.SourceTypeAgent, event.EventLLMUsage, usage)
			}

		case underlying.ResponseChunkTypeFinal:
			assistant = a.State.onFinalChunk(chunk)
		}
	}

	if assistant == nil {
		err := errors.New("image generation ended without a final message")
		a.onEvent(ctx, event.SourceTypeAgent, event.EventLLMError, err)
		return err
	}

	a.checkpoint(ctx, []*underlying.Message{assistant})
	a.onEvent(ctx, event.SourceTypeAgent, event.EventLLMComplete, assistant)
	a.onEvent(ctx, event.SourceTypeAgent, event.EventIterationEnd, nil)
	return nil
}
