package gemini

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/taichu-lang/raven-agents/generative/underlying"
	"github.com/taichu-lang/raven-agents/tool"
	"google.golang.org/genai/interactions/models/interactions"
)

// summaryHeader prefixes a compaction summary when rendered as user text.
const summaryHeader = "[context summary]\n"

// thoughtID marks a ReasoningContent made from a thought step, whose signature is stored in EncryptedContent.
// Only those are sent back: the reasoning of another model carries a payload Gemini cannot validate.
const thoughtID = "gemini_thought"

// noToolsFound answers a tool search without hits.
const noToolsFound = "no tools matched the query"

func (p *Provider) newInteraction(
	input *underlying.GenerateRequest,
) (*interactions.CreateModelInteraction, error) {
	steps := make([]interactions.Step, 0, len(input.Messages))
	for _, message := range input.Messages {
		converted, err := stepsFrom(message)
		if err != nil {
			return nil, err
		}

		steps = append(steps, converted...)
	}

	params := &interactions.CreateModelInteraction{
		Model:  interactions.Model(p.modelID()),
		Input:  new(interactions.NewInteractionsInput(steps)),
		Stream: new(input.Stream),
		// The whole history is sent on every call, so nothing needs to be kept on the server.
		Store: new(false),
	}

	if p.options.Instructions != "" {
		params.SystemInstruction = new(p.options.Instructions)
	}

	config := &interactions.GenerationConfig{}
	// The thoughts are only summarized on demand.
	if p.options.Catalog.Reasoning {
		config.ThinkingSummaries = new(interactions.ThinkingSummariesAuto)
	}

	if input.GenerationConfig != nil {
		if effort := p.options.Catalog.ReasoningEffort(input.GenerationConfig.ReasoningLevel); effort != "" {
			config.ThinkingLevel = new(interactions.ThinkingLevel(effort))
		}

		if input.GenerationConfig.MaxOutputTokens > 0 {
			config.MaxOutputTokens = new(int(input.GenerationConfig.MaxOutputTokens))
		}
	}

	if config.ThinkingSummaries != nil || config.ThinkingLevel != nil || config.MaxOutputTokens != nil {
		params.GenerationConfig = config
	}

	format := input.GetTextResponseFormat()
	if format != nil {
		schema, err := schemaToMap(format.Schema)
		if err != nil {
			return nil, fmt.Errorf("gemini: output schema: %w", err)
		}

		params.ResponseFormat = new(interactions.NewCreateModelInteractionResponseFormat(
			interactions.NewResponseFormat(interactions.TextResponseFormat{
				MimeType: new(interactions.TextResponseFormatMimeTypeApplicationJSON),
				Schema:   schema,
			}),
		))
	}

	tools, err := toolsFrom(input.Tools)
	if err != nil {
		return nil, err
	}

	params.Tools = tools
	return params, nil
}

func stepsFrom(message *underlying.Message) ([]interactions.Step, error) {
	switch message.Role {
	case underlying.RoleUser:
		return stepsFromUser(message.Contents)
	case underlying.RoleAssistant:
		return stepsFromAssistant(message.Contents)
	case underlying.RoleTool:
		return stepsFromTool(message.Contents)
	default:
		return nil, fmt.Errorf("gemini: unsupported message role %q", message.Role)
	}
}

func stepsFromUser(contents underlying.MessageContents) ([]interactions.Step, error) {
	parts := make([]interactions.Content, 0, len(contents))
	for _, content := range contents {
		switch c := content.(type) {
		case *underlying.TextContent:
			if c.Text != "" {
				parts = append(parts, textPart(c.Text))
			}

		case *underlying.SummaryContent:
			parts = append(parts, textPart(summaryHeader+c.Text))

		case *underlying.MediaContent:
			if part, ok := mediaPart(c); ok {
				parts = append(parts, part)
			}

		default:
			return nil, unsupportedContent(content)
		}
	}

	if len(parts) == 0 {
		return nil, nil
	}

	return []interactions.Step{interactions.NewStep(interactions.UserInputStep{Content: parts})}, nil
}

// stepsFromAssistant keeps the order of the contents: a thought step comes right before the output or the
// call it led to.
func stepsFromAssistant(contents underlying.MessageContents) ([]interactions.Step, error) {
	steps := make([]interactions.Step, 0, len(contents))
	for _, content := range contents {
		switch c := content.(type) {
		case *underlying.TextContent:
			if c.Text != "" {
				steps = append(steps, interactions.NewStep(interactions.ModelOutputStep{
					Content: []interactions.Content{textPart(c.Text)},
				}))
			}

		case *underlying.ReasoningContent:
			if c.ID != thoughtID || c.EncryptedContent == "" {
				continue
			}

			thought := interactions.ThoughtStep{Signature: new(c.EncryptedContent)}
			if c.Summary != "" {
				thought.Summary = []interactions.ThoughtSummaryContent{
					interactions.NewThoughtSummaryContent(interactions.TextContent{Text: c.Summary}),
				}
			}

			steps = append(steps, interactions.NewStep(thought))

		case *underlying.ToolCallContent:
			steps = append(steps, functionCallStep(c.ID, c.Name, c.Arguments))

		// A client-executed tool search is a function call of the search tool.
		case *underlying.ToolSearchCallContent:
			steps = append(
				steps,
				functionCallStep(c.CallID, underlying.ToolSearchToolName, string(c.Arguments)),
			)

		// The media middleware lifts the images of assistant messages into a user message, so an image left
		// here is dropped rather than failing the request.
		case *underlying.MediaContent:

		default:
			return nil, unsupportedContent(content)
		}
	}

	return steps, nil
}

func stepsFromTool(contents underlying.MessageContents) ([]interactions.Step, error) {
	steps := make([]interactions.Step, 0, len(contents))
	for _, content := range contents {
		switch c := content.(type) {
		case *underlying.ToolResultContent:
			result := interactions.FunctionResultStep{
				CallID: c.ToolCallID,
				Result: interactions.NewFunctionResultStepResultUnion(c.Result),
			}
			if c.Name != "" {
				result.Name = new(c.Name)
			}
			if c.IsError {
				result.IsError = new(true)
			}

			steps = append(steps, interactions.NewStep(result))

		case *underlying.ToolSearchResultContent:
			result, err := toolSearchResult(c.Tools)
			if err != nil {
				return nil, err
			}

			steps = append(steps, interactions.NewStep(interactions.FunctionResultStep{
				CallID: c.CallID,
				Name:   new(underlying.ToolSearchToolName),
				Result: result,
			}))

		default:
			return nil, unsupportedContent(content)
		}
	}

	return steps, nil
}

// toolSearchResult carries the definitions of the tools found, which makes them callable without being declared
// in the tools of the request.
func toolSearchResult(tools []*underlying.ToolDefinition) (interactions.FunctionResultStepResultUnion, error) {
	if len(tools) == 0 {
		return interactions.NewFunctionResultStepResultUnion(noToolsFound), nil
	}

	found := make([]interactions.FunctionResultSubcontent, 0, len(tools))
	for _, definition := range tools {
		function, err := functionFrom(definition.Name, definition.Description, definition.InputSchema)
		if err != nil {
			return interactions.FunctionResultStepResultUnion{}, err
		}

		found = append(found, interactions.NewFunctionResultSubcontent(*function))
	}

	return interactions.NewFunctionResultStepResultUnion(found), nil
}

func unsupportedContent(content underlying.MessageContent) error {
	return fmt.Errorf("gemini: unsupported message content %q", content.Kind())
}

func textPart(text string) interactions.Content {
	return interactions.NewContent(interactions.TextContent{Text: text})
}

// mediaPart converts an image or a resolved pdf; ok is false for any other media, ex: a media library reference
// the media middleware did not resolve.
func mediaPart(c *underlying.MediaContent) (part interactions.Content, ok bool) {
	switch {
	case c.MediaType.Image():
		return imagePart(c)

	case c.MediaType == underlying.MediaTypePDF && len(c.Data) > 0:
		return interactions.NewContent(interactions.DocumentContent{
			Data:     new(base64.StdEncoding.EncodeToString(c.Data)),
			MimeType: new(interactions.DocumentContentMimeTypeApplicationPdf),
		}), true

	default:
		return part, false
	}
}

// imagePart sends the bytes of an image as base64 in data, and the url of a remote image in uri. The model can
// only fetch http(s) urls: a media library reference is resolved to its bytes by the media middleware before.
func imagePart(c *underlying.MediaContent) (part interactions.Content, ok bool) {
	image := interactions.ImageContent{MimeType: new(interactions.ImageContentMimeType(c.MediaType))}
	switch {
	case len(c.Data) > 0:
		image.Data = new(base64.StdEncoding.EncodeToString(c.Data))

	case strings.HasPrefix(c.URI, "https://"), strings.HasPrefix(c.URI, "http://"):
		image.URI = &c.URI

	default:
		return part, false
	}

	return interactions.NewContent(image), true
}

func functionCallStep(id, name, arguments string) interactions.Step {
	return interactions.NewStep(interactions.FunctionCallStep{
		ID:        id,
		Name:      name,
		Arguments: argumentsFrom(name, arguments),
	})
}

// argumentsFrom decodes the arguments of a past call into the object the api requires. The call was already
// answered, so arguments that are not an object are dropped rather than failing the whole conversation.
func argumentsFrom(name, raw string) map[string]any {
	arguments := make(map[string]any)
	if strings.TrimSpace(raw) == "" {
		return arguments
	}

	// Keep the numbers as they were written: an int64 id does not fit a float64.
	decoder := json.NewDecoder(bytes.NewReader([]byte(raw)))
	decoder.UseNumber()
	if err := decoder.Decode(&arguments); err != nil || arguments == nil {
		slog.Warn(
			"tool call arguments are not an object, dropped",
			"provider",
			"gemini",
			"tool",
			name,
			"err",
			err,
		)
		return make(map[string]any)
	}

	return arguments
}

// toolsFrom declares the tools to the model. The tool carrying the reserved name underlying.ToolSearchToolName
// is declared as the native client-executed tool search, so that the model can call the tools it finds.
func toolsFrom(tools []tool.SchemaTool) ([]interactions.Tool, error) {
	declared := make([]interactions.Tool, 0, len(tools))
	for _, t := range tools {
		function, err := functionFrom(t.Name(), t.Description(), t.InSchema())
		if err != nil {
			return nil, err
		}

		if t.Name() == underlying.ToolSearchToolName {
			declared = append(declared, interactions.NewTool(interactions.ToolSearch{
				Execution:   new(interactions.ExecutionClient),
				Name:        function.Name,
				Description: function.Description,
				Parameters:  function.Parameters,
			}))
			continue
		}

		declared = append(declared, interactions.NewTool(*function))
	}

	return declared, nil
}

func functionFrom(name, description string, schema *jsonschema.Schema) (*interactions.Function, error) {
	function := &interactions.Function{Name: &name}
	if description != "" {
		function.Description = &description
	}

	if schema != nil {
		parameters, err := schemaToMap(schema)
		if err != nil {
			return nil, fmt.Errorf("gemini: schema of tool %q: %w", name, err)
		}

		function.Parameters = parameters
	}

	return function, nil
}

func schemaToMap(schema *jsonschema.Schema) (map[string]any, error) {
	data, err := json.Marshal(schema)
	if err != nil {
		return nil, err
	}

	var result map[string]any
	if err := json.Unmarshal(data, &result); err != nil {
		return nil, err
	}

	return result, nil
}
