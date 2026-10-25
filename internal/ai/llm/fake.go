package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"

	"github.com/anthropics/anthropic-sdk-go"

	"github.com/sooquna/sooquna/internal/ai/aiconfig"
)

// Fake is a scripted model for tests and evals without an API key: each
// Stream call takes the next step. A step sees the request (to check what
// the loop sent) and returns the turn.
type Fake struct {
	mu       sync.Mutex
	Steps    []func(Request) (Turn, error)
	Requests []Request
	Batches  map[string][]BatchItem
	// Answer, when set, answers batch items (by custom id).
	Answer func(BatchItem) Turn
}

// Turn is what the fake model says: text and/or tool calls.
type Turn struct {
	Text  string
	Tools []Call
	Usage aiconfig.Usage
	Stop  string // end_turn (default with no tools), tool_use, refusal, max_tokens
}

type Call struct {
	ID, Name string
	Input    any
}

// Say is a step that only answers text.
func Say(text string) func(Request) (Turn, error) {
	return func(Request) (Turn, error) {
		return Turn{Text: text, Usage: aiconfig.Usage{Input: 100, Output: 20}}, nil
	}
}

// Use is a step that calls tools.
func Use(calls ...Call) func(Request) (Turn, error) {
	return func(Request) (Turn, error) {
		return Turn{Tools: calls, Usage: aiconfig.Usage{Input: 100, Output: 30}}, nil
	}
}

func (f *Fake) Stream(_ context.Context, req Request, on func(Event)) (Response, error) {
	f.mu.Lock()
	f.Requests = append(f.Requests, req)
	if len(f.Steps) == 0 {
		f.mu.Unlock()
		return Response{}, fmt.Errorf("fake: no step left for request %d", len(f.Requests))
	}
	step := f.Steps[0]
	f.Steps = f.Steps[1:]
	f.mu.Unlock()
	t, err := step(req)
	if err != nil {
		return Response{}, err
	}
	if t.Text != "" && on != nil {
		on(Event{Kind: "text", Text: t.Text})
	}
	msg, err := t.message(req.Model)
	if err != nil {
		return Response{}, err
	}
	if t.Stop == "refusal" {
		return Response{Message: msg, Usage: t.Usage, Model: req.Model}, ErrRefused
	}
	return Response{Message: msg, Usage: t.Usage, Model: req.Model}, nil
}

func (t Turn) message(model string) (anthropic.BetaMessage, error) {
	type block struct {
		Type  string `json:"type"`
		Text  string `json:"text,omitempty"`
		ID    string `json:"id,omitempty"`
		Name  string `json:"name,omitempty"`
		Input any    `json:"input,omitempty"`
	}
	var content []block
	if t.Text != "" {
		content = append(content, block{Type: "text", Text: t.Text})
	}
	for i, c := range t.Tools {
		id := c.ID
		if id == "" {
			id = fmt.Sprintf("toolu_%d", i)
		}
		content = append(content, block{Type: "tool_use", ID: id, Name: c.Name, Input: c.Input})
	}
	if content == nil {
		content = []block{}
	}
	stop := t.Stop
	if stop == "" {
		stop = "end_turn"
		if len(t.Tools) > 0 {
			stop = "tool_use"
		}
	}
	raw, err := json.Marshal(map[string]any{"id": "msg_fake", "type": "message", "role": "assistant", "model": model,
		"content": content, "stop_reason": stop,
		"usage": map[string]any{"input_tokens": t.Usage.Input, "output_tokens": t.Usage.Output,
			"cache_creation_input_tokens": t.Usage.CacheWrite, "cache_read_input_tokens": t.Usage.CacheRead}})
	if err != nil {
		return anthropic.BetaMessage{}, err
	}
	var m anthropic.BetaMessage
	return m, json.Unmarshal(raw, &m)
}

func (f *Fake) SubmitBatch(_ context.Context, items []BatchItem) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.Batches == nil {
		f.Batches = map[string][]BatchItem{}
	}
	id := fmt.Sprintf("msgbatch_%d", len(f.Batches)+1)
	f.Batches[id] = items
	return id, nil
}

func (f *Fake) BatchStatus(context.Context, string) (bool, error) { return true, nil }

func (f *Fake) BatchResults(_ context.Context, id string) (map[string]BatchResult, error) {
	f.mu.Lock()
	items := f.Batches[id]
	f.mu.Unlock()
	out := map[string]BatchResult{}
	for _, it := range items {
		if f.Answer == nil {
			out[it.ID] = BatchResult{Err: "no answer"}
			continue
		}
		t := f.Answer(it)
		m, err := t.message(it.Req.Model)
		if err != nil {
			return nil, err
		}
		out[it.ID] = BatchResult{Message: &m, Usage: t.Usage}
	}
	return out, nil
}
