package application

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"strconv"

	"github.com/google/uuid"
	"github.com/taichu-lang/raven-agents/agent"
	"github.com/taichu-lang/raven-agents/agent/skill"
	"github.com/taichu-lang/raven-agents/apiserver/configs"
	"github.com/taichu-lang/raven-agents/apiserver/domain"
	"github.com/taichu-lang/raven-agents/apiserver/handler/middlewares"
	"github.com/taichu-lang/raven-agents/apiserver/infrastructure"
	"github.com/taichu-lang/raven-agents/generative"
	"github.com/taichu-lang/raven-agents/generative/underlying"
	"github.com/taichu-lang/raven-agents/pkg/event"
	"github.com/taichu-lang/raven-agents/pkg/webcrawler"
	"github.com/taichu-lang/raven-agents/sandbox"
	"github.com/taichu-lang/raven-agents/sandbox/local"
	"github.com/taichu-lang/raven-agents/tool"
)

const EventConversationStart = "conversation.start"

// maxAttachments bounds the media attached to one message.
const maxAttachments = 8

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
	media           *MediaService
}

func NewChatService(
	cfg *configs.Config,
	store *infrastructure.ConversationStore,
	mcpService *MCPService,
	router GenerativeProviderRouter,
	media *MediaService,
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
		media:           media,
	}
}

// Media returns the media library, nil when it is not configured.
func (s *ChatService) Media() *MediaService {
	return s.media
}

// Chat runs one turn of the conversation in the background and returns the stream of events it produces. The
// channel is closed once the turn is over, so the caller can simply range over it.
//
// The caller must keep receiving until the channel is closed, or cancel ctx. Both unblock the agent: the bus
// pushes back on a producer whose subscriber stopped reading, and only a cancelled ctx lets that producer give
// up.
//
// The channel is only set with ApiCodeSuccess. Any other code refuses the request before the turn starts, and
// the cause is logged here.
func (s *ChatService) Chat(
	ctx context.Context,
	req *domain.ChatRequest,
) (<-chan *event.Event, domain.ApiCode) {
	if req.Kind == underlying.ModelKindImage && s.media == nil {
		s.logger.Error("media store is required in image generation", "conversation", req.ConversationID)
		return nil, domain.ApiCodeResourceUnavailable
	}

	// Checked before anything is stored, so a refused request leaves no empty conversation behind.
	providerContext := s.prepareProviderContext(ctx, req)
	if err := providerContext.validate(); err != nil {
		s.logger.Error("model is not available", "err", err, "conversation", req.ConversationID)
		return nil, domain.ApiCodeResourceUnavailable
	}

	userID, _ := middlewares.UserIDFromContext(ctx)
	c, err := s.createConversationIfAbsent(ctx, req.ConversationID, userID)
	if err != nil {
		s.logger.Error("database error", "err", err, "conversation", req.ConversationID)
		return nil, domain.ApiCodeSystem
	}

	bus := event.NewMemoryBus()
	subscription := bus.Subscribe()

	// The title is always written by the chat model: an image model cannot write text.
	titleGen := s.NewTitleGeneration(ctx, c, req.Prompt, bus, providerContext.textProvider)
	options := &agent.AgentOptions{
		Name:           fmt.Sprintf("main-#%d", c.ID),
		UserID:         strconv.FormatInt(userID, 10),
		ConversationID: req.ConversationID,
		Store:          s.store.GetUnderlying(),
		Generator:      providerContext.MainProvider(),
		SkillDirs:      []string{s.skillsDir},
		// Plugins installed on the request context contribute their LLM middlewares; the chat service stays
		// unaware of what they are. They get the model that actually runs: the request may leave it out to use
		// the default one.
		Middlewares: s.middlewares(ctx, userID, req.ConversationID, providerContext.MainModel(), req.Kind),
	}

	// The tools only serve the chat model; the image model takes none.
	registry := tool.NewToolRegistry(nil)
	if req.Kind == underlying.ModelKindText {
		s.addChatTools(ctx, userID, options, registry)
	}

	if s.media != nil {
		options.Media = s.media.ForUser(userID, req.ConversationID)
	}

	a := agent.New(bus, registry, options)

	go func() {
		// Unsubscribing closes the channel, which ends the consumer's receive loop.
		defer func() {
			titleGen.wait()
			bus.Unsubscribe(subscription.ID)
		}()

		var err error
		switch req.Kind {
		case underlying.ModelKindText:
			err = s.handleTextTurn(ctx, a, req)
		case underlying.ModelKindImage:
			err = s.handleImageTurn(ctx, a, req)
		}

		if err != nil {
			// A cancelled turn is the user's choice, not a failure.
			if !errors.Is(err, context.Canceled) {
				s.logger.Error(
					"failed to run the turn",
					"kind",
					req.Kind,
					"err",
					err,
					"conversation",
					req.ConversationID,
				)
			}

			// Report the failure down the stream so that it keeps its place in the order of the events the
			// consumer has already seen. ctx is detached because the failure is usually the cancellation
			// itself, and the event would then be dropped by the bus.
			bus.Emit(context.WithoutCancel(ctx), &event.Event{
				ID:      uuid.NewString(),
				Source:  event.SourceTypeRuntime,
				Name:    event.EventRuntimeError,
				Payload: err,
			})
		}

		// Shutdown still has to drain the tracer and close the store, which ctx being already cancelled
		// would skip.
		if err := a.Shutdown(context.WithoutCancel(ctx)); err != nil {
			slog.Warn("failed to shutdown agent", "conversation_id", req.ConversationID, "err", err)
		}
	}()

	return subscription.Channel, domain.ApiCodeSuccess
}

// middlewares collects the LLM middlewares the plugins of the request contribute for the model.
func (s *ChatService) middlewares(
	ctx context.Context,
	userID int64,
	conversationID, model string,
	kind underlying.ModelKind,
) []generative.Middleware {
	mc := &agent.MiddlewareContext{
		UserID:         userID,
		ConversationID: conversationID,
		Model:          model,
		Kind:           kind,
	}

	middlewares := make([]generative.Middleware, 0)
	for _, source := range agent.MiddlewareSourcesFromContext(ctx) {
		middlewares = append(middlewares, source.WithMiddlewares(ctx, mc)...)
	}

	return middlewares
}

// addChatTools wires the execution tools of the chat model: sandbox, web crawler, and the MCP tools.
func (s *ChatService) addChatTools(
	ctx context.Context,
	userID int64,
	options *agent.AgentOptions,
	registry *tool.ToolRegistry,
) {
	options.SandboxProvider = s.sandboxProvider
	if s.cfg.WebCrawler != nil {
		options.Crawler = webcrawler.NewCrawler(s.cfg.WebCrawler)
	}

	// The MCP tools are deferred: they are dispatch-able by name and found through the tool search, but never
	// advertised in the tools param. They are registered before the agent is built, as the tool search entry is
	// broadcast only while the registry has deferred tools.
	if s.mcp != nil {
		servers, tools := s.mcp.Resolve(ctx, userID)
		options.MCPServers = servers
		for _, t := range tools {
			registry.RegisterDeferred(t)
		}
	}
}

func (s *ChatService) resolveSkills(skills []skill.Skill) []string {
	names := make([]string, 0, len(skills))
	for _, selected := range skills {
		names = append(names, selected.Name)
	}

	return names
}

// handleTextTurn starts a new turn from the user's text, or resumes the paused one with the answers to the
// question the model asked.
func (s *ChatService) handleTextTurn(
	ctx context.Context,
	a *agent.Agent,
	req *domain.ChatRequest,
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

	contents := underlying.MessageContents{underlying.NewTextContent(s.renderUserInput(req))}

	userID, _ := middlewares.UserIDFromContext(ctx)
	attachments, err := s.resolveAttachments(ctx, userID, req.Attachments)
	if err != nil {
		return err
	}

	for _, attachment := range attachments {
		contents = append(contents, attachment)
	}

	skills := s.resolveSkills(req.TextParams.Skills)
	messages := make([]*underlying.Message, 0, 1+len(skills))
	messages = append(messages, underlying.NewMessage(underlying.RoleUser, contents))
	for _, skill := range skills {
		messages = append(messages, underlying.NewMessage(
			underlying.RoleUser,
			underlying.MessageContents{
				underlying.NewUnresolvedSkillContent(skill),
			},
		))
	}

	return a.RunText(ctx, messages)
}

func (s *ChatService) renderUserInput(req *domain.ChatRequest) string {
	if len(req.TextParams.Selections) == 0 {
		return req.Prompt
	}

	if prompt, err := s.prompt.RenderSelection(req.Prompt, req.TextParams.Selections); err != nil {
		s.logger.Error(
			"failed to render prompt for user selections",
			"err",
			err,
			"selections",
			req.TextParams.Selections,
		)
		return req.Prompt
	} else {
		return prompt
	}
}

type ProviderContext struct {
	kind          underlying.ModelKind
	textModel     string
	textProvider  *underlying.ProviderOptions
	imageModel    string
	imageProvider *underlying.ProviderOptions
}

// MainModel returns the id of the model MainProvider serves.
func (p *ProviderContext) MainModel() string {
	if p.kind == underlying.ModelKindText {
		return p.textModel
	}

	return p.imageModel
}

func (p *ProviderContext) MainProvider() *underlying.ProviderOptions {
	if p.kind == underlying.ModelKindText {
		return p.textProvider
	}

	return p.imageProvider
}

// validate checks the models every turn needs: the main model, which runs it, and the text model, which writes
// the title of the conversation even in an image turn.
func (p *ProviderContext) validate() error {
	main := p.MainProvider()
	if main == nil {
		return fmt.Errorf("no provider serves the %s model %q", p.kind, p.MainModel())
	}

	if p.textProvider == nil {
		return fmt.Errorf("no provider serves the text model %q", p.textModel)
	}

	if kind := main.Catalog.Kind(); kind != p.kind {
		return fmt.Errorf("%q is of kind %q, not %q", p.MainModel(), kind, p.kind)
	}

	return nil
}

func (s *ChatService) prepareProviderContext(
	ctx context.Context,
	req *domain.ChatRequest,
) *ProviderContext {
	context := &ProviderContext{
		kind: req.Kind,
	}

	switch req.Kind {
	case underlying.ModelKindText:
		if req.Model == "" {
			context.textModel = s.cfg.DefaultTextModel
		} else {
			context.textModel = req.Model
		}

		context.imageModel = s.cfg.DefaultImageModel
	case underlying.ModelKindImage:
		if req.Model == "" {
			context.imageModel = s.cfg.DefaultImageModel
		} else {
			context.imageModel = req.Model
		}

		context.textModel = s.cfg.DefaultTextModel
	}

	context.imageProvider = s.router.Pick(ctx, context.imageModel)
	context.textProvider = s.router.Pick(ctx, context.textModel)
	return context
}

// handleImageTurn runs one call of the image model. The image model reads the text as its prompt, so it is
// passed as typed. The primary image goes first, as the mask applies to the first image, then the attachments
// as references.
func (s *ChatService) handleImageTurn(ctx context.Context, a *agent.Agent, req *domain.ChatRequest) error {
	userID, _ := middlewares.UserIDFromContext(ctx)
	input := &agent.ImageInput{
		Prompt:      req.Prompt,
		AspectRatio: req.ImageParams.AspectRatio,
		Quality:     req.ImageParams.Quality,
	}

	if req.ImageParams.Primary != "" {
		primary, err := s.media.Reference(ctx, userID, req.ImageParams.Primary)
		if err != nil {
			return err
		}

		if primary == nil {
			return errors.New("primary image not found")
		}

		if !primary.MediaType.Image() {
			return errors.New("the primary media must be an image")
		}

		input.Images = append(input.Images, primary)
	}

	attachments, err := s.resolveAttachments(ctx, userID, req.Attachments)
	if err != nil {
		return err
	}

	for _, attachment := range attachments {
		if !attachment.MediaType.Image() {
			return errors.New("only images can be attached in image mode")
		}
	}

	input.Images = append(input.Images, attachments...)
	if req.ImageParams.Mask != "" {
		if req.ImageParams.Primary == "" {
			return errors.New("mask image needs a primary image")
		}

		input.Mask, err = s.media.Reference(ctx, userID, req.ImageParams.Mask)
		if err != nil {
			return err
		}

		if input.Mask == nil {
			return errors.New("mask image not found")
		}

		if input.Mask.MediaType != underlying.MediaTypeImagePNG {
			return errors.New("mask image must be a png")
		}
	}

	return a.RunImage(ctx, input)
}

// resolveAttachments turns the attached media ids into message references; each media must belong to the user.
func (s *ChatService) resolveAttachments(
	ctx context.Context,
	userID int64,
	mediaIDs []string,
) ([]*underlying.MediaContent, error) {
	if len(mediaIDs) == 0 {
		return nil, nil
	}

	if s.media == nil {
		return nil, ErrMediaUnavailable
	}

	if len(mediaIDs) > maxAttachments {
		return nil, fmt.Errorf("at most %d attachments", maxAttachments)
	}

	references := make([]*underlying.MediaContent, 0, len(mediaIDs))
	for _, mediaID := range mediaIDs {
		reference, err := s.media.Reference(ctx, userID, mediaID)
		if err != nil {
			return nil, err
		}

		if reference == nil {
			return nil, fmt.Errorf("attachment %q not found", mediaID)
		}

		references = append(references, reference)
	}

	return references, nil
}

// PresentEvent returns the payload of a chat stream event as clients see it: the media references of its
// messages carry a signed url. The agent's own messages are left untouched.
func (s *ChatService) PresentEvent(e *event.Event) any {
	switch payload := e.Payload.(type) {
	case *underlying.Message:
		return s.media.PresentMessage(payload)
	case *event.TurnStartPayload:
		presented := *payload
		presented.Messages = s.media.PresentMessages(payload.Messages)
		return &presented
	default:
		return e.Payload
	}
}
