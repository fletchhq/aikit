package obs_test

import (
	"context"
	"errors"
	"io"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/fletchhq/aikit"
	"github.com/fletchhq/aikit/aitest"
	"github.com/fletchhq/aikit/obs"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func aiRun(t *testing.T, opts ...aikit.Option) (spans, string) {
	t.Helper()
	rec := tracetest.NewSpanRecorder()
	metrics := obs.NewMetrics()
	o := obs.NewObserver(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec)), obs.WithMetrics(metrics))
	lookup := aikit.NewTool("find_patient", "", func(_ context.Context, in struct {
		Email string `json:"email"`
	}) (string, error) {
		return "found " + in.Email, nil
	})
	primary := aitest.Fail(aikit.ErrOverloaded).As("p", "big")
	m := aitest.NewModel(aitest.CallTool("find_patient", `{"email":"ann@example.com"}`), aitest.Text("Call 555-123-4567.")).As("p", "small")
	approve := aikit.ApproverFunc(func(context.Context, aikit.ApprovalRequest) (aikit.ApprovalDecision, error) {
		return aikit.ApprovalDecision{Approved: true}, nil
	})
	gated := aikit.NewTool("noop", "", func(context.Context, struct{}) (string, error) { return "", nil }, aikit.RequireApproval())
	opts = append([]aikit.Option{aikit.WithTools(lookup, gated), aikit.WithMaxSteps(2), aikit.WithObserver(o), aikit.WithApprover(approve)}, opts...)
	if _, err := aikit.GenerateText(context.Background(), aikit.Failover(primary, m), aikit.User("Find ann@example.com, SSN 123-45-6789"), opts...); err != nil {
		t.Fatal(err)
	}
	w := httptest.NewRecorder()
	metrics.ServeHTTP(w, httptest.NewRequest("GET", "/metrics", nil))
	b, _ := io.ReadAll(w.Body)
	return spans(rec.Ended()), string(b)
}

func TestObserverSpansAndMetrics(t *testing.T) {
	ss, metrics := aiRun(t)
	run := ss.one(t, "ai.generate_text", nil)
	step := ss.one(t, "chat big", withAttr("fletch.ai.step", "0"))
	if step.Parent().SpanID() != run.SpanContext().SpanID() {
		t.Error("step span is not a child of the run span")
	}
	if attr(step, "gen_ai.provider.name") != "p" || attr(step, "gen_ai.request.model") != "big" || attr(step, "gen_ai.response.model") != "small" || attr(step, "gen_ai.usage.input_tokens") != "10" {
		t.Errorf("step attributes = %v", step.Attributes())
	}
	tool := ss.child(t, run, "execute_tool find_patient")
	if attr(tool, "gen_ai.operation.name") != "execute_tool" || attr(tool, "gen_ai.tool.call.id") == "" {
		t.Errorf("tool attributes = %v", tool.Attributes())
	}
	for _, s := range ss {
		for _, kv := range s.Attributes() {
			if strings.Contains(kv.Value.String(), "ann@example.com") || strings.Contains(kv.Value.String(), "Call 555") {
				t.Errorf("span %s records content without capture: %s", s.Name(), kv.Key)
			}
		}
	}
	var events []string
	for _, e := range step.Events() {
		events = append(events, e.Name)
	}
	if !strings.Contains(strings.Join(events, ","), "fletch.ai.failover") {
		t.Errorf("step events = %v", events)
	}
	for _, want := range []string{
		`fletch_ai_tokens_total{provider="p",model="small",kind="input"} 20`,
		`fletch_ai_steps_total{provider="p",model="small",status="ok"} 2`,
		`fletch_ai_failovers_total{from="p/big",to="p/small"} 2`,
		`fletch_ai_tool_calls_total{tool="find_patient",status="ok"} 1`,
		`fletch_ai_step_duration_seconds_count{provider="p",model="small"} 2`,
	} {
		if !strings.Contains(metrics, want) {
			t.Errorf("metrics lack %s", want)
		}
	}
}

func TestObserverRedactsCapturedContent(t *testing.T) {
	ss, _ := aiRun(t, aikit.WithContentCapture())
	step := ss.one(t, "chat big", withAttr("fletch.ai.step", "0"))
	in := attr(step, "gen_ai.input.messages")
	if in == "" || strings.Contains(in, "ann@example.com") || strings.Contains(in, "123-45-6789") || !strings.Contains(in, obs.RedactedText) {
		t.Errorf("input messages = %s", in)
	}
	tool := ss.one(t, "execute_tool find_patient", nil)
	if a := attr(tool, "gen_ai.tool.call.arguments"); a == "" || strings.Contains(a, "ann@") {
		t.Errorf("tool arguments = %s", a)
	}
	final := ss.one(t, "chat big", withAttr("fletch.ai.step", "1"))
	if out := attr(final, "gen_ai.output.messages"); strings.Contains(out, "555-123-4567") || !strings.Contains(out, "Call") {
		t.Errorf("output messages = %s", out)
	}
}

func TestObserverRedactsErrors(t *testing.T) {
	rec := tracetest.NewSpanRecorder()
	o := obs.NewObserver(sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec)), obs.WithErrorRedactor(func(error) string { return "model error" }))
	m := aitest.Fail(errors.New("upstream rejected ann@example.com")).As("p", "m")
	if _, err := aikit.GenerateText(context.Background(), m, aikit.User("hi"), aikit.WithObserver(o)); err == nil {
		t.Fatal("GenerateText succeeded, want the scripted failure")
	}
	ended := rec.Ended()
	if len(ended) == 0 {
		t.Fatal("no spans ended")
	}
	failed := 0
	for _, s := range ended {
		if s.Status().Code == codes.Error {
			failed++
			if s.Status().Description != "model error" {
				t.Errorf("span %s status = %q, want the redacted text", s.Name(), s.Status().Description)
			}
		}
		for _, e := range s.Events() {
			for _, kv := range e.Attributes {
				if strings.Contains(kv.Value.String(), "ann@example.com") {
					t.Errorf("span %s event %s leaks the error text", s.Name(), e.Name)
				}
			}
		}
	}
	if failed == 0 {
		t.Error("no span recorded the failure")
	}
}

func TestObserverWithoutMetricsOrProvider(t *testing.T) {
	o := obs.NewObserver(nil, obs.WithContentRedactor(nil), obs.WithMetrics(nil))
	m := aitest.NewModel(aitest.Text("ok"))
	if _, err := aikit.GenerateText(context.Background(), m, aikit.User("hi"), aikit.WithObserver(o), aikit.WithContentCapture()); err != nil {
		t.Fatal(err)
	}
}

func TestMetricsWriteTo(t *testing.T) {
	var b strings.Builder
	n, err := obs.NewMetrics().WriteTo(&b)
	if err != nil || n != int64(b.Len()) || !strings.Contains(b.String(), "# TYPE fletch_ai_tokens_total counter") {
		t.Errorf("WriteTo = %d, %v; wrote %q", n, err, b.String())
	}
}

func TestPHIRedactor(t *testing.T) {
	r := obs.PHIRedactor()
	got := r.Redact(context.Background(), "Ann (ann.lee@clinic.org, 555-867-5309, SSN 123-45-6789, DOB 4/12/1980, card 4111 1111 1111 1111, ip 10.0.0.12) has diabetes")
	for _, leak := range []string{"ann.lee@", "867-5309", "123-45-6789", "4/12/1980", "4111", "10.0.0.12"} {
		if strings.Contains(got, leak) {
			t.Errorf("%q leaks %q", got, leak)
		}
	}
	if !strings.HasPrefix(got, "Ann (") || !strings.HasSuffix(got, "has diabetes") {
		t.Errorf("redacted too much: %q", got)
	}
}

type spans []sdktrace.ReadOnlySpan

func (ss spans) names() []string {
	var out []string
	for _, s := range ss {
		out = append(out, s.Name())
	}
	return out
}

// one returns the only span that is named name and matches, or fails.
func (ss spans) one(t *testing.T, name string, match func(sdktrace.ReadOnlySpan) bool) sdktrace.ReadOnlySpan {
	t.Helper()
	var found []sdktrace.ReadOnlySpan
	for _, s := range ss {
		if s.Name() == name && (match == nil || match(s)) {
			found = append(found, s)
		}
	}
	if len(found) != 1 {
		t.Fatalf("%d matching spans named %q; spans: %q", len(found), name, ss.names())
	}
	return found[0]
}

func withAttr(key, value string) func(sdktrace.ReadOnlySpan) bool {
	return func(s sdktrace.ReadOnlySpan) bool { return attr(s, key) == value }
}

// child returns the only span named name under parent, in parent's trace.
func (ss spans) child(t *testing.T, parent sdktrace.ReadOnlySpan, name string) sdktrace.ReadOnlySpan {
	t.Helper()
	return ss.one(t, name, func(s sdktrace.ReadOnlySpan) bool {
		return s.SpanContext().TraceID() == parent.SpanContext().TraceID() && s.Parent().SpanID() == parent.SpanContext().SpanID()
	})
}

func attr(s sdktrace.ReadOnlySpan, key string) string {
	for _, kv := range s.Attributes() {
		if string(kv.Key) == key {
			return kv.Value.String()
		}
	}
	return ""
}
