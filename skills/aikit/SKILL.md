---
name: aikit
description: "Use when working in Go code that imports github.com/fletchhq/aikit or a module under it."
---

# aikit

Read when the code imports `github.com/fletchhq/aikit` or a module under it.

This skill routes to one topic skill per task. Read the topic that matches the change before editing, and only that one unless the change crosses topics.

## First steps

- Pure Go: `CGO_ENABLED=0`. The root `aikit` and `aikit/mcp` modules use only the standard library.
- Only `aikit/obs` imports OpenTelemetry.
- Before calling a change done: `go test ./...` in each changed module, and `scripts/lint.sh` in this repository.

## Topics

| Task | Read |
| --- | --- |
| Model calls, streaming, structured output, tools, middleware, tracing, evals | [ai](topics/ai/SKILL.md) |
| Stateful agents, approvals, background turns, chat endpoints and views | [agents](topics/agents/SKILL.md) |
| Slack, GitHub, Telegram, or web chat bots | [converse](topics/converse/SKILL.md) |
| MCP servers and clients | [mcp](topics/mcp/SKILL.md) |
