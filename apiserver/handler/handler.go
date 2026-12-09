package handler

import (
	"context"

	"github.com/gin-gonic/gin"
	"github.com/taichu-lang/raven-agents/apiserver/application"
	"github.com/taichu-lang/raven-agents/apiserver/configs"
	"github.com/taichu-lang/raven-agents/apiserver/handler/middlewares"
	"github.com/taichu-lang/raven-agents/apiserver/infrastructure"
	"github.com/taichu-lang/raven-agents/mcp"
)

func NewChatService(
	cfg *configs.Config,
	store *infrastructure.Store,
	mcpManager *mcp.Manager,
	catalogs configs.ModelCatalogSlice,
) *application.ChatService {
	mcpService, err := application.NewMCPService(store.MCP, mcpManager, cfg.MCP.CredentialKey)
	if err != nil {
		panic(err)
	}

	media, err := application.NewMediaService(context.Background(), cfg.Media, store.Media)
	if err != nil {
		panic(err)
	}

	generator := application.NewDefaultGenerativeRouter(cfg, catalogs)
	chatService := application.NewChatService(cfg, store.Conversation, mcpService, generator, media)
	return chatService
}

func AddRouters(
	router *gin.Engine,
	cfg *configs.Config,
	catalogs configs.ModelCatalogSlice,
	store *infrastructure.Store,
	chatService *application.ChatService,
	mcpManager *mcp.Manager,
) error {
	// Registered on the engine so that preflight OPTIONS requests, which match no route, still pass through it.
	router.Use(middlewares.CORS())
	group := router.Group("/api/v1")

	modelHandler := NewModelHandler(catalogs)
	modelHandler.AddRouters(group)

	chatHandler := NewChatHandler(chatService)
	chatHandler.AddRouters(group)

	mediaHandler := NewMediaHandler(chatService.Media())
	mediaHandler.AddRouters(group)

	skillService := application.NewSkillService(store.Skill)
	skillHandler := NewSkillHandler(skillService)
	skillHandler.AddRouters(group)

	return nil
}
