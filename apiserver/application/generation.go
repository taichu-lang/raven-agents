package application

import (
	"context"
	"errors"
	"fmt"
	"log/slog"

	"github.com/taichu-lang/raven-agents/apiserver/domain"
	"github.com/taichu-lang/raven-agents/generative"
	"github.com/taichu-lang/raven-agents/generative/underlying"
)

// GenerationService is the generation api, see package raven: an LLM-level api for a client that runs the agent
// loop elsewhere (ex: the local agent of the desktop) and holds no key of its own. It generates as a chat turn
// does, without the agent loop, the tools and the conversation.
type GenerationService struct {
	router GenerativeProviderRouter
	media  *MediaService
	logger *slog.Logger
}

// NewGenerationService builds the service. The media library is required: the references of the requests are
// resolved from it, and the generated images are saved into it.
func NewGenerationService(router GenerativeProviderRouter, media *MediaService) *GenerationService {
	return &GenerationService{
		router: router,
		media:  media,
		logger: slog.With("service", "generation"),
	}
}

// Generate returns the stream of the generation, which runs as it is read. The stream is only set with
// ApiCodeSuccess: ApiCodeInput is an invalid request, whose cause is the error, and ApiCodeResourceUnavailable
// a model without provider.
func (s *GenerationService) Generate(
	ctx context.Context,
	userID int64,
	request *underlying.GenerateRequest,
) (underlying.ResponseStream, domain.ApiCode, error) {
	if err := request.Validate(); err != nil {
		return nil, domain.ApiCodeInput, err
	}

	provider := s.router.Pick(ctx, request.Model)
	if provider == nil {
		s.logger.Warn("model is not available", "model", request.Model)
		return nil, domain.ApiCodeResourceUnavailable, fmt.Errorf("model %q is not available", request.Model)
	}

	kind := provider.Catalog.Kind()
	if err := validateForKind(request, kind); err != nil {
		return nil, domain.ApiCodeInput, err
	}

	// The instructions are the caller's, even when there are none: the ones of the server are for its own
	// conversations.
	options := *provider
	options.Instructions = request.Instructions

	runner := generative.NewRunner(
		&options,
		s.media.ForUser(userID, ""),
		middlewaresOf(ctx, userID, "", request.Model, kind)...,
	)

	return runner.Run(ctx, request), domain.ApiCodeSuccess, nil
}

// validateForKind checks what the request asks against the kind of its model, before anything is billed.
func validateForKind(request *underlying.GenerateRequest, kind underlying.ModelKind) error {
	if kind != underlying.ModelKindImage {
		if request.GetImageResponseFormat() != nil {
			return errors.New("a text model does not support the image response format")
		}

		return nil
	}

	if request.GetTextResponseFormat() != nil {
		return errors.New("an image model does not support the text response format")
	}

	if request.Stream {
		return errors.New("an image model does not stream")
	}

	if sources, _ := request.Images(); len(sources) > generative.MaxSourceImages {
		return fmt.Errorf("at most %d source images, got %d", generative.MaxSourceImages, len(sources))
	}

	return request.ValidateImage()
}
