package admin

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/catalog"
	"github.com/sooquna/sooquna/internal/gql"
)

// REST route prefixes (API paths, not shop links).
const (
	collectionsPath = "/collections/"
	productsPath    = "/products/"
)

// Mutations: GraphQL inputs mapped to the REST routes' bodies. Updates are
// partial (only what's sent changes): the current resource is read, the
// changes applied, and the whole sent back with its version.

func lower(s *ProductStatus) string {
	if s == nil {
		return ""
	}
	return strings.ToLower(string(*s))
}

// clear drops what the request's loaders cached (a mutation changed it).
func (l *loaders) clear() {
	l.product.ClearAll()
	l.variant.ClearAll()
	l.variantsOf.ClearAll()
	l.optionsOf.ClearAll()
	l.mediaOf.ClearAll()
	l.item.ClearAll()
	l.levelsOf.ClearAll()
	l.collection.ClearAll()
	l.collsOf.ClearAll()
	l.customer.ClearAll()
	l.addressesOf.ClearAll()
	l.order.ClearAll()
	l.linesOf.ClearAll()
	l.metafieldsOf.ClearAll()
	l.lazyMu.Lock()
	l.collPages, l.custOrders = nil, nil
	l.lazyMu.Unlock()
}

func (r *Resolver) mutate(ctx context.Context, method, path, input string, body any) (json.RawMessage, []*UserError, error) {
	resp, ue, err := r.call(ctx, method, path, input, body)
	if err == nil && ue == nil {
		ld(ctx).clear()
	}
	return resp, ue, err
}

func variantInput(v *VariantInput, into *catalog.VariantInput) {
	if v.Options != nil {
		into.Options = v.Options
	}
	if v.Price != nil {
		into.Price = *v.Price
	}
	if v.CompareAtPrice != nil {
		into.CompareAtPrice = v.CompareAtPrice
	}
	if v.Sku != nil {
		into.SKU = *v.Sku
	}
	if v.Barcode != nil {
		into.Barcode = *v.Barcode
	}
	if v.Taxable != nil {
		into.Taxable = v.Taxable
	}
	if v.InventoryPolicy != nil {
		into.InventoryPolicy = strings.ToLower(string(*v.InventoryPolicy))
	}
}

func applyProduct(in ProductInput, p *catalog.ProductInput) {
	set := func(dst *string, v *string) {
		if v != nil {
			*dst = *v
		}
	}
	set(&p.Title, in.Title)
	set(&p.Handle, in.Handle)
	set(&p.BodyHTML, in.DescriptionHTML)
	set(&p.Vendor, in.Vendor)
	set(&p.ProductType, in.ProductType)
	if in.Status != nil {
		p.Status = lower(in.Status)
	}
	if in.Tags != nil {
		p.Tags = in.Tags
	}
	if in.Seo != nil {
		set(&p.SEOTitle, in.Seo.Title)
		set(&p.SEODescription, in.Seo.Description)
	}
}

func (r *Resolver) productCreate(ctx context.Context, in ProductInput) (*ProductCreatePayload, error) {
	if in.ID != nil {
		return &ProductCreatePayload{UserErrors: userErr([]string{"input", "id"}, "INVALID", "Leave id out to create a product (productUpdate changes one).")}, nil
	}
	body := catalog.ProductInput{Status: "active"}
	applyProduct(in, &body)
	for _, o := range in.Options {
		oi := catalog.OptionInput{Name: o.Name}
		for _, v := range o.Values {
			oi.Values = append(oi.Values, catalog.OptionValueInput{Value: v})
		}
		body.Options = append(body.Options, oi)
	}
	for _, v := range in.Variants {
		var vi catalog.VariantInput
		variantInput(v, &vi)
		body.Variants = append(body.Variants, vi)
	}
	resp, ue, err := r.mutate(ctx, http.MethodPost, "/products", "input", body)
	if err != nil || ue != nil {
		return &ProductCreatePayload{UserErrors: ue}, err
	}
	p, err := r.productByID(ctx, idOf(resp))
	return &ProductCreatePayload{Product: p, UserErrors: []*UserError{}}, err
}

// current reads a resource through REST into v (its version included).
func (r *Resolver) current(ctx context.Context, path string, v any) ([]*UserError, error) {
	resp, ue, err := r.call(ctx, http.MethodGet, path, "", nil)
	if err != nil || ue != nil {
		return ue, err
	}
	return nil, json.Unmarshal(resp, v)
}

func (r *Resolver) productUpdate(ctx context.Context, in ProductInput) (*ProductUpdatePayload, error) {
	if in.ID == nil {
		return &ProductUpdatePayload{UserErrors: userErr([]string{"input", "id"}, "BLANK", "Give the product's id.")}, nil
	}
	id, ok := gql.IDOf(*in.ID, "Product")
	if !ok {
		return &ProductUpdatePayload{UserErrors: userErr([]string{"input", "id"}, "INVALID", "Not a product id.")}, nil
	}
	if in.Options != nil || in.Variants != nil {
		return &ProductUpdatePayload{UserErrors: userErr([]string{"input", "variants"}, "INVALID",
			"Change variants with productVariantsBulkUpdate.")}, nil
	}
	var cur catalog.ProductInput
	if ue, err := r.current(ctx, productsPath+id.String(), &cur); err != nil || ue != nil {
		return &ProductUpdatePayload{UserErrors: ue}, err
	}
	applyProduct(in, &cur)
	_, ue, err := r.mutate(ctx, http.MethodPut, productsPath+id.String(), "input", cur)
	if err != nil || ue != nil {
		return &ProductUpdatePayload{UserErrors: ue}, err
	}
	p, err := r.productByID(ctx, id.String())
	return &ProductUpdatePayload{Product: p, UserErrors: []*UserError{}}, err
}

func (r *Resolver) productDelete(ctx context.Context, in ProductDeleteInput) (*ProductDeletePayload, error) {
	id, ok := gql.IDOf(in.ID, "Product")
	if !ok {
		return &ProductDeletePayload{UserErrors: userErr([]string{"input", "id"}, "INVALID", "Not a product id.")}, nil
	}
	_, ue, err := r.mutate(ctx, http.MethodDelete, productsPath+id.String(), "input", nil)
	if err != nil || ue != nil {
		return &ProductDeletePayload{UserErrors: ue}, err
	}
	g := gid("Product", id)
	return &ProductDeletePayload{DeletedProductID: &g, UserErrors: []*UserError{}}, nil
}

func (r *Resolver) variantsBulkUpdate(ctx context.Context, productID string, variants []*VariantInput) (*ProductVariantsBulkUpdatePayload, error) {
	id, ok := gql.IDOf(productID, "Product")
	if !ok {
		return &ProductVariantsBulkUpdatePayload{UserErrors: userErr([]string{"productId"}, "INVALID", "Not a product id.")}, nil
	}
	var cur catalog.ProductInput
	if ue, err := r.current(ctx, productsPath+id.String(), &cur); err != nil || ue != nil {
		return &ProductVariantsBulkUpdatePayload{UserErrors: ue}, err
	}
	var changed []uuid.UUID
	for i, v := range variants {
		if v.ID == nil {
			return &ProductVariantsBulkUpdatePayload{UserErrors: userErr([]string{"variants", itoa(i), "id"}, "BLANK", "Give each variant's id.")}, nil
		}
		vid, ok := gql.IDOf(*v.ID, "ProductVariant")
		at := slices.IndexFunc(cur.Variants, func(x catalog.VariantInput) bool { return x.ID != nil && *x.ID == vid })
		if !ok || at < 0 {
			return &ProductVariantsBulkUpdatePayload{UserErrors: userErr([]string{"variants", itoa(i), "id"}, "NOT_FOUND",
				"This variant isn't the product's.")}, nil
		}
		variantInput(v, &cur.Variants[at])
		changed = append(changed, vid)
	}
	_, ue, err := r.mutate(ctx, http.MethodPut, productsPath+id.String(), "variants", cur)
	if err != nil || ue != nil {
		return &ProductVariantsBulkUpdatePayload{UserErrors: ue}, err
	}
	p, err := r.productByID(ctx, id.String())
	if err != nil {
		return nil, err
	}
	var vs []*ProductVariant
	for _, vid := range changed {
		v, err := one(ctx, ld(ctx).variant, vid)
		if err != nil {
			return nil, err
		}
		if v != nil {
			vs = append(vs, v)
		}
	}
	return &ProductVariantsBulkUpdatePayload{Product: p, ProductVariants: vs, UserErrors: []*UserError{}}, nil
}

// ---------- collections ----------

func applyCollection(in CollectionInput, c *catalog.CollectionInput) {
	if in.Title != nil {
		c.Title = *in.Title
	}
	if in.Handle != nil {
		c.Handle = *in.Handle
	}
	if in.DescriptionHTML != nil {
		c.BodyHTML = *in.DescriptionHTML
	}
	if in.SortOrder != nil {
		c.SortOrder = strings.ToLower(*in.SortOrder)
	}
	if in.RuleSet != nil {
		c.Disjunctive = in.RuleSet.AppliedDisjunctively
		c.Rules = nil
		for _, rule := range in.RuleSet.Rules {
			c.Rules = append(c.Rules, catalog.Rule{Column: rule.Column, Relation: rule.Relation, Condition: rule.Condition})
		}
	}
}

func productIDs(ids []string) ([]uuid.UUID, int) {
	out := make([]uuid.UUID, 0, len(ids))
	for i, s := range ids {
		id, ok := gql.IDOf(s, "Product")
		if !ok {
			return nil, i
		}
		out = append(out, id)
	}
	return out, -1
}

func (r *Resolver) collectionCreate(ctx context.Context, in CollectionInput) (*CollectionCreatePayload, error) {
	body := catalog.CollectionInput{Kind: "manual"}
	if in.Kind != nil {
		body.Kind = strings.ToLower(*in.Kind)
	}
	applyCollection(in, &body)
	ids, bad := productIDs(in.ProductsToAdd)
	if bad >= 0 {
		return &CollectionCreatePayload{UserErrors: userErr([]string{"input", "productsToAdd", itoa(bad)}, "INVALID", "Not a product id.")}, nil
	}
	body.ProductIDs = ids
	resp, ue, err := r.mutate(ctx, http.MethodPost, "/collections", "input", body)
	if err != nil || ue != nil {
		return &CollectionCreatePayload{UserErrors: ue}, err
	}
	c, err := r.collectionByID(ctx, idOf(resp))
	return &CollectionCreatePayload{Collection: c, UserErrors: []*UserError{}}, err
}

func (r *Resolver) collectionUpdate(ctx context.Context, in CollectionInput) (*CollectionUpdatePayload, error) {
	if in.ID == nil {
		return &CollectionUpdatePayload{UserErrors: userErr([]string{"input", "id"}, "BLANK", "Give the collection's id.")}, nil
	}
	id, ok := gql.IDOf(*in.ID, "Collection")
	if !ok {
		return &CollectionUpdatePayload{UserErrors: userErr([]string{"input", "id"}, "INVALID", "Not a collection id.")}, nil
	}
	var cur catalog.CollectionInput
	if ue, err := r.current(ctx, collectionsPath+id.String(), &cur); err != nil || ue != nil {
		return &CollectionUpdatePayload{UserErrors: ue}, err
	}
	applyCollection(in, &cur)
	cur.ProductIDs = nil
	if _, ue, err := r.mutate(ctx, http.MethodPut, collectionsPath+id.String(), "input", cur); err != nil || ue != nil {
		return &CollectionUpdatePayload{UserErrors: ue}, err
	}
	if len(in.ProductsToAdd) > 0 {
		ids, bad := productIDs(in.ProductsToAdd)
		if bad >= 0 {
			return &CollectionUpdatePayload{UserErrors: userErr([]string{"input", "productsToAdd", itoa(bad)}, "INVALID", "Not a product id.")}, nil
		}
		if _, ue, err := r.mutate(ctx, http.MethodPost, collectionsPath+id.String()+"/products", "input", map[string]any{"product_ids": ids}); err != nil || ue != nil {
			return &CollectionUpdatePayload{UserErrors: ue}, err
		}
	}
	c, err := r.collectionByID(ctx, id.String())
	return &CollectionUpdatePayload{Collection: c, UserErrors: []*UserError{}}, err
}

func (r *Resolver) collectionDelete(ctx context.Context, id string) (*CollectionDeletePayload, error) {
	uid, ok := gql.IDOf(id, "Collection")
	if !ok {
		return &CollectionDeletePayload{UserErrors: userErr([]string{"id"}, "INVALID", "Not a collection id.")}, nil
	}
	if _, ue, err := r.mutate(ctx, http.MethodDelete, collectionsPath+uid.String(), "", nil); err != nil || ue != nil {
		return &CollectionDeletePayload{UserErrors: ue}, err
	}
	g := gid("Collection", uid)
	return &CollectionDeletePayload{DeletedCollectionID: &g, UserErrors: []*UserError{}}, nil
}

// ---------- customers ----------

func customerBody(in CustomerInput) map[string]any {
	b := map[string]any{}
	put := func(k string, v *string) {
		if v != nil {
			b[k] = *v
		}
	}
	put("first_name", in.FirstName)
	put("last_name", in.LastName)
	put("email", in.Email)
	put("phone", in.Phone)
	put("locale", in.Locale)
	put("note", in.Note)
	if in.Tags != nil {
		b["tags"] = in.Tags
	}
	return b
}

func (r *Resolver) customerCreate(ctx context.Context, in CustomerInput) (*CustomerCreatePayload, error) {
	resp, ue, err := r.mutate(ctx, http.MethodPost, "/customers", "input", customerBody(in))
	if err != nil || ue != nil {
		return &CustomerCreatePayload{UserErrors: ue}, err
	}
	c, err := r.customerByID(ctx, idOf(resp))
	return &CustomerCreatePayload{Customer: c, UserErrors: []*UserError{}}, err
}

func (r *Resolver) customerUpdate(ctx context.Context, in CustomerInput) (*CustomerUpdatePayload, error) {
	if in.ID == nil {
		return &CustomerUpdatePayload{UserErrors: userErr([]string{"input", "id"}, "BLANK", "Give the customer's id.")}, nil
	}
	id, ok := gql.IDOf(*in.ID, "Customer")
	if !ok {
		return &CustomerUpdatePayload{UserErrors: userErr([]string{"input", "id"}, "INVALID", "Not a customer id.")}, nil
	}
	if _, ue, err := r.mutate(ctx, http.MethodPatch, "/customers/"+id.String(), "input", customerBody(in)); err != nil || ue != nil {
		return &CustomerUpdatePayload{UserErrors: ue}, err
	}
	c, err := r.customerByID(ctx, id.String())
	return &CustomerUpdatePayload{Customer: c, UserErrors: []*UserError{}}, err
}

func (r *Resolver) customerDelete(ctx context.Context, id string) (*CustomerDeletePayload, error) {
	uid, ok := gql.IDOf(id, "Customer")
	if !ok {
		return &CustomerDeletePayload{UserErrors: userErr([]string{"id"}, "INVALID", "Not a customer id.")}, nil
	}
	if _, ue, err := r.mutate(ctx, http.MethodDelete, "/customers/"+uid.String(), "", nil); err != nil || ue != nil {
		return &CustomerDeletePayload{UserErrors: ue}, err
	}
	g := gid("Customer", uid)
	return &CustomerDeletePayload{DeletedCustomerID: &g, UserErrors: []*UserError{}}, nil
}

// ---------- orders ----------

func (r *Resolver) orderUpdate(ctx context.Context, in OrderInput) (*OrderUpdatePayload, error) {
	id, ok := gql.IDOf(in.ID, "Order")
	if !ok {
		return &OrderUpdatePayload{UserErrors: userErr([]string{"input", "id"}, "INVALID", "Not an order id.")}, nil
	}
	b := map[string]any{}
	if in.Note != nil {
		b["note"] = *in.Note
	}
	if in.Tags != nil {
		b["tags"] = in.Tags
	}
	if in.Email != nil {
		b["email"] = *in.Email
	}
	if in.Phone != nil {
		b["phone"] = *in.Phone
	}
	if _, ue, err := r.mutate(ctx, http.MethodPatch, "/orders/"+id.String(), "input", b); err != nil || ue != nil {
		return &OrderUpdatePayload{UserErrors: ue}, err
	}
	o, err := r.orderByID(ctx, id.String())
	return &OrderUpdatePayload{Order: o, UserErrors: []*UserError{}}, err
}

func (r *Resolver) orderCancel(ctx context.Context, orderID, reason string, refund, restock, notify *bool) (*OrderCancelPayload, error) {
	id, ok := gql.IDOf(orderID, "Order")
	if !ok {
		return &OrderCancelPayload{UserErrors: userErr([]string{"orderId"}, "INVALID", "Not an order id.")}, nil
	}
	b := map[string]any{"reason": reason, "refund": refund != nil && *refund, "restock": restock == nil || *restock, "notify_customer": notify != nil && *notify}
	if _, ue, err := r.mutate(ctx, http.MethodPost, "/orders/"+id.String()+"/cancel", "", b); err != nil || ue != nil {
		return &OrderCancelPayload{UserErrors: ue}, err
	}
	o, err := r.orderByID(ctx, id.String())
	return &OrderCancelPayload{Order: o, UserErrors: []*UserError{}}, err
}

// ---------- metafields and tags ----------

var ownerTypes = map[string]string{"Product": "product", "Collection": "collection", "Customer": "customer", "Order": "order"}

// metafieldValue is the REST value (JSON): text types are quoted.
func metafieldValue(typ *string, v string) json.RawMessage {
	t := ""
	if typ != nil {
		t = *typ
	}
	textual := strings.Contains(t, "text") || strings.Contains(t, "url") || strings.Contains(t, "color") || strings.Contains(t, "date") ||
		strings.Contains(t, "reference") && !strings.HasPrefix(t, "list.")
	if !textual && json.Valid([]byte(v)) {
		return json.RawMessage(v)
	}
	b, _ := json.Marshal(v)
	return b
}

func (r *Resolver) metafieldsSet(ctx context.Context, in []*MetafieldsSetInput) (*MetafieldsSetPayload, error) {
	if len(in) > 25 {
		return &MetafieldsSetPayload{UserErrors: userErr([]string{"metafields"}, "TOO_MANY", "Set up to 25 at a time.")}, nil
	}
	type group struct {
		kind  string
		id    uuid.UUID
		items []map[string]any
	}
	var order []string
	groups := map[string]*group{}
	for i, m := range in {
		kind, id, ok := parseGID(m.OwnerID)
		ot := ownerTypes[kind]
		if !ok || ot == "" {
			return &MetafieldsSetPayload{UserErrors: userErr([]string{"metafields", itoa(i), "ownerId"}, "INVALID",
				"Give a product, collection, customer or order id.")}, nil
		}
		k := ot + id.String()
		if groups[k] == nil {
			groups[k] = &group{kind: ot, id: id}
			order = append(order, k)
		}
		item := map[string]any{"namespace": m.Namespace, "key": m.Key}
		if m.Type != nil {
			item["type"] = *m.Type
		}
		if m.Value == nil {
			item["value"] = nil
		} else {
			item["value"] = metafieldValue(m.Type, *m.Value)
		}
		groups[k].items = append(groups[k].items, item)
	}
	for _, k := range order {
		g := groups[k]
		if _, ue, err := r.mutate(ctx, http.MethodPut, "/metafields", "metafields", map[string]any{"owner_type": g.kind, "owner_id": g.id,
			"metafields": g.items}); err != nil || ue != nil {
			return &MetafieldsSetPayload{UserErrors: ue}, err
		}
	}
	var out []*Metafield
	for _, m := range in {
		kind, id, _ := parseGID(m.OwnerID)
		mf, err := r.metafield(ctx, owner{ownerTypes[kind], id}, m.Namespace, m.Key)
		if err != nil {
			return nil, err
		}
		if mf != nil {
			out = append(out, mf)
		}
	}
	return &MetafieldsSetPayload{Metafields: out, UserErrors: []*UserError{}}, nil
}

func (r *Resolver) changeTags(ctx context.Context, id string, tags []string, add bool) (Node, []*UserError, error) {
	kind, uid, ok := parseGID(id)
	edit := func(cur []string) []string {
		out := []string{}
		for _, t := range cur {
			if add || !slices.ContainsFunc(tags, func(x string) bool { return strings.EqualFold(x, t) }) {
				out = append(out, t)
			}
		}
		if add {
			for _, t := range tags {
				if t = strings.TrimSpace(t); t != "" && !slices.ContainsFunc(out, func(x string) bool { return strings.EqualFold(x, t) }) {
					out = append(out, t)
				}
			}
		}
		return out
	}
	switch {
	case ok && kind == "Product":
		var cur catalog.ProductInput
		if ue, err := r.current(ctx, productsPath+uid.String(), &cur); err != nil || ue != nil {
			return nil, ue, err
		}
		cur.Tags = edit(cur.Tags)
		if _, ue, err := r.mutate(ctx, http.MethodPut, productsPath+uid.String(), "", cur); err != nil || ue != nil {
			return nil, ue, err
		}
		n, err := asNode(one(ctx, ld(ctx).product, uid))
		return n, nil, err
	case ok && (kind == "Customer" || kind == "Order"):
		path := "/customers/"
		if kind == "Order" {
			path = "/orders/"
		}
		var cur struct {
			Tags []string `json:"tags"`
		}
		if ue, err := r.current(ctx, path+uid.String(), &cur); err != nil || ue != nil {
			return nil, ue, err
		}
		if _, ue, err := r.mutate(ctx, http.MethodPatch, path+uid.String(), "", map[string]any{"tags": edit(cur.Tags)}); err != nil || ue != nil {
			return nil, ue, err
		}
		if kind == "Order" {
			n, err := asNode(one(ctx, ld(ctx).order, uid))
			return n, nil, err
		}
		n, err := asNode(one(ctx, ld(ctx).customer, uid))
		return n, nil, err
	}
	return nil, userErr([]string{"id"}, "INVALID", "Give a product, customer or order id."), nil
}

func (r *Resolver) tagsAdd(ctx context.Context, id string, tags []string) (*TagsAddPayload, error) {
	n, ue, err := r.changeTags(ctx, id, tags, true)
	if ue == nil {
		ue = []*UserError{}
	}
	return &TagsAddPayload{Node: n, UserErrors: ue}, err
}

func (r *Resolver) tagsRemove(ctx context.Context, id string, tags []string) (*TagsRemovePayload, error) {
	n, ue, err := r.changeTags(ctx, id, tags, false)
	if ue == nil {
		ue = []*UserError{}
	}
	return &TagsRemovePayload{Node: n, UserErrors: ue}, err
}

// ---------- inventory ----------

func (r *Resolver) inventoryAdjust(ctx context.Context, in InventoryAdjustQuantitiesInput) (*InventoryAdjustQuantitiesPayload, error) {
	changes := make([]map[string]any, 0, len(in.Changes))
	var items []uuid.UUID
	for i, c := range in.Changes {
		item, ok1 := gql.IDOf(c.InventoryItemID, "InventoryItem")
		loc, ok2 := gql.IDOf(c.LocationID, "Location")
		if !ok1 || !ok2 {
			return &InventoryAdjustQuantitiesPayload{UserErrors: userErr([]string{"input", "changes", itoa(i)}, "INVALID",
				"Give an inventory item id and a location id.")}, nil
		}
		changes = append(changes, map[string]any{"inventory_item_id": item, "location_id": loc, "state": "available", "delta": c.Delta, "reason": in.Reason})
		items = append(items, item)
	}
	if _, ue, err := r.mutate(ctx, http.MethodPost, "/inventory/adjust", "input", map[string]any{"changes": changes}); err != nil || ue != nil {
		return &InventoryAdjustQuantitiesPayload{UserErrors: ue}, err
	}
	var out []*InventoryLevel
	for i, item := range items {
		levels, err := one(ctx, ld(ctx).levelsOf, item)
		if err != nil {
			return nil, err
		}
		loc, _ := gql.IDOf(in.Changes[i].LocationID, "Location")
		for _, l := range levels {
			if l.locationID == loc {
				out = append(out, l)
			}
		}
	}
	return &InventoryAdjustQuantitiesPayload{InventoryLevels: out, UserErrors: []*UserError{}}, nil
}

// ---------- webhooks ----------

func (r *Resolver) webhookCreate(ctx context.Context, topic string, in WebhookSubscriptionInput) (*WebhookSubscriptionCreatePayload, error) {
	b := map[string]any{"topic": topic, "endpoint": in.Endpoint, "fields": in.IncludeFields, "metafield_namespaces": in.MetafieldNamespaces}
	if in.AWSRoleArn != nil {
		b["aws_role_arn"] = *in.AWSRoleArn
	}
	resp, ue, err := r.mutate(ctx, http.MethodPost, "/webhooks", "webhookSubscription", b)
	if err != nil || ue != nil {
		return &WebhookSubscriptionCreatePayload{UserErrors: ue}, err
	}
	id, _ := uuid.Parse(idOf(resp))
	w, err := r.webhookByID(ctx, id)
	return &WebhookSubscriptionCreatePayload{WebhookSubscription: w, UserErrors: []*UserError{}}, err
}

func (r *Resolver) webhookDelete(ctx context.Context, id string) (*WebhookSubscriptionDeletePayload, error) {
	uid, ok := gql.IDOf(id, "WebhookSubscription")
	if !ok {
		return &WebhookSubscriptionDeletePayload{UserErrors: userErr([]string{"id"}, "INVALID", "Not a webhook subscription id.")}, nil
	}
	if _, ue, err := r.mutate(ctx, http.MethodDelete, "/webhooks/"+uid.String(), "", nil); err != nil || ue != nil {
		return &WebhookSubscriptionDeletePayload{UserErrors: ue}, err
	}
	g := gid("WebhookSubscription", uid)
	return &WebhookSubscriptionDeletePayload{DeletedWebhookSubscriptionID: &g, UserErrors: []*UserError{}}, nil
}
