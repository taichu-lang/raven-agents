package agent

import (
	"context"
	"errors"
	"strings"

	"github.com/taichu-lang/raven-agents/generative"
	"github.com/taichu-lang/raven-agents/generative/underlying"
	"github.com/taichu-lang/raven-agents/pkg/database"
	"github.com/taichu-lang/raven-agents/pkg/event"
)

// ImageInput is the user's input of an image turn.
type ImageInput struct {
	Prompt string

	// Images are the source images, in order: the mask applies to the first one. Empty edits the latest image
	// generated in the conversation, if any, or creates a new image.
	Images []*underlying.MediaContent

	// Mask is an optional PNG of the first image's size; alpha 0 marks the region to edit. It is a guide of
	// this request only, so it is not part of the conversation.
	Mask *underlying.MediaContent

	// AspectRatio is "1:1", "3:2" or "2:3"; empty lets the model decide.
	AspectRatio string
}

// newImageRunner builds the image model of the agent, nil for a text model.
func newImageRunner(options *AgentOptions) *generative.ImageRunner {
	if options.Generator.Catalog.Kind() != underlying.ModelKindImage {
		return nil
	}

	return generative.NewImageRunner(options.Generator, options.Media, options.Middlewares...)
}

// RunImage runs an image turn: a single call of the image model, without tools, skills or compaction. The
// conversation records the prompt and the source images as the user message, and the generated images as the
// assistant message.
func (a *Agent) RunImage(ctx context.Context, input *ImageInput) error {
	if a.image == nil {
		return errors.New("the agent runs a text model, use RunText")
	}

	request := &underlying.ImageRequest{
		Prompt:      strings.TrimSpace(input.Prompt),
		Images:      input.Images,
		Mask:        input.Mask,
		AspectRatio: input.AspectRatio,
	}

	// A follow-up without images refines the latest generated image; the user message keeps what the user sent.
	if len(request.Images) == 0 && request.Mask == nil {
		request.Images = generative.LatestGeneratedImage(a.contextManager.Messages)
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

func (a *Agent) generateImage(ctx context.Context, request *underlying.ImageRequest) error {
	a.State.Iterations++
	a.onEvent(ctx, event.SourceTypeAgent, event.EventIterationStart, a.State.Iterations)
	a.onEvent(ctx, event.SourceTypeAgent, event.EventLLMStart, a.contextManager.Messages)

	output, err := a.image.Generate(ctx, request)
	if err != nil {
		a.onEvent(ctx, event.SourceTypeAgent, event.EventLLMError, err)
		return err
	}

	// Like the text loop, the usage comes before the completion.
	if output.Usage != nil {
		a.State.TokenUsage += output.Usage.Total
		a.onEvent(ctx, event.SourceTypeAgent, event.EventLLMUsage, output.Usage)
	}

	a.checkpoint(ctx, []*underlying.Message{output.Message})
	a.onEvent(ctx, event.SourceTypeAgent, event.EventLLMComplete, output.Message)
	a.onEvent(ctx, event.SourceTypeAgent, event.EventIterationEnd, nil)
	return nil
}
