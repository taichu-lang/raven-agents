package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"

	"github.com/google/uuid"
	"github.com/taichu-lang/raven-agents/agent"
	"github.com/taichu-lang/raven-agents/generative/underlying"
	"github.com/taichu-lang/raven-agents/pkg/database"
	"github.com/taichu-lang/raven-agents/pkg/event"
	"github.com/taichu-lang/raven-agents/pkg/observability"
	"github.com/taichu-lang/raven-agents/tool"
)

func main() {
	agent.UseJsonLog(agent.WithLoggerLevel("debug"))
	ctx := context.Background()
	tp, _ := observability.NewTracerProvider(ctx)
	defer tp.Shutdown(ctx)

	firstReceived := make(chan struct{}, 1)
	done := make(chan struct{}, 1)

	bus := event.NewMemoryBus()
	subscription := bus.Subscribe()
	defer bus.Unsubscribe(subscription.ID)

	go func() {
		count := 0
		for e := range subscription.Channel {
			if e.Name == event.EventLLMComplete {
				count++
				slog.Info("assistant message is accepted", "message", e.Payload)
				if count == 1 {
					firstReceived <- struct{}{}
				}

				if count == 2 {
					done <- struct{}{}
				}
			}
		}
	}()

	a := agent.New(bus, tool.NewToolRegistry(nil), &agent.AgentOptions{
		Name:           "postgres-store",
		UserID:         "user-0",
		ConversationID: "conv-1",
		Generator: &underlying.ProviderOptions{
			ApiKey:       os.Getenv("OPENAI_APIKEY"),
			ChatURL:      fmt.Sprintf("%s/v1/responses", os.Getenv("OPENAI_API")),
			Instructions: "You are a helpful assistant!",
			Catalog: &underlying.Catalog{
				ID: "gpt-4.1",
			},
		},
		StoreCfg: &database.StoreConfig{
			Postgres: &database.PostgresConfig{
				Address:  "localhost:15432",
				User:     "postgres",
				Password: "postgres",
				Database: "raven",
				Insecure: true,
			},
		},
	})

	if err := a.RunText(ctx, []*underlying.Message{
		{
			ID:   uuid.NewString(),
			Role: underlying.RoleUser,
			Contents: underlying.MessageContents{
				underlying.NewTextContent("Hi, i am leo"),
			},
		},
	}); err != nil {
		panic(err)
	}

	<-firstReceived
	if err := a.RunText(ctx, []*underlying.Message{
		{
			ID:   uuid.NewString(),
			Role: underlying.RoleUser,
			Contents: underlying.MessageContents{
				underlying.NewTextContent("Who am i?"),
			},
		},
	}); err != nil {
		panic(err)
	}

	<-done

	a.Shutdown(ctx)
}
