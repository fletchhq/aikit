---
name: agents
description: "Use when building stateful agents, tool approvals, Quiver background turns, AG-UI or Vercel chat endpoints, or Crest/Live chat views."
---

# Agents

Read when a change builds or configures an `aikit/agent`, `aikit/nock`, `aikit/agent/web`, or `aikit/live` chat surface.

## Rules

- Build each `*agent.Agent` once via `agent.New` and share it across requests; agents are immutable and concurrency-safe after construction.
- Always pass `agent.WithStore` when using `agent.WithApprovals`; `agent.New` fails at construction time without a `ThreadStore`.
- Use `ainock.Store(db)` for SQLite/Postgres persistence (`ai_threads`, `ai_messages`, `ai_turns`, `ai_turn_events`, `ai_approvals`) and `agent.MemoryStore()` only in tests or local dev.
- Mount `web.Handler` under a prefix with `http.StripPrefix`, and gate approval actions with `web.WithAuthorize` (HTTP) or `ailive.WithAuthorize` (Live).
- Register agents with `agent.Register(q, agents...)` before enqueuing `RunJob` turns; wire `agent.WithEvents(broker)` to stream worker turns across nodes on `agent.Topic(turn)`.
- Keep `aikit/live` views CSP-clean: rely on `ai-*` classes and `"ai:delta"` events with zero inline styles or scripts.
- Remember stability boundaries: `aikit` and `aikit/mcp` are frozen in `TestAPIFreeze`; `aikit/agent`, `aikit/nock`, `aikit/live`, and provider modules remain experimental.

## Tools

- Fletch's `fletch db generate` with `ainock.Tables` / `ainock.SchemaSource` for agent table migrations.
- `<app> ai chat [agent] [--thread <id>]` via `agent.Commands(agents...)` for local interactive testing and approval prompts (`y/n/e`).

## Docs

- `docs/agents.md` in `github.com/fletchhq/aikit`
- `docs/ai.md` in `github.com/fletchhq/aikit`
- `api_freeze_test.go` and `testdata/api_freeze.txt` (the frozen `aikit` and `aikit/mcp` API)

## Done when

- [ ] Agents using `WithApprovals` configure a durable `ThreadStore` (`ainock.Store` in production) and authorize approval endpoints/actions.
- [ ] Background turns call `agent.Register` and wire `WithEvents` when cross-node streaming is needed.
- [ ] Chat HTTP handlers strip their mount prefix and Live views pass `live.WithNonce` with strict CSP intact.
