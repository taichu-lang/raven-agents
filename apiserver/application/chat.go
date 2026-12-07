package application

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"path"
	"strconv"

	"github.com/google/uuid"
	"github.com/taichu-lang/raven-agents/agent"
	"github.com/taichu-lang/raven-agents/agent/skill"
	"github.com/taichu-lang/raven-agents/apiserver/configs"
	"github.com/taichu-lang/raven-agents/apiserver/domain"
	"github.com/taichu-lang/raven-agents/apiserver/infrastructure"
	"github.com/taichu-lang/raven-agents/generative/underlying"
	"github.com/taichu-lang/raven-agents/pkg/event"
	"github.com/taichu-lang/raven-agents/pkg/webcrawler"
	"github.com/taichu-lang/raven-agents/sandbox"
	"github.com/taichu-lang/raven-agents/sandbox/local"
	"github.com/taichu-lang/raven-agents/tool"
)

const EventConversationStart = "conversation.start"

type GenerativeProviderRouter interface {
	// Pick defined the provider discovery, ctx is the request context, which can be used to add customized
	// strategy.
	Pick(ctx context.Context, model string) *underlying.ProviderOptions
}

type ChatService struct {
	cfg             *configs.Config
	logger          *slog.Logger
	store           *infrastructure.ConversationStore
	skillsDir       string
	sandboxProvider sandbox.Provider
	models          map[string]*underlying.Catalog
	mcp             *MCPService
	router          GenerativeProviderRouter
	prompt          *PromptTemplate
}

func NewChatService(
	cfg *configs.Config,
	store *infrastructure.ConversationStore,
	mcpService *MCPService,
	router GenerativeProviderRouter,
) *ChatService {
	prompt := NewPromptTemplate(cfg.Prompt.TitleGen)

	return &ChatService{
		cfg:             cfg,
		logger:          slog.With("service", "chat"),
		store:           store,
		skillsDir:       path.Join(cfg.AppDir, ".agents", "skills"),
		sandboxProvider: local.NewProvider(),
		mcp:             mcpService,
		router:          router,
		prompt:          prompt,
	}
}

// Chat runs one turn of the conversation in the background and returns the stream of events it
// produces. The channel is closed once the turn is over, so the caller can simply range over it.
//
// The caller must keep receiving until the channel is closed, or cancel ctx. Both unblock the agent:
// the bus pushes back on a producer whose subscriber stopped reading, and only a cancelled ctx lets
// that producer give up.
func (s *ChatService) Chat(
	ctx context.Context,
	req *domain.ChatRequest,
	userID int64,
) (<-chan *event.Event, error) {
	if req.Model == "" {
		req.Model = s.cfg.DefaultModel
	}

	provider := s.router.Pick(ctx, req.Model)
	if provider == nil {
		return nil, fmt.Errorf("model [%s] does not support", req.Model)
	}

	c, err := s.store.Get(ctx, req.ConversationID)
	if err != nil {
		return nil, fmt.Errorf("database error: %w", err)
	}

	if c == nil {
		c = &infrastructure.ConversationModel{
			ConversationID: req.ConversationID,
			UserID:         userID,
		}
		if err := s.store.Create(ctx, c); err != nil {
			return nil, fmt.Errorf("database error: %w", err)
		}
	}

	bus := event.NewMemoryBus()
	subscription := bus.Subscribe()

	titleGen := s.genConversationTitle(ctx, c, req.Text, req.Model, bus)
	options := &agent.AgentOptions{
		Name:            fmt.Sprintf("main-#%d", c.ID),
		UserID:          strconv.FormatInt(userID, 10),
		ConversationID:  req.ConversationID,
		Store:           s.store.GetUnderlying(),
		LLM:             provider,
		SkillDirs:       []string{s.skillsDir},
		SandboxProvider: s.sandboxProvider,
	}
	if s.cfg.WebCrawler != nil {
		options.Crawler = webcrawler.NewCrawler(s.cfg.WebCrawler)
	}

	// Plugins installed on the request context contribute their LLM middlewares; the chat service stays unaware
	// of what they are.
	mc := &agent.MiddlewareContext{
		UserID:         userID,
		ConversationID: req.ConversationID,
		Model:          req.Model,
	}
	for _, source := range agent.MiddlewareSourcesFromContext(ctx) {
		options.Middlewares = append(options.Middlewares, source.WithMiddlewares(ctx, mc)...)
	}

	// The MCP tools are deferred: they are dispatch-able by name and found through the tool search, but never
	// advertised in the tools param. They are registered before the agent is built, as the tool search entry is
	// broadcast only while the registry has deferred tools.
	registry := tool.NewToolRegistry(nil)
	if s.mcp != nil {
		servers, tools := s.mcp.Resolve(ctx, userID)
		options.MCPServers = servers
		for _, t := range tools {
			registry.RegisterDeferred(t)
		}
	}

	a := agent.New(bus, registry, options)

	skills := s.resolveSkills(req.Metadata.Skills)
	go func() {
		// Unsubscribing closes the channel, which ends the consumer's receive loop.
		defer func() {
			titleGen.wait()
			bus.Unsubscribe(subscription.ID)
		}()
		runErr := s.runTurn(ctx, a, req, skills)
		if runErr != nil {
			// Report the failure down the stream so that it keeps its place in the order of the events the
			// consumer has already seen. ctx is detached because the failure is usually the cancellation
			// itself, and the event would then be dropped by the bus.
			bus.Emit(context.WithoutCancel(ctx), &event.Event{
				ID:      uuid.NewString(),
				Source:  event.SourceTypeRuntime,
				Name:    event.EventRuntimeError,
				Payload: runErr,
			})
		}

		// Shutdown still has to drain the tracer and close the store, which ctx being already cancelled
		// would skip.
		if err := a.Shutdown(context.WithoutCancel(ctx)); err != nil {
			slog.Warn("failed to shutdown agent", "conversation_id", req.ConversationID, "err", err)
		}
	}()

	return subscription.Channel, nil
}

func (s *ChatService) resolveSkills(skills []skill.Skill) []string {
	names := make([]string, 0, len(skills))
	for _, selected := range skills {
		names = append(names, selected.Name)
	}

	return names
}

// runTurn starts a new turn from the user's text, or resumes the paused one with the answers to the
// question the model asked.
func (s *ChatService) runTurn(
	ctx context.Context,
	a *agent.Agent,
	req *domain.ChatRequest,
	skills []string,
) error {
	if req.Resume != nil {
		answers, err := json.Marshal(req.Resume.Answers)
		if err != nil {
			return err
		}

		return a.Resume(ctx, []*underlying.ToolResultContent{
			underlying.NewToolResultContent(req.Resume.ID, req.Resume.Name, string(answers), false),
		})
	}

	messages := make([]*underlying.Message, 0, 1+len(skills))
	messages = append(messages, underlying.NewMessage(
		underlying.RoleUser,
		underlying.MessageContents{
			underlying.NewTextContent(s.renderUserInput(req)),
		},
	))
	for _, skill := range skills {
		messages = append(messages, underlying.NewMessage(
			underlying.RoleUser,
			underlying.MessageContents{
				underlying.NewUnresolvedSkillContent(skill),
			},
		))
	}

	return a.Run(ctx, messages)
}

func (s *ChatService) renderUserInput(req *domain.ChatRequest) string {
	if len(req.Metadata.Selections) == 0 {
		return req.Text
	}

	if prompt, err := s.prompt.RenderSelection(req.Text, req.Metadata.Selections); err != nil {
		s.logger.Error(
			"failed to render prompt for user selections",
			"err",
			err,
			"selections",
			req.Metadata.Selections,
		)
		return req.Text
	} else {
		return prompt
	}
}
