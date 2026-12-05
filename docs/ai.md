# aikit

aikit provides text generation, streaming, structured output, tool calling, middleware, observability, and testing for Go applications. Everything builds with `CGO_ENABLED=0` and zero Node.

## Module Layout

Core `github.com/fletchhq/aikit` is a stdlib-only module. Import it in any Go program, with or without Fletch.

Provider drivers and adapters live in separate modules so your binary only pulls in what you call:

| Module | Purpose |
| --- | --- |
| `github.com/fletchhq/aikit` | Core interfaces, generation, streaming, tools, errors, failover, middleware |
| `github.com/fletchhq/aikit/schema` | Reflection-cached JSON Schema generation from Go struct tags |
| `github.com/fletchhq/aikit/openai` | OpenAI Responses API, OpenAI-compatible endpoints, Azure OpenAI, embeddings, images, speech, transcription |
| `github.com/fletchhq/aikit/anthropic` | Anthropic Messages API, prompt caching, extended thinking, hosted tools |
| `github.com/fletchhq/aikit/gemini` | Gemini Generative Language API, `responseSchema`, Google Search grounding, embeddings |
| `github.com/fletchhq/aikit/stream/vercel` | Vercel AI SDK stream encoder |
| `github.com/fletchhq/aikit/airec` | In-memory observer ring buffer for the Dev Dashboard AI panel |
| `github.com/fletchhq/aikit/aitest` | Deterministic fake models, assertions, HTTP cassettes, contract tests |
| `github.com/fletchhq/aikit/obs` | OpenTelemetry GenAI spans, Prometheus metrics, PHI redaction |

All three provider modules talk directly to vendor APIs over Go's `net/http` with zero third-party SDK dependencies.

aikit does not ship a catalog of model IDs or pricing tables. Pass model names from your own `config` or environment variables so upgrading a model never requires an aikit release.

## Generation and Streaming

Use `aikit.GenerateText` for buffered responses and `aikit.StreamText` for incremental events. Prompt helpers (`aikit.System`, `aikit.User`, `aikit.Assistant`, `aikit.ToolMessage`) construct messages without boilerplate.

```go
client := openai.New(cfg.AI.OpenAIKey)
model := client.Model(cfg.AI.Model) // *openai.Model, an aikit.Model; the name comes from config or env

res, err := aikit.GenerateText(ctx, model,
    aikit.Messages{
        aikit.System("Answer in plain English. Keep replies under 3 sentences."),
        aikit.User("What does CGO_ENABLED=0 guarantee?"),
    },
    aikit.WithMaxTokens(256),
    aikit.WithTemperature(0.2),
)
if err != nil {
    return err
}
fmt.Println(res.Text()) // res is an *aikit.Response; res.Usage counts tokens
```

A prompt is a single `aikit.Message` or an `aikit.Messages` conversation.

`aikit.StreamText` returns an `iter.Seq2[aikit.Event, error]`. Range over it to handle each event (`aikit.TextDelta`, `aikit.ToolCallStart`, `aikit.Finish`, and so on), or drain it into the final `*aikit.Response` with `aikit.Collect`. Breaking out of the loop cancels the run.

```go
events := aikit.StreamText(ctx, model,
    aikit.User(prompt),
    aikit.WithSystem("You are a concise SQL reviewer."),
)
res, err := aikit.Collect(events)
```

### Generation Options

| Option | Behavior |
| --- | --- |
| `aikit.WithSystem` | Sets the system instruction |
| `aikit.WithMaxTokens` | Caps output tokens |
| `aikit.WithTemperature` | Sets sampling temperature |
| `aikit.WithReasoning` | Configures reasoning / extended thinking with `aikit.ReasoningOptions{Effort, BudgetTokens}` |
| `aikit.WithCache` | Marks prompt-cache breakpoints (`aikit.CacheSystem`, `aikit.CacheTools`, `aikit.CacheHistory`, combined with `\|`) where supported |
| `aikit.WithTools` | Attaches local or provider-hosted tools |
| `aikit.WithToolChoice` | Controls automatic, required, or specific tool selection |
| `aikit.WithMaxSteps` | Caps tool-loop iterations |
| `aikit.WithMiddleware` | Attaches per-step middleware (`Budget`, `Guard`, `Redact`, `RouteModel`) |
| `aikit.WithObserver` | Attaches an `aikit.Observer` (such as `obs.NewObserver` or an `airec.Recorder`) |
| `aikit.WithRepair` | Sets how many times invalid structured output goes back to the model with its validation errors (default 1) |
| `aikit.WithContentCapture` | Opts into capturing prompts and responses in observability spans (off by default) |
| `aikit.WithProviderOptions` | Passes provider-specific fields through, keyed by provider name, without leaking vendor types into core |
| `aikit.WithApprover` | Decides tool calls that need approval |
| `aikit.WithMeta` | Attaches string labels to the run's steps and observer reports |

## Structured Output

`aikit.GenerateObject[T]` and `aikit.StreamObject[T]` decode model output directly into a typed Go value.

`aikit/schema` derives and caches JSON Schema via reflection from standard struct tags:

- `json:"field,omitempty"` controls property names and required fields.
- `validate:"min=,max=,oneof="` emits numeric/length bounds and enum constraints.
- `desc:"..."` populates field descriptions sent to the model.

The `validate` rules map to JSON Schema the same way Fletch's `fletch gen openapi` does. `schema.For[T]()` returns the cached `*schema.Schema` directly.

```go
type TicketTriage struct {
    Priority string   `json:"priority" validate:"oneof=low medium high" desc:"Urgency level"`
    Summary  string   `json:"summary" validate:"min=10,max=200" desc:"One-line summary"`
    Tags     []string `json:"tags" desc:"Up to three topic labels"`
}

triage, res, err := aikit.GenerateObject[TicketTriage](ctx, model,
    aikit.User(ticketBody),
    aikit.WithRepair(2),
)
if err != nil {
    var schemaErr *aikit.SchemaError
    if errors.As(err, &schemaErr) {
        // Inspect validation or decode failure details.
    }
    return err
}
```

Malformed JSON or schema violations trigger up to `WithRepair(n)` repair turns before `aikit.GenerateObject` returns `*aikit.SchemaError`. `aikit.StreamObject[T]` yields `iter.Seq2[aikit.Partial[T], error]`, where each `aikit.Partial[T]` holds the latest `Value` and a `Done` flag.

## Tools

`aikit.Tool` is a stdlib-only interface. Define typed tools with `aikit.NewTool[In, Out]`, which derives the input schema from `In`. `aikit.Tools(...)` checks that names are unique and returns an `*aikit.Toolset`; pass its `Tools()` slice to `aikit.WithTools`.

```go
type LookupOrderIn struct {
    OrderID string `json:"order_id" desc:"Customer order identifier"`
}

type LookupOrderOut struct {
    Status string `json:"status"`
    Total  int64  `json:"total_cents"`
}

lookupOrder := aikit.NewTool[LookupOrderIn, LookupOrderOut](
    "lookup_order",
    "Fetch current status and total for an order ID.",
    func(ctx context.Context, in LookupOrderIn) (LookupOrderOut, error) {
        return orders.Lookup(ctx, in.OrderID)
    },
    aikit.ReadOnly(),
    aikit.ToolTimeout(5*time.Second),
)

tools, err := aikit.Tools(lookupOrder)
if err != nil {
    return err
}

res, err := aikit.GenerateText(ctx, model, aikit.User("Where is order ord_123?"),
    aikit.WithTools(tools.Tools()...),
    aikit.WithMaxSteps(4),
)
```

### Tool Options

- `ReadOnly` marks a tool as side-effect-free.
- `Destructive` flags mutating or irreversible actions.
- `RequireApproval` makes calls wait for approval, either every call or only those where a predicate over the decoded input returns true. Set an `aikit.Approver` with `aikit.WithApprover`, or the run ends with `aikit.FinishApproval` and lists the waiting calls in `Response.Approvals`.
- `ToolTimeout` bounds per-call execution time.
- `Deferred` keeps a tool's full schema out of the initial prompt until loaded on demand.

When a `Toolset` contains `Deferred` tools, providers that support native deferred tool loading use it directly. On providers without native deferred loading, aikit emulates discovery via a BM25-backed `search_tools` meta-tool (once a toolset holds `aikit.DefaultToolSearchThreshold` deferred tools; change it with `aikit.WithToolSearchThreshold`) so large tool catalogs do not bloat every request.

If a model emits malformed JSON arguments for a tool call, call-time JSON repair attempts to recover valid arguments before invoking the handler.

### Provider-Hosted Tools

Hosted tools implement `aikit.HostedTool`. Pass them alongside local tools in `aikit.WithTools`:

- **OpenAI:** `openai.WebSearch()`, `openai.FileSearch(storeIDs...)`
- **Anthropic:** `anthropic.WebSearch(maxUses ...int)`, `anthropic.WebFetch()`, `anthropic.CodeExecution()`
- **Gemini:** `gemini.GoogleSearch()`

Hosted tools are bound to their vendor. See [Typed Errors and Failover](#typed-errors-and-failover) for how `aikit.Failover` handles them.

## Providers

### OpenAI (`aikit/openai`)

- `openai.New(key)` targets the OpenAI Responses API.
- `openai.Compatible(baseURL, key)` talks to OpenAI-compatible servers including Ollama, vLLM, Groq, xAI, DeepSeek, Mistral, OpenRouter, and Together.
- `openai.Azure(endpoint, deployment, key)` returns the `*openai.Model` of an Azure OpenAI deployment.

`New` and `Compatible` return an `*openai.Client`; call `client.Model(id)` for text. Both take `openai.Option`s such as `WithBaseURL`, `WithHTTPClient`, `WithHeader`, and `WithName`. `openai.WithChatCompletions()` makes `New` speak Chat Completions instead.

Besides text and structured generation, the client builds `EmbeddingModel(id)` (`aikit.Embedder`), `ImageModel(id)` (`aikit.ImageGenerator`), `SpeechModel(id)` (`aikit.SpeechGenerator`), and `TranscriptionModel(id)` (`aikit.Transcriber`).

### Anthropic (`aikit/anthropic`)

- `anthropic.New(key)` returns an `*anthropic.Client`; `client.Model(id)` returns the model.
- Supports prompt-cache breakpoints (`aikit.WithCache`), extended thinking (`aikit.WithReasoning`), and hosted tools (`anthropic.WebSearch()`, `anthropic.WebFetch()`, `anthropic.CodeExecution()`). `anthropic.WithBeta(flag)` adds an `anthropic-beta` flag.
- The Messages API requires `max_tokens`; without `aikit.WithMaxTokens` the driver sends `anthropic.DefaultMaxTokens` (4096).

### Gemini (`aikit/gemini`)

- `gemini.New(key)` returns a `*gemini.Client`; `client.Model(id)` returns the model and `client.EmbeddingModel(id)` an `aikit.Embedder`.
- Maps `aikit/schema` output onto `responseSchema` and supports Google Search grounding (`gemini.GoogleSearch()`).

## Typed Errors and Failover

Provider failures normalize to sentinel errors and `*aikit.ProviderError` (which exposes `RetryAfter` when the upstream returns a retry hint):

- `aikit.ErrRateLimited`
- `aikit.ErrOverloaded`
- `aikit.ErrInsufficientCredits`
- `aikit.ErrInvalidRequest`
- `aikit.ErrContextLength`
- `aikit.ErrContentFiltered`
- `aikit.ErrStopped`

Check `aikit.Failoverable(err)` to test whether an error is eligible for fallback. Wrap a primary model and fallbacks with `aikit.Failover`:

```go
model := aikit.Failover(primary, backupA, backupB) // an aikit.Model
```

`aikit.Failover` enforces three rules:

1. It fails over only when `aikit.Failoverable(err)` is true. Bad requests or context-length errors surface immediately.
2. On streams, failover happens strictly before the first content event is emitted. Once tokens have started flowing to the caller, the stream fails instead of splicing two completions together.
3. Requests that include provider-hosted tools only fail over to models from the same provider.

## Per-Step Middleware

Attach middleware with `aikit.WithMiddleware(...)`. Middleware runs around each step of a generation or tool loop.

- **`aikit.Budget(limits ...aikit.Limit)`**: stops a run before a step that would pass any limit. The limits are `aikit.MaxSteps(n)`, `aikit.MaxInputTokens(n)`, `aikit.MaxTotalTokens(n)`, and `aikit.MaxCost(usd, pricing)`. Cost caps use your own `aikit.Pricing`, a map from model ID to `aikit.Price` in USD per million tokens; aikit ships no built-in prices.
- **`aikit.Guard(gs ...aikit.Guardrail)`**: runs guardrails on each step's input and output (and on tool calls, for guardrails that implement `aikit.ToolCallGuardrail`). A refusal returns `*aikit.GuardrailError`.
- **`aikit.Redact(r aikit.Redactor, scope aikit.RedactScope)`**: rewrites text with `r`. `aikit.RedactPrompt` also hides values from the model; `aikit.RedactObserver` hides them only from observers.
- **`aikit.RouteModel(fn func(s *aikit.Step) aikit.Model)`**: picks each step's model, for example a smaller model for simple steps. Returning nil keeps the step's model.

Middleware (or any code) ends a run early with `aikit.Stop(reason)`, which matches `aikit.ErrStopped`.

```go
pricing := aikit.Pricing{
    cfg.AI.Model: {Input: 2.50, Output: 10.00}, // your numbers, USD per million tokens
}

res, err := aikit.GenerateText(ctx, model, msgs,
    aikit.WithTools(lookupOrder),
    aikit.WithMaxSteps(6),
    aikit.WithMiddleware(
        aikit.Redact(obs.PHIRedactor(), aikit.RedactPrompt),
        aikit.Budget(aikit.MaxTotalTokens(16000), aikit.MaxCost(0.10, pricing)),
        aikit.Guard(myGuardrail), // myGuardrail implements aikit.Guardrail
    ),
)
```

## Observability and Dev Dashboard

`github.com/fletchhq/aikit/obs` is the only aikit module that imports OpenTelemetry. Create an observer with `obs.NewObserver(tp, opts ...obs.Option)` and pass it with `aikit.WithObserver`:

- Emits OTel GenAI semantic convention spans on `tp` (the global provider when `tp` is nil): a run span, a `chat <model>` client span per model call, and an `execute_tool <name>` span per tool call.
- Counts tokens, steps, tool calls, failovers, guardrail trips, approvals, and stops in Prometheus metrics when given `obs.WithMetrics(m)`. A `*obs.Metrics` from `obs.NewMetrics()` is an `http.Handler`; `m.WriteTo(w)` appends the same text to another exposition.
- Keeps prompt and completion content **off** by default. Pass `aikit.WithContentCapture()` to opt in; content capture runs after `aikit.Redact` middleware so redacted values stay redacted.
- Redacts captured content with `obs.PHIRedactor()` by default. Swap it with `obs.WithContentRedactor(r)`, and replace error text on spans with `obs.WithErrorRedactor(fn)`.
- Pair `obs.PHIRedactor()` with `aikit.Redact` when handling regulated data.

```go
metrics := obs.NewMetrics()
observer := obs.NewObserver(tp, obs.WithMetrics(metrics))
mux.Handle("GET /metrics", metrics)

res, err := aikit.GenerateText(ctx, model, prompt, aikit.WithObserver(observer))
```

To inspect live calls in the [Fletch](https://github.com/fletchhq/fletch) Dev Dashboard, record runs with `airec.New(n, opts ...airec.Option)` from `github.com/fletchhq/aikit/airec`, which keeps the last `n` runs. A `*airec.Recorder` is an `aikit.Observer`: pass it with `aikit.WithObserver(rec)`. Register its `Panel` and `Action` methods as the panel with ID `ai`, and the dashboard draws runs, steps, tokens, tool input and output, and approvals. `airec.WithPricing(p)` adds a cost column.

`rec.Approver()` returns an `aikit.Approver` for development that waits until you press Approve or Reject in the panel.

```go
rec := airec.New(100)
// per call: aikit.WithObserver(rec), and aikit.WithApprover(rec.Approver()) in dev

app := fletch.New(
    fletch.WithDevDashboard(fletch.DevDashboard{
        Panels: []fletch.DevPanel{
            {ID: "ai", Title: "AI", Data: rec.Panel, Action: rec.Action},
        },
    }),
)
```

## Frontend Streaming (Vercel AI SDK)

`github.com/fletchhq/aikit/stream/vercel` encodes aikit stream events in the Vercel AI SDK wire format for browser clients. `vercel.NewSink(w)` sets the required response headers (`vercel.Headers`) and `vercel.Encode` writes events until the stream ends, then `[DONE]`. A stream error is sent to the client as an error chunk and also returned. `vercel.WithMessageID(id)` sets the assistant message ID.

```go
func streamHandler(w http.ResponseWriter, r *http.Request) {
    events := aikit.StreamText(r.Context(), model, aikit.User(prompt))
    if err := vercel.Encode(vercel.NewSink(w), events); err != nil {
        // The client already got an error chunk; log it.
        slog.Error("ai stream", "err", err)
    }
}
```

### AG-UI (`aikit/stream/agui`)

For CopilotKit and other AG-UI clients, `github.com/fletchhq/aikit/stream/agui` (part of the stdlib-only `aikit` module) encodes an `iter.Seq2[aikit.Event, error]` stream as AG-UI SSE events. Use `agui.Headers` for response headers and `agui.NewSink(w)` to adapt an `http.ResponseWriter` to `agui.Sink`:

```go
err := agui.Encode(
	agui.NewSink(w),
	events,
	agui.WithRunID(runID),
	agui.WithThreadID(threadID),
)
```

## Testing

`github.com/fletchhq/aikit/aitest` gives you deterministic unit tests without hitting live APIs:

- **Scripted fake models:** `aitest.NewModel(replies ...aitest.Reply)` returns an `*aitest.Model` that gives one turn per call. Build replies with `aitest.Text`, `aitest.CallTool(name, args)`, `aitest.Object`, and `aitest.Error`. `aitest.Func` answers from a function and `aitest.Fail(err)` fails every call. `m.As(provider, id)` renames a fake for failover and routing tests.
- **Assertions:** `aitest.AssertToolCalled(t, m, name, ...aitest.CallMatcher)` with `aitest.ArgsEqual`, and `aitest.AssertPrompted(t, m, ...aitest.PromptMatcher)` with `aitest.Contains`. `m.Requests()` and `m.ToolCalls()` expose what the fake saw.
- **HTTP cassettes:** `aitest.NewCassette(t, path)` replays a recorded exchange; `cassette.Client()` gives the `*http.Client` to hand to a provider's `WithHTTPClient`. Run with `AI_RECORD=1` to call the real API and save fixtures, then replay offline in CI.
- **Provider conformance:** run `aitest.ModelContract` against any custom `aikit.Model` to verify error mapping, streaming, and tool-loop invariants.

```go
func TestOrderSupport(t *testing.T) {
    m := aitest.NewModel(
        aitest.CallTool("lookup_order", `{"order_id":"ord_123"}`),
        aitest.Text("Order ord_123 shipped yesterday."),
    )

    answer, err := runSupport(t.Context(), m, "Where is order ord_123?")
    if err != nil {
        t.Fatal(err)
    }
    if answer != "Order ord_123 shipped yesterday." {
        t.Fatalf("answer = %q", answer)
    }

    aitest.AssertToolCalled(t, m, "lookup_order", aitest.ArgsEqual(`{"order_id":"ord_123"}`))
    aitest.AssertPrompted(t, m, aitest.Contains("ord_123"))
}
```

## Cloud Provider Drivers

### AWS Bedrock (`aikit/bedrock`)

`github.com/fletchhq/aikit/bedrock` calls the AWS SDK v2 Bedrock Runtime `Converse` and `ConverseStream` APIs with standard SigV4 signing:

```go
cfg, err := config.LoadDefaultConfig(ctx)
if err != nil {
	return err
}
m := bedrock.New(bedrockruntime.NewFromConfig(cfg)).Model(modelID)
```

Read `modelID` from app configuration rather than hard-coding model identifiers. `bedrock.Provider` is `"bedrock"` and `bedrock.DefaultMaxTokens` is `4096`.

### Google Vertex AI (`aikit/vertex`)

`github.com/fletchhq/aikit/vertex` reuses the `aikit/gemini` wire codecs over Google Application Default Credentials OAuth (`vertex.Scope = "https://www.googleapis.com/auth/cloud-platform"`):

```go
c, err := vertex.New(ctx, project, location)
if err != nil {
	return err
}
m := c.Model(modelID)
```

For custom credentials or endpoints, use `vertex.NewWithTokenSource(project, location, ts, opts...)` with `vertex.WithBaseURL` or `vertex.WithTransport` (`vertex.BaseURL(project, location)` builds the default regional endpoint).

`aikit/vertex` keeps the provider name `"gemini"`, so `Request.Provider["gemini"]` options and Gemini hosted tools apply without changes.

## Vectors and RAG

Core `aikit` defines the minimal vector retrieval types:

- `aikit.VectorStore` with `Upsert`, `Query`, and `Delete`.
- `aikit.VectorDoc{ID, Vector, Text, Meta}` and `aikit.VectorHit{VectorDoc, Score}`.
- `aikit.SimilaritySearch(store, embedder, ns, k)`: returns a read-only `aikit.Tool` that embeds the query and searches namespace `ns` for the top `k` hits.

### Nock Vector Store (`aikit/nock`)

`github.com/fletchhq/aikit/nock` provides `ainock.Vectors(db, dim)`, an `aikit.VectorStore` implementation backed by the `ai_vectors` table:

- **Postgres**: stores `vector(dim)` columns with a `pgvector` HNSW index.
- **SQLite**: stores little-endian float32 blobs and runs a pure-Go exact cosine scan (practical up to roughly 100k vectors per namespace).

Schema and DDL helpers:

- `ainock.VectorTable(dim)`: returns the `nock/schema` table definition for `ai_vectors`.
- `ainock.VectorSQL(dialect, dim)`: returns `(up, down string, err error)`, the DDL that creates and drops the table for a `nock.Dialect`.
- `ainock.CreateVectorTable(ctx, db, dim)`: runs the `up` DDL against a `nock.Executor`.

## Evals (`aikit/eval`)

Put behavioral evaluations in `*_eval_test.go` files gated behind `//go:build eval` so regular `go test ./...` runs stay fast and free of live model calls.

```go
//go:build eval

package evals_test

import (
	"testing"

	"github.com/fletchhq/aikit/eval"
)

func TestAssistantHelpfulness(t *testing.T) {
	eval.Run(t,
		eval.Model(m, opts...),
		eval.Cases{
			{Input: "How do I reset my password?", Expect: eval.Rubric("Explains the reset flow clearly without inventing URLs.")},
		},
		eval.Judge(judge),
		eval.Threshold(0.8),
		eval.Repeat(3),
	)
}
```

Key primitives:

- `eval.Model(m, opts...)` and `eval.Func`: wrap a model or custom Go function as the eval target.
- `eval.Evaluate(ctx, target, cases, opts...)`: programmatic runner when you are outside `testing.T`.
- `eval.Rubric(...)`, `eval.Contains(subs...)`, and `eval.CheckFunc`: expectation checkers.
- `eval.Judge(judge)`, `eval.Threshold(score)` (default `eval.DefaultThreshold = 0.8`), and `eval.Repeat(n)`: configure LLM-as-judge grading, pass thresholds, and multi-run averaging.
- `eval.ReportDirEnv` (`"FLETCH_EVAL_REPORT_DIR"`): environment variable controlling where JSON eval reports are written.

Run eval suites and compare against prior baselines with `fletch test --evals` (see Fletch's [CLI and AX](https://github.com/fletchhq/fletch/blob/main/docs/cli-and-ax.md) docs).
