package functions_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/functions"
	"github.com/sooquna/sooquna/internal/functions/fntest"
)

const discountQuery = `# what the VIP discount reads
query Input {
  cart {
    lines { id quantity cost { subtotal } merchandise { id product { handle vip: metafield(namespace: "custom", key: "vip") { value } } } }
    buyer { customer { tags } }
  }
  settings
}`

func TestInputQuery(t *testing.T) {
	q, err := functions.ParseQuery(discountQuery)
	require.NoError(t, err)
	require.NoError(t, q.Check(functions.InputSchema(functions.TargetDiscounts)))
	assert.Equal(t, map[string][]string{"cart.lines.merchandise.product": {"custom.vip"}}, q.Metafields())

	// Fields the target doesn't have, and malformed queries.
	for src, want := range map[string]string{
		`{ cart { lines { price } } }`:  "no field cart.lines.price",
		`{ cart { lines } }`:            "select fields of cart.lines",
		`{ cart { item_count { x } } }`: "no fields to select",
		`{ cart { buyer { customer { metafield(namespace: "a") { value } } } } }`: "needs namespace and key",
		`{ delivery_options { handle } }`:                                         "no field delivery_options",
	} {
		q, err := functions.ParseQuery(src)
		if err == nil {
			err = q.Check(functions.InputSchema(functions.TargetDiscounts))
		}
		require.Error(t, err, src)
		assert.Contains(t, err.Error(), want, src)
	}
	for _, src := range []string{`{ cart { lines { id } }`, `{ cart { id id } }`, `{}`, `{ cart(x: 1) { id } }`} {
		_, err := functions.ParseQuery(src)
		assert.Error(t, err, src)
	}
	q2, err := functions.ParseQuery(`{ delivery_options { handle price } }`)
	require.NoError(t, err)
	assert.NoError(t, q2.Check(functions.InputSchema(functions.TargetDelivery)))

	// Projection: only what's asked for, aliases, metafields.
	snap := functions.SampleInput()
	snap["settings"] = map[string]any{"percent": 10}
	lines := snap["cart"].(functions.Node)["lines"].([]functions.Node)
	lines[0]["merchandise"].(functions.Node)["product"].(functions.Node)["__metafields"] = map[string]functions.Node{
		"custom.vip": {"value": true, "type": "boolean"}}
	got := q.Project(snap)
	line := got["cart"].(map[string]any)["lines"].([]any)[0].(map[string]any)
	assert.Equal(t, map[string]any{"subtotal": 24000}, line["cost"])
	product := line["merchandise"].(map[string]any)["product"].(map[string]any)
	assert.Equal(t, map[string]any{"value": true}, product["vip"])
	assert.Equal(t, "linen-shirt", product["handle"])
	assert.NotContains(t, product, "title")
	assert.Nil(t, got["cart"].(map[string]any)["buyer"].(map[string]any)["customer"])
	assert.Equal(t, map[string]any{"percent": 10}, got["settings"])

	need := functions.NeedOf([]functions.Function{{Query: q}})
	assert.True(t, need.Wants("cart.buyer.customer.tags"))
	assert.False(t, need.Wants("cart.delivery_address"))
}

func TestAnswers(t *testing.T) {
	for target, ok := range map[string]string{
		functions.TargetDiscounts:   `{"discounts":[{"title":"VIP","value":{"percentage":10},"targets":[{"line":"a"}]}]}`,
		functions.TargetValidation:  `{"errors":[{"message":"At most 3 per order","target":"a"}]}`,
		functions.TargetTransform:   `{"operations":[{"expand":{"line":"a","items":[{"variant":"v","quantity":2}],"price":{"fixed_unit_price":500}}}]}`,
		functions.TargetDelivery:    `{"operations":[{"hide":{"handle":"x"}},{"move":{"handle":"y","index":0}}]}`,
		functions.TargetPayment:     `{"operations":[{"rename":{"handle":"cod","title":"Pay at the door"}}]}`,
		functions.TargetFulfillment: `{"constraints":[{"lines":["0"],"locations":["l"]}]}`,
	} {
		_, err := functions.ParseAnswer(target, []byte(ok))
		assert.NoError(t, err, target)
	}
	for target, bad := range map[string]string{
		functions.TargetDiscounts:  `{"discounts":[{"title":"VIP","value":{"percentage":150},"targets":[{"order":{}}]}]}`,
		functions.TargetValidation: `{"errors":[{"message":""}]}`,
		functions.TargetTransform:  `{"operations":[{"update":{"line":"a"}}]}`,
		functions.TargetDelivery:   `{"operations":[{"hide":{"handle":"x"},"move":{"handle":"x","index":1}}]}`,
		functions.TargetPayment:    `{"operations":[{"explode":{}}]}`,
	} {
		_, err := functions.ParseAnswer(target, []byte(bad))
		assert.Error(t, err, target)
	}
	_, err := functions.ParseAnswer(functions.TargetDiscounts,
		[]byte(`{"discounts":[{"title":"Mixed","value":{"fixed_amount":5},"targets":[{"order":{}},{"line":"a"}]}]}`))
	assert.ErrorContains(t, err, "not a mix")
}

func TestRunAll(t *testing.T) {
	ctx := context.Background()
	rt := functions.NewRuntime(ctx)
	defer rt.Close(ctx)
	rt.SetDeadline(200 * time.Millisecond)
	q, err := functions.ParseQuery(`{ cart { item_count } }`)
	require.NoError(t, err)
	fn := func(handle string, mod []byte) functions.Function {
		return functions.Function{AppID: uuid.New(), Handle: handle, Target: functions.TargetPayment, Query: q, Module: mod}
	}
	outs := rt.RunAll(ctx, []functions.Function{
		fn("loop", fntest.Loop()),
		fn("bad", fntest.Const(`{"operations":[{"nope":1}]}`)),
		fn("hide-cod", fntest.Const(`{"operations":[{"hide":{"handle":"cod"}}]}`)),
	}, functions.SampleInput())
	require.Len(t, outs, 3)
	assert.ErrorIs(t, outs[0].Err, functions.ErrTimeout, "an infinite loop is cut off; the next functions still run")
	assert.Error(t, outs[1].Err)
	require.NoError(t, outs[2].Err)
	ans := outs[2].Answer.(functions.CustomizeAnswer)
	assert.Equal(t, "cod", ans.Operations[0].Hide.Handle)
	assert.Equal(t, len(`{"cart":{"item_count":2}}`), outs[2].Input)
}
