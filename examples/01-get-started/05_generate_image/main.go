package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/taichu-lang/raven-agents/agent"
	"github.com/taichu-lang/raven-agents/generative"
	"github.com/taichu-lang/raven-agents/generative/openai"
	"github.com/taichu-lang/raven-agents/generative/underlying"
)

type imageResult struct {
	Contents underlying.MessageContents
	Usage    *underlying.UsageContent
}

func main() {
	agent.UseJsonLog(agent.WithLoggerLevel("debug"))

	ctx := context.Background()
	provider := openai.NewProvider(&underlying.ProviderOptions{
		ApiKey:       os.Getenv("OPENAI_APIKEY"),
		ImageGenURL:  fmt.Sprintf("%s/v1/images/generations", os.Getenv("OPENAI_API")),
		ImageEditURL: fmt.Sprintf("%s/v1/images/edits", os.Getenv("OPENAI_API")),
		Catalog: &underlying.Catalog{
			ID: "gpt-image-2.5-flare",
			Modalities: underlying.Modalities{
				Input:  []string{"text", "image"},
				Output: []string{"image"},
			},
		},
	})

	dir, err := os.MkdirTemp("", "raven-image-")
	if err != nil {
		slog.Error("failed to create output directory", "err", err)
		return
	}
	defer slog.Info("images are kept in", "dir", dir)

	// Text-to-image.
	generated, err := generate(
		ctx,
		provider,
		dir,
		"generated.png",
		"A red panda sipping tea on a mountain cliff at dawn",
		nil,
		&underlying.ResponseFormat{
			Type:    underlying.ResponseFormatImage,
			Size:    underlying.ImageSizeSquare,
			Quality: underlying.ImageQualityMedium,
			Format:  underlying.ImageFormatPNG,
		},
	)
	if err != nil {
		slog.Error("generation failed", "err", err)
		return
	}

	// Edit the generated image: source images travel as bytes in the request.
	edited, err := generate(ctx, provider, dir, "edited.png", "Recolor the scene in a warm sunset palette",
		generated.Contents, &underlying.ResponseFormat{
			Type: underlying.ResponseFormatImage,
			Size: underlying.ImageSizeLandscape,
		})
	if err != nil {
		slog.Error("editing failed", "err", err)
		return
	}

	// Feed the result back to a chat model as vision input.
	vision := generative.NewRunner(&underlying.ProviderOptions{
		ApiKey:  os.Getenv("OPENAI_APIKEY"),
		ChatURL: fmt.Sprintf("%s/v1/responses", os.Getenv("OPENAI_API")),
		Catalog: &underlying.Catalog{ID: "gpt-6-astra"},
	})
	feedbackContents := underlying.MessageContents{
		underlying.NewTextContent("Describe the edited image in one sentence."),
	}
	feedbackContents = append(feedbackContents, edited.Contents...)
	feedback := underlying.NewMessage(underlying.RoleUser, feedbackContents)
	for chunk, err := range vision.Run(ctx, &underlying.GenerateRequest{
		Messages: []*underlying.Message{feedback},
	}) {
		if err != nil {
			slog.Error("vision feedback failed", "err", err)
			return
		}

		if chunk.Type == underlying.ResponseChunkTypeFinal {
			slog.Info("vision feedback", "text", chunk.Contents.CollectText())
		}
	}
}

// generate consumes the image stream, saves the first final image into dir/name and returns the result.
func generate(
	ctx context.Context,
	provider *openai.Provider,
	dir string,
	name string,
	prompt string,
	sources underlying.MessageContents,
	format *underlying.ResponseFormat,
) (*imageResult, error) {
	contents := underlying.MessageContents{underlying.NewTextContent(prompt)}
	contents = append(contents, sources...)
	request := &underlying.GenerateRequest{
		Messages:       []*underlying.Message{underlying.NewMessage(underlying.RoleUser, contents)},
		ResponseFormat: []*underlying.ResponseFormat{format},
	}

	var result *imageResult
	for chunk, err := range provider.Generate(ctx, request) {
		if err != nil {
			return nil, err
		}

		switch chunk.Type {
		case underlying.ResponseChunkTypeUsage:
			usage, _ := chunk.Contents[0].(*underlying.UsageContent)
			if result == nil {
				result = &imageResult{}
			}
			result.Usage = usage

		case underlying.ResponseChunkTypeFinal:
			if result == nil {
				result = &imageResult{}
			}
			result.Contents = chunk.Contents
		}
	}

	if result == nil || len(result.Contents) == 0 {
		slog.Error("stream ended without a result", "request", name)
		return nil, nil
	}

	image, ok := result.Contents[0].(*underlying.MediaContent)
	if !ok {
		return nil, fmt.Errorf("unexpected result type %T", result.Contents[0])
	}

	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, image.Data, 0o600); err != nil {
		return nil, err
	}

	if result.Usage != nil {
		slog.Info("image saved", "path", path, "usage", result.Usage.Total)
	}

	return result, nil
}
