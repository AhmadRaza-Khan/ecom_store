// Package llm is the AI Builder's only door to the Claude API: one request
// shape for the agent loop, streaming with prompt caching on the stable
// prefix, our own retries (429 backoff honouring retry-after, one retry on
// overload) so the router can fall back, and Message Batches for bulk jobs.
// The API key never leaves the backend.
package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"strconv"
	"time"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"

	"github.com/sooquna/sooquna/internal/ai/aiconfig"
)

// Tool is a client tool the model may call.
type Tool struct {
	Name        string
	Description string
	Schema      map[string]any // JSON Schema object (properties, required, additionalProperties)
}

// Request is one model turn.
type Request struct {
	Model     string
	MaxTokens int64
	Effort    string
	// ShowThinking returns reasoning summaries (deep tier); otherwise the
	// model's between-tool progress notes come back as updates.
	ShowThinking bool
	// Stable is the cached prefix (system prompt + theme contract), Dynamic
	// the store-specific context after the cache breakpoint.
	Stable, Dynamic string
	Tools           []Tool
	Messages        []anthropic.BetaMessageParam
	// Schema, when set, asks for a JSON answer matching it (structured output).
	Schema map[string]any
}

// Event is a streamed piece of the answer for the merchant's screen.
type Event struct {
	Kind string // text | thinking
	Text string
}

// Response is a finished turn.
type Response struct {
	Message anthropic.BetaMessage
	Usage   aiconfig.Usage
	Model   string // the model that answered (a refusal fallback may differ)
}

// Client is what the agent loop talks to; Anthropic in production, Fake in tests.
type Client interface {
	Stream(ctx context.Context, req Request, on func(Event)) (Response, error)
	SubmitBatch(ctx context.Context, items []BatchItem) (string, error)
	BatchStatus(ctx context.Context, id string) (done bool, err error)
	BatchResults(ctx context.Context, id string) (map[string]BatchResult, error)
}

type BatchItem struct {
	ID  string
	Req Request
}

type BatchResult struct {
	Message *anthropic.BetaMessage
	Usage   aiconfig.Usage
	Err     string
}

// Errors the router acts on.
var (
	ErrUnavailable = errors.New("llm: model unavailable") // overloaded / 5xx after a retry: fall back
	ErrRefused     = errors.New("llm: request refused")
	ErrBadRequest  = errors.New("llm: bad request")
	ErrNoKey       = errors.New("llm: ANTHROPIC_API_KEY is not set")
)

// ---------- Anthropic ----------

type Anthropic struct {
	c       anthropic.Client
	sleep   func(context.Context, time.Duration) error
	retries int
}

// NewAnthropic returns nil without a key (AI features then report they're off).
func NewAnthropic(apiKey string, opts ...option.RequestOption) *Anthropic {
	if apiKey == "" {
		return nil
	}
	opts = append([]option.RequestOption{option.WithAPIKey(apiKey), option.WithMaxRetries(0), option.WithRequestTimeout(10 * time.Minute)}, opts...)
	return &Anthropic{
		c:       anthropic.NewClient(opts...),
		sleep:   sleepCtx,
		retries: 3,
	}
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// fallbackModels are the tiers whose refusals the API re-serves on another
// model (server-side fallback); Haiku has none.
func withFallback(model string) bool {
	return model != "" && model[:min(len(model), 12)] != "claude-haiku"
}

func params(req Request) anthropic.BetaMessageNewParams {
	p := anthropic.BetaMessageNewParams{Model: anthropic.Model(req.Model), MaxTokens: req.MaxTokens, Messages: req.Messages}
	// Prefix caching: tools render first, then system. The breakpoint on
	// the stable system block caches tools + system prompt + theme contract.
	p.System = []anthropic.BetaTextBlockParam{{Text: req.Stable, CacheControl: anthropic.NewBetaCacheControlEphemeralParam()}}
	if req.Dynamic != "" {
		p.System = append(p.System, anthropic.BetaTextBlockParam{Text: req.Dynamic})
	}
	for _, t := range req.Tools {
		schema := anthropic.BetaToolInputSchemaParam{Properties: t.Schema["properties"], ExtraFields: map[string]any{}}
		if r, ok := t.Schema["required"].([]string); ok {
			schema.Required = r
		}
		if v, ok := t.Schema["additionalProperties"]; ok {
			schema.ExtraFields["additionalProperties"] = v
		}
		tp := anthropic.BetaToolParam{Name: t.Name, Description: anthropic.String(t.Description), InputSchema: schema,
			EagerInputStreaming: anthropic.Bool(true)} // inputs are validated server side before any tool runs
		p.Tools = append(p.Tools, anthropic.BetaToolUnionParam{OfTool: &tp})
	}
	display := anthropic.BetaThinkingConfigAdaptiveDisplayUpdates
	if req.ShowThinking {
		display = anthropic.BetaThinkingConfigAdaptiveDisplaySummarized
	}
	p.Thinking = anthropic.BetaThinkingConfigParamUnion{OfAdaptive: &anthropic.BetaThinkingConfigAdaptiveParam{Display: display}}
	p.Betas = []anthropic.AnthropicBeta{"thinking-display-updates-2026-08-18"}
	if req.Effort != "" {
		p.OutputConfig.Effort = anthropic.BetaOutputConfigEffort(req.Effort)
	}
	if req.Schema != nil {
		p.OutputConfig.Format = anthropic.BetaJSONOutputFormatParam{Schema: req.Schema}
	}
	if withFallback(req.Model) {
		p.Betas = append(p.Betas, anthropic.AnthropicBetaServerSideFallback2026_07_01)
		p.Fallbacks = anthropic.BetaFallbacksParamOfDefault()
	}
	return p
}

func usageOf(u anthropic.BetaUsage) aiconfig.Usage {
	return aiconfig.Usage{Input: u.InputTokens, Output: u.OutputTokens, CacheWrite: u.CacheCreationInputTokens, CacheRead: u.CacheReadInputTokens}
}

// Stream runs one turn, calling on for each text / thinking delta.
func (a *Anthropic) Stream(ctx context.Context, req Request, on func(Event)) (Response, error) {
	if a == nil {
		return Response{}, ErrNoKey
	}
	overloadRetried := false
	for attempt := 0; ; attempt++ {
		msg, err := a.streamOnce(ctx, req, on)
		if err == nil {
			if msg.StopReason == anthropic.BetaStopReasonRefusal {
				return Response{Message: msg, Usage: usageOf(msg.Usage), Model: string(msg.Model)}, ErrRefused
			}
			return Response{Message: msg, Usage: usageOf(msg.Usage), Model: string(msg.Model)}, nil
		}
		var apiErr *anthropic.Error
		if !errors.As(err, &apiErr) {
			if ctx.Err() != nil {
				return Response{}, ctx.Err()
			}
			if attempt < a.retries { // connection reset, timeout
				if serr := a.sleep(ctx, backoff(attempt, 0)); serr != nil {
					return Response{}, serr
				}
				continue
			}
			return Response{}, fmt.Errorf("%w: %v", ErrUnavailable, err)
		}
		switch code := apiErr.StatusCode; {
		case code == http.StatusTooManyRequests && attempt < a.retries:
			if serr := a.sleep(ctx, backoff(attempt, retryAfter(apiErr.Response))); serr != nil {
				return Response{}, serr
			}
		case code == 529 || code >= 500:
			if overloadRetried {
				return Response{}, fmt.Errorf("%w: %d", ErrUnavailable, code)
			}
			overloadRetried = true
			if serr := a.sleep(ctx, backoff(attempt, 0)); serr != nil {
				return Response{}, serr
			}
		case code == http.StatusTooManyRequests:
			return Response{}, fmt.Errorf("%w: rate limited", ErrUnavailable)
		default:
			return Response{}, fmt.Errorf("%w: %d %s", ErrBadRequest, code, apiErr.Error())
		}
	}
}

func (a *Anthropic) streamOnce(ctx context.Context, req Request, on func(Event)) (anthropic.BetaMessage, error) {
	stream := a.c.Beta.Messages.NewStreaming(ctx, params(req))
	defer stream.Close()
	var msg anthropic.BetaMessage
	for stream.Next() {
		ev := stream.Current()
		if err := msg.Accumulate(ev); err != nil {
			return msg, err
		}
		if d, ok := ev.AsAny().(anthropic.BetaRawContentBlockDeltaEvent); ok && on != nil {
			switch v := d.Delta.AsAny().(type) {
			case anthropic.BetaTextDelta:
				on(Event{Kind: "text", Text: v.Text})
			case anthropic.BetaThinkingDelta:
				on(Event{Kind: "thinking", Text: v.Thinking})
			}
		}
	}
	return msg, stream.Err()
}

// backoff: exponential with full jitter, at least the server's retry-after.
func backoff(attempt int, retryAfter time.Duration) time.Duration {
	base := time.Duration(1<<min(attempt, 5)) * time.Second
	d := time.Duration(rand.Int64N(int64(base))) + base/2 //nolint:gosec // jitter
	return max(d, retryAfter)
}

func retryAfter(r *http.Response) time.Duration {
	if r == nil {
		return 0
	}
	if s, err := strconv.Atoi(r.Header.Get("retry-after")); err == nil {
		return time.Duration(s) * time.Second
	}
	return 0
}

// ---------- batches ----------

func (a *Anthropic) SubmitBatch(ctx context.Context, items []BatchItem) (string, error) {
	if a == nil {
		return "", ErrNoKey
	}
	reqs := make([]anthropic.BetaMessageBatchNewParamsRequest, 0, len(items))
	for _, it := range items {
		p := params(it.Req)
		var body anthropic.BetaMessageBatchNewParamsRequestParams
		raw, err := json.Marshal(p)
		if err != nil {
			return "", err
		}
		if err := json.Unmarshal(raw, &body); err != nil {
			return "", err
		}
		reqs = append(reqs, anthropic.BetaMessageBatchNewParamsRequest{CustomID: it.ID, Params: body})
	}
	b, err := a.c.Beta.Messages.Batches.New(ctx, anthropic.BetaMessageBatchNewParams{Requests: reqs,
		Betas: []anthropic.AnthropicBeta{"thinking-display-updates-2026-08-18", anthropic.AnthropicBetaServerSideFallback2026_07_01}})
	if err != nil {
		return "", err
	}
	return b.ID, nil
}

func (a *Anthropic) BatchStatus(ctx context.Context, id string) (bool, error) {
	if a == nil {
		return false, ErrNoKey
	}
	b, err := a.c.Beta.Messages.Batches.Get(ctx, id, anthropic.BetaMessageBatchGetParams{})
	if err != nil {
		return false, err
	}
	return b.ProcessingStatus == anthropic.BetaMessageBatchProcessingStatusEnded, nil
}

func (a *Anthropic) BatchResults(ctx context.Context, id string) (map[string]BatchResult, error) {
	if a == nil {
		return nil, ErrNoKey
	}
	out := map[string]BatchResult{}
	s := a.c.Beta.Messages.Batches.ResultsStreaming(ctx, id, anthropic.BetaMessageBatchResultsParams{})
	defer s.Close()
	for s.Next() {
		r := s.Current()
		switch v := r.Result.AsAny().(type) {
		case anthropic.BetaMessageBatchSucceededResult:
			m := v.Message
			out[r.CustomID] = BatchResult{Message: &m, Usage: usageOf(m.Usage)}
		case anthropic.BetaMessageBatchErroredResult:
			out[r.CustomID] = BatchResult{Err: "errored"}
		default:
			out[r.CustomID] = BatchResult{Err: string(r.Result.Type)}
		}
	}
	return out, s.Err()
}
