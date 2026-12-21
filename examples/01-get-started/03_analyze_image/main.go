package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"

	"github.com/taichu-lang/raven-agents/agent"
	"github.com/taichu-lang/raven-agents/generative"
	"github.com/taichu-lang/raven-agents/generative/underlying"
)

func main() {
	agent.UseJsonLog(agent.WithLoggerLevel("debug"))

	model := generative.NewRunner(&underlying.ProviderOptions{
		ApiKey:  os.Getenv("OPENAI_APIKEY"),
		ChatURL: fmt.Sprintf("%s/v1/responses", os.Getenv("OPENAI_API")),
		Catalog: &underlying.Catalog{
			ID: "gpt-6-astra",
		},
	})

	image := "<your_image_file>"
	imageData, err := os.ReadFile(image)
	if err != nil {
		slog.Error("failed to load image", "err", err)
		return
	}

	for chunk, err := range model.Run(
		context.Background(),
		&underlying.GenerateRequest{
			Messages: []*underlying.Message{
				{
					ID:   "0",
					Role: underlying.RoleUser,
					Contents: underlying.MessageContents{
						underlying.NewTextContent("what's in this image?"),
					},
				},
				{
					ID:   "1",
					Role: underlying.RoleUser,
					Contents: underlying.MessageContents{
						underlying.NewMediaContentFromData(underlying.MediaTypeImageJPG, imageData),
					},
				},
			},
			Stream: true,
		},
	) {
		if err != nil {
			slog.Error("something wrong", "err", err)
			return
		}

		for range chunk.Contents {
		}
	}
}
