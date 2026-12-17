package handler

import (
	"errors"
	"io"
	"log/slog"
	"mime"
	"net/http"
	"strconv"

	"github.com/gin-gonic/gin"
	"github.com/taichu-lang/raven-agents/apiserver/application"
	"github.com/taichu-lang/raven-agents/apiserver/domain"
	"github.com/taichu-lang/raven-agents/apiserver/handler/middlewares"
	"github.com/taichu-lang/raven-agents/pkg/database"
)

// MediaContentPath is the route serving media content. It is authorized by the signature of the url rather than
// the auth header, so an auth middleware must let it through.
const MediaContentPath = "/api/v1/media/:id/content"

type MediaHandler struct {
	service *application.MediaService
	logger  *slog.Logger
}

// NewMediaHandler serves the media library; service is nil when the library is not configured, and the routes
// then answer 503.
func NewMediaHandler(service *application.MediaService) *MediaHandler {
	return &MediaHandler{service: service, logger: slog.With("handler", "media")}
}

func (h *MediaHandler) AddRouters(router *gin.RouterGroup) {
	router.POST("/media", h.upload)
	router.GET("/media", h.list)
	router.GET("/media/:id", h.get)
	router.DELETE("/media/:id", h.delete)
	router.GET("/media/:id/content", h.content)
}

func (h *MediaHandler) upload(c *gin.Context) {
	if !h.available(c) {
		return
	}

	file, err := c.FormFile("file")
	if err != nil {
		c.JSON(http.StatusBadRequest, domain.ApiCodeInput.WithError(err))
		return
	}

	body, err := file.Open()
	if err != nil {
		c.JSON(http.StatusBadRequest, domain.ApiCodeInput.WithError(err))
		return
	}
	defer body.Close()

	ctx := c.Request.Context()
	userID, _ := middlewares.UserIDFromContext(ctx)
	media, err := h.service.Upload(ctx, userID, body, file.Filename, c.PostForm("purpose"))
	if err != nil {
		h.fail(c, err)
		return
	}

	c.JSON(http.StatusOK, domain.ApiCodeSuccess.WithData(media))
}

func (h *MediaHandler) list(c *gin.Context) {
	if !h.available(c) {
		return
	}

	var request domain.MediaPageRequest
	if err := c.ShouldBindQuery(&request); err != nil {
		c.JSON(http.StatusBadRequest, domain.ApiCodeInput.WithError(err))
		return
	}

	ctx := c.Request.Context()
	userID, _ := middlewares.UserIDFromContext(ctx)
	page, err := h.service.List(ctx, userID, &request)
	if err != nil {
		h.fail(c, err)
		return
	}

	c.JSON(http.StatusOK, domain.ApiCodeSuccess.WithData(page))
}

func (h *MediaHandler) get(c *gin.Context) {
	if !h.available(c) {
		return
	}

	ctx := c.Request.Context()
	userID, _ := middlewares.UserIDFromContext(ctx)
	media, err := h.service.Get(ctx, userID, c.Param("id"))
	if err != nil {
		h.fail(c, err)
		return
	}

	c.JSON(http.StatusOK, domain.ApiCodeSuccess.WithData(media))
}

func (h *MediaHandler) delete(c *gin.Context) {
	if !h.available(c) {
		return
	}

	ctx := c.Request.Context()
	userID, _ := middlewares.UserIDFromContext(ctx)
	if err := h.service.Delete(ctx, userID, c.Param("id")); err != nil {
		h.fail(c, err)
		return
	}

	c.JSON(http.StatusOK, domain.ApiCodeSuccess.Empty())
}

// content streams the bytes of a media. A media never changes, so the response is cached for as long as the
// signed url is valid.
func (h *MediaHandler) content(c *gin.Context) {
	if !h.available(c) {
		return
	}

	object, err := h.service.Content(c.Request.Context(), c.Param("id"), c.Request.URL.Query())
	if err != nil {
		h.fail(c, err)
		return
	}
	defer object.Body.Close()

	c.Header("Cache-Control", "private, max-age=3600")
	c.Header("Content-Length", strconv.FormatInt(object.Size, 10))
	c.Header("Content-Type", object.ContentType)
	if object.Name != "" {
		// Inline, so a pdf opens in the browser viewer; the name is used when it is saved.
		c.Header(
			"Content-Disposition",
			mime.FormatMediaType("inline", map[string]string{"filename": object.Name}),
		)
	}
	c.Status(http.StatusOK)
	if _, err := io.Copy(c.Writer, object.Body); err != nil {
		h.logger.Warn("failed to stream media content", "media_id", c.Param("id"), "err", err)
	}
}

func (h *MediaHandler) available(c *gin.Context) bool {
	if h.service == nil {
		c.JSON(
			http.StatusServiceUnavailable,
			domain.ApiCodeResourceUnavailable.WithError(application.ErrMediaUnavailable),
		)
		return false
	}

	return true
}

func (h *MediaHandler) fail(c *gin.Context, err error) {
	switch {
	case errors.Is(err, database.ErrRecordNotFound):
		c.JSON(http.StatusNotFound, domain.ApiCodeInput.WithError(err))
	case errors.Is(err, application.ErrMediaURLInvalid):
		c.JSON(http.StatusForbidden, domain.ApiCodeInput.WithError(err))
	case errors.Is(err, application.ErrMediaTooLarge):
		c.JSON(http.StatusRequestEntityTooLarge, domain.ApiCodeInput.WithError(err))
	case errors.Is(err, application.ErrMediaUnsupported):
		c.JSON(http.StatusUnsupportedMediaType, domain.ApiCodeInput.WithError(err))
	default:
		h.logger.Error("media request failed", "err", err)
		c.JSON(http.StatusInternalServerError, domain.ApiCodeSystem.WithError(err))
	}
}
