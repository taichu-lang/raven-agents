# raven-agents

<p align="center">
  <b>English</b> | <a href="README-CN.md">简体中文</a>
</p>

A Go framework for building LLM agents: a harness loop that drives multi-turn conversations,
tool calling, skills, human-in-the-loop approval, event streaming and persistence — plus an
API server that exposes it all over HTTP/SSE.

Companion UI: [raven-ai](https://github.com/taichu-lang/raven-ai) — a UI adapted for this agent.

## Architecture

The framework is split into two layers:

- **Harness Loop (outer layer)** — the `Agent` owns control flow: turn lifecycle, tool
  activation, context building, budget, human-in-the-loop pausing, checkpointing and events.
- **Middleware Chain (inner layer)** — the `generative.Runner` wraps a single LLM call only:
  onion-style middlewares (structured output, logging, ...) around a pluggable provider
  adapter, yielding a stream of typed response chunks.

```
┌──────────────────────────────────────────────────────────────┐
│  apiserver (handler → application → domain ← infrastructure) │
│                 HTTP / SSE chat API                          │
└───────────────────────────┬──────────────────────────────────┘
                            │
┌───────────────────────────┴──────────────────────────────────┐
│  Agent — Harness Loop                                        │
│    Run / Resume → turn → iterations → tool calls             │
│    AgentState · Budget · Hook Registry (user_input,          │
│    pre_tool_use, post_tool_use) · ToolRegistry · SkillRegistry│
├──────────────────────────────────────────────────────────────┤
│  generative.Runner — Middleware Chain                        │
│    structured_output → logger → provider adapter             │
│    (OpenAI Responses API and Anthropic Messages API today;   │
│    underlying.Provider is the extension point)               │
├──────────────────────────────────────────────────────────────┤
│  EventBus (turn/iteration/llm/tool/runtime events)           │
│  Repository (Postgres / SQLite / discard) · Sandbox · Tracer │
└──────────────────────────────────────────────────────────────┘
```

### Core components

| Component     | Package                                                                      | Responsibility                                                                                                                                                                                                                                                                                               |
| ------------- | ---------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| Agent loop    | [`agent`](agent/agent.go)                                                    | `Run` starts a turn, `Resume` continues one paused for approval; iterates LLM call → tool execution until done, paused, or the budget is exceeded. Tool calls within an iteration run concurrently; every message is checkpointed to the store as it is produced.                                            |
| State         | [`agent/state.go`](agent/state.go)                                           | Serializable per-turn state: status (`idle` / `running` / `waiting_approval` / `done` / `failed` / `interrupted`), messages, pending tool calls, activated skills, token usage. A fresh Agent restores prior turns from the store, so any process can resume a conversation.                                 |
| LLM runner    | [`generative`](generative/generator.go)                                      | Compiles the middleware chain and streams `delta` / `usage` / `final` chunks from the provider ([`generative/openai`](generative/openai/responses.go) implements the OpenAI Responses API, [`generative/claude`](generative/claude/provider.go) the Anthropic Messages API; [`generative/underlying`](generative/underlying/provider.go) defines the provider abstraction). |
| Tools         | [`agent/tool.go`](agent/tool.go), [`tool/functool`](tool/functool)           | `ToolRegistry` computes the active tool set per turn via selector functions. Builtin tools: `Skill` (load a skill by name), `exec-command` (registered when a sandbox is configured), `question` (human-in-the-loop). `functool` turns a plain Go function into a tool with a JSON-schema-derived signature. |
| Skills        | [`agent/skill.go`](agent/skill.go), [`agent/skill`](agent/skill/loader.go)   | Reusable `SKILL.md` instruction packs loaded from directories (e.g. `~/.agents/skills`). Users can select skills eagerly (rewritten into a `Skill` tool-call/result pair before the turn) and the model can pull them lazily by name — both paths look identical to the model.                               |
| Hooks         | [`agent/hook`](agent/hook/hook.go), [`agent/hooks.go`](agent/hooks.go)       | Named extension points (`user_input`, `pre_tool_use`, `post_tool_use`) returning `allow` / `deny` / `ask` decisions; `ask` pauses the turn into `waiting_approval` and emits a HITL event.                                                                                                                   |
| Events        | [`pkg/event`](pkg/event/source.go)                                           | Async broadcast bus (`turn.start/end`, `iteration.start/end`, `llm.start/delta/usage/complete/error`, `tool.call/result`, `runtime.hitl/error`). The API server streams them to clients over SSE; the tracer consumes them for observability.                                                                |
| Persistence   | [`agent/persistent`](agent/persistent/store.go), [`migrations`](migrations)  | Turn/message store backed by Postgres or SQLite (bun), or a discard store for stateless use. Turns get contiguous sequence numbers per conversation; messages are append-only.                                                                                                                               |
| Sandbox       | [`sandbox`](sandbox/sandbox.go)                                              | Isolated execution environment abstraction for `exec-command`; one sandbox instance per agent, provisioned by a pluggable `Provider` (local process today, containers later).                                                                                                                                |
| Observability | [`pkg/observability`](pkg/observability), [`agent/trace.go`](agent/trace.go) | OpenTelemetry tracing wired from the event stream; structured `slog` logging throughout.                                                                                                                                                                                                                     |
| API server    | [`apiserver`](apiserver), [`cmd/apiserver`](cmd/apiserver)                   | DDD-layered chat service (dependency rule: `handler → application → domain ← infrastructure`) exposing multi-turn conversations, skill selection and HITL resume over HTTP with SSE streaming.                                                                                                               |

## Quickstart

Run the API server locally in three steps.

### 1. Set the environment variables

The server reads its provider configuration from `configs/config.yml`, which expands two
environment variables:

```sh
export RAVEN_APIKEY=<your-api-key>
export RAVEN_API=<responses-api-endpoint>   # must be compatible with the OpenAI Responses API,
                                            # e.g. https://api.openai.com/v1/responses
```

### 2. Configure the database

Pick either SQLite or Postgres in the `store` section of `configs/config.yml`.

SQLite (no extra setup):

```yaml
store:
  sqlite:
    path: "raven.db"
```

Postgres (create the database manually first):

```sql
CREATE DATABASE raven;
```

```yaml
store:
  postgres:
    database: raven
    address: "localhost:5432"
    user: postgres
    password: postgres
    insecure: true
```

Schema migrations are applied automatically on startup.

### 3. Build and run

Build the apiserver binary with [Task](https://taskfile.dev/):

```sh
task apiserver
```

Then start it from the repository root (the config path `configs/config.yml` is resolved
relative to the working directory). The server listens on `http://localhost:8001`:

```sh
./bin/apiserver
```

To try it out with a frontend, use the companion UI
[raven-ai](https://github.com/taichu-lang/raven-ai), which is adapted for this agent.

## Examples

Most examples read the provider configuration from `OPENAI_APIKEY` / `OPENAI_API`; examples
that target a gateway use `RAVEN_APIKEY` / `RAVEN_API`, and `09_web_search` also needs
`TAVILY_APIKEY`:

```sh
export OPENAI_APIKEY=<your-api-key>
export OPENAI_API=<responses-api-endpoint>   # e.g. https://api.openai.com/v1/responses
```

### 01 — Get started (LLM runner)

Direct use of the `generative.Runner` / middleware chain, without the harness loop.

| Example                                                                      | Description                                                                                     |
| ---------------------------------------------------------------------------- | ----------------------------------------------------------------------------------------------- |
| [01_hello_agent](examples/01-get-started/01_hello_agent/main.go)             | Minimal single-shot call: build a runner, send one user message, consume the streamed response. |
| [02_multi_turn](examples/01-get-started/02_multi_turn/main.go)               | Keep the message list yourself and carry on a multi-turn conversation at the runner level.      |
| [03_analyze_image](examples/01-get-started/03_analyze_image/main.go)         | Multimodal input: attach an image file to a message and have the model analyze it.              |
| [04_structured_output](examples/01-get-started/04_structured_output/main.go) | Constrain the response to a Go struct via the structured-output middleware.                     |
| [05_generate_image](examples/01-get-started/05_generate_image/main.go)       | Text-to-image via the OpenAI image API, with progressive previews while the image renders.      |

### 02 — Harness (agent loop)

Full `Agent` instances driven by the event bus.

| Example                                                            | Description                                                                                              |
| ------------------------------------------------------------------ | -------------------------------------------------------------------------------------------------------- |
| [01_hello_harness](examples/02-harness/01_hello_harness/main.go)   | Minimal agent: subscribe to the event bus, run one turn, watch the turn/iteration/LLM events flow by.    |
| [02_function](examples/02-harness/02_function/main.go)             | Register custom function tools with `functool` and let the model chain them (weather → travel planning). |
| [03_multi_turn](examples/02-harness/03_multi_turn/main.go)         | Multiple turns on one conversation: each `Run` appends a turn and restores the history.                  |
| [04_postgres_store](examples/02-harness/04_postgres_store/main.go) | Persist turns and messages to Postgres so the conversation survives across agent instances.              |
| [05_hello_skill](examples/02-harness/05_hello_skill/main.go)       | Install a `SKILL.md` under `$HOME/.agents/skills` and let the agent load it through the `Skill` tool.    |
| [06_tool_search](examples/02-harness/06_tool_search/main.go)       | Deferred tool discovery: register MCP-style tools with `RegisterDeferred` and let the model find them via `tool_search`. |
| [07_middleware_injection](examples/02-harness/07_middleware_injection/main.go) | Inject a custom `generative.Middleware` into the runner chain (token metering).                |
| [08_context_compact](examples/02-harness/08_context_compact/main.go) | Context compaction under a low `Budget.MaxContextTokens`; summaries persist and reload on a fresh agent. |
| [09_web_search](examples/02-harness/09_web_search/main.go)         | Give the agent web search and fetch tools backed by `pkg/webcrawler` (Tavily).                          |

Run any example with:

```sh
go run ./examples/01-get-started/01_hello_agent
```

## Project layout

```
agent/          Harness loop, state, tools, skills, hooks, persistence
  persistent/   Turn/message store
generative/     Middleware chain + provider adapters (openai, claude, underlying)
apiserver/      DDD-layered HTTP/SSE chat service (handler/application/domain/infrastructure)
cmd/apiserver/  API server entrypoint
pkg/            database, event bus, observability, webcrawler
sandbox/        Execution environment abstraction (+ local provider)
tool/           Tool interface and functool helper
mcp/            MCP server bridge (deferred tool discovery)
configs/        Server config and model catalog
migrations/     Postgres and SQLite schema migrations
docs/           Design documents (中文)
examples/       Runnable examples (get-started, harness)
```

## License

Licensed under the [PolyForm Noncommercial License 1.0.0](LICENSE) — free to use and
modify for non-commercial purposes; commercial use is not permitted.
