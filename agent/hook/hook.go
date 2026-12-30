package hook

import "context"

// TODO(Leo): the hooks a skill declares in its frontmatter (ex: Stop, PreToolUse) are ignored. To support them:
// a stop event, whose handler can send the agent back to work with a reason; a handler running the command of the
// skill in the sandbox, so on the desktop only; and the approval of the user, as neither they nor the model ask
// for these commands. EventUserInput and EventPostToolUse are not emitted yet either.

type Event string

const (
	// EventUserInput invokes when a user message is accepted, before sending to llm. Ex: give a chance to
	// check for sensitive words or biases.
	EventUserInput   Event = "user_input"
	EventPreToolUse  Event = "pre_tool_use"
	EventPostToolUse Event = "post_tool_use"
)

type Permission string

const (
	PermissionAllow Permission = "allow"
	PermissionDeny  Permission = "deny"
	PermissionAsk   Permission = "ask"
)

type ToolInput struct {
	Name  string `json:"name"`
	Input string `json:"input"`
}

type Input struct {
	Event Event
	Tool  *ToolInput
}

type ToolOutput struct {
	UpdatedArgs *string
}

type Output struct {
	Decision Permission
	Reason   string
	Tool     *ToolOutput
}

type HookHandler func(ctx context.Context, in *Input) (*Output, error)
