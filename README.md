# aikit

aikit is an AI SDK for Go: text and object generation, streaming, tool calling, failover, middleware, agents, MCP, and chat-platform bots. It is pure Go, builds with `CGO_ENABLED=0`, and the core needs only the standard library.

It is the AI layer of [Fletch](https://github.com/fletchhq/fletch), and it works in any Go program without Fletch.

## Modules

Each driver and runtime is its own module, so a binary pulls in only what it uses.

| Module | What it is | Dependencies |
| --- | --- | --- |
| `github.com/fletchhq/aikit` | Messages, the `Model` contract, tools, structured output, failover, middleware, observers, vectors. Packages `schema`, `stream/vercel`, `stream/agui`, `aitest`, `airec`, `eval` | Standard library only |
| `github.com/fletchhq/aikit/mcp` | Model Context Protocol server and client over stdio and Streamable HTTP, plus `mcptest` | Standard library only |
| `github.com/fletchhq/aikit/openai` | OpenAI Responses and Chat Completions, compatible endpoints, Azure OpenAI, embeddings, images, speech | `aikit` |
| `github.com/fletchhq/aikit/anthropic` | Anthropic Messages API | `aikit` |
| `github.com/fletchhq/aikit/gemini` | Gemini API | `aikit` |
| `github.com/fletchhq/aikit/bedrock` | Amazon Bedrock Converse | `aikit`, AWS SDK v2 |
| `github.com/fletchhq/aikit/vertex` | Gemini on Vertex AI | `aikit`, `aikit/gemini`, `x/oauth2` |
| `github.com/fletchhq/aikit/obs` | OpenTelemetry GenAI spans, Prometheus metrics, PHI redaction | `aikit`, OpenTelemetry |
| `github.com/fletchhq/aikit/agent` | Stateful agents, threads, approvals, background turns, HTTP chat endpoints | `aikit`, Fletch `quiver`, `pubsub`, `router`, `audit`, `cli` |
| `github.com/fletchhq/aikit/nock` | SQLite and Postgres stores for agents, links, and vectors | `aikit/agent`, Fletch `nock` |
| `github.com/fletchhq/aikit/live` | Crest and Live chat views | `aikit/agent`, Fletch `live`, `crest` |
| `github.com/fletchhq/aikit/converse` | Slack, GitHub, Telegram, and web chat bots | `aikit/agent`, Fletch `quiver`, `router` |

## Quick start

```sh
go get github.com/fletchhq/aikit github.com/fletchhq/aikit/openai
```

```go
model := openai.New(os.Getenv("OPENAI_API_KEY")).Model(os.Getenv("OPENAI_MODEL"))

res, err := aikit.GenerateText(ctx, model, aikit.User("Name three Go proverbs."),
	aikit.WithMaxSteps(4))
if err != nil {
	return err
}
fmt.Println(res.Text())
```

[`examples/standalone-ai`](examples/standalone-ai) serves an agent and its tools on a plain `http.ServeMux`, with the same tools over MCP.

## Docs

- [AI](docs/ai.md): generation, streaming, tools, middleware, observability, testing, evals
- [Agents](docs/agents.md): the agent runtime, stores, chat endpoints and views
- [Converse](docs/converse.md): chat-platform bots
- [MCP](docs/mcp.md): servers, clients, auth, testing

When `github.com/fletchhq/aikit` is in a Fletch app's `go.mod`, `fletch ax sync` and `fletch docs` automatically discover and sync its `docs/` and `skills/`.

Agent skills for these topics are in [`skills/aikit`](skills/aikit/SKILL.md).

## Stability

The exported API of `aikit` and `aikit/mcp` is frozen: `TestAPIFreeze` compares it with [`testdata/api_freeze.txt`](testdata/api_freeze.txt), and removing or changing anything fails the test. The other modules may still change.

`depgraph_test.go` holds the module graph: `aikit` and `aikit/mcp` use only the standard library, each driver depends only on the contract it implements, and only `aikit/obs` imports OpenTelemetry.

## Development

`go.work` lists every module except `examples/standalone-ai`, which builds in module mode against this checkout.

```sh
for m in $(go work edit -json | sed -nE 's/.*"DiskPath": "([^"]*)".*/\1/p') examples/standalone-ai; do
	(cd "$m" && CGO_ENABLED=0 go test -race ./...)
done
scripts/lint.sh   # golangci-lint v2.15.0, CGO_ENABLED=0
```

## License

Licensed under either of [MIT](LICENSE-MIT) or [Apache-2.0](LICENSE-APACHE), at your option.
