// Package bedrock is the Amazon Bedrock driver for aikit, on the Converse and
// ConverseStream APIs of the AWS SDK, which signs requests with SigV4 and
// decodes the event stream.
//
//	cfg, _ := config.LoadDefaultConfig(ctx)
//	m := bedrock.New(bedrockruntime.NewFromConfig(cfg)).Model(modelID)
package bedrock

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
	"mime"
	"net/http"
	"regexp"
	"strings"

	"github.com/aws/aws-sdk-go-v2/aws"
	awshttp "github.com/aws/aws-sdk-go-v2/aws/transport/http"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime/document"
	"github.com/aws/aws-sdk-go-v2/service/bedrockruntime/types"
	"github.com/aws/smithy-go"

	"github.com/fletchhq/aikit"
	"github.com/fletchhq/aikit/internal/wire"
)

// Provider is the provider name of Bedrock models.
const Provider = "bedrock"

// DefaultMaxTokens is the output limit when a request sets none.
const DefaultMaxTokens = 4096

// API is the part of *bedrockruntime.Client the driver uses.
type API interface {
	Converse(ctx context.Context, in *bedrockruntime.ConverseInput, opts ...func(*bedrockruntime.Options)) (*bedrockruntime.ConverseOutput, error)
	ConverseStream(ctx context.Context, in *bedrockruntime.ConverseStreamInput, opts ...func(*bedrockruntime.Options)) (*bedrockruntime.ConverseStreamOutput, error)
}

// Client is a Bedrock client. It is safe for concurrent use.
type Client struct{ api API }

// New returns a client on api, usually a *bedrockruntime.Client.
func New(api API) *Client { return &Client{api: api} }

// Model returns the model or inference profile id.
func (c *Client) Model(id string) *Model { return &Model{c: c, id: id} }

// Model is one Bedrock model. It implements aikit.Model.
type Model struct {
	c  *Client
	id string
}

// Provider implements aikit.Model.
func (m *Model) Provider() string { return Provider }

// ID implements aikit.Model.
func (m *Model) ID() string { return m.id }

// request is the shared body of ConverseInput and ConverseStreamInput.
type request struct {
	system    []types.SystemContentBlock
	messages  []types.Message
	tools     *types.ToolConfiguration
	inference *types.InferenceConfiguration
	output    *types.OutputConfig
	extra     document.Interface
}

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: bedrock: %s", aikit.ErrInvalidRequest, fmt.Sprintf(format, args...))
}

func jsonDoc(raw json.RawMessage) (document.Interface, error) {
	var v any
	if len(raw) == 0 {
		v = map[string]any{}
	} else if err := json.Unmarshal(raw, &v); err != nil {
		return nil, err
	}
	return document.NewLazyDocument(v), nil
}

func imageFormat(mimeType string) (types.ImageFormat, bool) {
	for _, f := range types.ImageFormat("").Values() {
		if mimeType == "image/"+string(f) || (f == types.ImageFormatJpeg && mimeType == "image/jpg") {
			return f, true
		}
	}
	return "", false
}

var docFormats = map[string]types.DocumentFormat{
	"application/pdf": types.DocumentFormatPdf, "text/csv": types.DocumentFormatCsv, "application/msword": types.DocumentFormatDoc,
	"application/vnd.openxmlformats-officedocument.wordprocessingml.document": types.DocumentFormatDocx,
	"application/vnd.ms-excel": types.DocumentFormatXls, "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet": types.DocumentFormatXlsx,
	"text/html": types.DocumentFormatHtml, "text/plain": types.DocumentFormatTxt, "text/markdown": types.DocumentFormatMd,
}

var docNameRE = regexp.MustCompile(`[^A-Za-z0-9 ()\[\]-]+`)

func content(p aikit.Part) (types.ContentBlock, error) {
	switch x := p.(type) {
	case aikit.Text:
		return &types.ContentBlockMemberText{Value: x.Text}, nil
	case aikit.Image:
		f, ok := imageFormat(x.MIMEType)
		if len(x.Data) == 0 || !ok {
			return nil, invalid("images must be inline png, jpeg, gif, or webp data")
		}
		return &types.ContentBlockMemberImage{Value: types.ImageBlock{Format: f, Source: &types.ImageSourceMemberBytes{Value: x.Data}}}, nil
	case aikit.File:
		mt, _, _ := mime.ParseMediaType(x.MIMEType)
		f, ok := docFormats[mt]
		if len(x.Data) == 0 || !ok {
			return nil, invalid("file %q must be inline data of a supported document type", x.Name)
		}
		name := strings.TrimSpace(docNameRE.ReplaceAllString(x.Name, " "))
		if name == "" {
			name = "document"
		}
		return &types.ContentBlockMemberDocument{Value: types.DocumentBlock{Format: f, Name: aws.String(name), Source: &types.DocumentSourceMemberBytes{Value: x.Data}}}, nil
	case aikit.ToolCall:
		in, err := jsonDoc(x.Args)
		if err != nil {
			return nil, invalid("tool call %s arguments: %v", x.Name, err)
		}
		return &types.ContentBlockMemberToolUse{Value: types.ToolUseBlock{ToolUseId: aws.String(x.ID), Name: aws.String(x.Name), Input: in}}, nil
	case aikit.ToolResult:
		block := types.ToolResultBlock{ToolUseId: aws.String(x.CallID), Status: types.ToolResultStatusSuccess}
		if x.IsError {
			block.Status = types.ToolResultStatusError
		}
		if len(x.Output) > 0 && x.Output[0] == '{' && json.Valid(x.Output) {
			d, _ := jsonDoc(x.Output)
			block.Content = []types.ToolResultContentBlock{&types.ToolResultContentBlockMemberJson{Value: d}}
		} else {
			block.Content = []types.ToolResultContentBlock{&types.ToolResultContentBlockMemberText{Value: string(x.Output)}}
		}
		return &types.ContentBlockMemberToolResult{Value: block}, nil
	case aikit.Reasoning:
		if x.Redacted != "" {
			return &types.ContentBlockMemberReasoningContent{Value: &types.ReasoningContentBlockMemberRedactedContent{Value: []byte(x.Redacted)}}, nil
		}
		if x.Signature == "" {
			return nil, nil
		}
		return &types.ContentBlockMemberReasoningContent{Value: &types.ReasoningContentBlockMemberReasoningText{Value: types.ReasoningTextBlock{Text: aws.String(x.Text), Signature: aws.String(x.Signature)}}}, nil
	}
	return nil, invalid("unsupported part %T", p)
}

func (m *Model) request(req *aikit.Request) (*request, error) {
	r := &request{}
	if req.System != "" {
		r.system = append(r.system, &types.SystemContentBlockMemberText{Value: req.System})
	}
	for _, msg := range req.Messages {
		if msg.Role == aikit.RoleSystem {
			r.system = append(r.system, &types.SystemContentBlockMemberText{Value: msg.Text()})
			continue
		}
		role := types.ConversationRoleUser
		if msg.Role == aikit.RoleAssistant {
			role = types.ConversationRoleAssistant
		}
		var blocks []types.ContentBlock
		for _, p := range msg.Parts {
			b, err := content(p)
			if err != nil {
				return nil, err
			}
			if b != nil {
				blocks = append(blocks, b)
			}
		}
		if len(blocks) == 0 {
			continue
		}
		// Converse wants roles to alternate; tool results travel as user.
		if n := len(r.messages); n > 0 && r.messages[n-1].Role == role {
			r.messages[n-1].Content = append(r.messages[n-1].Content, blocks...)
			continue
		}
		r.messages = append(r.messages, types.Message{Role: role, Content: blocks})
	}
	if len(r.system) > 0 && req.Cache&aikit.CacheSystem != 0 {
		r.system = append(r.system, &types.SystemContentBlockMemberCachePoint{Value: types.CachePointBlock{Type: types.CachePointTypeDefault}})
	}
	if len(req.Tools) > 0 {
		cfg := &types.ToolConfiguration{}
		for _, t := range req.Tools {
			if h, ok := t.(aikit.HostedTool); ok {
				return nil, wire.HostedError(Provider, h)
			}
			schema, err := jsonDoc(t.InputSchema())
			if err != nil {
				return nil, invalid("tool %s schema: %v", t.Name(), err)
			}
			cfg.Tools = append(cfg.Tools, &types.ToolMemberToolSpec{Value: types.ToolSpecification{
				Name: aws.String(t.Name()), Description: aws.String(t.Description()), InputSchema: &types.ToolInputSchemaMemberJson{Value: schema},
			}})
		}
		if req.Cache&aikit.CacheTools != 0 {
			cfg.Tools = append(cfg.Tools, &types.ToolMemberCachePoint{Value: types.CachePointBlock{Type: types.CachePointTypeDefault}})
		}
		switch req.ToolChoice {
		case aikit.ToolAuto, aikit.ToolNone:
		case aikit.ToolRequired:
			cfg.ToolChoice = &types.ToolChoiceMemberAny{}
		default:
			cfg.ToolChoice = &types.ToolChoiceMemberTool{Value: types.SpecificToolChoice{Name: aws.String(string(req.ToolChoice))}}
		}
		r.tools = cfg
	}
	maxTokens := req.MaxTokens
	if maxTokens <= 0 {
		maxTokens = DefaultMaxTokens
	}
	r.inference = &types.InferenceConfiguration{MaxTokens: aws.Int32(int32(min(maxTokens, 1<<31-1)))}
	if req.Temperature != nil {
		r.inference.Temperature = aws.Float32(float32(*req.Temperature))
	}
	if req.Output != nil {
		name := req.Output.Name
		if name == "" {
			name = "output"
		}
		r.output = &types.OutputConfig{TextFormat: &types.OutputFormat{
			Type:      types.OutputFormatTypeJsonSchema,
			Structure: &types.OutputFormatStructureMemberJsonSchema{Value: types.JsonSchemaDefinition{Name: aws.String(name), Schema: aws.String(string(req.Output.JSON))}},
		}}
	}
	extra := map[string]any{}
	if rs := req.Reasoning; rs != nil {
		if rs.BudgetTokens > 0 {
			extra["thinking"] = map[string]any{"type": "enabled", "budget_tokens": rs.BudgetTokens}
		} else if rs.Effort != "" {
			if r.output == nil {
				r.output = &types.OutputConfig{}
			}
			r.output.Effort = aws.String(rs.Effort)
		}
	}
	wire.Merge(extra, req.Provider[Provider])
	if len(extra) > 0 {
		r.extra = document.NewLazyDocument(extra)
	}
	return r, nil
}

func usage(u *types.TokenUsage) aikit.Usage {
	if u == nil {
		return aikit.Usage{}
	}
	return aikit.Usage{
		Input:      int(aws.ToInt32(u.InputTokens)),
		Output:     int(aws.ToInt32(u.OutputTokens)),
		CacheRead:  int(aws.ToInt32(u.CacheReadInputTokens)),
		CacheWrite: int(aws.ToInt32(u.CacheWriteInputTokens)),
	}
}

func (m *Model) finish(stop types.StopReason, msg aikit.Message) (aikit.FinishReason, error) {
	switch stop {
	case types.StopReasonEndTurn, types.StopReasonStopSequence:
		return aikit.FinishStop, nil
	case types.StopReasonToolUse:
		return aikit.FinishToolCalls, nil
	case types.StopReasonMaxTokens:
		return aikit.FinishLength, nil
	case types.StopReasonGuardrailIntervened, types.StopReasonContentFiltered:
		return aikit.FinishContentFilter, nil
	case types.StopReasonModelContextWindowExceeded:
		return "", &aikit.ProviderError{Provider: Provider, Model: m.id, Code: string(stop), Message: "context window exceeded", Err: aikit.ErrContextLength}
	}
	if len(msg.ToolCalls()) > 0 {
		return aikit.FinishToolCalls, nil
	}
	return aikit.FinishOther, nil
}

func docJSON(d document.Interface) json.RawMessage {
	if d == nil {
		return json.RawMessage("{}")
	}
	var v any
	if err := d.UnmarshalSmithyDocument(&v); err != nil {
		return json.RawMessage("{}")
	}
	b, err := json.Marshal(v)
	if err != nil {
		return json.RawMessage("{}")
	}
	return b
}

func parts(blocks []types.ContentBlock) []aikit.Part {
	var out []aikit.Part
	for _, b := range blocks {
		switch x := b.(type) {
		case *types.ContentBlockMemberText:
			out = append(out, aikit.Text{Text: x.Value})
		case *types.ContentBlockMemberToolUse:
			out = append(out, aikit.ToolCall{ID: aws.ToString(x.Value.ToolUseId), Name: aws.ToString(x.Value.Name), Args: docJSON(x.Value.Input)})
		case *types.ContentBlockMemberReasoningContent:
			switch r := x.Value.(type) {
			case *types.ReasoningContentBlockMemberReasoningText:
				out = append(out, aikit.Reasoning{Text: aws.ToString(r.Value.Text), Signature: aws.ToString(r.Value.Signature)})
			case *types.ReasoningContentBlockMemberRedactedContent:
				out = append(out, aikit.Reasoning{Redacted: string(r.Value)})
			}
		}
	}
	return out
}

// Generate implements aikit.Model with Converse.
func (m *Model) Generate(ctx context.Context, req *aikit.Request) (*aikit.Response, error) {
	r, err := m.request(req)
	if err != nil {
		return nil, err
	}
	out, err := m.c.api.Converse(ctx, &bedrockruntime.ConverseInput{
		ModelId: aws.String(m.id), System: r.system, Messages: r.messages, ToolConfig: r.tools,
		InferenceConfig: r.inference, OutputConfig: r.output, AdditionalModelRequestFields: r.extra,
	})
	if err != nil {
		return nil, m.mapError(err)
	}
	msg := aikit.Message{Role: aikit.RoleAssistant}
	if o, ok := out.Output.(*types.ConverseOutputMemberMessage); ok {
		msg.Parts = parts(o.Value.Content)
	}
	finish, err := m.finish(out.StopReason, msg)
	if err != nil {
		return nil, err
	}
	return &aikit.Response{Message: msg, FinishReason: finish, Usage: usage(out.Usage)}, nil
}

type streamCall struct {
	id, name string
	args     strings.Builder
}

// Stream implements aikit.Model with ConverseStream.
func (m *Model) Stream(ctx context.Context, req *aikit.Request) iter.Seq2[aikit.Event, error] {
	return func(yield func(aikit.Event, error) bool) {
		r, err := m.request(req)
		if err != nil {
			yield(nil, err)
			return
		}
		out, err := m.c.api.ConverseStream(ctx, &bedrockruntime.ConverseStreamInput{
			ModelId: aws.String(m.id), System: r.system, Messages: r.messages, ToolConfig: r.tools,
			InferenceConfig: r.inference, OutputConfig: r.output, AdditionalModelRequestFields: r.extra,
		})
		if err != nil {
			yield(nil, m.mapError(err))
			return
		}
		stream := out.GetStream()
		defer stream.Close()
		var (
			text, think   strings.Builder
			thinkSig      string
			calls         = map[int32]*streamCall{}
			done          []aikit.ToolCall
			stop          types.StopReason
			use           aikit.Usage
			sawStop, sent bool
		)
		for ev := range stream.Events() {
			var evs []aikit.Event
			switch x := ev.(type) {
			case *types.ConverseStreamOutputMemberContentBlockStart:
				if tu, ok := x.Value.Start.(*types.ContentBlockStartMemberToolUse); ok {
					c := &streamCall{id: aws.ToString(tu.Value.ToolUseId), name: aws.ToString(tu.Value.Name)}
					calls[aws.ToInt32(x.Value.ContentBlockIndex)] = c
					evs = append(evs, aikit.ToolCallStart{ID: c.id, Name: c.name})
				}
			case *types.ConverseStreamOutputMemberContentBlockDelta:
				switch d := x.Value.Delta.(type) {
				case *types.ContentBlockDeltaMemberText:
					text.WriteString(d.Value)
					evs = append(evs, aikit.TextDelta{Text: d.Value})
				case *types.ContentBlockDeltaMemberToolUse:
					if c := calls[aws.ToInt32(x.Value.ContentBlockIndex)]; c != nil {
						c.args.WriteString(aws.ToString(d.Value.Input))
						evs = append(evs, aikit.ToolCallDelta{ID: c.id, Args: aws.ToString(d.Value.Input)})
					}
				case *types.ContentBlockDeltaMemberReasoningContent:
					switch rd := d.Value.(type) {
					case *types.ReasoningContentBlockDeltaMemberText:
						think.WriteString(rd.Value)
						evs = append(evs, aikit.ReasoningDelta{Text: rd.Value})
					case *types.ReasoningContentBlockDeltaMemberSignature:
						thinkSig = rd.Value
					}
				}
			case *types.ConverseStreamOutputMemberContentBlockStop:
				idx := aws.ToInt32(x.Value.ContentBlockIndex)
				if c := calls[idx]; c != nil {
					call := aikit.ToolCall{ID: c.id, Name: c.name, Args: wire.ArgsJSON(c.args.String())}
					done = append(done, call)
					delete(calls, idx)
					evs = append(evs, aikit.ToolCallEnd{Call: call})
				}
			case *types.ConverseStreamOutputMemberMessageStop:
				stop, sawStop = x.Value.StopReason, true
			case *types.ConverseStreamOutputMemberMetadata:
				use = usage(x.Value.Usage)
			}
			for _, e := range evs {
				sent = true
				if !yield(e, nil) {
					return
				}
			}
		}
		if err := stream.Err(); err != nil {
			yield(nil, m.mapError(err))
			return
		}
		if !sawStop && !sent {
			yield(nil, fmt.Errorf("bedrock: stream ended with no message: %w", wire.ErrNoBody))
			return
		}
		msg := aikit.Message{Role: aikit.RoleAssistant}
		if think.Len() > 0 {
			msg.Parts = append(msg.Parts, aikit.Reasoning{Text: think.String(), Signature: thinkSig})
		}
		if text.Len() > 0 {
			msg.Parts = append(msg.Parts, aikit.Text{Text: text.String()})
		}
		for _, c := range done {
			msg.Parts = append(msg.Parts, c)
		}
		finish, err := m.finish(stop, msg)
		if err != nil {
			yield(nil, err)
			return
		}
		yield(aikit.Finish{Response: &aikit.Response{Message: msg, FinishReason: finish, Usage: use}}, nil)
	}
}

// mapError turns an AWS error into an *aikit.ProviderError with the sentinel
// its code or HTTP status means.
func (m *Model) mapError(err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	status := 0
	var h http.Header
	var re *awshttp.ResponseError
	if errors.As(err, &re) {
		status = re.HTTPStatusCode()
		if re.Response != nil {
			h = re.Response.Header
		}
	}
	code, msg := "", err.Error()
	var ae smithy.APIError
	if errors.As(err, &ae) {
		code, msg = ae.ErrorCode(), ae.ErrorMessage()
	}
	pe := aikit.StatusError(Provider, m.id, status, h, code, msg)
	switch code {
	case "ThrottlingException", "ServiceQuotaExceededException":
		pe.Err = aikit.ErrRateLimited
	case "ServiceUnavailableException", "ModelNotReadyException", "InternalServerException", "ModelTimeoutException", "ModelStreamErrorException":
		pe.Err = aikit.ErrOverloaded
	case "ValidationException", "AccessDeniedException", "ResourceNotFoundException", "ModelErrorException":
		pe.Err = aikit.ErrInvalidRequest
	default:
		if status == 0 {
			return fmt.Errorf("bedrock: %w", err)
		}
	}
	if wire.ContextLengthHint(msg, code) || (code == "ValidationException" && strings.Contains(strings.ToLower(msg), "input is too long")) {
		pe.Err = aikit.ErrContextLength
	}
	return pe
}
