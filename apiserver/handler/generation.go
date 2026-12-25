package handler

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/gin-gonic/gin"
	"github.com/taichu-lang/raven-agents/apiserver/domain"
	"github.com/taichu-lang/raven-agents/apiserver/handler/middlewares"
	"github.com/taichu-lang/raven-agents/generative/raven"
	"github.com/taichu-lang/raven-agents/generative/underlying"
)

// Generator starts the generations, see application.GenerationService.
type Generator interface {
	Generate(
		ctx context.Context,
		userID int64,
		request *underlying.GenerateRequest,
	) (underlying.ResponseStream, domain.ApiCode, error)
}

type GenerationHandler struct {
	generator Generator
	logger    *slog.Logger
}

func NewGenerationHandler(generator Generator) *GenerationHandler {
	return &GenerationHandler{
		generator: generator,
		logger:    slog.With("handler", "generation"),
	}
}

func (h *GenerationHandler) AddRouters(router *gin.RouterGroup) {
	router.POST("/generations", h.generate)
}

// generate answers with server-sent events when the request streams, with the whole response otherwise; see
// package raven for the protocol.
func (h *GenerationHandler) generate(c *gin.Context) {
	var request underlying.GenerateRequest
	if err := c.ShouldBindJSON(&request); err != nil {
		c.JSON(http.StatusBadRequest, domain.ApiCodeInput.WithError(err))
		return
	}

	ctx := c.Request.Context()
	userID, _ := middlewares.UserIDFromContext(ctx)
	stream, code, err := h.generator.Generate(ctx, userID, &request)
	switch code {
	case domain.ApiCodeSuccess:
	case domain.ApiCodeInput:
		c.JSON(http.StatusBadRequest, code.WithError(err))
		return
	case domain.ApiCodeResourceUnavailable:
		c.JSON(http.StatusServiceUnavailable, code.WithError(err))
		return
	default:
		c.JSON(http.StatusInternalServerError, code.Empty())
		return
	}

	if request.Stream {
		h.stream(c, request.Model, stream)
		return
	}

	response, err := raven.Collect(stream)
	if err != nil {
		h.logFailure(ctx, request.Model, err)
		c.JSON(http.StatusBadGateway, domain.ApiCodeSystem.WithError(err))
		return
	}

	c.JSON(http.StatusOK, response)
}

// stream sends the chunks as they come. It ends with a done event only after a final chunk, so the client can
// rely on having the message.
func (h *GenerationHandler) stream(c *gin.Context, model string, stream underlying.ResponseStream) {
	c.Header("Content-Type", "text/event-stream")
	c.Header("Cache-Control", "no-cache")
	c.Header("Connection", "keep-alive")
	c.Header("X-Accel-Buffering", "no")

	ctx := c.Request.Context()
	send := func(event string, payload any) {
		c.SSEvent(event, payload)
		c.Writer.Flush()
	}

	finished := false
	for chunk, err := range stream {
		if err != nil {
			h.logFailure(ctx, model, err)
			send(raven.EventError, &raven.StreamError{Message: err.Error()})
			return
		}

		finished = finished || chunk.Type == underlying.ResponseChunkTypeFinal
		send(raven.EventChunk, chunk)
	}

	if !finished {
		h.logFailure(ctx, model, raven.ErrNoMessage)
		send(raven.EventError, &raven.StreamError{Message: raven.ErrNoMessage.Error()})
		return
	}

	send(raven.EventDone, struct{}{})
}

// logFailure logs the failure of a generation, but the one of a client that left.
func (h *GenerationHandler) logFailure(ctx context.Context, model string, err error) {
	if ctx.Err() == nil {
		h.logger.Warn("generation failed", "model", model, "err", err)
	}
}
