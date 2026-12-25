package handler

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/taichu-lang/raven-agents/apiserver/domain"
	"github.com/taichu-lang/raven-agents/generative/raven"
	"github.com/taichu-lang/raven-agents/generative/underlying"
)

// scriptedGenerator answers with the chunks, then the error if any.
type scriptedGenerator struct {
	chunks []*underlying.ResponseChunk
	err    error
	code   domain.ApiCode
}

func (g *scriptedGenerator) Generate(
	context.Context,
	int64,
	*underlying.GenerateRequest,
) (underlying.ResponseStream, domain.ApiCode, error) {
	if g.code != domain.ApiCodeSuccess {
		return nil, g.code, g.err
	}

	return func(yield func(*underlying.ResponseChunk, error) bool) {
		for _, chunk := range g.chunks {
			if !yield(chunk, nil) {
				return
			}
		}

		if g.err != nil {
			yield(nil, g.err)
		}
	}, domain.ApiCodeSuccess, nil
}

func newGenerationServer(t *testing.T, generator Generator) *httptest.Server {
	t.Helper()
	gin.SetMode(gin.TestMode)
	engine := gin.New()
	NewGenerationHandler(generator).AddRouters(engine.Group("/api/v1"))
	server := httptest.NewServer(engine)
	t.Cleanup(server.Close)
	return server
}

func textChunk(kind underlying.ResponseChunkType, text string) *underlying.ResponseChunk {
	return &underlying.ResponseChunk{
		ID: "m1", Type: kind, Role: underlying.RoleAssistant,
		Contents: underlying.MessageContents{underlying.NewTextContent(text)},
	}
}

func usageChunk() *underlying.ResponseChunk {
	return &underlying.ResponseChunk{
		Type: underlying.ResponseChunkTypeUsage, Role: underlying.RoleAssistant,
		Contents: underlying.MessageContents{&underlying.UsageContent{Input: 3, Output: 4, Total: 7}},
	}
}

// The raven provider gets from the handler the chunks the server generated, streamed or not.
func TestGenerationReachesTheRavenProvider(t *testing.T) {
	final := textChunk(underlying.ResponseChunkTypeFinal, "a <b>\nc")
	final.FinishReason = underlying.FinishReasonDone
	chunks := []*underlying.ResponseChunk{
		textChunk(underlying.ResponseChunkTypeDelta, "a <b>"), usageChunk(), final,
	}
	server := newGenerationServer(t, &scriptedGenerator{chunks: chunks})
	provider := raven.NewProvider(&underlying.ProviderOptions{
		BaseURL: server.URL + "/api", Catalog: &underlying.Catalog{ID: "m"},
	})

	for stream, want := range map[bool]string{true: "delta usage final", false: "usage final"} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			got := make([]string, 0)
			var last *underlying.ResponseChunk
			for chunk, err := range provider.Generate(t.Context(), &underlying.GenerateRequest{Stream: stream}) {
				if err != nil {
					t.Fatal(err)
				}
				got, last = append(got, string(chunk.Type)), chunk
			}

			if strings.Join(got, " ") != want {
				t.Errorf("chunks = %v, want %s", got, want)
			}

			if last.ID != "m1" || last.Contents.CollectText() != "a <b>\nc" ||
				last.FinishReason != underlying.FinishReasonDone {
				t.Errorf("final = %+v", last)
			}
		})
	}
}

func TestGenerationFailures(t *testing.T) {
	upstream := errors.New("upstream is down")
	tests := []struct {
		name      string
		generator *scriptedGenerator
		body      string
		status    int
		want      string
	}{
		{"malformed", &scriptedGenerator{}, `{"messages":[{"contents":[{"type":"x"}]}]}`, 400, "unknown type"},
		{
			"invalid",
			&scriptedGenerator{code: domain.ApiCodeInput, err: errors.New("no model")},
			`{}`,
			400,
			"no model",
		},
		{
			"unavailable model",
			&scriptedGenerator{code: domain.ApiCodeResourceUnavailable, err: errors.New("not available")},
			`{}`, 503, "not available",
		},
		{"upstream", &scriptedGenerator{err: upstream}, `{}`, 502, "upstream is down"},
		{"no message", &scriptedGenerator{}, `{}`, 502, raven.ErrNoMessage.Error()},
		{
			"streamed upstream",
			&scriptedGenerator{err: upstream},
			`{"stream":true}`,
			200,
			"event:error\ndata:{\"message\":\"upstream is down\"}",
		},
		{"streamed without message", &scriptedGenerator{}, `{"stream":true}`, 200, "event:error\n"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			gin.SetMode(gin.TestMode)
			engine := gin.New()
			NewGenerationHandler(test.generator).AddRouters(engine.Group("/api/v1"))

			recorder := httptest.NewRecorder()
			engine.ServeHTTP(recorder, httptest.NewRequest(
				http.MethodPost, "/api/v1/generations", strings.NewReader(test.body)))
			body := recorder.Body.String()
			if recorder.Code != test.status || !strings.Contains(body, test.want) ||
				strings.Contains(body, "event:done") {
				t.Errorf("answer = %d %s, want %d %q", recorder.Code, body, test.status, test.want)
			}
		})
	}
}
