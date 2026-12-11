package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/taichu-lang/raven-agents/agent/hook"
	"github.com/taichu-lang/raven-agents/generative"
	"github.com/taichu-lang/raven-agents/generative/underlying"
	"github.com/taichu-lang/raven-agents/pkg/database"
	"github.com/taichu-lang/raven-agents/pkg/event"
	"github.com/taichu-lang/raven-agents/pkg/webcrawler"
	"github.com/taichu-lang/raven-agents/sandbox"
	"github.com/taichu-lang/raven-agents/tool"
	"github.com/uptrace/bun"
)

var (
	ErrBudgetExceeded = errors.New("budget exceeded")

	// ErrCompactionExhausted is returned when a turn hits its compaction cap: the context keeps crossing the
	// trigger threshold right after each compaction, so the turn is interrupted rather than compacting forever.
	ErrCompactionExhausted = errors.New("compaction exhausted")
)

type AgentOptions struct {
	ConversationID string
	UserID         string
	Name           string
	Generator      *underlying.ProviderOptions
	SkillDirs      []string

	// Persistent store configuration, either creating a new database connection or using the shared one.
	StoreCfg *database.StoreConfig
	Store    *bun.DB

	// SandboxProvider provisions the sandbox that backs the execution tools (ex: exec-command). The provider is
	// shared process-wide while the sandbox instance is created per agent and closed on Shutdown. When nil, the
	// execution tools are not registered.
	SandboxProvider sandbox.Provider

	// WorkDir is the working directory of the sandbox; empty means the backend default.
	WorkDir string

	// Middlewares are appended to the default LLM middleware chain, so they wrap every LLM call of the agent,
	// one per iteration. They run closest to the provider.
	Middlewares []generative.Middleware

	// Compact configures context compaction; nil selects the defaults. Compaction stays disabled when a context
	// window is not provided.
	Compact *CompactOptions

	Crawler webcrawler.Crawler

	// MCPServers lists the MCP servers whose tools are registered as deferred tools of the registry, so the
	// model knows there is something to search for. The list must stay constant within a turn.
	MCPServers []MCPServerInfo

	// Media is the media library of the user; nil disables image generation and leaves media references
	// unresolved.
	Media underlying.MediaStore
}

// Generator is the text model of the agent, run by the agent loop. The image model is called once per turn by
// RunImage instead.
type Generator interface {
	Run(
		ctx context.Context,
		messages []*underlying.Message,
		options ...underlying.WithGenOption,
	) underlying.ResponseStream
}

// MCPServerInfo is the model facing summary of an enabled MCP server.
type MCPServerInfo struct {
	Name        string
	Description string
}

type Agent struct {
	State         *AgentState
	Budget        Budget
	SkillRegistry *SkillRegistry
	ToolRegistry  *tool.ToolRegistry
	Hooks         *hook.Registry
	Store         Repository
	Sandbox       sandbox.Sandbox

	generator      Generator
	image          *generative.ImageRunner
	mq             event.Bus
	contextManager *ContextManager
	tracer         *TraceSubscriber
}

func New(mq event.Bus, tools *tool.ToolRegistry, options *AgentOptions) *Agent {
	if err := options.validate(); err != nil {
		panic(err)
	}

	a := &Agent{
		State: &AgentState{
			Status:         database.TurnStatusIdle,
			StartedAt:      time.Now(),
			Model:          options.Generator.Catalog.ID,
			UserID:         options.UserID,
			ConversationID: options.ConversationID,
		},
		mq:           mq,
		ToolRegistry: tools,
		Hooks:        hook.NewRegistry(),
		generator:    newGenerator(options),
		image:        newImageRunner(options),
	}
	a.init(options)
	return a
}

func (a *Agent) init(options *AgentOptions) {
	if store, err := NewRepository(options.Store, options.StoreCfg); err != nil {
		panic(fmt.Errorf("failed to create persistent store, %v", err))
	} else {
		a.Store = store
	}

	a.contextManager = NewContextManager(
		options.Generator,
		options.Compact,
		compactionMiddlewares(options),
		a.Store,
	)

	// As the Agent instance can be used in multi-turn conversation, ex: keep the Agent instance alive in a
	// RunManager in a standalone environment, restore the previous turns here rather than before each turn.
	if err := a.restoreIfPresent(options.ConversationID); err != nil {
		panic(fmt.Errorf("failed to restore messages, %v", err))
	}

	a.Budget.MaxIterations = DefaultMaxIterations
	a.SkillRegistry = NewSkillRegistry(options.SkillDirs)

	if options.SandboxProvider != nil {
		// The sandbox ID is left to the provider rather than fixed to the conversation ID: turns of one
		// conversation run on separate agent instances, and a fixed ID would collide when turns overlap.
		// Revisit once Provider. Attach lands persistent sandboxes.
		sb, err := options.SandboxProvider.Create(context.Background(), &sandbox.Spec{
			WorkingDir: options.WorkDir,
		})
		if err != nil {
			panic(fmt.Errorf("failed to create sandbox, %v", err))
		}

		a.Sandbox = sb
	}

	a.addBuiltinTools(options)

	// Subscribe synchronously so that no event emitted by Run is missed, and only consume the
	// events in the background.
	a.tracer = NewTraceSubscriber(a.mq.Subscribe(), options.Name, options.UserID)
	a.tracer.Start()
}

func (a *Agent) addBuiltinTools(options *AgentOptions) {
	// vlm does not support tools.
	if options.Generator.Catalog.Kind() != underlying.ModelKindText {
		return
	}

	if a.SkillRegistry == nil {
		panic("call this function after SkillRegistry is initialized")
	}

	loadSkillTool := NewSkillTool(a.SkillRegistry)

	// The active set is computed once per turn, so the tool stays available for the whole turn as long as any
	// active skill is installed.
	a.ToolRegistry.Register(loadSkillTool, func() bool {
		return len(a.SkillRegistry.Available(a.State)) > 0
	})
	if a.Sandbox != nil {
		a.ToolRegistry.Register(NewExecTool(a.Sandbox), nil)
	}

	a.ToolRegistry.Register(NewQuestionTool(a.mq), nil)

	// The tool search entry is broadcast only while deferred tools exist; the active set is
	// computed once per turn, and deferred tools are registered before the turn starts.
	a.ToolRegistry.Register(NewToolSearchTool(a.ToolRegistry, options.MCPServers), func() bool {
		return a.ToolRegistry.HasDeferred()
	})

	// TODO(Leo)
	// if options.Media != nil {
	// 	a.ToolRegistry.Register(NewImageGenerationTool(options.Media, &options.Image), nil)
	// }

	if options.Crawler != nil {
		registry := a.State.newAnnotationSourceRegistry()
		a.ToolRegistry.Register(NewWebSearchTool(options.Crawler, registry), nil)
		a.ToolRegistry.Register(NewWebFetchTool(options.Crawler, registry), nil)
	}
}

// Shutdown unsubscribes the tracer from the event bus and waits for it to consume the events still buffered in
// the subscription channel before closing the sandbox and the store.
func (a *Agent) Shutdown(ctx context.Context) error {
	if err := a.tracer.Close(a.mq); err != nil {
		slog.Warn("failed to close tracer", "err", err)
	}

	// The agent owns the sandbox instance, so it is closed here; the provider belongs to the caller and
	// outlives the agent.
	if a.Sandbox != nil {
		if err := a.Sandbox.Close(ctx); err != nil {
			slog.Warn("failed to close sandbox", "sandbox_id", a.Sandbox.ID(), "err", err)
		}
	}

	return a.Store.Close()
}

func (a *Agent) RunText(ctx context.Context, input []*underlying.Message) error {
	if a.generator == nil {
		return errors.New("the agent runs an image model, use RunImage")
	}

	messages, err := a.beforeUserInput(ctx, input)
	if err != nil {
		return err
	}

	return a.runTurn(ctx, messages, a.loop)
}

// runTurn starts a new turn with the user's messages, then runs it; the turn is saved whatever the outcome.
func (a *Agent) runTurn(
	ctx context.Context,
	messages []*underlying.Message,
	run func(ctx context.Context) error,
) error {
	turn, err := a.Store.AddTurn(ctx, &a.State.TurnContext, messages[0].ID)
	if err != nil {
		return err
	}

	a.State.resetPerTurn(turn)
	a.onEvent(ctx, event.SourceTypeAgent, event.EventTurnStart, &event.TurnStartPayload{
		ConversationID: a.State.ConversationID,
		TurnSeq:        a.State.TurnSeq,
		Model:          a.State.Model,
		Messages:       messages,
	})
	defer func() {
		a.onEvent(ctx, event.SourceTypeAgent, event.EventTurnEnd, a.saveTurn(ctx))
	}()

	// Add user message first, as the tool selector might depend on the latest user message.
	a.checkpoint(ctx, messages)

	return run(ctx)
}

// Resume continues a turn that paused on a question (or approval) with the user's responses, one tool result
// per pending tool call. The agent instance may be a fresh one: the pending calls are restored from the latest
// turn of the conversation when the agent is created.
func (a *Agent) Resume(ctx context.Context, resume []*underlying.ToolResultContent) error {
	if a.State.Status != database.TurnStatusWaitingApproval || len(a.State.Pending) == 0 {
		return errors.New("the conversation has no turn waiting for a response")
	}

	pending := a.State.Pending
	results := make(map[string]*underlying.ToolResultContent, len(resume))
	for _, r := range resume {
		results[r.ToolCallID] = r
	}

	message := underlying.NewMessage(underlying.RoleTool, nil)
	for _, call := range pending {
		r, ok := results[call.ID]
		if !ok {
			return fmt.Errorf("missing response for tool call %q", call.ID)
		}

		delete(results, call.ID)
		message.Contents = append(message.Contents, r)
	}

	if len(results) > 0 {
		return fmt.Errorf("responses do not match any pending tool call: %d unknown", len(results))
	}

	// The turn goes on rather than starting over, so the counters restored from the store are kept.
	a.State.StartedAt = time.Now()
	a.State.Pending = a.State.Pending[:0]
	a.State.Status = database.TurnStatusRunning

	// TODO(Leo): change event to EventTurnResume ?
	a.onEvent(ctx, event.SourceTypeAgent, event.EventTurnStart, &event.TurnStartPayload{
		ConversationID: a.State.ConversationID,
		TurnSeq:        a.State.TurnSeq,
		Model:          a.State.Model,
		Messages:       []*underlying.Message{message},
	})
	defer func() {
		a.onEvent(ctx, event.SourceTypeAgent, event.EventTurnEnd, a.saveTurn(ctx))
	}()

	a.onEvent(ctx, event.SourceTypeAgent, event.EventToolResult, message)
	a.checkpoint(ctx, []*underlying.Message{message})

	return a.loop(ctx)
}

// loop iterates until the turn is done, paused for the user, or failed.
func (a *Agent) loop(ctx context.Context) error {
	opts := a.generationOptions()

	for {
		if a.Budget.Exceeded(a.State) {
			a.State.Status = database.TurnStatusInterrupted
			return ErrBudgetExceeded
		}

		a.State.Iterations++
		if err := a.iterate(ctx, opts); err != nil {
			if errors.Is(err, ErrCompactionExhausted) {
				a.State.Status = database.TurnStatusInterrupted
			} else {
				a.State.Status = database.TurnStatusFailed
			}
			return err
		}

		// The turn paused on a human approval: the approval event has been emitted, and the deferred UpdateTurn
		// saves the state, which the resume logic restores once the user responds.
		if a.State.Status == database.TurnStatusWaitingApproval {
			return nil
		}

		if len(a.State.ToolCalls) == 0 && len(a.State.ToolSearches) == 0 {
			a.State.Status = database.TurnStatusDone
			return nil
		}
	}
}

func (a *Agent) iterate(
	ctx context.Context,
	opts []underlying.WithGenOption,
) error {
	a.onEvent(ctx, event.SourceTypeAgent, event.EventIterationStart, a.State.Iterations)
	// Searches are returned from the previous iteration; they run before the tool calls (and
	// before beforeToolCall) and checkpoint right away, so a turn that pauses on an approval
	// never leaves a tool_search_call without its output.
	if len(a.State.ToolSearches) > 0 {
		a.invokeToolSearches(ctx)
	}

	// tools are returned from the previous iteration, and should be invoked first.
	if len(a.State.ToolCalls) > 0 {
		a.invokeToolCalls(ctx)

		// The tool calls hit one that needs the user's approval: close the iteration and skip the LLM call, so
		// Run saves the state and exits without touching the status.
		if a.State.Status == database.TurnStatusWaitingApproval {
			a.onEvent(ctx, event.SourceTypeAgent, event.EventIterationEnd, nil)
			return nil
		}
	}

	compact, err := a.contextManager.CompactIfNeed(ctx, a.State, a.onEvent)
	if err != nil {
		return err
	}

	if compact != nil {
		// Compaction is real spend and counts toward the time-dimension budgets.
		a.State.TokenUsage += compact.Usage.Total
	}

	// The input is captured at the call site so that it includes the tool results just added by
	// invokeToolCalls; consumers can rely on llm.start preceding the delta/usage/complete events.
	a.onEvent(ctx, event.SourceTypeAgent, event.EventLLMStart, a.contextManager.Messages)
	for chunk, err := range a.generator.Run(ctx, a.contextManager.Messages, opts...) {
		if err != nil {
			a.onEvent(ctx, event.SourceTypeAgent, event.EventLLMError, err)
			return err
		}

		switch chunk.Type {
		case underlying.ResponseChunkTypeDelta:
			a.onEvent(ctx, event.SourceTypeAgent, event.EventLLMDelta, &chunk.Message)
		case underlying.ResponseChunkTypeReasoningDelta:
			a.onEvent(ctx, event.SourceTypeAgent, event.EventLLMReasoningDelta, &chunk.Message)
		case underlying.ResponseChunkTypeFinal:
			// TODO(Leo): if using tools, llm might returns two assistant messages which declare the same tool
			// call. The assistant message id are same in this case. Filter out the duplicate assistant message
			// and tool call content.
			assistant := a.State.onFinalChunk(chunk)
			a.checkpoint(ctx, []*underlying.Message{assistant})
			a.onEvent(ctx, event.SourceTypeAgent, event.EventLLMComplete, assistant)
		case underlying.ResponseChunkTypeUsage:
			usage, _ := chunk.Contents[0].(*underlying.UsageContent)
			if usage != nil {
				a.State.TokenUsage += usage.Total
				a.contextManager.OnUsage(usage)

				// The provider yields the usage chunk before the final one, so consumers can rely on llm.usage
				// preceding llm.complete.
				a.onEvent(ctx, event.SourceTypeAgent, event.EventLLMUsage, usage)
			}
		}
	}

	a.onEvent(ctx, event.SourceTypeAgent, event.EventIterationEnd, nil)
	return nil
}

func (a *Agent) onEvent(
	ctx context.Context,
	source event.SourceType,
	name event.EventName,
	payload interface{},
) {
	if err := a.mq.Emit(ctx, &event.Event{
		ID:      uuid.NewString(),
		Source:  source,
		Name:    name,
		Payload: payload,
	}); err != nil {
		slog.Warn("failed to emit event", "name", name, "err", err)
	}
}

func (a *Agent) checkpoint(ctx context.Context, messages []*underlying.Message) {
	for _, msg := range messages {
		if msg.ID == "" {
			panic(fmt.Sprintf("message id is required: %v", msg))
		}
	}

	a.contextManager.Messages = append(a.contextManager.Messages, messages...)
	err := a.Store.StoreMessages(ctx, &a.State.TurnContext, messages)
	if err != nil {
		slog.Warn("failed to persistent messages into store", "err", err)
		a.onEvent(ctx, event.SourceTypeAgent, event.EventRuntimeError, err)
	}
}

// invokeToolCalls runs the pending tool calls. When beforeToolCall holds back calls that need
// the user's approval, it emits the human approval event and reports false; the state then goes
// to waiting_approval, which iterate and Run check to pause the turn for the resume logic.
func (a *Agent) invokeToolCalls(ctx context.Context) {
	continueInvoke, err := a.beforeToolCall(ctx)
	if err != nil {
		return
	}

	if !continueInvoke {
		a.State.Status = database.TurnStatusWaitingApproval
		return
	}

	result := underlying.NewMessage(underlying.RoleTool, nil)
	tools := a.State.ToolCalls
	if len(tools) == 1 {
		result.Contents = append(result.Contents, a.invokeOneTool(ctx, tools[0]))
	} else {
		var mu sync.Mutex
		var wg sync.WaitGroup
		wg.Add(len(tools))
		for _, call := range tools {
			go func() {
				defer wg.Done()
				content := a.invokeOneTool(ctx, call)
				mu.Lock()
				defer mu.Unlock()
				// TODO(Leo): The tool results array should be sorted to match the order of tool IDs in the
				// tool calls array.
				result.Contents = append(result.Contents, content)
			}()
		}
		wg.Wait()
	}

	a.recordActivatedSkills(tools, result)
	a.onEvent(ctx, event.SourceTypeAgent, event.EventToolResult, result)

	a.checkpoint(ctx, []*underlying.Message{result})
	a.State.ToolCalls = tools[:0]
}

// recordActivatedSkills notes which skills the model pulled in with the skill tool, so that they
// are no longer offered in the catalog. It runs once the concurrent invocations have been joined,
// which is what keeps the state written from a single goroutine.
func (a *Agent) recordActivatedSkills(
	calls []*underlying.ToolCallContent,
	result *underlying.Message,
) {
	succeeded := make(map[string]struct{}, len(result.Contents))
	for _, content := range result.Contents {
		if out, ok := content.(*underlying.ToolResultContent); ok && !out.IsError {
			succeeded[out.ToolCallID] = struct{}{}
		}
	}

	for _, call := range calls {
		if call.Name != ToolNameSkill {
			continue
		}

		if _, ok := succeeded[call.ID]; !ok {
			continue
		}

		var in skillToolInput
		if err := json.Unmarshal([]byte(call.Arguments), &in); err != nil {
			slog.Warn("failed to read back the name of an activated skill", "err", err)
			continue
		}

		a.State.activateSkill(in.Name)
	}
}

func (a *Agent) invokeOneTool(
	ctx context.Context,
	call *underlying.ToolCallContent,
) *underlying.ToolResultContent {
	t := a.ToolRegistry.Get(call.Name)
	if t == nil {
		slog.Error("tool not found in the registry", "name", call.Name)
		return underlying.NewToolResultContent(
			call.ID,
			call.Name,
			fmt.Sprintf("tool %q not found", call.Name),
			true,
		)
	}

	a.onEvent(ctx, event.SourceTypeAgent, event.EventToolCall, call)

	out, err := t.Call(ctx, call.Arguments)
	if err != nil {
		slog.Error("failed to invoke tool", "name", call.Name, "args", call.Arguments, "err", err)
		return underlying.NewToolResultContent(call.ID, call.Name, err.Error(), true)
	}

	encoded, err := json.Marshal(out)
	if err != nil {
		slog.Error("tool output is not json", "name", call.Name, "err", err)
		return underlying.NewToolResultContent(call.ID, call.Name, err.Error(), true)
	}

	result := underlying.NewToolResultContent(call.ID, call.Name, string(encoded), false)
	if output, ok := out.(MediaOutput); ok {
		result.Media = output.ToolMedia()
	}

	return result
}

// restoreToolCalls rebuilds Pending and ToolCalls from the last assistant message. Pending is what the hooks
// held back, which is the only part that cannot be derived; ToolCalls are the calls the hooks let through that
// still have no result.
func (a *Agent) restoreToolCalls(pendingIDs []string) {
	answered := make(map[string]struct{})
	for i := len(a.contextManager.Messages) - 1; i >= 0; i-- {
		msg := a.contextManager.Messages[i]
		if msg.Role == underlying.RoleTool {
			for _, content := range msg.Contents {
				if r, ok := content.(*underlying.ToolResultContent); ok {
					answered[r.ToolCallID] = struct{}{}
				}
			}

			continue
		}

		if msg.Role != underlying.RoleAssistant {
			return
		}

		for _, content := range msg.Contents {
			call, ok := content.(*underlying.ToolCallContent)
			if !ok {
				continue
			}

			if _, done := answered[call.ID]; done {
				continue
			}

			if slices.Contains(pendingIDs, call.ID) {
				a.State.Pending = append(a.State.Pending, call)
			} else {
				a.State.ToolCalls = append(a.State.ToolCalls, call)
			}
		}

		return
	}
}

// saveTurn syncs the mutable turn state, including the calls waiting for the user, to the store and returns
// the latest turn, which is the payload of the turn end event. It returns nil when the update failed.
func (a *Agent) saveTurn(ctx context.Context) *database.TurnModel {
	pendingIDs := make([]string, 0, len(a.State.Pending))
	for _, call := range a.State.Pending {
		pendingIDs = append(pendingIDs, call.ID)
	}

	a.State.PendingTools = pendingIDs

	var annotations json.RawMessage
	if a.State.Annotations != nil {
		annotations = a.State.Annotations.marshalEvidences()
	}

	turn, err := a.Store.UpdateTurn(ctx, &a.State.TurnContext, annotations)
	if err != nil {
		slog.Warn("failed to save turn", "err", err)
		return nil
	}

	return turn
}

func (o *AgentOptions) validate() error {
	if o.Name == "" {
		return errors.New("name is required")
	}

	if o.UserID == "" {
		return errors.New("user_id is required")
	}

	if o.ConversationID == "" {
		return errors.New("conversation_id is required")
	}

	if o.Generator == nil {
		return errors.New("generative options is required")
	}

	if err := o.Generator.Validate(); err != nil {
		return err
	}

	if o.StoreCfg != nil {
		if err := o.StoreCfg.Validate(); err != nil {
			return err
		}
	}

	return nil
}
