// Package raven speaks the generation api of the apiserver (POST /api/v1/generations): an LLM-level api that
// generates text and images with the provider the server picks for the model. The request is
// underlying.GenerateRequest as it is. The media of a request are inline, an http(s) url, or a reference of the
// media library of the user, which the server resolves; the images it generates are saved into that library
// and returned as references. The wire types are shared by the client (Provider) and the server handler.
package raven

import (
	"errors"

	"github.com/taichu-lang/raven-agents/generative/underlying"
)

// Event names of a streamed generation. A chunk event carries an underlying.ResponseChunk. The stream ends with
// either a done event, which comes after a final chunk, or an error event carrying a StreamError: a stream
// without them was interrupted.
const (
	EventChunk = "chunk"
	EventDone  = "done"
	EventError = "error"
)

// ErrNoMessage is a generation that ended without the message of the model.
var ErrNoMessage = errors.New("the model returned no message")

// GenerateResponse is the response of a generation that is not streamed. Usage is nil when the provider does
// not report it.
type GenerateResponse struct {
	Message      *underlying.Message      `json:"message"`
	Usage        *underlying.UsageContent `json:"usage,omitzero"`
	FinishReason string                   `json:"finish_reason,omitzero"`
}

// StreamError reports the failure of a streamed generation.
type StreamError struct {
	Message string `json:"message"`
}

// Collect reads the stream of a generation into its response.
func Collect(stream underlying.ResponseStream) (*GenerateResponse, error) {
	response := &GenerateResponse{}
	for chunk, err := range stream {
		if err != nil {
			return nil, err
		}

		switch chunk.Type {
		case underlying.ResponseChunkTypeUsage:
			for _, content := range chunk.Contents {
				if usage, ok := content.(*underlying.UsageContent); ok {
					response.Usage = usage
				}
			}

		case underlying.ResponseChunkTypeFinal:
			message := chunk.Message
			response.Message = &message
			response.FinishReason = chunk.FinishReason
		}
	}

	if response.Message == nil {
		return nil, ErrNoMessage
	}

	return response, nil
}

// chunks returns the response as a stream delivers it: the usage, then the final chunk.
func (r *GenerateResponse) chunks() ([]*underlying.ResponseChunk, error) {
	if r.Message == nil {
		return nil, ErrNoMessage
	}

	chunks := make([]*underlying.ResponseChunk, 0, 2)
	if r.Usage != nil {
		chunks = append(chunks, &underlying.ResponseChunk{
			Type:     underlying.ResponseChunkTypeUsage,
			Role:     underlying.RoleAssistant,
			Contents: underlying.MessageContents{r.Usage},
		})
	}

	return append(chunks, &underlying.ResponseChunk{
		Message:      *r.Message,
		Type:         underlying.ResponseChunkTypeFinal,
		FinishReason: r.FinishReason,
	}), nil
}
