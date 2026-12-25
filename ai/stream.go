package ai

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"

	"github.com/nuulabhq/goforest/core"
	"github.com/nuulabhq/goforest/tools"
)

// StreamPartType identifies events in StreamTextResult.FullStream.
type StreamPartType string

const (
	StreamPartReasoningDelta      StreamPartType = "reasoning-delta"
	StreamPartToolDelta           StreamPartType = "tool-delta"
	StreamPartTextDelta           StreamPartType = "text-delta"
	StreamPartPartialObject       StreamPartType = "object-delta"
	StreamPartToolCall            StreamPartType = "tool-call"
	StreamPartToolResult          StreamPartType = "tool-result"
	StreamPartToolApprovalRequest StreamPartType = "tool-approval-request"
	StreamPartStepFinish          StreamPartType = "step-finish"
	StreamPartFinish              StreamPartType = "finish"
	StreamPartError               StreamPartType = "error"
)

// StreamPart represents an item emitted during StreamText.
//
// Which fields are set depends on Type:
//   - text-delta: Text
//   - object-delta: Object (the latest complete JSON value of the step text)
//   - tool-call: ToolCall
//   - tool-result: ToolResult, ToolName
//   - tool-approval-request: ToolCall, Approval
//   - step-finish: Step, FinishReason, Usage (of the step)
//   - finish: FinishReason, StoppedBy, Usage (total)
//   - error: Error
type StreamPart struct {
	ToolDelta    *core.ToolDelta   `json:"tool_delta,omitempty"`
	Type         StreamPartType    `json:"type"`
	Text         string            `json:"text,omitempty"`
	Object       json.RawMessage   `json:"object,omitempty"`
	Step         *StepResult       `json:"step,omitempty"`
	ToolCall     *core.ToolCall    `json:"tool_call,omitempty"`
	ToolResult   *tools.ToolResult `json:"tool_result,omitempty"`
	ToolName     string            `json:"tool_name,omitempty"`
	Approval     *PendingApproval  `json:"approval,omitempty"`
	FinishReason string            `json:"finish_reason,omitempty"`
	StoppedBy    string            `json:"stopped_by,omitempty"`
	Usage        *core.Usage       `json:"usage,omitempty"`
	Error        error             `json:"-"`
}

// StreamTextResult provides streaming channels and final result resolution.
//
// The three channels are independent views of the same stream: read any,
// all, or none of them. The producer never waits for a reader; parts a
// consumer has not read yet are buffered in memory. Unread channels are
// released when the stream's context is cancelled or Close is called, so a
// caller that will not drain every channel and uses a context that is never
// cancelled should call Close when done.
type StreamTextResult struct {
	TextStream          <-chan string
	PartialObjectStream <-chan json.RawMessage
	FullStream          <-chan StreamPart

	done   chan struct{}
	final  *GenerateTextResult
	err    error
	cancel context.CancelFunc
}

// Wait blocks until streaming completes and returns the aggregated result.
// It does not require any of the channels to be read.
func (s *StreamTextResult) Wait() (*GenerateTextResult, error) {
	<-s.done
	return s.final, s.err
}

// Done is closed when generation has finished (successfully or not).
func (s *StreamTextResult) Done() <-chan struct{} { return s.done }

// Close cancels generation if it is still running and releases any unread
// stream buffers. Channels are closed; Wait returns once the producer exits.
func (s *StreamTextResult) Close() {
	if s.cancel != nil {
		s.cancel()
	}
}

// StreamObjectResult provides typed incremental object streaming.
type StreamObjectResult[T any] struct {
	PartialStream <-chan T
	done          chan struct{}
	final         *ObjectResult[T]
	err           error
	cancel        context.CancelFunc
}

// Wait blocks until object streaming finishes and returns the validated object.
// It does not require PartialStream to be read.
func (s *StreamObjectResult[T]) Wait() (*ObjectResult[T], error) {
	<-s.done
	return s.final, s.err
}

// Close cancels generation and releases the unread PartialStream buffer.
func (s *StreamObjectResult[T]) Close() {
	if s.cancel != nil {
		s.cancel()
	}
}

// StreamText streams a generation: text deltas (from the provider's native
// stream when it implements core.ToolStreamer or when the step has no tools),
// tool-call and tool-result parts for every step, partial JSON objects when
// Output is set, and a final aggregated result with usage. Step limits follow
// GenerateTextRequest.EffectiveMaxSteps.
func StreamText(ctx context.Context, req GenerateTextRequest) (*StreamTextResult, error) {
	if req.Model == nil {
		return nil, fmt.Errorf("ai: model is required")
	}
	return streamText(ctx, req, nil), nil
}

type recordCompletion func(*ToolLoopResult, error)

func streamText(ctx context.Context, req GenerateTextRequest, record recordCompletion) *StreamTextResult {
	agent := req.agent()
	history := req.history()
	return startStream(ctx, func(ctx context.Context, emit func(StreamPart)) (*ToolLoopResult, error) {
		res, err := agent.runLoop(ctx, history, nil, emit)
		if record != nil {
			record(res, err)
		}
		return res, err
	})
}

// startStream runs fn in a goroutine and fans its parts out to the result's
// channels without ever blocking fn.
func startStream(parent context.Context, fn func(ctx context.Context, emit func(StreamPart)) (*ToolLoopResult, error)) *StreamTextResult {
	ctx, cancel := context.WithCancel(parent)
	text := newPipe[string](ctx, 256)
	obj := newPipe[json.RawMessage](ctx, 64)
	full := newPipe[StreamPart](ctx, 256)
	res := &StreamTextResult{
		TextStream:          text.out,
		PartialObjectStream: obj.out,
		FullStream:          full.out,
		done:                make(chan struct{}),
		cancel:              cancel,
	}

	emit := func(p StreamPart) {
		full.push(p)
		switch p.Type {
		case StreamPartTextDelta:
			text.push(p.Text)
		case StreamPartPartialObject:
			obj.push(p.Object)
		}
	}

	go func() {
		defer close(res.done)
		defer func() {
			full.close()
			obj.close()
			text.close()
			// Everything left fits in the channel buffers: nothing needs the
			// context any more, so release it now instead of on Close.
			if full.idle() && obj.idle() && text.idle() {
				cancel()
			}
		}()

		loopRes, err := fn(ctx, emit)
		if err != nil {
			res.err = err
			if loopRes != nil && loopRes.StoppedBy == "budget" {
				res.final = fromLoopResult(loopRes)
			}
			emit(StreamPart{Type: StreamPartError, Error: err})
			return
		}
		res.final = fromLoopResult(loopRes)
		usage := res.final.Usage
		emit(StreamPart{
			Type:         StreamPartFinish,
			FinishReason: res.final.FinishReason,
			StoppedBy:    res.final.StoppedBy,
			Usage:        &usage,
		})
	}()
	return res
}

// StreamObject streams typed partial objects T as valid JSON chunks complete.
func StreamObject[T any](ctx context.Context, req GenerateObjectRequest[T]) (*StreamObjectResult[T], error) {
	if req.Model == nil {
		return nil, fmt.Errorf("ai: model is required")
	}
	return streamObject[T](ctx, req.textRequest(), nil), nil
}

func streamObject[T any](ctx context.Context, genReq GenerateTextRequest, record recordCompletion) *StreamObjectResult[T] {
	agent := genReq.agent()
	history := genReq.history()

	ctx, cancel := context.WithCancel(ctx)
	partials := newPipe[T](ctx, 64)
	out := &StreamObjectResult[T]{
		PartialStream: partials.out,
		done:          make(chan struct{}),
		cancel:        cancel,
	}

	go func() {
		defer close(out.done)
		defer func() {
			partials.close()
			if partials.idle() {
				cancel()
			}
		}()

		loopRes, err := agent.runLoop(ctx, history, nil, func(p StreamPart) {
			if p.Type != StreamPartPartialObject {
				return
			}
			var v T
			if json.Unmarshal(p.Object, &v) == nil {
				partials.push(v)
			}
		})
		out.final, out.err = decodeObject[T](textResult(loopRes, err))
		if record != nil {
			record(loopRes, out.err)
		}
	}()
	return out
}

// pipe is a single-producer channel that never blocks the producer. Values
// go straight into the buffered out channel while it has room; overflow is
// queued in memory and delivered by a forwarder goroutine that is started
// only when needed. The forwarder exits once the queue is drained after
// close, or when ctx is done (dropping undelivered values and closing out).
type pipe[T any] struct {
	ctx     context.Context
	out     chan T
	mu      sync.Mutex
	queue   []T
	closed  bool
	running bool
	wake    chan struct{}
}

func newPipe[T any](ctx context.Context, buffer int) *pipe[T] {
	return &pipe[T]{ctx: ctx, out: make(chan T, buffer), wake: make(chan struct{}, 1)}
}

func (p *pipe[T]) push(v T) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return
	}
	if !p.running {
		select {
		case p.out <- v:
			return
		default:
		}
		p.queue = append(p.queue, v)
		p.running = true
		go p.forward()
		return
	}
	p.queue = append(p.queue, v)
	p.signal()
}

func (p *pipe[T]) close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return
	}
	p.closed = true
	if p.running {
		p.signal()
		return
	}
	close(p.out)
}

// idle reports whether no forwarder goroutine is running.
func (p *pipe[T]) idle() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return !p.running
}

func (p *pipe[T]) signal() {
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

func (p *pipe[T]) forward() {
	for {
		p.mu.Lock()
		if len(p.queue) == 0 {
			if p.closed {
				p.running = false
				close(p.out)
				p.mu.Unlock()
				return
			}
			p.mu.Unlock()
			select {
			case <-p.wake:
			case <-p.ctx.Done():
				p.abandon()
				return
			}
			continue
		}
		v := p.queue[0]
		var zero T
		p.queue[0] = zero
		p.queue = p.queue[1:]
		p.mu.Unlock()

		select {
		case p.out <- v:
		case <-p.ctx.Done():
			p.abandon()
			return
		}
	}
}

func (p *pipe[T]) abandon() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.queue = nil
	p.running = false
	p.closed = true
	close(p.out)
}
