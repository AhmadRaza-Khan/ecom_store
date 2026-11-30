package flows

// Template is a ready-made workflow the merchant starts from.
type Template struct {
	Key        string     `json:"key"`
	Category   string     `json:"category"`
	Definition Definition `json:"definition"`
}

func cond(field, op string, value any) *Cond { return &Cond{Field: field, Op: op, Value: value} }

// Templates (specs-v2/55 §1). Names and descriptions are translated in the
// admin (flows.template.<key>).
var Templates = []Template{
	{Key: "vip_orders", Category: "orders", Definition: Definition{
		Trigger: Trigger{Type: "order_paid"},
		Steps: []Step{{ID: "c1", Type: "condition", If: cond("order.total", "gte", "1000"),
			Then: []Step{
				{ID: "a1", Type: "action", Action: "order_add_tags", Params: map[string]any{"tags": []any{"VIP"}}},
				{ID: "a2", Type: "action", Action: "customer_add_tags", Params: map[string]any{"tags": []any{"VIP"}}},
			}}},
	}},
	{Key: "hold_large_cod", Category: "orders", Definition: Definition{
		Trigger: Trigger{Type: "order_created"},
		Steps: []Step{{ID: "c1", Type: "condition", If: &Cond{All: []Cond{
			{Field: "order.payment_method", Op: "eq", Value: "cod"}, {Field: "order.total", Op: "gte", Value: "2000"}}},
			Then: []Step{
				{ID: "a1", Type: "action", Action: "order_hold", Params: map[string]any{"reason": "high_risk", "note": "Large cash on delivery order: call to confirm before shipping."}},
				{ID: "a2", Type: "action", Action: "notify_staff", Params: map[string]any{"title": "Confirm order {{order.name}} before shipping",
					"body": "{{order.total}} {{order.currency}} cash on delivery to {{order.shipping_address.city}}.", "permission": "orders.fulfill"}},
			}}},
	}},
	{Key: "low_stock_alert", Category: "inventory", Definition: Definition{
		Trigger: Trigger{Type: "inventory_changed"},
		Steps: []Step{{ID: "c1", Type: "condition", If: cond("inventory.available", "lte", "5"),
			Then: []Step{{ID: "a1", Type: "action", Action: "notify_staff", Params: map[string]any{"title": "Low stock: {{inventory.product_title}}",
				"body": "{{inventory.variant_title}} ({{inventory.sku}}) has {{inventory.available}} left.", "permission": "inventory.view"}}}}},
	}},
	{Key: "tag_cod_refusers", Category: "customers", Definition: Definition{
		Trigger: Trigger{Type: "order_cancelled"},
		Steps: []Step{{ID: "c1", Type: "condition", If: &Cond{All: []Cond{
			{Field: "order.payment_method", Op: "eq", Value: "cod"}, {Field: "order.cancel_reason", Op: "in", Value: "declined,customer"}}},
			Then: []Step{{ID: "a1", Type: "action", Action: "customer_add_tags", Params: map[string]any{"tags": []any{"cod-refused"}}}}}},
	}},
	{Key: "archive_delivered", Category: "orders", Definition: Definition{
		Trigger: Trigger{Type: "fulfillment_updated"},
		Steps: []Step{{ID: "c1", Type: "condition", If: cond("fulfillment.shipment_status", "eq", "delivered"),
			Then: []Step{
				{ID: "w1", Type: "wait", Minutes: 7 * 24 * 60},
				{ID: "a1", Type: "action", Action: "order_archive", Params: map[string]any{}},
			}}},
	}},
	{Key: "notify_chat", Category: "integrations", Definition: Definition{
		Trigger: Trigger{Type: "order_created"},
		Steps: []Step{{ID: "a1", Type: "action", Action: "http_request", Params: map[string]any{"url": "https://hooks.slack.com/services/…", "method": "POST",
			"body": `{"text": "New order {{order.name}}: {{order.total}} {{order.currency}} from {{order.shipping_address.city}}"}`}}},
	}},
	{Key: "unpublish_sold_out", Category: "products", Definition: Definition{
		Trigger: Trigger{Type: "inventory_changed"},
		Steps: []Step{{ID: "c1", Type: "condition", If: cond("inventory.available", "lte", "0"),
			Then: []Step{{ID: "a1", Type: "action", Action: "product_unpublish", Params: map[string]any{}}}}},
	}},
	{Key: "tag_by_city", Category: "customers", Definition: Definition{
		Trigger: Trigger{Type: "customer_created"},
		Steps: []Step{{ID: "c1", Type: "condition", If: cond("customer.default_address.city", "is_not_empty", nil),
			Then: []Step{{ID: "a1", Type: "action", Action: "customer_add_tags", Params: map[string]any{"tags": []any{"{{customer.default_address.city}}"}}}}}},
	}},
}
