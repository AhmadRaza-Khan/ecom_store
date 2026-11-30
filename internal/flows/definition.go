// Package flows is flow automation (specs-v2/55): workflows that run on the
// store's events, on a schedule or on selected records — a trigger, then
// steps: conditions (with branches), actions, waits and loops over a list.
package flows

import (
	"fmt"
	"strings"

	"github.com/sooquna/sooquna/internal/platform/errs"
)

// Definition is one version of a workflow.
type Definition struct {
	Trigger Trigger `json:"trigger"`
	Steps   []Step  `json:"steps"`
}

// Trigger: what starts a run.
type Trigger struct {
	Type string `json:"type"` // a key of Triggers
	// Schedule (type "schedule"): every day / week / hour, at a time, in the
	// store's time zone.
	Every   string `json:"every,omitempty"`   // hour | day | week
	At      string `json:"at,omitempty"`      // "09:00"
	Weekday int    `json:"weekday,omitempty"` // 0 Sunday … 6
	// Manual (type "manual"): run on selected records of this kind.
	Resource string `json:"resource,omitempty"` // order | product | customer
}

// Step is a condition, an action, a wait or a loop.
type Step struct {
	ID   string `json:"id"`
	Type string `json:"type"` // condition | action | wait | foreach
	Name string `json:"name,omitempty"`
	// condition: Then when true, Else when false.
	If   *Cond  `json:"if,omitempty"`
	Then []Step `json:"then,omitempty"`
	Else []Step `json:"else,omitempty"`
	// action
	Action string         `json:"action,omitempty"`
	Params map[string]any `json:"params,omitempty"`
	// wait: a duration, or until a time of day.
	Minutes int    `json:"minutes,omitempty"`
	Until   string `json:"until,omitempty"` // "09:00" (store time)
	// foreach: Do for every element of the list at Over (as {{item}}).
	Over string `json:"over,omitempty"`
	Do   []Step `json:"do,omitempty"`
}

// Cond is an AND/OR group or one comparison. Fields are paths into the
// run's data ("order.total", "customer.tags").
type Cond struct {
	All   []Cond `json:"all,omitempty"`
	Any   []Cond `json:"any,omitempty"`
	Field string `json:"field,omitempty"`
	Op    string `json:"op,omitempty"`
	Value any    `json:"value,omitempty"`
	// Where: for op any/all over a list field, the condition each element
	// is checked with (fields relative to the element, as "item.sku").
	Where *Cond `json:"where,omitempty"`
}

// Ops are the comparisons a condition may use.
var Ops = []string{"eq", "neq", "gt", "gte", "lt", "lte", "contains", "not_contains", "starts_with", "in", "not_in",
	"is_empty", "is_not_empty", "any", "all", "none"}

// Field is one value a trigger offers (the editor's variable picker).
type Field struct {
	Path string `json:"path"`
	Type string `json:"type"` // string | number | money | boolean | list | date
}

// TriggerDef: an event (or a schedule, or manual), and the data a run gets.
type TriggerDef struct {
	Key      string   `json:"key"`
	Events   []string `json:"events,omitempty"` // event types that start it
	Resource string   `json:"resource"`         // order | product | customer | inventory_item | checkout | none
	Fields   []Field  `json:"fields"`
}

var orderFields = []Field{
	{"order.name", "string"}, {"order.total", "money"}, {"order.subtotal", "money"}, {"order.total_discounts", "money"},
	{"order.total_shipping", "money"}, {"order.currency", "string"}, {"order.financial_status", "string"},
	{"order.fulfillment_status", "string"}, {"order.payment_method", "string"}, {"order.source", "string"},
	{"order.channel", "string"}, {"order.email", "string"}, {"order.phone", "string"}, {"order.tags", "list"},
	{"order.note", "string"}, {"order.discount_codes", "list"}, {"order.cancel_reason", "string"}, {"order.cod_status", "string"},
	{"order.shipping_address.city", "string"}, {"order.shipping_address.country_code", "string"},
	{"order.customer.name", "string"}, {"order.lines", "list"}, {"order.processed_at", "date"},
}

var lineFields = []Field{{"item.title", "string"}, {"item.variant_title", "string"}, {"item.sku", "string"},
	{"item.quantity", "number"}, {"item.total", "money"}, {"item.vendor", "string"}}

var customerFields = []Field{
	{"customer.display_name", "string"}, {"customer.first_name", "string"}, {"customer.last_name", "string"},
	{"customer.email", "string"}, {"customer.phone", "string"}, {"customer.tags", "list"}, {"customer.orders_count", "number"},
	{"customer.amount_spent", "money"}, {"customer.state", "string"}, {"customer.accepts_email_marketing", "boolean"},
	{"customer.default_address.city", "string"}, {"customer.default_address.country_code", "string"}, {"customer.created_at", "date"},
}

var productFields = []Field{
	{"product.title", "string"}, {"product.status", "string"}, {"product.vendor", "string"}, {"product.product_type", "string"},
	{"product.tags", "list"}, {"product.handle", "string"}, {"product.total_inventory", "number"}, {"product.variants", "list"},
}

var inventoryFields = []Field{
	{"inventory.sku", "string"}, {"inventory.product_title", "string"}, {"inventory.variant_title", "string"},
	{"inventory.available", "number"}, {"inventory.product_id", "string"}, {"inventory.locations", "list"},
}

var checkoutFields = []Field{{"checkout.email", "string"}, {"checkout.phone", "string"}, {"checkout.total", "money"},
	{"checkout.currency", "string"}, {"checkout.items", "number"}, {"checkout.recovery_url", "string"}}

var shopFields = []Field{{"shop.name", "string"}, {"shop.currency", "string"}, {"now", "date"}}

// Triggers are what a workflow can start on.
var Triggers = []TriggerDef{
	{Key: "order_created", Events: []string{"order.created"}, Resource: "order", Fields: orderFields},
	{Key: "order_paid", Events: []string{"order.paid"}, Resource: "order", Fields: orderFields},
	{Key: "order_fulfilled", Events: []string{"order.fulfilled"}, Resource: "order", Fields: orderFields},
	{Key: "order_cancelled", Events: []string{"order.cancelled"}, Resource: "order", Fields: orderFields},
	{Key: "refund_created", Events: []string{"refund.created"}, Resource: "order", Fields: append(append([]Field{}, orderFields...), Field{"order.total_refunded", "money"})},
	{Key: "fulfillment_updated", Events: []string{"fulfillment.updated"}, Resource: "order",
		Fields: append(append([]Field{}, orderFields...), Field{"fulfillment.shipment_status", "string"}, Field{"fulfillment.tracking_number", "string"})},
	{Key: "return_requested", Events: []string{"return.requested"}, Resource: "order", Fields: orderFields},
	{Key: "product_created", Events: []string{"product.created"}, Resource: "product", Fields: productFields},
	{Key: "product_updated", Events: []string{"product.updated"}, Resource: "product", Fields: productFields},
	{Key: "inventory_changed", Events: []string{"inventory_level.updated"}, Resource: "inventory_item", Fields: inventoryFields},
	{Key: "customer_created", Events: []string{"customer.created"}, Resource: "customer", Fields: customerFields},
	{Key: "customer_updated", Events: []string{"customer.updated"}, Resource: "customer", Fields: customerFields},
	{Key: "checkout_abandoned", Resource: "checkout", Fields: checkoutFields},
	{Key: "schedule", Resource: "none", Fields: nil},
	{Key: "manual", Resource: "", Fields: nil},
}

func triggerDef(key string) (TriggerDef, bool) {
	for _, t := range Triggers {
		if t.Key == key {
			return t, true
		}
	}
	return TriggerDef{}, false
}

// fieldsFor: what a definition's steps may refer to.
func fieldsFor(t Trigger) []Field {
	d, _ := triggerDef(t.Type)
	f := append([]Field{}, d.Fields...)
	if t.Type == "manual" {
		switch t.Resource {
		case "order":
			f = append(f, orderFields...)
		case "product":
			f = append(f, productFields...)
		case "customer":
			f = append(f, customerFields...)
		}
	}
	if strings.HasPrefix(d.Resource, "order") || t.Resource == "order" {
		f = append(f, lineFields...)
	}
	return append(f, shopFields...)
}

// Param describes one action input (the editor's form).
type Param struct {
	Key      string   `json:"key"`
	Type     string   `json:"type"` // text | textarea | number | tags | url | select | boolean | id
	Required bool     `json:"required,omitempty"`
	Options  []string `json:"options,omitempty"`
}

// ActionDef: an action, the record it needs, and its inputs.
type ActionDef struct {
	Key    string  `json:"key"`
	Needs  string  `json:"needs,omitempty"` // order | customer | product | inventory_item: the run must have it
	Group  string  `json:"group"`
	Params []Param `json:"params"`
}

// Actions are what a workflow can do.
var Actions = []ActionDef{
	{Key: "order_add_tags", Needs: "order", Group: "orders", Params: []Param{{Key: "tags", Type: "tags", Required: true}}},
	{Key: "order_remove_tags", Needs: "order", Group: "orders", Params: []Param{{Key: "tags", Type: "tags", Required: true}}},
	{Key: "order_add_note", Needs: "order", Group: "orders", Params: []Param{{Key: "note", Type: "textarea", Required: true}}},
	{Key: "order_hold", Needs: "order", Group: "orders", Params: []Param{{Key: "reason", Type: "select", Options: []string{"awaiting_payment", "high_risk", "incorrect_address", "inventory_out_of_stock", "other"}}, {Key: "note", Type: "text"}}},
	{Key: "order_release", Needs: "order", Group: "orders", Params: []Param{}},
	{Key: "order_cancel", Needs: "order", Group: "orders", Params: []Param{{Key: "reason", Type: "select", Options: []string{"customer", "inventory", "fraud", "declined", "staff", "other"}},
		{Key: "restock", Type: "boolean"}, {Key: "notify_customer", Type: "boolean"}}},
	{Key: "order_archive", Needs: "order", Group: "orders", Params: []Param{}},
	{Key: "customer_add_tags", Needs: "customer", Group: "customers", Params: []Param{{Key: "tags", Type: "tags", Required: true}}},
	{Key: "customer_remove_tags", Needs: "customer", Group: "customers", Params: []Param{{Key: "tags", Type: "tags", Required: true}}},
	{Key: "customer_set_metafield", Needs: "customer", Group: "customers", Params: []Param{{Key: "namespace", Type: "text", Required: true},
		{Key: "key", Type: "text", Required: true}, {Key: "value", Type: "text"}}},
	{Key: "product_add_tags", Needs: "product", Group: "products", Params: []Param{{Key: "tags", Type: "tags", Required: true}}},
	{Key: "product_remove_tags", Needs: "product", Group: "products", Params: []Param{{Key: "tags", Type: "tags", Required: true}}},
	{Key: "product_publish", Needs: "product", Group: "products", Params: []Param{}},
	{Key: "product_unpublish", Needs: "product", Group: "products", Params: []Param{}},
	{Key: "product_add_to_collection", Needs: "product", Group: "products", Params: []Param{{Key: "collection_id", Type: "id", Required: true}}},
	{Key: "product_set_metafield", Needs: "product", Group: "products", Params: []Param{{Key: "namespace", Type: "text", Required: true},
		{Key: "key", Type: "text", Required: true}, {Key: "value", Type: "text"}}},
	{Key: "adjust_inventory", Needs: "inventory_item", Group: "inventory", Params: []Param{{Key: "location_id", Type: "id", Required: true},
		{Key: "delta", Type: "number", Required: true}, {Key: "reason", Type: "select", Options: []string{"correction", "received", "damaged", "shrinkage"}}}},
	{Key: "notify_staff", Group: "messages", Params: []Param{{Key: "title", Type: "text", Required: true}, {Key: "body", Type: "textarea"},
		{Key: "permission", Type: "text"}}},
	{Key: "email_customer", Group: "messages", Params: []Param{{Key: "to", Type: "text"}, {Key: "subject", Type: "text", Required: true},
		{Key: "body", Type: "textarea", Required: true}, {Key: "button_label", Type: "text"}, {Key: "button_url", Type: "url"}}},
	{Key: "create_discount_code", Group: "marketing", Params: []Param{{Key: "percent", Type: "number", Required: true},
		{Key: "days", Type: "number"}, {Key: "prefix", Type: "text"}}},
	{Key: "create_draft_order", Group: "orders", Params: []Param{{Key: "variant_id", Type: "id", Required: true}, {Key: "quantity", Type: "number"},
		{Key: "email", Type: "text"}, {Key: "note", Type: "text"}}},
	{Key: "http_request", Group: "integrations", Params: []Param{{Key: "url", Type: "url", Required: true},
		{Key: "method", Type: "select", Options: []string{"POST", "PUT", "GET"}}, {Key: "body", Type: "textarea"}, {Key: "secret", Type: "text"}}},
	{Key: "log", Group: "other", Params: []Param{{Key: "message", Type: "textarea", Required: true}}},
}

func actionDef(key string) (ActionDef, bool) {
	for _, a := range Actions {
		if a.Key == key {
			return a, true
		}
	}
	return ActionDef{}, false
}

// Limits keep a definition reasonable.
const (
	maxSteps      = 100
	maxDepth      = 5            // nesting of branches and loops
	maxLoopItems  = 100          // elements a loop goes through
	maxWait       = 60 * 24 * 90 // minutes (90 days)
	maxRunDepth   = 3            // workflows started by workflows' own changes
	maxRunsMinute = 100          // per workflow
)

func fieldErr(field, code, msg string) error {
	return errs.Invalid("invalid_"+code, msg, errs.FieldError{Field: field, Code: code, Message: msg})
}

// Validate checks a definition: the trigger, every step, and what the
// actions need from the run (an order action needs an order).
func (d Definition) Validate() error {
	t, ok := triggerDef(d.Trigger.Type)
	if !ok {
		return fieldErr("trigger.type", "invalid", "Choose what starts the workflow.")
	}
	resource := t.Resource
	switch d.Trigger.Type {
	case "schedule":
		if d.Trigger.Every != "hour" && d.Trigger.Every != "day" && d.Trigger.Every != "week" {
			return fieldErr("trigger.every", "invalid", "Choose how often it runs.")
		}
		if d.Trigger.Every != "hour" && !validClock(d.Trigger.At) {
			return fieldErr("trigger.at", "invalid", "Enter a time like 09:00.")
		}
		if d.Trigger.Weekday < 0 || d.Trigger.Weekday > 6 {
			return fieldErr("trigger.weekday", "invalid", "Choose a day of the week.")
		}
	case "manual":
		if d.Trigger.Resource != "order" && d.Trigger.Resource != "product" && d.Trigger.Resource != "customer" {
			return fieldErr("trigger.resource", "invalid", "Choose what it runs on: orders, products or customers.")
		}
		resource = d.Trigger.Resource
	}
	if len(d.Steps) == 0 {
		return fieldErr("steps", "required", "Add at least one step.")
	}
	n := 0
	ids := map[string]bool{}
	return validateSteps(d.Steps, "steps", resource, 0, false, &n, ids)
}

func validClock(s string) bool {
	var h, m int
	if _, err := fmt.Sscanf(s, "%d:%d", &h, &m); err != nil {
		return false
	}
	return len(s) == 5 && h >= 0 && h < 24 && m >= 0 && m < 60
}

// has: whether the run gets this kind of record (orders give customers too,
// inventory changes their product).
func has(resource, need string) bool {
	switch need {
	case "":
		return true
	case "customer":
		return resource == "customer" || resource == "order"
	case "product":
		return resource == "product" || resource == "inventory_item" // an inventory change carries its product
	default:
		return resource == need
	}
}

func validateSteps(steps []Step, path, resource string, depth int, inLoop bool, n *int, ids map[string]bool) error {
	if depth > maxDepth {
		return fieldErr(path, "too_deep", "Branches and loops can be nested 5 deep at most.")
	}
	for i, st := range steps {
		p := fmt.Sprintf("%s[%d]", path, i)
		*n++
		if *n > maxSteps {
			return fieldErr(p, "too_many", "A workflow can have 100 steps at most.")
		}
		if st.ID == "" || ids[st.ID] {
			return fieldErr(p+".id", "invalid", "Every step needs its own id.")
		}
		ids[st.ID] = true
		switch st.Type {
		case "condition":
			if st.If == nil {
				return fieldErr(p+".if", "required", "Set the condition.")
			}
			if err := validateCond(*st.If, p+".if", 0); err != nil {
				return err
			}
			if err := validateSteps(st.Then, p+".then", resource, depth+1, inLoop, n, ids); err != nil {
				return err
			}
			if err := validateSteps(st.Else, p+".else", resource, depth+1, inLoop, n, ids); err != nil {
				return err
			}
		case "action":
			a, ok := actionDef(st.Action)
			if !ok {
				return fieldErr(p+".action", "invalid", "Choose an action.")
			}
			if !has(resource, a.Needs) {
				return fieldErr(p+".action", "needs_"+a.Needs, fmt.Sprintf("This action needs a %s: choose a trigger that has one.", strings.ReplaceAll(a.Needs, "_", " ")))
			}
			for _, prm := range a.Params {
				v, ok := st.Params[prm.Key]
				if prm.Required && (!ok || fmt.Sprint(v) == "" || v == nil) {
					return fieldErr(p+".params."+prm.Key, "required", "Fill in "+strings.ReplaceAll(prm.Key, "_", " ")+".")
				}
			}
		case "wait":
			if inLoop {
				return fieldErr(p, "wait_in_loop", "A loop can't wait: put the wait before or after it.")
			}
			if (st.Minutes <= 0 && st.Until == "") || st.Minutes > maxWait || (st.Until != "" && !validClock(st.Until)) {
				return fieldErr(p, "invalid", "Wait between a minute and 90 days, or until a time like 09:00.")
			}
		case "foreach":
			if strings.TrimSpace(st.Over) == "" {
				return fieldErr(p+".over", "required", "Choose the list to go through.")
			}
			if len(st.Do) == 0 {
				return fieldErr(p+".do", "required", "Add a step to run for each element.")
			}
			if err := validateSteps(st.Do, p+".do", resource, depth+1, true, n, ids); err != nil {
				return err
			}
		default:
			return fieldErr(p+".type", "invalid", "A step is a condition, an action, a wait or a loop.")
		}
	}
	return nil
}

func validateCond(c Cond, path string, depth int) error {
	if depth > 6 {
		return fieldErr(path, "too_deep", "Conditions can be nested 6 deep at most.")
	}
	groups := 0
	for _, x := range [][]Cond{c.All, c.Any} {
		if len(x) > 0 {
			groups++
		}
	}
	if groups > 0 {
		if groups > 1 || c.Field != "" {
			return fieldErr(path, "invalid", "A group is either all of or any of its conditions.")
		}
		for i, sub := range append(c.All, c.Any...) {
			if err := validateCond(sub, fmt.Sprintf("%s.conditions[%d]", path, i), depth+1); err != nil {
				return err
			}
		}
		return nil
	}
	if c.Field == "" {
		return fieldErr(path+".field", "required", "Choose a field.")
	}
	ok := false
	for _, o := range Ops {
		ok = ok || o == c.Op
	}
	if !ok {
		return fieldErr(path+".op", "invalid", "Choose a comparison.")
	}
	if (c.Op == "any" || c.Op == "all" || c.Op == "none") && c.Where == nil {
		return fieldErr(path+".where", "required", "Set the condition each element is checked with.")
	}
	if c.Where != nil {
		return validateCond(*c.Where, path+".where", depth+1)
	}
	return nil
}
