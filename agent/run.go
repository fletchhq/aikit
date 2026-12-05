package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"

	"github.com/fletchhq/aikit"
	"github.com/fletchhq/fletch/audit"
)

// turnRun executes one run of a turn: from Resume, or a Run, Stream, or
// sub-agent call. A stateless run belongs to an agent without a store and
// persists nothing.
type turnRun struct {
	a         *Agent
	t         *Turn
	stateless bool
	// retry leaves a turn that failed with a transient error queued, for a
	// background job to retry.
	retry bool
	seq   int64
	yield func(aikit.Event, error) bool
	// stopped is set when the consumer stopped reading.
	stopped bool
}

func (a *Agent) resume(ctx context.Context, id TurnID, out **Result) iter.Seq2[aikit.Event, error] {
	return func(yield func(aikit.Event, error) bool) {
		res, err := a.resumeTurn(ctx, id, false, yield)
		if out != nil {
			*out = res
		}
		if err != nil {
			yield(nil, err)
		}
	}
}

// resumeTurn claims and runs a turn. Only a job may take over a running
// turn, which a crashed worker left behind: Quiver delivers a turn's job
// to one worker at a time, while a direct Resume cannot tell a crashed
// run from a live one.
func (a *Agent) resumeTurn(ctx context.Context, id TurnID, job bool, yield func(aikit.Event, error) bool) (*Result, error) {
	if a.store == nil {
		return nil, ErrNoStore
	}
	ctx = a.auditCtx(ctx)
	t, err := a.store.Turn(ctx, id)
	if err != nil {
		return nil, err
	}
	switch t.Status {
	case StatusAwaitingApproval:
		for _, ap := range t.Approvals {
			if ap.Status == ApprovalPending {
				return nil, fmt.Errorf("%w: %s", ErrPendingApprovals, ap.ID)
			}
		}
	case StatusQueued:
	case StatusRunning:
		if !job {
			return nil, fmt.Errorf("%w: turn %s is running", ErrConflict, id)
		}
	default:
		return nil, fmt.Errorf("%w: turn %s is %s", ErrNotResumable, id, t.Status)
	}
	t.Status, t.Error = StatusRunning, ""
	if err := a.store.SaveTurn(ctx, t); err != nil {
		return nil, err
	}
	r := &turnRun{a: a, t: t, retry: job, yield: yield, seq: t.Seq}
	res, err := r.resume(ctx)
	if r.stopped {
		return res, nil
	}
	return res, err
}

func (a *Agent) statelessStream(ctx context.Context, in aikit.Message, out **Result) iter.Seq2[aikit.Event, error] {
	return func(yield func(aikit.Event, error) bool) {
		ctx := a.auditCtx(ctx)
		r := &turnRun{a: a, t: &Turn{ID: TurnID(newID("turn_")), Agent: a.name, Status: StatusRunning}, stateless: true, yield: yield}
		res, err := r.generate(ctx, nil, []aikit.Message{in})
		if out != nil {
			*out = res
		}
		if err != nil && !r.stopped {
			yield(nil, err)
		}
	}
}

func (a *Agent) auditCtx(ctx context.Context) context.Context {
	if a.recorder != nil {
		return audit.WithRecorder(ctx, a.recorder)
	}
	return ctx
}

// record writes an audit event when a recorder is set. Audit is best
// effort inside a run: a recorder failure does not fail the turn.
func record(ctx context.Context, e audit.Event) {
	_ = audit.Record(ctx, e)
}

func (r *turnRun) meta(extra map[string]any) map[string]any {
	m := map[string]any{"agent": r.a.name, "turn": string(r.t.ID)}
	if r.t.ThreadID != "" {
		m["thread"] = r.t.ThreadID
	}
	for k, v := range extra {
		m[k] = v
	}
	return m
}

func (r *turnRun) resume(ctx context.Context) (*Result, error) {
	a, t := r.a, r.t
	if a.log != nil {
		for e, err := range a.log.Events(ctx, t.ID, t.Seq) {
			if err != nil {
				return r.fail(ctx, err)
			}
			r.seq = e.Seq
		}
	}
	thread, err := a.store.Thread(ctx, t.ThreadID)
	if err != nil {
		return r.fail(ctx, err)
	}
	stored, err := a.store.Messages(ctx, t.ThreadID, Page{})
	if err != nil {
		return r.fail(ctx, err)
	}
	history := make([]aikit.Message, len(stored))
	for i, sm := range stored {
		history[i] = sm.Message
	}
	if calls := unanswered(history); len(calls) > 0 {
		if needs, err := r.needApproval(ctx, calls); err != nil || len(needs) > 0 {
			if err != nil {
				return r.fail(ctx, err)
			}
			res := &aikit.Response{Message: history[len(history)-1], FinishReason: aikit.FinishApproval, Approvals: needs}
			return r.await(ctx, res, needs)
		}
		results, err := r.runCalls(ctx, calls)
		if err != nil {
			return r.fail(ctx, err)
		}
		msg := aikit.ToolMessage(results...)
		if err := a.store.AppendMessages(ctx, t.ThreadID, t.ID, StoredMessage{Message: msg}); err != nil {
			return r.fail(ctx, err)
		}
		history = append(history, msg)
		if r.stopped {
			return r.abandon(ctx)
		}
	}
	return r.generate(ctx, thread, history)
}

// unanswered returns the tool calls of a last assistant message that has no
// tool results yet.
func unanswered(history []aikit.Message) []aikit.ToolCall {
	if len(history) == 0 || history[len(history)-1].Role != aikit.RoleAssistant {
		return nil
	}
	var out []aikit.ToolCall
	for _, c := range history[len(history)-1].ToolCalls() {
		if !c.Hosted {
			out = append(out, c)
		}
	}
	return out
}

// needApproval returns the calls that still wait for a decision: pending
// approvals, and calls that need one but were never asked about, which a
// turn left mid-step by a crash or a stopped stream can end in. Neither may
// run.
func (r *turnRun) needApproval(ctx context.Context, calls []aikit.ToolCall) ([]aikit.ApprovalRequest, error) {
	ts, err := aikit.Tools(r.a.tools...)
	if err != nil {
		return nil, err
	}
	var out []aikit.ApprovalRequest
	for _, c := range calls {
		ap, err := r.a.store.Approval(ctx, ApprovalID(r.t.ID, c.ID))
		if err == nil {
			if ap.Status == ApprovalPending {
				out = append(out, aikit.ApprovalRequest{ID: c.ID, Tool: c.Name, Args: c.Args})
			}
			continue
		}
		if !errors.Is(err, ErrNotFound) {
			return nil, err
		}
		if t, ok := ts.Lookup(c.Name); ok {
			if ta, ok := t.(aikit.ToolApproval); ok && ta.NeedsApproval(ctx, c.Args) {
				out = append(out, aikit.ApprovalRequest{ID: c.ID, Tool: c.Name, Args: c.Args})
			}
		}
	}
	return out, nil
}

// runCalls runs the calls of the step that waited for approval: an
// approved call with its (possibly edited) arguments, a rejected one as a
// refusal the model reads, and a call that needed no approval as asked. It
// runs every call even when the consumer stops reading, so no call runs
// twice.
func (r *turnRun) runCalls(ctx context.Context, calls []aikit.ToolCall) ([]aikit.ToolResult, error) {
	ts, err := aikit.Tools(r.a.tools...)
	if err != nil {
		return nil, err
	}
	results := make([]aikit.ToolResult, 0, len(calls))
	for _, c := range calls {
		args := c.Args
		var out json.RawMessage
		isErr := false
		ap, err := r.a.store.Approval(ctx, ApprovalID(r.t.ID, c.ID))
		switch {
		case errors.Is(err, ErrNotFound):
			out, isErr, err = callTool(ctx, ts, c.Name, args)
		case err != nil:
		case ap.Status == ApprovalPending:
			err = fmt.Errorf("%w: %s", ErrPendingApprovals, ap.ID)
		case ap.Status == ApprovalRejected:
			out, err = json.Marshal(map[string]any{"rejected": true, "reason": ap.Reason})
		default:
			if len(ap.EditedArgs) > 0 {
				args = ap.EditedArgs
			}
			out, isErr, err = callTool(ctx, ts, c.Name, args)
		}
		if err != nil {
			return nil, err
		}
		res := aikit.ToolResult{CallID: c.ID, Name: c.Name, Output: out, IsError: isErr}
		results = append(results, res)
		r.auditTool(ctx, res)
		if _, err := r.emit(ctx, res); err != nil {
			return nil, err
		}
	}
	return results, nil
}

// callTool runs one tool the way an aikit run does: an unknown tool, a refused
// authorization, or a failing call becomes an error result for the model;
// only a canceled context ends the run.
func callTool(ctx context.Context, ts *aikit.Toolset, name string, args json.RawMessage) (json.RawMessage, bool, error) {
	errorOutput := func(msg string) (json.RawMessage, bool, error) {
		b, _ := json.Marshal(map[string]string{"error": msg})
		return b, true, nil
	}
	t, ok := ts.Lookup(name)
	if !ok {
		return errorOutput("unknown tool " + name)
	}
	if len(args) == 0 {
		args = json.RawMessage("{}")
	}
	if az, ok := t.(aikit.ToolAuthorizer); ok {
		if err := az.Authorize(ctx); err != nil {
			return errorOutput("not authorized: " + err.Error())
		}
	}
	out, err := t.Call(ctx, args)
	if err != nil {
		if ctx.Err() != nil {
			return nil, false, err
		}
		return errorOutput(err.Error())
	}
	if len(out) == 0 {
		out = json.RawMessage("null")
	}
	if !json.Valid(out) {
		out, _ = json.Marshal(string(out))
	}
	return out, false, nil
}

// offset numbers a run's steps and counts its usage from where the turn
// left off, so budgets and observers see the whole turn across approvals.
func offset(step int, usage aikit.Usage) aikit.Middleware {
	return func(next aikit.StepFunc) aikit.StepFunc {
		return func(ctx context.Context, s *aikit.Step) (*aikit.StepResult, error) {
			s.Index += step
			s.Usage = usage.Add(s.Usage)
			return next(ctx, s)
		}
	}
}

func (r *turnRun) generate(ctx context.Context, thread *Thread, history []aikit.Message) (*Result, error) {
	a, t := r.a, r.t
	system := a.instructions
	if a.instructionsFn != nil {
		system = a.instructionsFn(ctx, thread)
	}
	remaining := max(a.maxSteps-t.Step, 1)
	meta := map[string]string{"agent": a.name, "turn": string(t.ID)}
	if t.ThreadID != "" {
		meta["thread"] = t.ThreadID
	}
	opts := []aikit.Option{
		aikit.WithSystem(system),
		aikit.WithTools(a.tools...),
		aikit.WithMaxSteps(remaining),
		aikit.WithMiddleware(append([]aikit.Middleware{offset(t.Step, t.Usage)}, a.middleware...)...),
		aikit.WithMeta(meta),
	}
	for _, o := range a.observers {
		opts = append(opts, aikit.WithObserver(o))
	}
	var held []aikit.ApprovalRequest
	var final *aikit.Response
	for e, err := range aikit.StreamText(ctx, a.model, aikit.Messages(history), opts...) {
		if err != nil {
			return r.fail(ctx, err)
		}
		switch x := e.(type) {
		case aikit.ApprovalRequested:
			held = append(held, x.Request)
			continue
		case aikit.Finish:
			final = x.Response
			continue
		case aikit.StepFinish:
			if err := r.persistStep(ctx, x.Step); err != nil {
				return r.fail(ctx, err)
			}
		case aikit.ToolResult:
			r.auditTool(ctx, x)
		}
		ok, err := r.emit(ctx, e)
		if err != nil {
			return r.fail(ctx, err)
		}
		if !ok {
			return r.abandon(ctx)
		}
	}
	if final == nil {
		return r.fail(ctx, errors.New("agent: model stream ended without a Finish event"))
	}
	if final.FinishReason == aikit.FinishApproval {
		return r.await(ctx, final, held)
	}
	t.Status = StatusCompleted
	if err := r.save(ctx); err != nil {
		return nil, err
	}
	if _, err := r.emit(ctx, aikit.Finish{Response: final}); err != nil {
		return r.result(final), err
	}
	r.publishStatus(ctx)
	return r.result(final), nil
}

func (r *turnRun) result(res *aikit.Response) *Result {
	out := &Result{Status: r.t.Status, Response: res, Turn: r.t.ID}
	if r.t.Status == StatusAwaitingApproval {
		out.Approvals = r.t.Approvals
	}
	return out
}

func (r *turnRun) persistStep(ctx context.Context, s aikit.StepResult) error {
	t := r.t
	t.Step++
	t.Usage = t.Usage.Add(s.Usage)
	if r.stateless {
		return nil
	}
	msgs := []StoredMessage{{Message: s.Message}}
	if len(s.ToolResults) > 0 {
		msgs = append(msgs, StoredMessage{Message: aikit.ToolMessage(s.ToolResults...)})
	}
	if err := r.a.store.AppendMessages(ctx, t.ThreadID, t.ID, msgs...); err != nil {
		return err
	}
	return r.save(ctx)
}

// await persists the waiting step's approvals before any client can see
// them, then emits them and the Finish.
func (r *turnRun) await(ctx context.Context, res *aikit.Response, held []aikit.ApprovalRequest) (*Result, error) {
	t := r.t
	if r.stateless {
		return r.fail(ctx, fmt.Errorf("%w: the call to %s needs approval, which needs a thread", ErrNoStore, held[0].Tool))
	}
	t.Approvals = t.Approvals[:0]
	for _, req := range held {
		t.Approvals = append(t.Approvals, Approval{ID: ApprovalID(t.ID, req.ID), Turn: t.ID, ThreadID: t.ThreadID, CallID: req.ID, Tool: req.Tool, Args: req.Args, Status: ApprovalPending})
	}
	t.Status = StatusAwaitingApproval
	if err := r.save(ctx); err != nil {
		return nil, err
	}
	for _, ap := range t.Approvals {
		record(ctx, audit.Event{Action: "approval.requested", Resource: "ai_approval/" + ap.ID, Metadata: r.meta(map[string]any{"tool": ap.Tool, "call": ap.CallID})})
	}
	for _, req := range held {
		if _, err := r.emit(ctx, aikit.ApprovalRequested{Request: req}); err != nil {
			return r.result(res), err
		}
	}
	if _, err := r.emit(ctx, aikit.Finish{Response: res}); err != nil {
		return r.result(res), err
	}
	r.publishStatus(ctx)
	return r.result(res), nil
}

// fail ends the turn on err. A canceled run, and a transient failure of a
// retrying run, leave the turn queued for Resume.
func (r *turnRun) fail(ctx context.Context, err error) (*Result, error) {
	t := r.t
	var ge *aikit.GuardrailError
	switch {
	case errors.Is(err, aikit.ErrStopped):
		t.Status = StatusStopped
		record(ctx, audit.Event{Action: "budget.stopped", Resource: "ai_turn/" + string(t.ID), Outcome: audit.Denied, Metadata: r.meta(map[string]any{"reason": err.Error()})})
	case errors.As(err, &ge):
		t.Status = StatusFailed
		record(ctx, audit.Event{Action: "guardrail.tripped", Resource: "ai_turn/" + string(t.ID), Outcome: audit.Denied, Metadata: r.meta(map[string]any{"guardrail": ge.Name, "stage": ge.Stage, "reason": ge.Reason})})
	case errors.Is(err, context.Canceled), r.retry && !permanent(err):
		t.Status = StatusQueued
	default:
		t.Status = StatusFailed
	}
	t.Error = err.Error()
	if serr := r.save(context.WithoutCancel(ctx)); serr != nil {
		err = errors.Join(err, serr)
	}
	r.publishStatus(context.WithoutCancel(ctx))
	return &Result{Status: t.Status, Turn: t.ID}, err
}

// abandon leaves a turn whose consumer stopped reading queued, so Resume
// can finish it from its last persisted step.
func (r *turnRun) abandon(ctx context.Context) (*Result, error) {
	r.stopped = true
	r.t.Status, r.t.Error = StatusQueued, "stream consumer stopped"
	ctx = context.WithoutCancel(ctx)
	if err := r.save(ctx); err != nil {
		return nil, err
	}
	r.publishStatus(ctx)
	return &Result{Status: StatusQueued, Turn: r.t.ID}, nil
}

// permanent reports whether retrying a turn that failed with err cannot
// help.
func permanent(err error) bool {
	var ge *aikit.GuardrailError
	var se *aikit.SchemaError
	return errors.As(err, &ge) || errors.As(err, &se) || errors.Is(err, aikit.ErrInvalidRequest) ||
		errors.Is(err, aikit.ErrStopped) || errors.Is(err, aikit.ErrContextLength) || errors.Is(err, ErrNoStore)
}

func (r *turnRun) save(ctx context.Context) error {
	if r.stateless {
		return nil
	}
	r.t.Seq = r.seq
	return r.a.store.SaveTurn(ctx, r.t)
}

func (r *turnRun) auditTool(ctx context.Context, res aikit.ToolResult) {
	outcome := audit.Success
	if res.IsError {
		outcome = audit.Failure
	}
	record(ctx, audit.Event{Action: "tool.called", Resource: "ai_turn/" + string(r.t.ID), Outcome: outcome, Metadata: r.meta(map[string]any{"tool": res.Name, "call": res.CallID})})
}

// emit numbers e, logs it, publishes it, and hands it to the consumer
// until the consumer stops reading. It reports false once it has.
func (r *turnRun) emit(ctx context.Context, e aikit.Event) (bool, error) {
	r.seq++
	if r.a.log != nil && !r.stateless {
		if err := r.a.log.AppendEvent(ctx, r.t.ID, r.seq, e); err != nil {
			return false, err
		}
	}
	r.a.publish(ctx, TurnEvent{Turn: r.t.ID, Seq: r.seq, Event: e})
	if r.stopped {
		return false, nil
	}
	if !r.yield(e, nil) {
		r.stopped = true
		return false, nil
	}
	return true, nil
}

func (r *turnRun) publishStatus(ctx context.Context) {
	r.a.publish(ctx, TurnEvent{Turn: r.t.ID, Seq: r.seq, Status: r.t.Status, Error: r.t.Error})
}
