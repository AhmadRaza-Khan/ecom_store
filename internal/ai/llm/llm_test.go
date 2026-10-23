package llm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func request(model string) Request {
	return Request{Model: model, MaxTokens: 1000, Effort: "medium", Stable: "SYSTEM", Dynamic: "STORE",
		Tools:    []Tool{{Name: "get_store_profile", Description: "d", Schema: map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false}}},
		Messages: []anthropic.BetaMessageParam{anthropic.NewBetaUserMessage(anthropic.NewBetaTextBlock("hi"))}}
}

func TestParamsShape(t *testing.T) {
	raw, err := json.Marshal(params(request("claude-sonnet-5-5")))
	require.NoError(t, err)
	var p map[string]any
	require.NoError(t, json.Unmarshal(raw, &p))
	sys := p["system"].([]any)
	require.Len(t, sys, 2)
	assert.Equal(t, "ephemeral", sys[0].(map[string]any)["cache_control"].(map[string]any)["type"], "the stable prefix is cached")
	assert.Nil(t, sys[1].(map[string]any)["cache_control"], "store context sits after the breakpoint")
	tool := p["tools"].([]any)[0].(map[string]any)
	assert.Equal(t, true, tool["eager_input_streaming"])
	assert.Equal(t, false, tool["input_schema"].(map[string]any)["additionalProperties"])
	assert.Equal(t, "medium", p["output_config"].(map[string]any)["effort"])
	assert.Equal(t, "adaptive", p["thinking"].(map[string]any)["type"])
	assert.Equal(t, "default", p["fallbacks"], "refusals fall back server side on Sonnet/Opus")
	assert.NotContains(t, p, "temperature")

	raw, _ = json.Marshal(params(request("claude-haiku-5-5")))
	assert.NotContains(t, string(raw), `"fallbacks"`, "Haiku has no server-side fallback")
}

func TestBackoffHonoursRetryAfter(t *testing.T) {
	assert.GreaterOrEqual(t, backoff(0, 7*time.Second), 7*time.Second)
	assert.Less(t, backoff(0, 0), 2*time.Second)
}

const sse = "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"claude-sonnet-5-5\",\"content\":[],\"stop_reason\":null,\"usage\":{\"input_tokens\":10,\"output_tokens\":0,\"cache_read_input_tokens\":900,\"cache_creation_input_tokens\":0}}}\n\n" +
	"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
	"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"Done.\"}}\n\n" +
	"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
	"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\"},\"usage\":{\"output_tokens\":3}}\n\n" +
	"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"

func server(t *testing.T, codes ...int) (*Anthropic, *atomic.Int32) {
	var n atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		i := int(n.Add(1)) - 1
		code := 200
		if i < len(codes) {
			code = codes[i]
		}
		if code != 200 {
			w.Header().Set("retry-after", "0")
			w.WriteHeader(code)
			fmt.Fprintf(w, `{"type":"error","error":{"type":"x","message":"status %d"}}`, code)
			return
		}
		w.Header().Set("content-type", "text/event-stream")
		fmt.Fprint(w, sse)
	}))
	t.Cleanup(srv.Close)
	a := NewAnthropic("test-key", option.WithBaseURL(srv.URL))
	a.sleep = func(context.Context, time.Duration) error { return nil }
	return a, &n
}

func TestStreamRetries(t *testing.T) {
	a, n := server(t, 429, 429)
	var got string
	res, err := a.Stream(context.Background(), request("claude-sonnet-5-5"), func(e Event) { got += e.Text })
	require.NoError(t, err)
	assert.Equal(t, "Done.", got)
	assert.EqualValues(t, 3, n.Load(), "429s are retried")
	assert.EqualValues(t, 900, res.Usage.CacheRead, "cache usage is metered")

	a, n = server(t, 529, 529)
	_, err = a.Stream(context.Background(), request("claude-sonnet-5-5"), nil)
	assert.True(t, errors.Is(err, ErrUnavailable), "overloaded twice: the router falls back")
	assert.EqualValues(t, 2, n.Load())

	a, n = server(t, 400)
	_, err = a.Stream(context.Background(), request("claude-sonnet-5-5"), nil)
	assert.True(t, errors.Is(err, ErrBadRequest))
	assert.EqualValues(t, 1, n.Load(), "bad requests aren't retried")
}

func TestNoKey(t *testing.T) {
	var a *Anthropic = NewAnthropic("")
	_, err := a.Stream(context.Background(), request("x"), nil)
	assert.ErrorIs(t, err, ErrNoKey)
}

func TestFake(t *testing.T) {
	f := &Fake{Steps: []func(Request) (Turn, error){Use(Call{Name: "finish", Input: map[string]any{"summary": "ok"}}), Say("bye")}}
	res, err := f.Stream(context.Background(), request("m"), nil)
	require.NoError(t, err)
	assert.Equal(t, anthropic.BetaStopReasonToolUse, res.Message.StopReason)
	tu := res.Message.Content[0].AsAny().(anthropic.BetaToolUseBlock)
	assert.Equal(t, "finish", tu.Name)
	res, err = f.Stream(context.Background(), request("m"), nil)
	require.NoError(t, err)
	assert.Equal(t, "bye", res.Message.Content[0].AsAny().(anthropic.BetaTextBlock).Text)
}
