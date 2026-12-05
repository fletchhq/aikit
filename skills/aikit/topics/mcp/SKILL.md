---
name: mcp
description: "Use when building an MCP server or client with aikit/mcp, exposing aikit.Tool handlers over Streamable HTTP or stdio, configuring RFC 9728 OAuth metadata, or testing with mcptest."
---

# MCP

Read when a change builds or connects to an MCP server with `aikit/mcp`.

## Rules

- `github.com/fletchhq/aikit/mcp` is a stdlib-only module that imports no other aikit module, not even the root `aikit`. Keep it that way.
- Pass `aikit.NewTool[In, Out]` tools straight to `mcp.WithTools`, and `(*mcp.Client).Tools(ctx)` straight to `aikit.WithTools`. Do not write adapters.
- Leave protocol negotiation alone (`mcp.LatestProtocol` is `"2026-07-28"`, with fallback to `"2025-11-25"`, `"2025-06-18"` and `"2025-03-26"`). Pin with `mcp.WithProtocolVersion` only for a peer that cannot negotiate.
- Mount the HTTP handler at `/mcp` with `mux.Handle("/mcp", srv.Handler())`; on a Fletch router use `r.Mount("/mcp", srv.Handler())`, not `r.Handle`, which needs a method. Put it behind auth middleware (in a Fletch app, `auth/apikey`, `auth/oidc`, `auth/jwt` or `auth/rbac`), or check tokens with `mcp.WithAuthenticator`. Set `mcp.WithAllowedOrigins` on endpoints a browser can reach.
- `mcp.WithProtectedResource` needs `mcp.WithAuthenticator` and serves RFC 9728 metadata for an external OAuth 2.1 provider. Under a prefix, also mount `srv.ProtectedResourceHandler()` at `/.well-known/oauth-protected-resource`. aikit/mcp hosts no authorization server.
- Limit what each caller sees with `mcp.WithVisible` and `mcp.ToolAuthorizer`. Return `*mcp.InsufficientScopeError` from the authenticator for a missing scope.
- In Fletch, `fletch mcp` stays in `cmd/fletch`; an app binary links `aikit/mcp` only when the app hosts or calls MCP itself.
- Test in process with `aikit/mcp/mcptest`: `mcptest.NewClient`, `mcptest.Call(...).AssertOK(t)`, `mcptest.ReadResource`, `mcptest.GetPrompt`, `mcptest.Transcript`.

## Tools (Fletch CLI)

- `fletch mcp` serves the project tools, the bundled docs as `fletch-docs://<id>` resources, and the topic skills as prompts.
- `fletch mcp inspect <url>` or `fletch mcp inspect -- <cmd> [args...]` lists a server's tools, resources and prompts; `--call`, `--read` and `--prompt` act on one.
- `fletch ax sync --agents=claude,cursor,codex,gemini,vscode,opencode` (alias `fletch ax init`) writes each editor's MCP config and skills.

## Docs

- `docs/mcp.md` in `github.com/fletchhq/aikit`
- Fletch `docs/cli-and-ax.md` (`fletch docs show cli-and-ax`)

## Done when

- [ ] The server or client uses `aikit/mcp` directly, with no third-party MCP SDK and no `aikit.Tool` wrappers.
- [ ] HTTP endpoints check authentication and origins, and limit visibility or scopes per caller.
- [ ] `mcptest` covers tool calls, tool errors, and every resource and prompt.
