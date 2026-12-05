// Package anthropic is the Anthropic Messages API driver for package aikit,
// written on net/http. It supports streaming, prompt-cache breakpoints,
// extended thinking, structured output, native tool search, and the hosted
// web search, web fetch, and code execution tools.
//
//	c := anthropic.New(os.Getenv("ANTHROPIC_API_KEY"))
//	res, err := aikit.GenerateText(ctx, c.Model("claude-sonnet-5-5"), aikit.User("Hi"))
package anthropic

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"net/http"
	"slices"
	"strings"

	"github.com/fletchhq/aikit"
	"github.com/fletchhq/aikit/internal/wire"
	"github.com/fletchhq/aikit/schema"
)

// DefaultBaseURL is the Anthropic API.
const DefaultBaseURL = "https://api.anthropic.com/v1"

// Version is the anthropic-version header sent with every request.
const Version = "2023-06-01"

// DefaultMaxTokens is the max_tokens sent when a request sets none; the
// Messages API requires one.
const DefaultMaxTokens = 4096

// Client is an Anthropic API client. It is safe for concurrent use.
type Client struct {
	key          string
	baseURL      string
	http         *http.Client
	header       http.Header
	nativeSearch bool
}

// Option configures a Client.
type Option func(*Client)

// WithHTTPClient sets the HTTP client. Default http.DefaultClient.
func WithHTTPClient(hc *http.Client) Option { return func(c *Client) { c.http = hc } }

// WithBaseURL sets the API base URL, such as a proxy.
func WithBaseURL(u string) Option { return func(c *Client) { c.baseURL = strings.TrimSuffix(u, "/") } }

// WithHeader adds a header to every request.
func WithHeader(k, v string) Option { return func(c *Client) { c.header.Add(k, v) } }

// WithBeta adds an anthropic-beta feature flag to every request.
func WithBeta(flag string) Option { return WithHeader("anthropic-beta", flag) }

// WithNativeToolSearch turns the API's tool search tool on or off for
// deferred tools. Default on.
func WithNativeToolSearch(on bool) Option { return func(c *Client) { c.nativeSearch = on } }

// New returns a client.
func New(key string, opts ...Option) *Client {
	c := &Client{key: key, baseURL: DefaultBaseURL, http: http.DefaultClient, header: http.Header{}, nativeSearch: true}
	for _, o := range opts {
		o(c)
	}
	return c
}

// Model returns the model id.
func (c *Client) Model(id string) *Model { return &Model{c: c, id: id} }

// Model is one Anthropic model. It implements aikit.Model.
type Model struct {
	c  *Client
	id string
}

// Provider returns "anthropic".
func (m *Model) Provider() string { return "anthropic" }

// ID returns the model ID.
func (m *Model) ID() string { return m.id }

// NativeToolSearch reports whether deferred tools use the API's tool
// search tool.
func (m *Model) NativeToolSearch() bool { return m.c.nativeSearch }

func (m *Model) post(ctx context.Context, body map[string]any, betas []string) (*http.Response, error) {
	h := m.c.header.Clone()
	h.Set("x-api-key", m.c.key)
	h.Set("anthropic-version", Version)
	for _, b := range betas {
		if !slices.Contains(h.Values("anthropic-beta"), b) {
			h.Add("anthropic-beta", b)
		}
	}
	if v := h.Values("anthropic-beta"); len(v) > 1 {
		h.Set("anthropic-beta", strings.Join(v, ","))
	}
	return wire.Post(ctx, m.c.http, m.c.baseURL+"/messages", h, body, func(status int, hh http.Header, b []byte) error {
		return wire.StatusError("anthropic", m.id, status, hh, b)
	})
}

// hosted is a tool Anthropic runs itself.
type hosted struct {
	name string
	spec map[string]any
	beta string
}

func (h *hosted) Name() string                 { return h.name }
func (h *hosted) Description() string          { return "Anthropic hosted " + h.name }
func (h *hosted) InputSchema() json.RawMessage { return json.RawMessage(`{"type":"object"}`) }
func (h *hosted) HostedBy() string             { return "anthropic" }
func (h *hosted) Call(context.Context, json.RawMessage) (json.RawMessage, error) {
	return nil, errors.New("anthropic: hosted tools run at Anthropic")
}

// WebSearch is Anthropic's hosted web search. maxUses caps searches per
// request; 0 leaves it to the API.
func WebSearch(maxUses ...int) aikit.HostedTool {
	spec := map[string]any{"type": "web_search_20250305", "name": "web_search"}
	if len(maxUses) > 0 && maxUses[0] > 0 {
		spec["max_uses"] = maxUses[0]
	}
	return &hosted{name: "web_search", spec: spec}
}

// WebFetch is Anthropic's hosted web page fetcher.
func WebFetch() aikit.HostedTool {
	return &hosted{name: "web_fetch", spec: map[string]any{"type": "web_fetch_20250910", "name": "web_fetch"}, beta: "web-fetch-2025-09-10"}
}

// CodeExecution is Anthropic's hosted code sandbox.
func CodeExecution() aikit.HostedTool {
	return &hosted{name: "code_execution", spec: map[string]any{"type": "code_execution_20250825", "name": "code_execution"}, beta: "code-execution-2025-08-25"}
}

var ephemeral = map[string]any{"type": "ephemeral"}

func b64(b []byte) string { return base64.StdEncoding.EncodeToString(b) }

func (m *Model) body(req *aikit.Request, stream bool) (map[string]any, []string, error) {
	body := map[string]any{"model": m.id}
	var betas []string
	system := req.System
	type turn struct {
		role    string
		content []any
	}
	var turns []turn
	add := func(role string, blocks ...any) {
		if len(blocks) == 0 {
			return
		}
		if n := len(turns); n > 0 && turns[n-1].role == role {
			turns[n-1].content = append(turns[n-1].content, blocks...)
			return
		}
		turns = append(turns, turn{role: role, content: blocks})
	}
	for _, msg := range req.Messages {
		switch msg.Role {
		case aikit.RoleSystem:
			system = strings.TrimSpace(system + "\n\n" + msg.Text())
		case aikit.RoleUser:
			blocks, err := userBlocks(msg.Parts)
			if err != nil {
				return nil, nil, err
			}
			add("user", blocks...)
		case aikit.RoleAssistant:
			add("assistant", assistantBlocks(msg.Parts)...)
		case aikit.RoleTool:
			var blocks []any
			for _, p := range msg.Parts {
				if r, ok := p.(aikit.ToolResult); ok {
					b := map[string]any{"type": "tool_result", "tool_use_id": r.CallID, "content": string(r.Output)}
					if r.IsError {
						b["is_error"] = true
					}
					blocks = append(blocks, b)
				}
			}
			add("user", blocks...)
		}
	}
	msgs := make([]any, len(turns))
	for i, t := range turns {
		if i == len(turns)-1 && req.Cache&aikit.CacheHistory != 0 {
			if last, ok := t.content[len(t.content)-1].(map[string]any); ok {
				last["cache_control"] = ephemeral
			}
		}
		msgs[i] = map[string]any{"role": t.role, "content": t.content}
	}
	body["messages"] = msgs
	if system != "" {
		sb := map[string]any{"type": "text", "text": system}
		if req.Cache&aikit.CacheSystem != 0 {
			sb["cache_control"] = ephemeral
		}
		body["system"] = []any{sb}
	}
	tools, tb, err := m.tools(req)
	if err != nil {
		return nil, nil, err
	}
	betas = append(betas, tb...)
	if len(tools) > 0 {
		body["tools"] = tools
	}
	switch req.ToolChoice {
	case aikit.ToolAuto:
	case aikit.ToolNone:
		body["tool_choice"] = map[string]any{"type": "none"}
	case aikit.ToolRequired:
		body["tool_choice"] = map[string]any{"type": "any"}
	default:
		body["tool_choice"] = map[string]any{"type": "tool", "name": string(req.ToolChoice)}
	}
	maxTokens := cmp.Or(req.MaxTokens, DefaultMaxTokens)
	if budget := thinkingBudget(req.Reasoning); budget > 0 {
		body["thinking"] = map[string]any{"type": "enabled", "budget_tokens": budget}
		// max_tokens must exceed the thinking budget.
		maxTokens += budget
	} else if req.Temperature != nil {
		body["temperature"] = *req.Temperature
	}
	body["max_tokens"] = maxTokens
	if req.Output != nil {
		s, err := schema.Transform(req.Output.JSON, "anthropic")
		if err != nil {
			return nil, nil, fmt.Errorf("%w: %v", aikit.ErrInvalidRequest, err)
		}
		body["output_config"] = map[string]any{"format": map[string]any{"type": "json_schema", "schema": json.RawMessage(s)}}
	}
	if stream {
		body["stream"] = true
	}
	wire.Merge(body, req.Provider["anthropic"])
	return body, betas, nil
}

func thinkingBudget(r *aikit.ReasoningOptions) int {
	if r == nil {
		return 0
	}
	if r.BudgetTokens > 0 {
		return max(r.BudgetTokens, 1024)
	}
	switch r.Effort {
	case "low":
		return 2048
	case "medium":
		return 8192
	case "high":
		return 24576
	}
	return 0
}

func source(mime, url string, data []byte) map[string]any {
	if url != "" {
		return map[string]any{"type": "url", "url": url}
	}
	return map[string]any{"type": "base64", "media_type": mime, "data": b64(data)}
}

func userBlocks(parts []aikit.Part) ([]any, error) {
	var out []any
	for _, p := range parts {
		switch x := p.(type) {
		case aikit.Text:
			out = append(out, map[string]any{"type": "text", "text": x.Text})
		case aikit.Image:
			out = append(out, map[string]any{"type": "image", "source": source(cmp.Or(x.MIMEType, "image/png"), x.URL, x.Data)})
		case aikit.File:
			src := source(cmp.Or(x.MIMEType, "application/pdf"), x.URL, x.Data)
			if x.FileID != "" {
				src = map[string]any{"type": "file", "file_id": x.FileID}
			}
			out = append(out, map[string]any{"type": "document", "source": src})
		case aikit.Audio:
			return nil, fmt.Errorf("%w: anthropic takes no audio input", aikit.ErrInvalidRequest)
		}
	}
	return out, nil
}

func assistantBlocks(parts []aikit.Part) []any {
	var out []any
	for _, p := range parts {
		switch x := p.(type) {
		case aikit.Reasoning:
			switch {
			case x.Redacted != "":
				out = append(out, map[string]any{"type": "redacted_thinking", "data": x.Redacted})
			case x.Signature != "":
				out = append(out, map[string]any{"type": "thinking", "thinking": x.Text, "signature": x.Signature})
			}
		case aikit.Text:
			if x.Text != "" {
				out = append(out, map[string]any{"type": "text", "text": x.Text})
			}
		case aikit.ToolCall:
			typ := "tool_use"
			if x.Hosted {
				typ = "server_tool_use"
			}
			out = append(out, map[string]any{"type": typ, "id": x.ID, "name": x.Name, "input": inputOrEmpty(x.Args)})
		case aikit.ToolResult:
			if json.Valid(x.Output) && len(x.Output) > 0 && x.Output[0] == '{' {
				out = append(out, json.RawMessage(x.Output))
			}
		}
	}
	return out
}

func inputOrEmpty(a json.RawMessage) json.RawMessage {
	if len(a) == 0 || !json.Valid(a) {
		return json.RawMessage("{}")
	}
	return a
}

func (m *Model) tools(req *aikit.Request) ([]any, []string, error) {
	var out []any
	var betas []string
	deferred := false
	for _, t := range req.Tools {
		if h, ok := t.(aikit.HostedTool); ok {
			hh, mine := h.(*hosted)
			if !mine {
				return nil, nil, wire.HostedError("anthropic", h)
			}
			out = append(out, hh.spec)
			if hh.beta != "" {
				betas = append(betas, hh.beta)
			}
			continue
		}
		def := map[string]any{"name": t.Name(), "description": t.Description(), "input_schema": inputSchema(t.InputSchema())}
		if d, ok := t.(aikit.ToolDeferred); ok && d.Deferred() && req.DeferTools {
			def["defer_loading"] = true
			deferred = true
		}
		out = append(out, def)
	}
	if deferred {
		out = append(out, map[string]any{"type": "tool_search_tool_bm25_20251119", "name": "tool_search_tool_bm25"})
	}
	if req.Cache&aikit.CacheTools != 0 {
		// The breakpoint goes on the last tool that loads up front.
		for i := len(out) - 1; i >= 0; i-- {
			if d, ok := out[i].(map[string]any); ok && d["defer_loading"] == nil {
				d["cache_control"] = ephemeral
				break
			}
		}
	}
	return out, betas, nil
}

func inputSchema(s json.RawMessage) json.RawMessage {
	if len(s) == 0 {
		return json.RawMessage(`{"type":"object","properties":{}}`)
	}
	return s
}

type usage struct {
	InputTokens              int `json:"input_tokens"`
	OutputTokens             int `json:"output_tokens"`
	CacheCreationInputTokens int `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int `json:"cache_read_input_tokens"`
}

func (u usage) usage() aikit.Usage {
	return aikit.Usage{
		Input:      u.InputTokens + u.CacheReadInputTokens + u.CacheCreationInputTokens,
		Output:     u.OutputTokens,
		CacheRead:  u.CacheReadInputTokens,
		CacheWrite: u.CacheCreationInputTokens,
	}
}

type block struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Thinking  string          `json:"thinking"`
	Signature string          `json:"signature"`
	Data      string          `json:"data"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
}

type message struct {
	Content    []json.RawMessage `json:"content"`
	StopReason string            `json:"stop_reason"`
	Usage      usage             `json:"usage"`
}

func finishReason(stop string, m aikit.Message) aikit.FinishReason {
	switch stop {
	case "end_turn", "stop_sequence", "":
		return aikit.FinishStop
	case "max_tokens", "model_context_window_exceeded":
		return aikit.FinishLength
	case "tool_use":
		for _, c := range m.ToolCalls() {
			if !c.Hosted {
				return aikit.FinishToolCalls
			}
		}
		return aikit.FinishStop
	case "refusal":
		return aikit.FinishContentFilter
	}
	return aikit.FinishOther
}

// part turns one content block into a message part. Hosted tool results
// keep their raw block, so they go back unchanged.
func part(raw json.RawMessage) (aikit.Part, error) {
	var b block
	if err := json.Unmarshal(raw, &b); err != nil {
		return nil, fmt.Errorf("anthropic: decode content block: %w", err)
	}
	switch b.Type {
	case "text":
		return aikit.Text{Text: b.Text}, nil
	case "thinking":
		return aikit.Reasoning{Text: b.Thinking, Signature: b.Signature}, nil
	case "redacted_thinking":
		return aikit.Reasoning{Redacted: b.Data}, nil
	case "tool_use":
		return aikit.ToolCall{ID: b.ID, Name: b.Name, Args: inputOrEmpty(b.Input)}, nil
	case "server_tool_use":
		return aikit.ToolCall{ID: b.ID, Name: b.Name, Args: inputOrEmpty(b.Input), Hosted: true}, nil
	}
	var res struct {
		ToolUseID string `json:"tool_use_id"`
	}
	_ = json.Unmarshal(raw, &res)
	return aikit.ToolResult{CallID: res.ToolUseID, Name: b.Type, Output: append(json.RawMessage(nil), raw...)}, nil
}

func (m *Model) parse(raw []byte) (*aikit.Response, error) {
	var msg message
	if err := json.Unmarshal(raw, &msg); err != nil {
		return nil, fmt.Errorf("anthropic: decode response: %w", err)
	}
	out := aikit.Message{Role: aikit.RoleAssistant}
	for _, c := range msg.Content {
		p, err := part(c)
		if err != nil {
			return nil, err
		}
		out.Parts = append(out.Parts, p)
	}
	return &aikit.Response{Message: out, FinishReason: finishReason(msg.StopReason, out), Usage: msg.Usage.usage(), Raw: raw}, nil
}

// Generate sends one request.
func (m *Model) Generate(ctx context.Context, req *aikit.Request) (*aikit.Response, error) {
	body, betas, err := m.body(req, false)
	if err != nil {
		return nil, err
	}
	res, err := m.post(ctx, body, betas)
	if err != nil {
		return nil, err
	}
	var raw json.RawMessage
	if _, err := wire.DecodeJSON(res, &raw); err != nil {
		return nil, err
	}
	return m.parse(raw)
}

// Stream sends one streaming request.
func (m *Model) Stream(ctx context.Context, req *aikit.Request) iter.Seq2[aikit.Event, error] {
	return func(yield func(aikit.Event, error) bool) {
		body, betas, err := m.body(req, true)
		if err != nil {
			yield(nil, err)
			return
		}
		res, err := m.post(ctx, body, betas)
		if err != nil {
			yield(nil, err)
			return
		}
		defer res.Body.Close()
		type open struct {
			raw   json.RawMessage
			block block
			text  strings.Builder
			think strings.Builder
			sig   strings.Builder
			args  strings.Builder
		}
		blocks := map[int]*open{}
		var order []int
		var u usage
		stop := ""
		for ev, err := range wire.Events(res.Body) {
			if err != nil {
				yield(nil, err)
				return
			}
			var x struct {
				Type         string          `json:"type"`
				Index        int             `json:"index"`
				ContentBlock json.RawMessage `json:"content_block"`
				Delta        struct {
					Type        string `json:"type"`
					Text        string `json:"text"`
					Thinking    string `json:"thinking"`
					Signature   string `json:"signature"`
					PartialJSON string `json:"partial_json"`
					StopReason  string `json:"stop_reason"`
				} `json:"delta"`
				Message struct {
					Usage usage `json:"usage"`
				} `json:"message"`
				Usage *usage `json:"usage"`
				Error struct {
					Type    string `json:"type"`
					Message string `json:"message"`
				} `json:"error"`
			}
			if ev.Data == "" || json.Unmarshal([]byte(ev.Data), &x) != nil {
				continue
			}
			var out aikit.Event
			switch x.Type {
			case "message_start":
				u = x.Message.Usage
			case "content_block_start":
				o := &open{raw: x.ContentBlock}
				_ = json.Unmarshal(x.ContentBlock, &o.block)
				blocks[x.Index] = o
				order = append(order, x.Index)
				switch o.block.Type {
				case "tool_use":
					out = aikit.ToolCallStart{ID: o.block.ID, Name: o.block.Name}
				case "text":
					if o.block.Text != "" {
						o.text.WriteString(o.block.Text)
						out = aikit.TextDelta{Text: o.block.Text}
					}
				}
			case "content_block_delta":
				o := blocks[x.Index]
				if o == nil {
					continue
				}
				switch x.Delta.Type {
				case "text_delta":
					o.text.WriteString(x.Delta.Text)
					out = aikit.TextDelta{Text: x.Delta.Text}
				case "thinking_delta":
					o.think.WriteString(x.Delta.Thinking)
					out = aikit.ReasoningDelta{Text: x.Delta.Thinking}
				case "signature_delta":
					o.sig.WriteString(x.Delta.Signature)
				case "input_json_delta":
					o.args.WriteString(x.Delta.PartialJSON)
					if o.block.Type == "tool_use" {
						out = aikit.ToolCallDelta{ID: o.block.ID, Args: x.Delta.PartialJSON}
					}
				}
			case "content_block_stop":
				if o := blocks[x.Index]; o != nil && o.block.Type == "tool_use" {
					out = aikit.ToolCallEnd{Call: aikit.ToolCall{ID: o.block.ID, Name: o.block.Name, Args: wire.ArgsJSON(o.args.String())}}
				}
			case "message_delta":
				if x.Delta.StopReason != "" {
					stop = x.Delta.StopReason
				}
				if x.Usage != nil {
					u.OutputTokens = x.Usage.OutputTokens
					if x.Usage.InputTokens > 0 {
						u.InputTokens = x.Usage.InputTokens
					}
				}
			case "message_stop":
				msg := aikit.Message{Role: aikit.RoleAssistant}
				for _, i := range order {
					o := blocks[i]
					switch o.block.Type {
					case "text":
						msg.Parts = append(msg.Parts, aikit.Text{Text: o.text.String()})
					case "thinking":
						msg.Parts = append(msg.Parts, aikit.Reasoning{Text: o.think.String(), Signature: o.block.Signature + o.sig.String()})
					case "redacted_thinking":
						msg.Parts = append(msg.Parts, aikit.Reasoning{Redacted: o.block.Data})
					case "tool_use", "server_tool_use":
						msg.Parts = append(msg.Parts, aikit.ToolCall{ID: o.block.ID, Name: o.block.Name, Args: wire.ArgsJSON(o.args.String()), Hosted: o.block.Type == "server_tool_use"})
					default:
						p, err := part(o.raw)
						if err != nil {
							yield(nil, err)
							return
						}
						msg.Parts = append(msg.Parts, p)
					}
				}
				yield(aikit.Finish{Response: &aikit.Response{Message: msg, FinishReason: finishReason(stop, msg), Usage: u.usage()}}, nil)
				return
			case "error":
				yield(nil, wire.StreamError("anthropic", m.id, x.Error.Type, x.Error.Message))
				return
			}
			if out != nil && !yield(out, nil) {
				return
			}
		}
		yield(nil, fmt.Errorf("anthropic: stream ended without message_stop: %w", wire.ErrNoBody))
	}
}
