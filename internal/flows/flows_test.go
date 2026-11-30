package flows

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Every template is a valid workflow.
func TestTemplatesAreValid(t *testing.T) {
	for _, tp := range Templates {
		assert.NoError(t, tp.Definition.Validate(), tp.Key)
	}
}

func TestConditions(t *testing.T) {
	var d Data
	require.NoError(t, json.Unmarshal([]byte(`{"order": {"total": "1250.50", "payment_method": "cod", "tags": ["gift", "VIP"],
		"shipping_address": {"city": "Doha"}, "lines": [{"sku": "A1", "quantity": 2}, {"sku": "B2", "quantity": 1}]}}`), &d))
	cases := []struct {
		c    Cond
		want bool
	}{
		{Cond{Field: "order.total", Op: "gte", Value: "1000"}, true},
		{Cond{Field: "order.total", Op: "lt", Value: "1000"}, false},
		{Cond{Field: "order.payment_method", Op: "eq", Value: "COD"}, true},
		{Cond{Field: "order.tags", Op: "contains", Value: "vip"}, true},
		{Cond{Field: "order.tags", Op: "not_contains", Value: "wholesale"}, true},
		{Cond{Field: "order.shipping_address.city", Op: "in", Value: "Doha, Al Wakrah"}, true},
		{Cond{Field: "order.note", Op: "is_empty"}, true},
		{Cond{Field: "order.note", Op: "eq", Value: "x"}, false},
		{Cond{Field: "order.lines", Op: "any", Where: &Cond{Field: "item.sku", Op: "eq", Value: "B2"}}, true},
		{Cond{Field: "order.lines", Op: "all", Where: &Cond{Field: "item.quantity", Op: "gte", Value: "2"}}, false},
		{Cond{Field: "order.lines", Op: "none", Where: &Cond{Field: "item.sku", Op: "eq", Value: "Z9"}}, true},
		{Cond{All: []Cond{{Field: "order.total", Op: "gt", Value: "1"}, {Field: "order.payment_method", Op: "eq", Value: "card"}}}, false},
		{Cond{Any: []Cond{{Field: "order.total", Op: "gt", Value: "1"}, {Field: "order.payment_method", Op: "eq", Value: "card"}}}, true},
	}
	for i, c := range cases {
		assert.Equal(t, c.want, Eval(c.c, d), "case %d: %+v", i, c.c)
	}
	assert.Equal(t, "Order total 1250.50 in Doha", render("Order total {{order.total}} in {{ order.shipping_address.city }}{{missing.x}}", d))
}

func TestValidation(t *testing.T) {
	ok := Definition{Trigger: Trigger{Type: "order_paid"}, Steps: []Step{{ID: "a", Type: "action", Action: "order_add_tags",
		Params: map[string]any{"tags": []any{"x"}}}}}
	assert.NoError(t, ok.Validate())
	bad := []Definition{
		{Trigger: Trigger{Type: "nope"}, Steps: ok.Steps},
		{Trigger: Trigger{Type: "order_paid"}},
		{Trigger: Trigger{Type: "product_created"}, Steps: ok.Steps}, // an order action without an order
		{Trigger: Trigger{Type: "order_paid"}, Steps: []Step{{ID: "a", Type: "action", Action: "order_add_tags"}}},
		{Trigger: Trigger{Type: "order_paid"}, Steps: []Step{{ID: "a", Type: "foreach", Over: "order.lines",
			Do: []Step{{ID: "b", Type: "wait", Minutes: 5}}}}}, // no waits in loops
		{Trigger: Trigger{Type: "schedule", Every: "day", At: "25:00"}, Steps: []Step{{ID: "a", Type: "action", Action: "log", Params: map[string]any{"message": "x"}}}},
		{Trigger: Trigger{Type: "order_paid"}, Steps: []Step{{ID: "a", Type: "action", Action: "log", Params: map[string]any{"message": "x"}},
			{ID: "a", Type: "action", Action: "log", Params: map[string]any{"message": "y"}}}}, // duplicate id
	}
	for i, d := range bad {
		assert.Error(t, d.Validate(), "case %d", i)
	}
}

func TestNextRun(t *testing.T) {
	loc := time.FixedZone("AST", 3*3600)
	now := time.Date(2026, 11, 30, 8, 30, 0, 0, loc) // a Monday
	assert.Equal(t, time.Date(2026, 11, 30, 9, 0, 0, 0, loc), nextRun(Trigger{Every: "day", At: "09:00"}, now, loc))
	assert.Equal(t, time.Date(2026, 12, 1, 8, 0, 0, 0, loc), nextRun(Trigger{Every: "day", At: "08:00"}, now, loc))
	assert.Equal(t, time.Date(2026, 11, 30, 9, 0, 0, 0, loc), nextRun(Trigger{Every: "hour"}, now, loc))
	assert.Equal(t, time.Date(2026, 12, 4, 10, 0, 0, 0, loc), nextRun(Trigger{Every: "week", At: "10:00", Weekday: 5}, now, loc))
}
