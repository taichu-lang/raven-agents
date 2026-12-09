package agent

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/taichu-lang/raven-agents/generative"
	"github.com/taichu-lang/raven-agents/generative/underlying"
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

// newGenerator builds the main model of the agent. In chat mode, the media middleware runs first, so the
// other middlewares (ex: metering) see the request as the provider does.
func newGenerator(options *AgentOptions) Generator {
	if options.Generator.Catalog.Kind() == underlying.ModelKindImage {
		return generative.NewImageRunner(options.Generator, options.Media, options.Middlewares...)
	}

	middlewares := options.Middlewares
	if options.Media != nil {
		budget := 0
		if options.Generator.Catalog.AcceptsImage() {
			budget = generative.DefaultMediaBudget
		}

		media := generative.NewMediaMiddleware(options.Media, budget)
		middlewares = append([]generative.Middleware{media}, middlewares...)
	}

	return generative.NewRunner(options.Generator, middlewares...)
}

// compactionMiddlewares are the middlewares of the compaction call: the summary only needs the text, so the
// media are replaced by their placeholders.
func compactionMiddlewares(options *AgentOptions) []generative.Middleware {
	if options.Media == nil {
		return options.Middlewares
	}

	media := generative.NewMediaMiddleware(options.Media, 0)
	return append([]generative.Middleware{media}, options.Middlewares...)
}

// generationOptions are the options of every iteration of the turn; they stay immutable during the turn. The
// image model takes no tools.
func (a *Agent) generationOptions() []underlying.WithGenOption {
	tools := a.ToolRegistry.Active()
	opts := make([]underlying.WithGenOption, 0, len(tools))
	for _, t := range tools {
		opts = append(opts, underlying.WithTool(t))
	}

	return opts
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
// through the same image runner as image mode, from a user message made of the prompt and the source images.
func NewImageGenerationTool(media underlying.MediaStore, options *ImageOptions) tool.FuncTool {
	runner := generative.NewImageRunner(options.Model, media, options.Middlewares...)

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
			// Loaded here rather than by the runner: it checks the id belongs to the user, and gives the media
			// type.
			source, err := media.Load(ctx, id)
			if err != nil {
				return nil, fmt.Errorf("source image %s: %w", id, err)
			}

			contents = append(contents, source)
		}

		messages := []*underlying.Message{underlying.NewMessage(underlying.RoleUser, contents)}
		image := &underlying.ImageGenOptions{AspectRatio: input.AspectRatio}
		for chunk, err := range runner.Run(ctx, messages, underlying.WithImageOptions(image)) {
			if err != nil {
				return nil, err
			}

			if chunk.Type != underlying.ResponseChunkTypeFinal {
				continue
			}

			output := &ImageGenerationOutput{
				Prompt: input.Prompt,
				Images: make([]string, 0, len(chunk.Contents)),
			}
			for _, content := range chunk.Contents {
				if reference, ok := content.(*underlying.MediaContent); ok {
					id, _ := reference.MediaID()
					output.Images = append(output.Images, id)
					output.media = append(output.media, reference)
				}
			}

			return output, nil
		}

		return nil, errors.New("the image model returned no image")
	})
	if err != nil {
		panic(err)
	}

	return imageTool
}
