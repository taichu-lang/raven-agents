package claude

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/taichu-lang/raven-agents/generative/underlying"
)

func TestRequestEndpointAndCredentials(t *testing.T) {
	t.Setenv("ANTHROPIC_AUTH_TOKEN", "server-secret")

	var path, key, authorization string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path, key, authorization = r.URL.Path, r.Header.Get("X-Api-Key"), r.Header.Get("Authorization")
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"id":"m1","type":"message","role":"assistant","stop_reason":"end_turn",
			"content":[{"type":"text","text":"Hello"}],"usage":{"input_tokens":1,"output_tokens":2}}`)
	}))
	defer server.Close()

	provider := NewProvider(&underlying.ProviderOptions{
		ApiKey:  "key",
		BaseURL: server.URL + "/gateway",
		Catalog: &underlying.Catalog{ID: "claude-model"},
	})
	request := &underlying.GenerateRequest{Messages: []*underlying.Message{
		underlying.NewMessage(underlying.RoleUser, underlying.MessageContents{underlying.NewTextContent("hi")}),
	}}

	var text string
	for chunk, err := range provider.Generate(t.Context(), request) {
		if err != nil {
			t.Fatal(err)
		}

		if chunk.Type == underlying.ResponseChunkTypeFinal {
			text = chunk.Contents.CollectText()
		}
	}

	if path != "/gateway/v1/messages" || key != "key" || text != "Hello" {
		t.Fatalf("path = %q, key = %q, text = %q", path, key, text)
	}

	if authorization != "" {
		t.Fatalf("the credentials of the environment were sent: %q", authorization)
	}
}
