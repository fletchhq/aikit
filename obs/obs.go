// Package obs traces and measures aikit runs with OpenTelemetry, following
// the GenAI semantic conventions, and counts them in Prometheus metrics. It
// is the only aikit module that imports OpenTelemetry.
//
//	m := obs.NewMetrics()
//	o := obs.NewObserver(tp, obs.WithMetrics(m))
//	aikit.GenerateText(ctx, model, aikit.User("hi"), aikit.WithObserver(o))
//	mux.Handle("/metrics", m)
package obs

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/fletchhq/aikit"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
)

// ScopeName is the instrumentation scope of every span obs starts.
const ScopeName = "github.com/fletchhq/aikit/obs"

// Option configures NewObserver.
type Option func(*observer)

// WithContentRedactor sets the redactor applied to prompts, answers, and
// tool input and output before they become span attributes. Default
// PHIRedactor. Content reaches the observer only from runs with
// aikit.WithContentCapture.
func WithContentRedactor(r aikit.Redactor) Option {
	return func(o *observer) {
		if r != nil {
			o.redact = r
		}
	}
}

// WithErrorRedactor makes every span record fn(err) instead of the error's
// own text, which can carry patient or card data.
func WithErrorRedactor(fn func(error) string) Option {
	return func(o *observer) { o.redactErr = fn }
}

// WithMetrics counts runs in m. Without it, the observer only traces.
func WithMetrics(m *Metrics) Option {
	return func(o *observer) {
		if m != nil {
			o.metrics = m
		}
	}
}

// NewObserver returns an aikit.Observer that traces runs on tp: a span per
// run, a "chat <model>" client span per model call, and an "execute_tool
// <name>" span per tool call, children of the span in the context. With
// WithMetrics it also counts tokens, steps, tool calls, failovers,
// guardrail trips, and approvals. A nil tp means the global provider of
// go.opentelemetry.io/otel.
//
// Prompts and answers are recorded only for runs with
// aikit.WithContentCapture, and then only after redaction.
func NewObserver(tp trace.TracerProvider, opts ...Option) aikit.Observer {
	if tp == nil {
		tp = otel.GetTracerProvider()
	}
	o := &observer{tracer: tp.Tracer(ScopeName), redact: PHIRedactor(), metrics: discard}
	for _, opt := range opts {
		opt(o)
	}
	return o
}

type observer struct {
	tracer    trace.Tracer
	redact    aikit.Redactor
	redactErr func(error) string
	metrics   *Metrics
}

func (o *observer) text(ctx context.Context, s string) string { return o.redact.Redact(ctx, s) }

func (o *observer) endSpan(span trace.Span, err error) {
	if err != nil {
		msg := err.Error()
		if o.redactErr != nil {
			msg = o.redactErr(err)
			err = errors.New(msg)
		}
		span.RecordError(err)
		span.SetStatus(codes.Error, msg)
	}
	span.End()
}

func status(err error) string {
	if err != nil {
		return "error"
	}
	return "ok"
}

// messagesJSON encodes messages in the GenAI semconv shape: role plus
// parts, with every text redacted.
func (o *observer) messagesJSON(ctx context.Context, msgs []aikit.Message) string {
	type part struct {
		Type      string `json:"type"`
		Content   string `json:"content,omitempty"`
		ID        string `json:"id,omitempty"`
		Name      string `json:"name,omitempty"`
		Arguments string `json:"arguments,omitempty"`
		Response  string `json:"response,omitempty"`
	}
	type message struct {
		Role  string `json:"role"`
		Parts []part `json:"parts"`
	}
	out := make([]message, 0, len(msgs))
	for _, m := range msgs {
		mm := message{Role: string(m.Role), Parts: []part{}}
		for _, p := range m.Parts {
			switch x := p.(type) {
			case aikit.Text:
				mm.Parts = append(mm.Parts, part{Type: "text", Content: o.text(ctx, x.Text)})
			case aikit.Reasoning:
				mm.Parts = append(mm.Parts, part{Type: "reasoning", Content: o.text(ctx, x.Text)})
			case aikit.ToolCall:
				mm.Parts = append(mm.Parts, part{Type: "tool_call", ID: x.ID, Name: x.Name, Arguments: o.text(ctx, string(x.Args))})
			case aikit.ToolResult:
				mm.Parts = append(mm.Parts, part{Type: "tool_call_response", ID: x.CallID, Response: o.text(ctx, string(x.Output))})
			default:
				mm.Parts = append(mm.Parts, part{Type: "blob"})
			}
		}
		out = append(out, mm)
	}
	b, _ := json.Marshal(out)
	return string(b)
}

func (o *observer) StartRun(ctx context.Context, r aikit.RunInfo) (context.Context, func(aikit.RunEnd)) {
	ctx, span := o.tracer.Start(ctx, "ai."+r.Operation, trace.WithAttributes(
		attribute.String("gen_ai.operation.name", r.Operation),
		attribute.String("gen_ai.provider.name", r.Provider),
		attribute.String("gen_ai.request.model", r.Model),
		attribute.String("fletch.ai.run_id", r.RunID)))
	return ctx, func(e aikit.RunEnd) {
		span.SetAttributes(
			attribute.Int("gen_ai.usage.input_tokens", e.Usage.Input),
			attribute.Int("gen_ai.usage.output_tokens", e.Usage.Output),
			attribute.Int("fletch.ai.steps", e.Steps))
		if e.FinishReason != "" {
			span.SetAttributes(attribute.StringSlice("gen_ai.response.finish_reasons", []string{string(e.FinishReason)}))
		}
		if e.Output != "" {
			span.SetAttributes(attribute.String("fletch.ai.output", o.text(ctx, e.Output)))
		}
		o.endSpan(span, e.Err)
	}
}

func (o *observer) StartStep(ctx context.Context, s aikit.StepInfo) (context.Context, func(aikit.StepEnd)) {
	attrs := []attribute.KeyValue{
		attribute.String("gen_ai.operation.name", "chat"),
		attribute.String("gen_ai.provider.name", s.Provider),
		attribute.String("gen_ai.request.model", s.Model),
		attribute.Int("fletch.ai.step", s.Index),
	}
	if s.MaxTokens > 0 {
		attrs = append(attrs, attribute.Int("gen_ai.request.max_tokens", s.MaxTokens))
	}
	if s.Temperature != nil {
		attrs = append(attrs, attribute.Float64("gen_ai.request.temperature", *s.Temperature))
	}
	if s.System != "" {
		attrs = append(attrs, attribute.String("gen_ai.system_instructions", o.text(ctx, s.System)))
	}
	if s.Messages != nil {
		attrs = append(attrs, attribute.String("gen_ai.input.messages", o.messagesJSON(ctx, s.Messages)))
	}
	ctx, span := o.tracer.Start(ctx, "chat "+s.Model, trace.WithSpanKind(trace.SpanKindClient), trace.WithAttributes(attrs...))
	start := time.Now()
	return ctx, func(e aikit.StepEnd) {
		m := o.metrics
		m.stepDur.observe(time.Since(start).Seconds(), e.Provider, e.Model)
		m.steps.add(1, e.Provider, e.Model, status(e.Err))
		for kind, n := range map[string]int{"input": e.Usage.Input, "output": e.Usage.Output, "cache_read": e.Usage.CacheRead, "cache_write": e.Usage.CacheWrite, "reasoning": e.Usage.Reasoning} {
			if n > 0 {
				m.tokens.add(float64(n), e.Provider, e.Model, kind)
			}
		}
		span.SetAttributes(
			attribute.String("gen_ai.response.model", e.Model),
			attribute.Int("gen_ai.usage.input_tokens", e.Usage.Input),
			attribute.Int("gen_ai.usage.output_tokens", e.Usage.Output))
		if e.Usage.CacheRead > 0 {
			span.SetAttributes(attribute.Int("gen_ai.usage.cache_read.input_tokens", e.Usage.CacheRead))
		}
		if e.FinishReason != "" {
			span.SetAttributes(attribute.StringSlice("gen_ai.response.finish_reasons", []string{string(e.FinishReason)}))
		}
		if e.Output != nil {
			span.SetAttributes(attribute.String("gen_ai.output.messages", o.messagesJSON(ctx, []aikit.Message{*e.Output})))
		}
		if e.Err != nil {
			var pe *aikit.ProviderError
			if errors.As(e.Err, &pe) {
				span.SetAttributes(attribute.String("error.type", pe.Code), attribute.Int("http.response.status_code", pe.Status))
			}
		}
		o.endSpan(span, e.Err)
	}
}

func (o *observer) StartTool(ctx context.Context, t aikit.ToolInfo) (context.Context, func(aikit.ToolEnd)) {
	attrs := []attribute.KeyValue{
		attribute.String("gen_ai.operation.name", "execute_tool"),
		attribute.String("gen_ai.tool.name", t.Name),
		attribute.String("gen_ai.tool.call.id", t.CallID),
	}
	if t.Args != nil {
		attrs = append(attrs, attribute.String("gen_ai.tool.call.arguments", o.text(ctx, string(t.Args))))
	}
	ctx, span := o.tracer.Start(ctx, "execute_tool "+t.Name, trace.WithAttributes(attrs...))
	return ctx, func(e aikit.ToolEnd) {
		outcome := "ok"
		switch {
		case e.Err != nil:
			outcome = "error"
		case e.IsError:
			outcome = "tool_error"
			span.SetStatus(codes.Error, "tool returned an error")
		}
		o.metrics.toolCalls.add(1, t.Name, outcome)
		if e.Output != nil {
			span.SetAttributes(attribute.String("gen_ai.tool.call.result", o.text(ctx, string(e.Output))))
		}
		o.endSpan(span, e.Err)
	}
}

func (o *observer) Notice(ctx context.Context, n aikit.Notice) {
	m := o.metrics
	attrs := []attribute.KeyValue{attribute.Int("fletch.ai.step", n.Step)}
	switch n.Kind {
	case aikit.NoticeFailover:
		m.failovers.add(1, n.From, n.To)
		attrs = append(attrs, attribute.String("fletch.ai.failover.from", n.From), attribute.String("fletch.ai.failover.to", n.To))
	case aikit.NoticeGuardrail:
		m.guardrails.add(1)
	case aikit.NoticeApproval:
		m.approvals.add(1, "requested")
	case aikit.NoticeApprovalResolved:
		outcome := "rejected"
		if n.Approved {
			outcome = "approved"
		}
		m.approvals.add(1, outcome)
		attrs = append(attrs, attribute.Bool("fletch.ai.approved", n.Approved))
	case aikit.NoticeStopped:
		m.stops.add(1)
	}
	if n.Approval != nil {
		attrs = append(attrs, attribute.String("gen_ai.tool.name", n.Approval.Tool), attribute.String("gen_ai.tool.call.id", n.Approval.ID))
	}
	if n.Err != nil {
		msg := n.Err.Error()
		if o.redactErr != nil {
			msg = o.redactErr(n.Err)
		}
		attrs = append(attrs, attribute.String("error.message", o.text(ctx, msg)))
	}
	trace.SpanFromContext(ctx).AddEvent("fletch.ai."+string(n.Kind), trace.WithAttributes(attrs...))
}
