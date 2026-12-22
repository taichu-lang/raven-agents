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

type Entities struct {
	Attributes []string `json:"attributes"`
	Colors     []string `json:"colors"`
	Animals    []string `json:"animals"`
}

func main() {
	agent.UseJsonLog(agent.WithLoggerLevel("debug"))

	model := generative.NewRunner(&underlying.ProviderOptions{
		ApiKey:       os.Getenv("OPENAI_APIKEY"),
		ChatURL:      fmt.Sprintf("%s/v1/responses", os.Getenv("OPENAI_API")),
		Instructions: "Extract entities from the input text",
		Catalog: &underlying.Catalog{
			ID: "gpt-6-astra",
		},
	}, generative.NewStructuredOutputMiddleware())

	name, format := underlying.WithTextOutputFormat[Entities]()
	if format == nil {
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
						underlying.NewTextContent("The quick brown fox jumps over the lazy dog with piercing blue eyes"),
					},
				},
			},
			ResponseFormat: []*underlying.ResponseFormat{
				{
					Type:   "text",
					Name:   name,
					Schema: format,
				},
			},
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
