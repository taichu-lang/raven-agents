package agent

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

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

// ImageInput is the user's input of an image turn.
type ImageInput struct {
	Prompt string

	// Images are the source images, in order: the mask applies to the first one. Empty edits the latest image
	// generated in the conversation, if any, or creates a new image.
	Images []*underlying.MediaContent

	// Mask is an optional PNG of the first image's size; alpha 0 marks the region to edit. It is a guide of
	// this request only, so it is not part of the conversation.
	Mask *underlying.MediaContent

	// AspectRatio is "1:1", "3:2", "2:3", "4:3", "3:4", "16:9" or "9:16". Empty is "1:1" for a new image, while
	// an edit lets the model decide, so that the source image is not reframed.
	AspectRatio string

	// Quality trades the quality of the image for the time it takes; empty uses the default of the model.
	Quality underlying.ImageQuality
}

// RunImage runs an image turn: a single call of the image model, without tools, skills or compaction. The
// conversation records the prompt and the source images as the user message, and the generated images as the
// assistant message.
func (a *Agent) RunImage(ctx context.Context, input *ImageInput) error {
	sources := input.Images
	// A follow-up without images refines the latest generated image; the user message keeps what the user sent.
	if len(sources) == 0 && input.Mask == nil {
		sources = generative.LatestGeneratedImage(a.contextManager.Messages)
	}

	aspectRatio := input.AspectRatio
	if aspectRatio == "" && len(sources) == 0 {
		aspectRatio = ImageAspectRatioSquare
	}

	requestContents := underlying.MessageContents{underlying.NewTextContent(strings.TrimSpace(input.Prompt))}
	for _, source := range sources {
		requestContents = append(requestContents, source)
	}
	if input.Mask != nil {
		mask := *input.Mask
		mask.Metadata = &underlying.MediaMetadata{ReferenceType: underlying.MediaReferenceMask}
		requestContents = append(requestContents, &mask)
	}

	request := &underlying.GenerateRequest{
		Messages: []*underlying.Message{underlying.NewMessage(underlying.RoleUser, requestContents)},
		ResponseFormat: []*underlying.ResponseFormat{{
			Type:        underlying.ResponseFormatImage,
			AspectRatio: aspectRatio,
			Quality:     input.Quality,
		}},
	}

	contents := underlying.MessageContents{underlying.NewTextContent(input.Prompt)}
	for _, image := range input.Images {
		contents = append(contents, image)
	}

	message := underlying.NewMessage(underlying.RoleUser, contents)
	return a.runTurn(ctx, []*underlying.Message{message}, func(ctx context.Context) error {
		if err := a.generateImage(ctx, request); err != nil {
			a.State.Status = database.TurnStatusFailed
			return err
		}

		a.State.Status = database.TurnStatusDone
		return nil
	})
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
