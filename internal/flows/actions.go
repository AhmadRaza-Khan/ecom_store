package flows

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/catalog"
	"github.com/sooquna/sooquna/internal/customers"
	"github.com/sooquna/sooquna/internal/inventory"
	"github.com/sooquna/sooquna/internal/notify"
	"github.com/sooquna/sooquna/internal/orders"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/tenancy"
)

// idOf: the run's record of a kind (an order's customer for customer actions).
func idOf(d Data, kind string) (uuid.UUID, error) {
	path := map[string]string{"order": "order.id", "customer": "customer.id", "product": "product.id", "inventory_item": "inventory.inventory_item_id"}[kind]
	v, ok := d.lookup(path)
	if !ok {
		return uuid.Nil, fmt.Errorf("this run has no %s", strings.ReplaceAll(kind, "_", " "))
	}
	return uuid.Parse(text(v))
}

// act runs one action with its rendered inputs; the output is logged and
// later steps can use it as {{steps.<step id>.<key>}}.
func (s *Service) act(ctx context.Context, r *runRow, action string, p map[string]any, d Data) (map[string]any, error) {
	def, _ := actionDef(action)
	var id uuid.UUID
	if def.Needs != "" {
		var err error
		if id, err = idOf(d, def.Needs); err != nil {
			return nil, err
		}
	}
	switch action {
	case "order_add_tags", "order_remove_tags":
		tags := tagsParam(p)
		return s.updateOrder(ctx, id, func(o orders.Order, in *orders.UpdateInput) bool {
			cur := append([]string{}, o.Tags...)
			changed := false
			for _, t := range tags {
				at := slices.IndexFunc(cur, func(x string) bool { return strings.EqualFold(x, t) })
				switch {
				case action == "order_add_tags" && at < 0:
					cur, changed = append(cur, t), true
				case action == "order_remove_tags" && at >= 0:
					cur, changed = slices.Delete(cur, at, at+1), true
				}
			}
			in.Tags = &cur
			return changed
		})
	case "order_add_note":
		note := strParam(p, "note")
		return s.updateOrder(ctx, id, func(o orders.Order, in *orders.UpdateInput) bool {
			n := strings.TrimSpace(o.Note + "\n" + note)
			in.Note = &n
			return true
		})
	case "order_hold", "order_release":
		o, err := s.orders.Get(ctx, id)
		if err != nil {
			return nil, err
		}
		reason := firstNonEmpty(strParam(p, "reason"), "other")
		n := 0
		for _, fo := range o.FulfillmentOrders {
			switch {
			case action == "order_hold" && (fo.Status == "open" || fo.Status == "scheduled"):
				if _, err := s.orders.Hold(ctx, id, fo.ID, reason, strParam(p, "note")); err != nil {
					return nil, err
				}
				n++
			case action == "order_release" && fo.Status == "on_hold":
				if _, err := s.orders.ReleaseHold(ctx, id, fo.ID); err != nil {
					return nil, err
				}
				n++
			}
		}
		return map[string]any{"fulfillment_orders": n}, nil
	case "order_cancel":
		_, err := s.orders.Cancel(ctx, id, orders.CancelInput{Reason: firstNonEmpty(strParam(p, "reason"), "other"), Restock: boolParam(p, "restock"),
			NotifyCustomer: boolParam(p, "notify_customer"), StaffNote: "Cancelled by a workflow."})
		return map[string]any{"cancelled": err == nil}, err
	case "order_archive":
		_, err := s.orders.Archive(ctx, id, true)
		return map[string]any{"archived": err == nil}, err
	case "customer_add_tags", "customer_remove_tags":
		act := "add_tags"
		if action == "customer_remove_tags" {
			act = "remove_tags"
		}
		_, err := s.customers.Bulk(ctx, customers.BulkInput{Action: act, IDs: []uuid.UUID{id}, Tags: tagsParam(p)})
		return map[string]any{"tags": tagsParam(p)}, err
	case "product_add_tags", "product_remove_tags", "product_publish", "product_unpublish", "product_add_to_collection":
		in := catalog.BulkInput{IDs: []uuid.UUID{id}}
		switch action {
		case "product_add_tags":
			in.Action, in.Tags = "add_tags", tagsParam(p)
		case "product_remove_tags":
			in.Action, in.Tags = "remove_tags", tagsParam(p)
		case "product_publish":
			in.Action = "publish"
		case "product_unpublish":
			in.Action = "unpublish"
		default:
			cid, err := uuid.Parse(strParam(p, "collection_id"))
			if err != nil {
				return nil, errors.New("choose a collection")
			}
			in.Action, in.CollectionIDs = "add_to_collections", []uuid.UUID{cid}
		}
		_, err := s.catalog.Bulk(ctx, in)
		return map[string]any{"done": err == nil}, err
	case "customer_set_metafield", "product_set_metafield":
		owner := "customer"
		if action == "product_set_metafield" {
			owner = "product"
		}
		val, _ := json.Marshal(strParam(p, "value"))
		_, err := s.catalog.SetMetafields(ctx, owner, id, []catalog.MetafieldInput{{Namespace: strParam(p, "namespace"), Key: strParam(p, "key"),
			Type: "single_line_text_field", Value: val}})
		return map[string]any{"value": strParam(p, "value")}, err
	case "adjust_inventory":
		loc, err := uuid.Parse(strParam(p, "location_id"))
		if err != nil {
			return nil, errors.New("choose a location")
		}
		delta := intParam(p, "delta", 0)
		if delta == 0 {
			return map[string]any{"delta": 0}, nil
		}
		reason := inventory.Reason(firstNonEmpty(strParam(p, "reason"), "correction"))
		_, err = s.inventory.Adjust(ctx, []inventory.AdjustInput{{ItemID: id, LocationID: loc, State: inventory.Available, Delta: delta, Reason: reason,
			Note: "By a workflow"}})
		return map[string]any{"delta": delta}, err
	case "notify_staff":
		perm := authz.Permission(firstNonEmpty(strParam(p, "permission"), string(authz.AutomationManage)))
		if !perm.Valid() {
			perm = authz.AutomationManage
		}
		err := s.inStore(ctx, func(tx db.TenantTx) error {
			return s.notify.Notify(ctx, tx, notify.AdminNotification{Type: "workflow", Title: clip(strParam(p, "title"), 200),
				Body: clip(strParam(p, "body"), 2000), Link: s.adminLink(d), Severity: "info", Permission: perm})
		})
		return map[string]any{"notified": err == nil}, err
	case "email_customer":
		to := firstNonEmpty(strParam(p, "to"), text(firstFound(d, "customer.email", "order.email", "checkout.email")))
		if to == "" || !strings.Contains(to, "@") {
			return nil, errors.New("there's no email address to send to")
		}
		sc, _ := tenancy.FromContext(ctx)
		err := s.inStore(ctx, func(tx db.TenantTx) error {
			return s.notify.Send(ctx, tx, notify.Email{Type: "store_message", To: to, Locale: text(firstFound(d, "customer.locale", "order.locale")),
				EventID: fmt.Sprintf("workflow:%s:%s", r.id, clip(strParam(p, "subject"), 60)), RelatedType: "workflow", RelatedID: r.workflowID.String(),
				Vars: map[string]string{"subject": clip(strParam(p, "subject"), 200), "body": clip(strParam(p, "body"), 5000),
					"action": clip(strParam(p, "button_label"), 60), "store": sc.Name},
				Link: strParam(p, "button_url")})
		})
		return map[string]any{"to": to}, err
	case "create_discount_code":
		pct := intParam(p, "percent", 10)
		days := intParam(p, "days", 30)
		if days <= 0 || days > 365 {
			days = 30
		}
		var code string
		err := s.inStore(ctx, func(tx db.TenantTx) error {
			var err error
			code, err = s.discounts.IssueCode(ctx, tx, "workflow:"+r.workflowID.String(), "Workflow: "+r.name, pct, time.Duration(days)*24*time.Hour,
				firstNonEmpty(strParam(p, "prefix"), "FLOW"))
			return err
		})
		return map[string]any{"code": code, "percent": pct}, err
	case "create_draft_order":
		vid, err := uuid.Parse(strParam(p, "variant_id"))
		if err != nil {
			return nil, errors.New("choose a product variant")
		}
		in := orders.DraftInput{Email: firstNonEmpty(strParam(p, "email"), text(firstFound(d, "customer.email"))), Note: strParam(p, "note"),
			Lines: []orders.DraftLineInput{{VariantID: &vid, Quantity: int64(max(intParam(p, "quantity", 1), 1))}}}
		if cid, err := idOf(d, "customer"); err == nil {
			in.CustomerID = &cid
		}
		dr, err := s.orders.SaveDraft(ctx, nil, in)
		return map[string]any{"draft_order_id": dr.ID.String(), "name": dr.Name}, err
	case "http_request":
		return s.httpRequest(ctx, r, p)
	case "log":
		return map[string]any{"message": clip(strParam(p, "message"), 2000)}, nil
	}
	return nil, fmt.Errorf("unknown action %q", action)
}

func firstFound(d Data, paths ...string) any {
	for _, p := range paths {
		if v, ok := d.lookup(p); ok && !empty(v) {
			return v
		}
	}
	return nil
}

func clip(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func (s *Service) inStore(ctx context.Context, fn func(tx db.TenantTx) error) error {
	sc, _ := tenancy.FromContext(ctx)
	return s.tdb.WithStore(ctx, sc.ID, fn)
}

// adminLink: the run's record in the admin, for staff notifications.
func (s *Service) adminLink(d Data) string {
	sc := d["shop"].(map[string]any)
	base := strings.TrimRight(s.cfg.AdminURL, "/") + "/store/" + text(sc["handle"])
	for _, k := range []string{"order", "customer", "product"} {
		if v, ok := d.lookup(k + ".id"); ok {
			return base + "/" + k + "s/" + text(v)
		}
	}
	return base
}

// updateOrder applies a change to an order, retrying once if it changed
// meanwhile.
func (s *Service) updateOrder(ctx context.Context, id uuid.UUID, change func(o orders.Order, in *orders.UpdateInput) bool) (map[string]any, error) {
	for attempt := 0; ; attempt++ {
		o, err := s.orders.Get(ctx, id)
		if err != nil {
			return nil, err
		}
		in := orders.UpdateInput{Version: o.Version}
		if !change(o, &in) {
			return map[string]any{"changed": false}, nil
		}
		_, err = s.orders.Update(ctx, id, in)
		if err != nil && attempt == 0 && strings.Contains(err.Error(), "changed") {
			continue
		}
		return map[string]any{"changed": err == nil}, err
	}
}

// httpRequest calls an outside URL (Slack, Telegram, a merchant's system):
// public addresses only, a 10-second limit, and a signature of the body
// with the workflow's secret (X-Sooquna-Signature: sha256=<hex HMAC>).
func (s *Service) httpRequest(ctx context.Context, r *runRow, p map[string]any) (map[string]any, error) {
	url := strParam(p, "url")
	if !strings.HasPrefix(url, "https://") {
		return nil, errors.New("use an https:// address")
	}
	if err := s.http.CheckURL(url); err != nil {
		return nil, errors.New("that address can't be called (it isn't a public https address)")
	}
	method := strings.ToUpper(firstNonEmpty(strParam(p, "method"), "POST"))
	if method != "POST" && method != "PUT" && method != "GET" {
		return nil, errors.New("use POST, PUT or GET")
	}
	body := []byte(text(p["body"]))
	var rd io.Reader
	if method != "GET" {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, rd)
	if err != nil {
		return nil, err
	}
	if method != "GET" {
		ct := "text/plain; charset=utf-8"
		if json.Valid(body) {
			ct = "application/json"
		}
		req.Header.Set("Content-Type", ct)
	}
	req.Header.Set("User-Agent", "Sooquna-Workflows/1.0")
	req.Header.Set("X-Sooquna-Workflow", r.workflowID.String())
	req.Header.Set("X-Sooquna-Run", r.id.String())
	if secret := strParam(p, "secret"); secret != "" {
		mac := hmac.New(sha256.New, []byte(secret))
		mac.Write(body)
		req.Header.Set("X-Sooquna-Signature", "sha256="+hex.EncodeToString(mac.Sum(nil)))
	}
	res, err := s.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("the request failed: %w", err)
	}
	defer res.Body.Close()
	resp, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
	out := map[string]any{"status": res.StatusCode, "body": string(resp)}
	if res.StatusCode >= 300 {
		return out, fmt.Errorf("the server answered %d", res.StatusCode)
	}
	return out, nil
}
