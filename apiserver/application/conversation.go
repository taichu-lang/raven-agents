package application

import (
	"context"
	"fmt"
	"sync"

	"github.com/google/uuid"
	"github.com/taichu-lang/raven-agents/apiserver/domain"
	"github.com/taichu-lang/raven-agents/apiserver/infrastructure"
	"github.com/taichu-lang/raven-agents/generative"
	"github.com/taichu-lang/raven-agents/generative/underlying"
	"github.com/taichu-lang/raven-agents/pkg/database"
	"github.com/taichu-lang/raven-agents/pkg/event"
)

type TitleGeneration struct {
	done sync.WaitGroup
}

// GetConversations returns one cursor page of the conversations of a user, the most recently created first.
// from is the id of the last item of the previous page, zero starts from the latest.
func (s *ChatService) GetConversations(
	ctx context.Context,
	userID, from, limit int64,
) ([]domain.Conversation, error) {
	if limit <= 0 {
		limit = domain.DefaultPaginationSize
	}

	if from < 0 {
		from = 0
	}

	models, err := s.store.List(ctx, userID, from, limit)
	if err != nil {
		return nil, fmt.Errorf("database error: %w", err)
	}

	items := make([]domain.Conversation, 0, len(models))
	for _, model := range models {
		items = append(items, domain.ConversationFromModel(model))
	}

	return items, nil
}

func (s *ChatService) GetConversation(
	ctx context.Context,
	conversationID string,
) (*domain.ConversationView, error) {
	cm, err := s.store.Get(ctx, conversationID)
	if cm != nil {
		tm, err := s.store.GetTurns(ctx, conversationID)
		if err != nil {
			return nil, err
		}

		mm, err := s.store.GetMessages(ctx, conversationID)
		if err != nil {
			return nil, err
		}

		// Group the messages under their turn; the rows arrive ordered by (turn_seq, id), so each group keeps
		// chronological order.
		messagesByTurn := make(map[int64][]*underlying.Message)
		grouped := make(map[int64][]database.MessageModel)
		for _, row := range mm {
			grouped[row.TurnSeq] = append(grouped[row.TurnSeq], row)
		}
		for seq, rows := range grouped {
			messages, err := database.FromMessageRows(rows)
			if err != nil {
				return nil, err
			}

			messagesByTurn[seq] = s.media.PresentMessages(ctx, messages)
		}

		view := &domain.ConversationView{
			Conversation: domain.ConversationFromModel(cm),
			Turns:        domain.TurnsFromModels(tm, messagesByTurn),
		}
		return view, nil
	}

	return nil, err
}

func (s *ChatService) createConversationIfAbsent(
	ctx context.Context,
	id string,
	userID int64,
) (*infrastructure.ConversationModel, error) {
	c, err := s.store.Get(ctx, id)
	if err != nil {
		return nil, err
	}

	if c == nil {
		c = &infrastructure.ConversationModel{
			ConversationID: id,
			UserID:         userID,
		}
		if err := s.store.Create(ctx, c); err != nil {
			return nil, err
		}
	}

	return c, nil
}

func (s *ChatService) NewTitleGeneration(
	ctx context.Context,
	c *infrastructure.ConversationModel,
	text string,
	bus event.Bus,
	provider *underlying.ProviderOptions,
) *TitleGeneration {
	gen := &TitleGeneration{}

	if c.Title == "" {
		gen.done.Add(1)
		prompt, err := s.prompt.RenderTitle(text)
		if err != nil {
			s.logger.Warn("failed to build prompt for title generation", "err", err)
			gen.done.Done()
			return gen
		}

		go func() {
			runner := generative.NewRunner(provider, nil)
			title := gen.generate(ctx, runner, prompt)
			if title != "" {
				if err := s.store.UpdateTitle(ctx, c.ID, title); err != nil {
					s.logger.Warn("database error", "err", err)
				}

				bus.Emit(ctx, &event.Event{
					ID:     uuid.NewString(),
					Source: event.SourceTypeAgent,
					Name:   EventConversationStart,
					Payload: &domain.Conversation{
						ID:             c.ID,
						ConversationID: c.ConversationID,
						Title:          title,
					},
				})
			}

			gen.done.Done()
		}()
	}

	return gen
}

func (g *TitleGeneration) generate(ctx context.Context, runner *generative.Runner, input string) string {
	var title string
	for chunk, err := range runner.Run(ctx, &underlying.GenerateRequest{Messages: []*underlying.Message{
		{
			ID:   uuid.NewString(),
			Role: underlying.RoleUser,
			Contents: underlying.MessageContents{
				underlying.NewTextContent(input),
			},
		},
	}}) {
		// Do not return here, i.e., do not break the stream iteration.
		if err == nil && chunk.Type == underlying.ResponseChunkTypeFinal {
			title = chunk.Contents.CollectText()
		}
	}

	return title
}

func (g *TitleGeneration) wait() {
	g.done.Wait()
}
