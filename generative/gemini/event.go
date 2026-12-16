package gemini

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/google/uuid"
	"github.com/taichu-lang/raven-agents/generative/underlying"
	"google.golang.org/genai/interactions/models/interactions"
)

// step is one output step being received. Only the fields of its kind are set.
type step struct {
	kind interactions.StepType

	// text is the output of a model_output step, or the summary of a thought step.
	text      strings.Builder
	signature string

	callID string
	name   string
	// arguments are the ones the step started with; deltas, when there are any, replace them.
	arguments map[string]any
	deltas    strings.Builder
}

// accumulator collects the output of one generation, either from the stream events or from a whole interaction.
//
// The SDK resumes a generation stopped at the decode limit of a request with further requests, whose events
// follow on the same stream: each of them starts with interaction.created, numbers its steps from zero, and
// reports its own usage.
type accumulator struct {
	id    string
	steps []*step
	// current maps the step indexes of the current request.
	current map[int]*step

	usage  underlying.UsageContent
	status interactions.InteractionStatus
	err    error
}

func newAccumulator() *accumulator {
	return &accumulator{current: make(map[int]*step)}
}

// onEvent records a stream event and returns the delta chunk to display, nil when it carries no text.
func (a *accumulator) onEvent(event *interactions.InteractionSSEEvent) *underlying.ResponseChunk {
	switch {
	case event.InteractionCreatedEvent != nil:
		a.setID(event.InteractionCreatedEvent.Interaction.ID)
		a.current = make(map[int]*step)

	case event.StepStart != nil:
		s, ok := a.addStep(&event.StepStart.Step)
		if !ok {
			return nil
		}

		a.current[event.StepStart.Index] = s
		// A step may start with a part of its text.
		return a.deltaChunk(s, s.text.String())

	case event.StepDelta != nil:
		s, ok := a.current[event.StepDelta.Index]
		if !ok {
			return nil
		}

		return a.deltaChunk(s, s.onDelta(&event.StepDelta.Delta))

	case event.InteractionCompletedEvent != nil:
		interaction := &event.InteractionCompletedEvent.Interaction
		a.setID(interaction.ID)
		a.status = interactions.InteractionStatus(interaction.Status)
		a.addUsage(interaction.Usage)

	case event.ErrorEvent != nil:
		a.err = errorFrom(event.ErrorEvent.Error)
	}

	return nil
}

// onInteraction records the whole interaction of a non-streaming call; the SDK already merged the requests.
func (a *accumulator) onInteraction(interaction *interactions.Interaction) {
	if interaction.ID != nil {
		a.setID(*interaction.ID)
	}

	a.status = interaction.Status
	a.addUsage(interaction.Usage)
	for i := range interaction.Steps {
		a.addStep(&interaction.Steps[i])
	}

	if a.status == interactions.InteractionStatusFailed && len(interaction.Errors) > 0 {
		a.err = errorFrom(&interaction.Errors[0])
	}
}

// setID keeps the first id, so that the deltas and the final chunk share it.
func (a *accumulator) setID(id string) {
	if a.id == "" {
		a.id = id
	}
}

// messageID returns the id of the interaction. An interaction that is not stored may have none, while the
// messages are persisted under this id.
func (a *accumulator) messageID() string {
	if a.id == "" {
		a.id = uuid.NewString()
	}

	return a.id
}

// addStep records an output step; ok is false for a step that carries no output of the model, ex: the input.
func (a *accumulator) addStep(received *interactions.Step) (s *step, ok bool) {
	s = &step{kind: received.Type}

	switch {
	case received.ModelOutputStep != nil:
		output := received.ModelOutputStep
		for i := range output.Content {
			s.text.WriteString(textOf(&output.Content[i]))
		}

		if output.Error != nil && output.Error.Message != nil {
			a.err = fmt.Errorf("gemini: %s", *output.Error.Message)
		}

	case received.ThoughtStep != nil:
		for _, summary := range received.ThoughtStep.Summary {
			if summary.TextContent != nil {
				s.text.WriteString(summary.TextContent.Text)
			}
		}

		if signature := received.ThoughtStep.Signature; signature != nil {
			s.signature = *signature
		}

	case received.FunctionCallStep != nil:
		s.callID = received.FunctionCallStep.ID
		s.name = received.FunctionCallStep.Name
		s.arguments = received.FunctionCallStep.Arguments

	default:
		return nil, false
	}

	a.steps = append(a.steps, s)
	return s, true
}

// onDelta records a delta and returns the text it adds to the step.
func (s *step) onDelta(delta *interactions.StepDeltaData) string {
	text := ""
	switch {
	case delta.TextDelta != nil:
		text = delta.TextDelta.Text

	case delta.ThoughtSummaryDelta != nil:
		if delta.ThoughtSummaryDelta.Content != nil {
			text = textOf(delta.ThoughtSummaryDelta.Content)
		}

	case delta.ThoughtSignatureDelta != nil:
		if signature := delta.ThoughtSignatureDelta.Signature; signature != nil {
			s.signature = *signature
		}

	case delta.ArgumentsDelta != nil:
		if arguments := delta.ArgumentsDelta.Arguments; arguments != nil {
			s.deltas.WriteString(*arguments)
		}
	}

	s.text.WriteString(text)
	return text
}

func (a *accumulator) deltaChunk(s *step, text string) *underlying.ResponseChunk {
	if text == "" {
		return nil
	}

	chunkType := underlying.ResponseChunkTypeDelta
	if s.kind == interactions.StepTypeThought {
		chunkType = underlying.ResponseChunkTypeReasoningDelta
	}

	return &underlying.ResponseChunk{
		ID:       a.messageID(),
		Role:     underlying.RoleAssistant,
		Contents: underlying.MessageContents{underlying.NewTextContent(text)},
		Type:     chunkType,
	}
}

// addUsage adds the usage of one request, converted to the priced counts: the api counts the cached tokens in
// the input, and the thoughts, which are billed as output, apart from the output.
func (a *accumulator) addUsage(usage *interactions.Usage) {
	if usage == nil {
		return
	}

	slog.Debug("gemini usage", "usage", usage)

	thoughts := count(usage.TotalThoughtTokens)
	cached := count(usage.TotalCachedTokens)
	a.usage.Input += max(count(usage.TotalInputTokens)-cached, 0)
	a.usage.Output += count(usage.TotalOutputTokens) + thoughts
	a.usage.CacheRead += cached
	a.usage.Reasoning += thoughts
	a.usage.Total = a.usage.Input + a.usage.CacheRead + a.usage.Output
}

// failure returns why the generation produced no usable response, nil when it did.
func (a *accumulator) failure() error {
	switch {
	case a.err != nil:
		return a.err
	case a.status == "":
		return errors.New("gemini: the stream ended before the interaction completed")
	case a.status == interactions.InteractionStatusFailed:
		return errors.New("gemini: the interaction failed")
	default:
		return nil
	}
}

func (a *accumulator) usageChunk() *underlying.ResponseChunk {
	if a.usage.Total == 0 {
		return nil
	}

	return &underlying.ResponseChunk{
		Role:     underlying.RoleAssistant,
		Contents: underlying.MessageContents{&a.usage},
		Type:     underlying.ResponseChunkTypeUsage,
	}
}

func (a *accumulator) finalChunk() *underlying.ResponseChunk {
	contents := make(underlying.MessageContents, 0, len(a.steps))
	for _, s := range a.steps {
		switch s.kind {
		case interactions.StepTypeModelOutput:
			text := s.text.String()
			if text == "" {
				continue
			}

			// A text cut at the decode limit goes on in the first step of the next request.
			if len(contents) > 0 {
				if previous, ok := contents[len(contents)-1].(*underlying.TextContent); ok {
					previous.Text += text
					continue
				}
			}

			contents = append(contents, underlying.NewTextContent(text))

		case interactions.StepTypeThought:
			reasoning := underlying.NewReasoningContent(thoughtID, s.text.String())
			reasoning.EncryptedContent = s.signature
			contents = append(contents, reasoning)

		case interactions.StepTypeFunctionCall:
			contents = append(contents, s.call())
		}
	}

	return &underlying.ResponseChunk{
		ID:           a.messageID(),
		Role:         underlying.RoleAssistant,
		Contents:     contents,
		Type:         underlying.ResponseChunkTypeFinal,
		FinishReason: finishReason(a.status),
	}
}

func (s *step) call() underlying.MessageContent {
	arguments := s.deltas.String()
	if arguments == "" {
		arguments = "{}"
		if len(s.arguments) > 0 {
			// The arguments were decoded from json, so they always encode.
			encoded, _ := json.Marshal(s.arguments)
			arguments = string(encoded)
		}
	}

	if s.name == underlying.ToolSearchToolName {
		// The arguments are kept as raw json, which must be valid for the message to be persisted; the ones of
		// a call cut at the output limit are not.
		if !json.Valid([]byte(arguments)) {
			arguments = "{}"
		}

		return underlying.NewToolSearchCallContent("", s.callID, json.RawMessage(arguments))
	}

	return underlying.NewToolCallContent(s.callID, s.name, "", arguments)
}

func finishReason(status interactions.InteractionStatus) string {
	switch status {
	case interactions.InteractionStatusCompleted, interactions.InteractionStatusRequiresAction:
		return underlying.FinishReasonDone
	default:
		return string(status)
	}
}

func textOf(content *interactions.Content) string {
	if content.TextContent == nil {
		return ""
	}

	return content.TextContent.Text
}

func count(tokens *int) int64 {
	if tokens == nil {
		return 0
	}

	return int64(*tokens)
}

func errorFrom(failure *interactions.Error) error {
	if failure == nil || failure.Message == nil {
		return errors.New("gemini: the interaction failed")
	}

	if failure.Code != nil && *failure.Code != "" {
		return fmt.Errorf("gemini: %s: %s", *failure.Code, *failure.Message)
	}

	return fmt.Errorf("gemini: %s", *failure.Message)
}
