// Package tenantfixtures provides one minimal valid row per tenant table for the
// RLS isolation suite (internal/tenancy). The suite discovers tenant tables from
// the schema and FAILS for any table without an entry here, so every module that
// adds a tenant table must add its fixture in the same change.
package tenantfixtures

import (
	"fmt"

	"time"

	"github.com/google/uuid"
)

// RowFunc returns column values for the n-th fixture row owned by storeID. Values
// are JSON-encoded and cast via json_populate_record, so use JSON-friendly types
// (bytea as "\\x..." hex strings).
type RowFunc func(storeID uuid.UUID, n int) map[string]any

// Row is one prerequisite row.
type Row struct {
	Table  string
	Values map[string]any
}

// Prereq lists rows (in insertion order) that must exist before a fixture row.
// They are inserted with ON CONFLICT DO NOTHING, so tables may share
// prerequisites (e.g. a product) by using the same fixedID kinds.
type Prereq func(storeID uuid.UUID, n int) []Row

// fixedID is a deterministic id so a fixture and its prerequisite agree.
func fixedID(storeID uuid.UUID, n int, kind string) uuid.UUID {
	return uuid.NewSHA1(storeID, []byte(fmt.Sprintf("%s-%d", kind, n)))
}

// Before lists prerequisites for tables with foreign keys to other tenant tables.
var Before = map[string]Prereq{
	"cart_lines": func(s uuid.UUID, n int) []Row {
		return append(variantPrereq(s, n), Row{"carts", map[string]any{"store_id": s, "id": fixedID(s, n, "cart"), "token": fmt.Sprintf("cart-%d-%s", n, s), "currency": "QAR"}})
	},
	"shipping_profile_variants": func(s uuid.UUID, n int) []Row { return append(profilePrereq(s, n), variantPrereq(s, n)...) },
	"shipping_location_groups":  profilePrereq,
	"shipping_zones":            groupPrereq,
	"shipping_rates": func(s uuid.UUID, n int) []Row {
		return append(groupPrereq(s, n), Row{"shipping_zones", map[string]any{"store_id": s, "id": fixedID(s, n, "zone"),
			"location_group_id": fixedID(s, n, "group"), "name": "Z"}})
	},
	"local_delivery_settings": locationPrereq,
	"local_delivery_areas":    locationPrereq,
	"delivery_slot_capacity":  locationPrereq,
	"delivery_slot_holds": func(s uuid.UUID, n int) []Row {
		return append(locationPrereq(s, n), Row{"delivery_slot_capacity", map[string]any{"store_id": s, "location_id": fixedID(s, n, "location"),
			"day": "2026-10-10", "slot_key": "10:00-12:00", "capacity": 5}})
	},
	"discount_codes":              discountPrereq,
	"discount_redemptions":        discountPrereq,
	"customer_tags":               customerPrereq,
	"customer_addresses":          customerPrereq,
	"customer_marketing_consents": customerPrereq,
	"customer_events":             customerPrereq,
	"privacy_requests":            customerPrereq,
	"customer_credentials":        customerPrereq,
	"customer_sessions":           customerPrereq,
	"customer_identities":         customerPrereq,
	"customer_tokens":             customerPrereq,
	"segment_members": func(s uuid.UUID, n int) []Row {
		return []Row{{"segments", map[string]any{"store_id": s, "id": fixedID(s, n, "segment"), "name": fmt.Sprintf("Seg %d", n), "query": "tax_exempt = true"}}}
	},
	"admin_notification_reads": func(s uuid.UUID, n int) []Row {
		return []Row{{"admin_notifications", map[string]any{"store_id": s, "id": fixedID(s, n, "notif"), "type": "test", "title": "t"}}}
	},
	"whatsapp_broadcast_messages": func(s uuid.UUID, n int) []Row {
		return []Row{{"whatsapp_broadcasts", map[string]any{"store_id": s, "id": fixedID(s, n, "broadcast"), "name": fmt.Sprintf("Eid %d", n)}}}
	},
	"product_tags":    productPrereq,
	"product_options": productPrereq,
	"variants":        productPrereq,
	"product_media":   productPrereq,
	"collection_products": func(s uuid.UUID, n int) []Row {
		return append(productPrereq(s, n), Row{"collections", map[string]any{"store_id": s, "id": fixedID(s, n, "collection"),
			"kind": "manual", "title": "C", "handle": fmt.Sprintf("c-%d", n)}})
	},
	"product_option_values": func(s uuid.UUID, n int) []Row {
		return append(productPrereq(s, n), Row{"product_options", map[string]any{"store_id": s, "id": fixedID(s, n, "option"),
			"product_id": fixedID(s, n, "product"), "position": 1, "name": "Size"}})
	},
	"metaobjects": func(s uuid.UUID, n int) []Row {
		return []Row{{"metaobject_definitions", map[string]any{"store_id": s, "id": fixedID(s, n, "mo_def"),
			"type": fmt.Sprintf("type_%d", n), "name": "T"}}}
	},
	"inventory_items": func(s uuid.UUID, n int) []Row {
		return []Row{
			{"products", map[string]any{"store_id": s, "id": fixedID(s, n, "product_i"), "title": "PI", "handle": fmt.Sprintf("pi-%d", n)}},
			{"variants", map[string]any{"store_id": s, "id": fixedID(s, n, "variant_i"), "product_id": fixedID(s, n, "product_i"),
				"title": "Default Title", "price": 100, "position": 1}},
		}
	},
	"inventory_levels": func(s uuid.UUID, n int) []Row { return append(itemPrereq(s, n), locationPrereq(s, n)...) },
	"purchase_orders":  locationPrereq,
	"purchase_order_lines": func(s uuid.UUID, n int) []Row {
		return append(append(itemPrereq(s, n), locationPrereq(s, n)...), Row{"purchase_orders", map[string]any{"store_id": s,
			"id": fixedID(s, n, "po"), "number": 9000 + n, "destination_location_id": fixedID(s, n, "location"), "currency": "QAR"}})
	},
	"inventory_transfers": func(s uuid.UUID, n int) []Row {
		return append(locationPrereq(s, n), Row{"locations", map[string]any{"store_id": s, "id": fixedID(s, n, "location2"), "name": fmt.Sprintf("Second %d", n)}})
	},
	"inventory_transfer_lines": func(s uuid.UUID, n int) []Row {
		return append(append(itemPrereq(s, n), locationPrereq(s, n)...),
			Row{"locations", map[string]any{"store_id": s, "id": fixedID(s, n, "location2"), "name": fmt.Sprintf("Second %d", n)}},
			Row{"inventory_transfers", map[string]any{"store_id": s, "id": fixedID(s, n, "transfer"), "number": 9000 + n,
				"origin_location_id": fixedID(s, n, "location"), "destination_location_id": fixedID(s, n, "location2")}})
	},
	"stock_counts": locationPrereq,
	"stock_count_lines": func(s uuid.UUID, n int) []Row {
		return append(append(itemPrereq(s, n), locationPrereq(s, n)...), Row{"stock_counts", map[string]any{"store_id": s,
			"id": fixedID(s, n, "count"), "number": 9000 + n, "location_id": fixedID(s, n, "location")}})
	},
	"domain_check_logs": func(s uuid.UUID, n int) []Row {
		return []Row{{"domains", map[string]any{"store_id": s, "id": fixedID(s, n, "domain"), "hostname": fmt.Sprintf("pd%d.example", n),
			"kind": "custom", "verification_token": "t"}}}
	},
	"articles": blogPrereq,
	"comments": func(s uuid.UUID, n int) []Row {
		return append(blogPrereq(s, n), Row{"articles", map[string]any{"store_id": s, "id": fixedID(s, n, "article"),
			"blog_id": fixedID(s, n, "blog"), "title": "A", "handle": fmt.Sprintf("pa-%d", n)}})
	},
	"theme_files":         themePrereq,
	"theme_file_versions": themePrereq,
	"theme_snapshots":     themePrereq,
	"theme_editor_drafts": themePrereq,
	"ai_messages":         aiSessionPrereq,
	"ai_jobs":             aiSessionPrereq,
	"ai_calls":            aiJobPrereq,
	"ai_tool_calls":       aiJobPrereq,
	"ai_changesets":       aiJobPrereq,
	"ai_changeset_items":  aiChangesetPrereq,
	"assistant_messages": func(s uuid.UUID, n int) []Row {
		return []Row{{"assistant_conversations", map[string]any{"store_id": s, "id": fixedID(s, n, "assistconv"), "user_id": uuid.New()}}}
	},
	"order_lines":               orderPrereq,
	"order_tags":                orderPrereq,
	"order_events":              orderPrereq,
	"order_customer_requests":   orderPrereq,
	"post_purchase_offer_views": orderPrereq,
	"order_action_challenges":   orderPrereq,
	"fulfillment_orders":        orderPrereq,
	"fulfillment_order_lines": func(s uuid.UUID, n int) []Row {
		return append(orderPrereq(s, n), Row{"fulfillment_orders", map[string]any{"store_id": s, "id": fixedID(s, n, "fo"), "order_id": fixedID(s, n, "order")}})
	},
	"fulfillments": orderPrereq,
	"fulfillment_lines": func(s uuid.UUID, n int) []Row {
		return append(orderPrereq(s, n), Row{"fulfillments", map[string]any{"store_id": s, "id": fixedID(s, n, "fulfillment"),
			"order_id": fixedID(s, n, "order"), "fulfillment_order_id": uuid.New(), "name": "#F"}})
	},
	"refunds": orderPrereq,
	"shipments": func(s uuid.UUID, n int) []Row {
		return append(orderPrereq(s, n), Row{"fulfillments", map[string]any{"store_id": s, "id": fixedID(s, n, "fulfillment"),
			"order_id": fixedID(s, n, "order"), "fulfillment_order_id": uuid.New(), "name": "#F"}})
	},
	"refund_lines": func(s uuid.UUID, n int) []Row {
		return append(orderPrereq(s, n), Row{"refunds", map[string]any{"store_id": s, "id": fixedID(s, n, "refund"), "order_id": fixedID(s, n, "order"),
			"amount": 0}})
	},
	"wishlist_items":  func(s uuid.UUID, n int) []Row { return append(customerPrereq(s, n), productPrereq(s, n)...) },
	"product_reviews": productPrereq,
	"review_votes": func(s uuid.UUID, n int) []Row {
		return append(productPrereq(s, n), Row{"product_reviews", map[string]any{"store_id": s, "id": fixedID(s, n, "review"),
			"product_id": fixedID(s, n, "product"), "author_name": "A", "rating": 5}})
	},
	"bundle_components": func(s uuid.UUID, n int) []Row {
		return append(variantPrereq(s, n),
			Row{"products", map[string]any{"store_id": s, "id": fixedID(s, n, "product_b"), "title": "B", "handle": fmt.Sprintf("pb-%d", n)}},
			Row{"variants", map[string]any{"store_id": s, "id": fixedID(s, n, "variant_b"), "product_id": fixedID(s, n, "product_b"),
				"title": "Default Title", "price": 100, "position": 1}})
	},
	"mix_match_bundles": productPrereq,
	"preorder_settings": func(s uuid.UUID, n int) []Row {
		return append(variantPrereq(s, n), Row{"selling_plans", map[string]any{"store_id": s, "id": fixedID(s, n, "plan"), "name": "Pre-order", "category": "pre_order"}})
	},
	"order_balance_requests": orderPrereq,
	"launch_event_actions": func(s uuid.UUID, n int) []Row {
		return []Row{{"launch_events", map[string]any{"store_id": s, "id": fixedID(s, n, "launch"), "name": "Sale", "starts_at": "2030-01-01T00:00:00Z"}}}
	},
	"theme_publish_schedules": themePrereq,
	"theme_git_connections": func(s uuid.UUID, n int) []Row {
		return append(themePrereq(s, n), Row{"github_installations", map[string]any{"store_id": s, "installation_id": 1000 + n, "account_login": "acme"}})
	},
	"theme_git_files": func(s uuid.UUID, n int) []Row {
		// Its own theme: theme_git_connections' fixture connects the shared one.
		return []Row{{"themes", map[string]any{"store_id": s, "id": fixedID(s, n, "gittheme"), "name": "G", "role": "unpublished", "source": "github"}},
			{"github_installations", map[string]any{"store_id": s, "installation_id": 1000 + n, "account_login": "acme"}},
			{"theme_git_connections", map[string]any{"store_id": s, "id": fixedID(s, n, "gitconn"), "theme_id": fixedID(s, n, "gittheme"),
				"installation_id": 1000 + n, "repo": "acme/theme", "branch": fmt.Sprintf("b%d", n)}}}
	},
	"channel_listings": func(s uuid.UUID, n int) []Row {
		return append(variantPrereq(s, n), connPrereq(s, n)...)
	},
	"channel_category_mappings": connPrereq,
	"pos_pairing_codes":         locationPrereq,
	"pos_devices":               locationPrereq,
	"pos_receipt_templates":     locationPrereq,
	"workflow_versions":         workflowPrereq,
	"loyalty_accounts":          customerPrereq,
	"combined_listings": func(s uuid.UUID, n int) []Row {
		return []Row{{"products", map[string]any{"store_id": s, "id": fixedID(s, n, "product_cl"), "title": "Family", "handle": fmt.Sprintf("family-%d", n)}}}
	},
	"combined_listing_children": func(s uuid.UUID, n int) []Row {
		return append(append(productPrereq(s, n), variantPrereq(s, n)...), Row{"combined_listings", map[string]any{"store_id": s,
			"parent_product_id": fixedID(s, n, "product"), "option_name": "Color"}})
	},
	"loyalty_transactions": loyaltyPrereq,
	"referrals":            loyaltyPrereq,
	"workflow_runs":        workflowPrereq,
	"workflow_run_steps": func(s uuid.UUID, n int) []Row {
		return append(workflowPrereq(s, n), Row{"workflow_runs", map[string]any{"store_id": s, "id": fixedID(s, n, "wfrun"),
			"workflow_id": fixedID(s, n, "workflow"), "workflow_version_id": uuid.New(), "trigger_key": "manual"}})
	},
	"pos_sessions": posDevicePrereq,
	"pos_shifts":   posDevicePrereq,
	"pos_cash_movements": func(s uuid.UUID, n int) []Row {
		return append(posDevicePrereq(s, n), Row{"pos_shifts", map[string]any{"store_id": s, "id": fixedID(s, n, "posshift"), "number": 1000 + n,
			"device_id": fixedID(s, n, "posdevice"), "location_id": fixedID(s, n, "location"), "currency": "QAR", "opened_by": fixedID(s, n, "user")}})
	},
	"channel_orders": connPrereq,
	"channel_sync_issues": func(s uuid.UUID, n int) []Row {
		return append(variantPrereq(s, n), connPrereq(s, n)...)
	},
	"review_media": func(s uuid.UUID, n int) []Row {
		return append(productPrereq(s, n), Row{"product_reviews", map[string]any{"store_id": s, "id": fixedID(s, n, "review"),
			"product_id": fixedID(s, n, "product"), "author_name": "A", "rating": 5}})
	},
	"stock_notifications": variantPrereq,
	"return_requests":     orderPrereq,
	"seed_records": func(s uuid.UUID, n int) []Row {
		return []Row{{"seed_batches", seedBatchRow(s, n)}}
	},
	"fact_order_lines": func(s uuid.UUID, n int) []Row {
		return []Row{{"fact_orders", factOrderRow(s, n, fixedID(s, n, "fact_order"))}}
	},
	"gift_card_transactions": func(s uuid.UUID, n int) []Row {
		return []Row{{"gift_cards", giftCardRow(s, fixedID(s, n, "gift_card"))}}
	},
	"marketing_flow_runs":     flowPrereq,
	"api_tokens":              appPrereq,
	"app_authorization_codes": appPrereq,
	"webhook_subscriptions":   appPrereq,
	"app_charges":             appPrereq,
	// Digital products (specs 13 §5).
	"product_files": func(s uuid.UUID, n int) []Row {
		return append(productPrereq(s, n), Row{"assets", map[string]any{"store_id": s, "id": fixedID(s, n, "digital_asset"), "kind": "file",
			"purpose": "digital", "filename": "guide.pdf", "content_type": "application/pdf", "size_bytes": 1, "public": false, "status": "ready"}})
	},
	"order_downloads": func(s uuid.UUID, n int) []Row {
		return append(orderPrereq(s, n), Row{"assets", map[string]any{"store_id": s, "id": fixedID(s, n, "digital_asset"), "kind": "file",
			"purpose": "digital", "filename": "guide.pdf", "content_type": "application/pdf", "size_bytes": 1, "public": false, "status": "ready"}})
	},
	"app_usage_records": func(s uuid.UUID, n int) []Row {
		return append(appPrereq(s, n), Row{"app_charges", map[string]any{"store_id": s, "id": fixedID(s, n, "app_charge"), "app_id": fixedID(s, n, "app"),
			"kind": "usage", "name": "Usage", "currency": "QAR", "capped_amount_minor": 10000, "status": "active", "confirmation_url_token": "t",
			"return_url": "https://app.example/"}})
	},
	"marketing_messages": flowPrereq,
	"asset_references": func(s uuid.UUID, n int) []Row {
		return []Row{{"assets", map[string]any{"store_id": s, "id": fixedID(s, n, "asset"), "kind": "image", "purpose": "library",
			"filename": "ref.jpg", "content_type": "image/jpeg", "size_bytes": 1, "public": true, "status": "ready"}}}
	},
	"model_metadata": func(s uuid.UUID, n int) []Row {
		return []Row{{"assets", map[string]any{"store_id": s, "id": fixedID(s, n, "model"), "kind": "model3d", "purpose": "product_media",
			"filename": "m.glb", "content_type": "model/gltf-binary", "size_bytes": 1, "public": true, "status": "ready"}}}
	},
}

func profilePrereq(s uuid.UUID, n int) []Row {
	return []Row{{"shipping_profiles", map[string]any{"store_id": s, "id": fixedID(s, n, "profile"), "name": fmt.Sprintf("Profile %d", n)}}}
}

func groupPrereq(s uuid.UUID, n int) []Row {
	return append(profilePrereq(s, n), Row{"shipping_location_groups", map[string]any{"store_id": s, "id": fixedID(s, n, "group"),
		"profile_id": fixedID(s, n, "profile")}})
}

func discountPrereq(s uuid.UUID, n int) []Row {
	return []Row{{"discounts", map[string]any{"store_id": s, "id": fixedID(s, n, "discount"), "title": "D", "method": "code", "type": "order"}}}
}

// customerPrereq is the customer every customer child table hangs off.
func customerPrereq(s uuid.UUID, n int) []Row {
	return []Row{{"customers", map[string]any{"store_id": s, "id": fixedID(s, n, "customer"), "email": fmt.Sprintf("c%d@example.com", n), "currency": "QAR"}}}
}

// productPrereq is the product every product child table hangs off.
func productPrereq(s uuid.UUID, n int) []Row {
	return []Row{{"products", map[string]any{"store_id": s, "id": fixedID(s, n, "product"), "title": "P", "handle": fmt.Sprintf("p-%d", n)}}}
}

// variantPrereq: a product + variant of its own (variants are unique per
// product option combination, so they can't share the plain product prereq).
func variantPrereq(s uuid.UUID, n int) []Row {
	return []Row{
		{"products", map[string]any{"store_id": s, "id": fixedID(s, n, "product_v"), "title": "PV", "handle": fmt.Sprintf("pv-%d", n)}},
		{"variants", map[string]any{"store_id": s, "id": fixedID(s, n, "variant"), "product_id": fixedID(s, n, "product_v"),
			"title": "Default Title", "price": 100, "position": 1}},
	}
}

func itemPrereq(s uuid.UUID, n int) []Row {
	return append(variantPrereq(s, n), Row{"inventory_items", map[string]any{"store_id": s, "id": fixedID(s, n, "item"),
		"variant_id": fixedID(s, n, "variant")}})
}

func posDevicePrereq(s uuid.UUID, n int) []Row {
	return append(locationPrereq(s, n), Row{"pos_devices", map[string]any{"store_id": s, "id": fixedID(s, n, "posdevice"),
		"location_id": fixedID(s, n, "location"), "name": "Till", "device_token_hash": []byte(fixedID(s, n, "posdevtoken").String())}})
}

func loyaltyPrereq(s uuid.UUID, n int) []Row {
	return append(customerPrereq(s, n), Row{"loyalty_accounts", map[string]any{"store_id": s, "customer_id": fixedID(s, n, "customer"),
		"referral_code": fmt.Sprintf("PRE%05d", n)}})
}

func workflowPrereq(s uuid.UUID, n int) []Row {
	return []Row{{"workflows", map[string]any{"store_id": s, "id": fixedID(s, n, "workflow"), "name": fmt.Sprintf("Workflow %d", n)}}}
}

func locationPrereq(s uuid.UUID, n int) []Row {
	return []Row{{"locations", map[string]any{"store_id": s, "id": fixedID(s, n, "location"), "name": fmt.Sprintf("Location %d", n)}}}
}

var Rows = map[string]RowFunc{
	"loyalty_programs":          func(s uuid.UUID, n int) map[string]any { return map[string]any{"store_id": s} },
	"combined_listing_settings": func(s uuid.UUID, n int) map[string]any { return map[string]any{"store_id": s} },
	"combined_listings": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "parent_product_id": fixedID(s, n, "product_cl"), "option_name": "Color"}
	},
	"combined_listing_children": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "parent_product_id": fixedID(s, n, "product"), "child_product_id": fixedID(s, n, "product_v"),
			"option_value": fmt.Sprintf("Shade %d", n)}
	},
	"loyalty_accounts": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "customer_id": fixedID(s, n, "customer"), "referral_code": fmt.Sprintf("FIX%05d", n)}
	},
	"loyalty_transactions": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "customer_id": fixedID(s, n, "customer"), "kind": "earn", "bucket": "available", "points": 10}
	},
	"referrals": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "referrer_customer_id": fixedID(s, n, "customer")}
	},
	"workflows": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "name": fmt.Sprintf("Flow %d", n)}
	},
	"workflow_versions": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "workflow_id": fixedID(s, n, "workflow"), "number": 100 + n, "definition": "{}"}
	},
	"workflow_runs": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "workflow_id": fixedID(s, n, "workflow"), "workflow_version_id": uuid.New(),
			"trigger_key": "manual"}
	},
	"workflow_run_steps": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "run_id": fixedID(s, n, "wfrun"), "seq": 100 + n, "step_id": "a1", "kind": "action", "status": "succeeded"}
	},
	"pos_pairing_codes": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "location_id": fixedID(s, n, "location"), "name": "Till",
			"code_hash": []byte(uuid.New().String()), "expires_at": "2030-01-01T00:00:00Z"}
	},
	"pos_devices": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "location_id": fixedID(s, n, "location"), "name": "Till",
			"device_token_hash": []byte(uuid.New().String())}
	},
	"pos_staff_pins": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "user_id": uuid.New(), "pin_hash": "x"}
	},
	"pos_sessions": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "device_id": fixedID(s, n, "posdevice"), "user_id": uuid.New(),
			"token_hash": []byte(uuid.New().String()), "expires_at": "2030-01-01T00:00:00Z"}
	},
	"pos_shifts": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "number": 2000 + n, "device_id": fixedID(s, n, "posdevice"),
			"location_id": fixedID(s, n, "location"), "currency": "QAR", "opened_by": uuid.New(), "closed_at": "2029-01-01T00:00:00Z"}
	},
	"pos_cash_movements": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "shift_id": fixedID(s, n, "posshift"), "kind": "in", "amount": 100}
	},
	"pos_offline_sales": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "device_id": uuid.New(), "idempotency_key": fmt.Sprintf("fixture-key-%d-%s", n, uuid.NewString()[:8]),
			"payload": "{}"}
	},
	"pos_receipt_templates": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "location_id": fixedID(s, n, "location"), "footer_text": "Thank you"}
	},
	"store_apps": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "key": []string{"wishlist", "skipcash"}[n%2], "installed": true}
	},
	"store_features": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "key": []string{"wishlist", "reviews"}[n%2], "enabled": true}
	},
	"whatsapp_settings": func(s uuid.UUID, n int) map[string]any { return map[string]any{"store_id": s} },
	"webhook_signing_keys": func(s uuid.UUID, _ int) map[string]any {
		return map[string]any{"store_id": s, "secret_enc": []byte("sealed")}
	},
	"wishlist_items": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "customer_id": fixedID(s, n, "customer"), "product_id": fixedID(s, n, "product")}
	},
	"product_reviews": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "product_id": fixedID(s, n, "product"), "author_name": "R", "rating": 4}
	},
	"review_votes": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "review_id": fixedID(s, n, "review"), "voter": fmt.Sprintf("v%d", n), "helpful": true}
	},
	"bundle_components": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "bundle_variant_id": fixedID(s, n, "variant_b"), "component_variant_id": fixedID(s, n, "variant"), "quantity": 1}
	},
	"selling_plans": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "name": fmt.Sprintf("Plan %d", n), "category": "pre_order"}
	},
	"preorder_settings": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "variant_id": fixedID(s, n, "variant"), "plan_id": fixedID(s, n, "plan")}
	},
	"preorder_holds": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "checkout_id": uuid.New(), "variant_id": uuid.New(), "quantity": 1, "expires_at": "2030-01-01T00:00:00Z"}
	},
	"channel_connections": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "channel": "amazon", "status": "disconnected"}
	},
	"channel_listings": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "connection_id": fixedID(s, n, "conn"), "marketplace_id": "A2VIGQ35RCS4UG",
			"variant_id": fixedID(s, n, "variant"), "external_sku": fmt.Sprintf("SKU-%d", n)}
	},
	"channel_category_mappings": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "connection_id": fixedID(s, n, "conn"), "taxonomy_id": fmt.Sprintf("t-%d", n), "external_category": "SHIRT"}
	},
	"channel_sync_issues": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "connection_id": fixedID(s, n, "conn"), "variant_id": fixedID(s, n, "variant"),
			"code": "missing_gtin"}
	},
	"channel_orders": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "connection_id": fixedID(s, n, "conn"), "external_order_id": fmt.Sprintf("111-%d", n)}
	},
	"launch_events": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "name": fmt.Sprintf("Sale %d", n), "starts_at": "2030-01-01T00:00:00Z"}
	},
	"launch_event_actions": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "event_id": fixedID(s, n, "launch"), "position": 0, "kind": "password"}
	},
	"theme_publish_schedules": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "theme_id": fixedID(s, n, "theme"), "publish_at": "2030-01-01T00:00:00Z"}
	},
	"order_balance_requests": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "order_id": fixedID(s, n, "order"), "amount": 100, "currency": "QAR"}
	},
	"mix_match_bundles": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "product_id": fixedID(s, n, "product")}
	},
	"review_media": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "review_id": fixedID(s, n, "review"), "asset_id": uuid.New(), "kind": "image"}
	},
	"review_requests": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "order_id": uuid.New(), "email": fmt.Sprintf("r%d@example.com", n),
			"token_hash": fmt.Sprintf("\\x%x", uuid.New()), "send_at": "2026-10-20T00:00:00Z"}
	},
	"stock_notifications": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "product_id": fixedID(s, n, "product_v"), "variant_id": fixedID(s, n, "variant"),
			"contact_type": "email", "contact_value": fmt.Sprintf("bis%d@example.com", n)}
	},
	"return_requests": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "order_id": fixedID(s, n, "order"), "name": fmt.Sprintf("#R%d", n), "lines": "[]"}
	},
	"seed_batches": seedBatchRow,
	"seed_records": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "batch_id": fixedID(s, n, "seed_batch"), "resource_type": "product", "resource_id": uuid.New()}
	},
	"product_sales_ranks": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "product_id": uuid.New(), "units": 1, "rank": n + 1}
	},
	"analytics_settings": func(s uuid.UUID, n int) map[string]any { return map[string]any{"store_id": s} },
	"analytics_events": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "ts": time.Now().UTC().Format(time.RFC3339), "id": uuid.New(), "session_id": uuid.New(), "type": "page_viewed"}
	},
	"analytics_sessions": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "started_at": "2026-10-16T10:00:00Z", "last_seen_at": "2026-10-16T10:00:00Z", "day": "2026-10-16"}
	},
	"fact_orders": func(s uuid.UUID, n int) map[string]any { return factOrderRow(s, n, uuid.New()) },
	"fact_order_lines": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "order_id": fixedID(s, n, "fact_order"), "line_id": uuid.New(), "day": "2026-10-16", "title": "T",
			"quantity": 1, "gross": 100, "discount": 0, "net": 100, "tax": 0}
	},
	"fact_refunds": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "refund_id": uuid.New(), "order_id": uuid.New(), "day": "2026-10-16", "amount": 1, "lines": 1, "shipping": 0, "units": 1}
	},
	"rollup_daily_sales": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "day": fmt.Sprintf("2026-10-%02d", n+1), "orders": 1, "gross": 1, "discounts": 0, "returns": 0, "net": 1,
			"shipping": 0, "tax": 0, "total": 1, "units": 1, "customers": 1, "new_customers": 1}
	},
	"rollup_daily_traffic": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "day": fmt.Sprintf("2026-10-%02d", n+1), "sessions": 1, "visitors": 1, "pageviews": 1, "added_to_cart": 0,
			"reached_checkout": 0, "converted": 0, "returning_sessions": 0}
	},
	"rollup_product_daily": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "day": "2026-10-16", "product_id": uuid.New()}
	},
	"customer_event_integrations": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "provider": []string{"ga4", "meta"}[n%2]}
	},
	"custom_pixels": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "name": "Pixel", "code": ""}
	},
	"conversion_events": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "provider": "meta", "event_id": uuid.NewString()}
	},
	"gift_cards": func(s uuid.UUID, n int) map[string]any {
		return giftCardRow(s, uuid.New())
	},
	"gift_card_transactions": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "gift_card_id": fixedID(s, n, "gift_card"), "kind": "issue", "amount": 100, "balance_after": 100}
	},
	"apps": func(s uuid.UUID, n int) map[string]any {
		return appRow(s, uuid.New())
	},
	"store_app_embeds": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "app_id": fixedID(s, n, "app"), "handle": "chat", "enabled": true}
	},
	"store_function_configs": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "app_id": fixedID(s, n, "app"), "handle": "vip-discount", "enabled": true}
	},
	"store_app_extensions": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "app_id": fixedID(s, n, "app"), "kind": "checkout_ui", "handle": "upsell", "enabled": true}
	},
	"app_charges": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": fixedID(s, n, "app_charge"), "app_id": fixedID(s, n, "app"), "kind": "usage", "name": "Usage",
			"currency": "QAR", "capped_amount_minor": 10000, "terms": "Per message", "status": "active", "confirmation_url_token": "t", "return_url": "https://app.example/"}
	},
	"product_files": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "product_id": fixedID(s, n, "product"), "asset_id": fixedID(s, n, "digital_asset"), "name": "Guide"}
	},
	"order_downloads": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "order_id": fixedID(s, n, "order"), "order_line_id": uuid.New(),
			"asset_id": fixedID(s, n, "digital_asset"), "name": "Guide", "max_downloads": 5, "expires_days": 30}
	},
	"app_usage_records": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "charge_id": fixedID(s, n, "app_charge"), "description": "Messages", "amount_minor": 100}
	},
	"api_tokens": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "app_id": fixedID(s, n, "app"), "kind": "admin", "prefix": "sooquna_at_",
			"token_hash": fmt.Sprintf("\\x%x", uuid.New()), "last4": "abcd"}
	},
	"app_authorization_codes": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "code_hash": fmt.Sprintf("\\x%x", uuid.New()), "partner_app_id": uuid.New(), "app_id": fixedID(s, n, "app"),
			"scopes": []string{"read_products"}, "redirect_uri": "https://example.com/cb", "expires_at": "2030-01-01T00:00:00Z"}
	},
	"webhook_subscriptions": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "app_id": fixedID(s, n, "app"), "topic": "products/create",
			"endpoint": fmt.Sprintf("https://example.com/hook/%d", n), "api_version": "2026-10"}
	},
	"webhook_deliveries": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "subscription_id": uuid.New(), "webhook_id": uuid.New(), "event_id": uuid.New(),
			"topic": "products/create", "attempt": 1}
	},
	"api_request_logs": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "surface": "admin", "api_version": "2026-10", "method": "GET", "path": "/products",
			"status": 200, "latency_ms": 5}
	},
	"bulk_operations": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "resource": "products"}
	},
	"marketing_flows": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "name": "Welcome", "trigger": map[string]any{"type": "customer_subscribed"}}
	},
	"marketing_flow_runs": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "flow_id": fixedID(s, n, "flow"), "customer_id": uuid.New()}
	},
	"campaigns": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "name": "Sale"}
	},
	"marketing_messages": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "flow_id": fixedID(s, n, "flow"), "flow_step": 0, "customer_id": uuid.New(),
			"email": fmt.Sprintf("m%d@example.com", n), "token": uuid.NewString()}
	},
	"feeds": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "channel": "google", "name": "Google", "token": uuid.NewString()}
	},
	"report_schedules": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "report": "sales_over_time", "frequency": "weekly", "recipients": []string{"a@example.com"},
			"next_run_at": "2026-10-20T07:00:00Z"}
	},
	"gateway_webhook_events": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"id": uuid.New(), "store_id": s, "provider": "skipcash", "event_id": uuid.NewString(), "signature_ok": true, "payload": "{}"}
	},
	"carrier_accounts": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "carrier": []string{"aramex", "nbox"}[n%2]}
	},
	"shipments": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "order_id": fixedID(s, n, "order"), "fulfillment_id": fixedID(s, n, "fulfillment"),
			"carrier": "aramex", "external_ref": fmt.Sprintf("R%d", n), "tracking_number": fmt.Sprintf("T%d", n), "currency": "QAR"}
	},
	"invoice_settings": func(s uuid.UUID, n int) map[string]any { return map[string]any{"store_id": s} },
	"invoice_series": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "kind": []string{"invoice", "credit_note"}[n%2], "prefix": "INV-"}
	},
	"invoices": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "kind": "credit_note", "number": fmt.Sprintf("CN-%d", n), "sequence": n + 1,
			"order_id": uuid.New(), "supply_date": "2026-10-15", "currency": "QAR", "seller": "{}", "buyer": "{}", "lines": "[]", "totals": "{}", "hash": "h"}
	},
	"einvoice_submissions": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "invoice_id": uuid.New(), "provider": "zatca", "status": "submitted"}
	},
	"payment_providers": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "provider": []string{"skipcash", "cod"}[n%2]}
	},
	"payment_attempts": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "checkout_id": uuid.New(), "checkout_token": fmt.Sprintf("t%d", n), "provider": "cod",
			"method": "cod", "amount": 100, "currency": "QAR", "idempotency_key": uuid.NewString()}
	},
	"payment_transactions": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "order_id": uuid.New(), "kind": "sale", "status": "pending", "provider": "cod",
			"method": "cod", "amount": 100, "currency": "QAR", "idempotency_key": uuid.NewString()}
	},
	"themes": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "name": fmt.Sprintf("Theme %d", n), "role": "unpublished", "source": "upload"}
	},
	"theme_blobs": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "sha": fmt.Sprintf("%064x", n+1), "size": 1, "data": "\\x41"}
	},
	"theme_files": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "theme_id": fixedID(s, n, "theme"), "path": fmt.Sprintf("snippets/f%d-%s.liquid", n, uuid.NewString()[:8]),
			"sha": fmt.Sprintf("%064x", n+1), "size": 1}
	},
	"theme_file_versions": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "theme_id": fixedID(s, n, "theme"), "path": "snippets/x.liquid"}
	},
	"theme_editor_drafts": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "theme_id": fixedID(s, n, "theme"), "base_version": 1}
	},
	"ai_requests": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "feature": "alt_text", "status": "ok"}
	},
	"ai_brand_profiles": func(s uuid.UUID, n int) map[string]any { return map[string]any{"store_id": s} },
	"assistant_conversations": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "user_id": uuid.New()}
	},
	"assistant_messages": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "conversation_id": fixedID(s, n, "assistconv"), "seq": 100 + n, "role": "user", "content": "{}"}
	},
	"ai_image_edits": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "source_asset_id": uuid.New(), "operation": "enlarge"}
	},
	"ai_sessions": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "user_id": "u", "title": "T"}
	},
	"ai_messages": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "session_id": fixedID(s, n, "ai_session"), "seq": 1, "role": "user", "content": `{"role":"user","content":[]}`}
	},
	"ai_jobs": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "session_id": fixedID(s, n, "ai_session"), "task_type": "meta", "status": "finished"}
	},
	"ai_calls": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "job_id": fixedID(s, n, "ai_job"), "tier": "fast", "model": "m"}
	},
	"ai_tool_calls": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "job_id": fixedID(s, n, "ai_job"), "name": "finish"}
	},
	"ai_changesets": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "job_id": fixedID(s, n, "ai_job"), "session_id": fixedID(s, n, "ai_session")}
	},
	"ai_changeset_items": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "changeset_id": fixedID(s, n, "ai_changeset"), "position": 1, "kind": "content",
			"resource_type": "product", "resource_id": fmt.Sprint(n), "field": "title"}
	},
	"theme_snapshots": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "theme_id": fixedID(s, n, "theme"), "name": "R", "theme_version": 1, "files": "[]"}
	},
	"store_locales": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "locale": []string{"ar", "fr", "ur", "hi", "tl", "ml"}[n%6]}
	},
	"translations": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "resource_type": "product", "resource_id": uuid.NewString(), "locale": "ar", "key": "title",
			"value": "عنوان", "digest": "d"}
	},
	"pages": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "title": "P", "handle": fmt.Sprintf("p-%d-%s", n, uuid.NewString()[:8])}
	},
	"blogs": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "title": "B", "handle": fmt.Sprintf("b-%d-%s", n, uuid.NewString()[:8])}
	},
	"articles": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "blog_id": fixedID(s, n, "blog"), "title": "A",
			"handle": fmt.Sprintf("a-%d-%s", n, uuid.NewString()[:8])}
	},
	"comments": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "article_id": fixedID(s, n, "article"), "author": "C",
			"email": fmt.Sprintf("c%d@example.com", n), "body": "hi"}
	},
	"menus": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "title": "M", "handle": fmt.Sprintf("m-%d-%s", n, uuid.NewString()[:8])}
	},
	"redirects": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "path": fmt.Sprintf("/old-%d-%s", n, uuid.NewString()[:8]), "target": "/new"}
	},
	"policies": func(s uuid.UUID, n int) map[string]any {
		kinds := []string{"refund", "privacy", "terms", "shipping", "contact", "legal"}
		return map[string]any{"store_id": s, "kind": kinds[n%len(kinds)], "title": "Policy"}
	},
	"online_store_prefs": func(s uuid.UUID, _ int) map[string]any {
		return map[string]any{"store_id": s}
	},
	"contact_submissions": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "email": fmt.Sprintf("m%d@example.com", n)}
	},
	"domains": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "hostname": fmt.Sprintf("d%d-%s.example", n, uuid.NewString()[:8]), "kind": "custom",
			"verification_token": "t"}
	},
	"domain_check_logs": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "domain_id": fixedID(s, n, "domain"), "result": "{}"}
	},
	"search_synonyms": func(s uuid.UUID, _ int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "terms": []string{"abaya", "عباية"}}
	},
	"search_filters": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "kind": "option", "key": fmt.Sprintf("Opt%d-%s", n, uuid.NewString()[:6]), "label": "Opt"}
	},
	"search_settings": func(s uuid.UUID, _ int) map[string]any {
		return map[string]any{"store_id": s}
	},
	"search_terms": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "day": "2026-10-09", "term": fmt.Sprintf("term %d %s", n, uuid.NewString()[:6])}
	},
	"orders": func(s uuid.UUID, n int) map[string]any {
		return orderRow(s, n, uuid.New())
	},
	"order_lines": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "order_id": fixedID(s, n, "order"), "position": 0, "title": "T", "quantity": 1,
			"price": 100, "original_price": 100}
	},
	"order_tags": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "order_id": fixedID(s, n, "order"), "tag": uuid.NewString()}
	},
	"post_purchase_offers": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "name": fmt.Sprintf("Offer %d", n)}
	},
	"post_purchase_offer_views": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "offer_id": uuid.New(), "order_id": fixedID(s, n, "order"), "expires_at": "2030-01-01T00:00:00Z",
			"currency": "QAR"}
	},
	"order_change_settings": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s}
	},
	"order_customer_requests": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "order_id": fixedID(s, n, "order"), "kind": "cancel", "status": "applied", "currency": "QAR"}
	},
	"order_action_challenges": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "order_id": fixedID(s, n, "order"), "code_hash": "\\x00",
			"expires_at": "2030-01-01T00:00:00Z"}
	},
	"order_events": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "order_id": fixedID(s, n, "order"), "kind": "placed"}
	},
	"fulfillment_orders": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "order_id": fixedID(s, n, "order")}
	},
	"fulfillment_order_lines": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "fulfillment_order_id": fixedID(s, n, "fo"), "order_line_id": uuid.New(), "quantity": 1, "remaining": 1}
	},
	"fulfillments": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "order_id": fixedID(s, n, "order"), "fulfillment_order_id": uuid.New(), "name": "#F"}
	},
	"fulfillment_lines": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "fulfillment_id": fixedID(s, n, "fulfillment"), "order_line_id": uuid.New(), "quantity": 1}
	},
	"refunds": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "order_id": fixedID(s, n, "order"), "amount": 0}
	},
	"refund_lines": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "refund_id": fixedID(s, n, "refund"), "order_line_id": uuid.New(), "quantity": 1, "subtotal": 0}
	},
	"draft_orders": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "number": 9000 + n, "currency": "QAR"}
	},
	"carts": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "token": uuid.NewString(), "currency": "QAR"}
	},
	"cart_lines": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "cart_id": fixedID(s, n, "cart"), "line_key": uuid.NewString(),
			"variant_id": fixedID(s, n, "variant"), "quantity": 1}
	},
	"checkout_settings": func(s uuid.UUID, _ int) map[string]any {
		return map[string]any{"store_id": s}
	},
	"checkouts": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "token": uuid.NewString(), "currency": "QAR"}
	},
	"shipping_profiles": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "name": fmt.Sprintf("Fixture %d", n)}
	},
	"shipping_profile_variants": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "profile_id": fixedID(s, n, "profile"), "variant_id": fixedID(s, n, "variant")}
	},
	"shipping_location_groups": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "profile_id": fixedID(s, n, "profile")}
	},
	"shipping_zones": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "location_group_id": fixedID(s, n, "group"), "name": fmt.Sprintf("Zone %d", n)}
	},
	"shipping_rates": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "zone_id": fixedID(s, n, "zone"), "name": "Standard", "price": 1500}
	},
	"local_delivery_settings": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "location_id": fixedID(s, n, "location")}
	},
	"local_delivery_areas": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "location_id": fixedID(s, n, "location"), "name": "Doha", "kind": "codes",
			"codes": []string{"66"}}
	},
	"delivery_slot_capacity": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "location_id": fixedID(s, n, "location"), "day": "2026-10-11", "slot_key": "10:00-12:00", "capacity": 5}
	},
	"delivery_slot_holds": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "location_id": fixedID(s, n, "location"), "day": "2026-10-10",
			"slot_key": "10:00-12:00", "ref": fmt.Sprintf("ref-%d-%s", n, uuid.NewString())}
	},
	"shipping_packages": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "name": fmt.Sprintf("Box %d", n), "length": 30, "width": 20, "height": 10}
	},
	"discounts": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "title": fmt.Sprintf("Fixture %d", n), "method": "automatic", "type": "order"}
	},
	"discount_codes": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "discount_id": fixedID(s, n, "discount"), "code": fmt.Sprintf("CODE%d", n)}
	},
	"discount_redemptions": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "discount_id": fixedID(s, n, "discount"), "order_id": uuid.New(), "amount": 100, "currency": "QAR"}
	},
	"tax_settings": func(s uuid.UUID, _ int) map[string]any {
		return map[string]any{"store_id": s}
	},
	"tax_registrations": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "country": []string{"AE", "SA", "BH", "OM"}[n%4]}
	},
	"store_tax_overrides": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "scope": "country", "country": "AE", "region": fmt.Sprintf("R%d", n), "rate": 0.05}
	},
	"customers": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "email": fmt.Sprintf("fixture%d@example.com", n), "currency": "QAR"}
	},
	"customer_tags": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "customer_id": fixedID(s, n, "customer"), "tag": "vip"}
	},
	"customer_addresses": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "customer_id": fixedID(s, n, "customer"), "country_code": "QA"}
	},
	"customer_marketing_consents": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "customer_id": fixedID(s, n, "customer"), "channel": "email",
			"state": "subscribed", "source": "admin"}
	},
	"customer_events": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "customer_id": fixedID(s, n, "customer"), "kind": "event", "verb": "test"}
	},
	"segments": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "name": fmt.Sprintf("Fixture %d", n), "query": "tax_exempt = true"}
	},
	"segment_members": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "segment_id": fixedID(s, n, "segment"), "customer_id": uuid.New()}
	},
	"privacy_requests": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "customer_id": fixedID(s, n, "customer"), "kind": "export", "source": "customer"}
	},
	"customer_settings": func(s uuid.UUID, _ int) map[string]any {
		return map[string]any{"store_id": s}
	},
	"customer_credentials": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "customer_id": fixedID(s, n, "customer"), "password_hash": "x"}
	},
	"customer_otp_challenges": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "email": fmt.Sprintf("o%d@example.com", n), "code_hash": "\\x00",
			"expires_at": "2030-01-01T00:00:00Z"}
	},
	"customer_sessions": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "customer_id": fixedID(s, n, "customer"), "token_hash": fmt.Sprintf("\\x%02x", n),
			"expires_at": "2030-01-01T00:00:00Z"}
	},
	"customer_identities": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "customer_id": fixedID(s, n, "customer"), "provider": "google",
			"provider_subject": fmt.Sprintf("sub-%d", n)}
	},
	"customer_tokens": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "customer_id": fixedID(s, n, "customer"), "purpose": "activate",
			"token_hash": fmt.Sprintf("\\x%02x", n), "expires_at": "2030-01-01T00:00:00Z"}
	},
	"locations": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "name": fmt.Sprintf("Fixture %d", n)}
	},
	"inventory_items": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "variant_id": fixedID(s, n, "variant_i")}
	},
	"inventory_levels": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "inventory_item_id": fixedID(s, n, "item"), "location_id": fixedID(s, n, "location"), "available": 3}
	},
	"inventory_adjustments": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "inventory_item_id": uuid.New(), "location_id": uuid.New(),
			"state": "available", "delta": n, "quantity_after": n, "reason": "correction", "actor_type": "system"}
	},
	"inventory_reservations": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "checkout_id": uuid.New(), "inventory_item_id": uuid.New(),
			"location_id": uuid.New(), "qty": n, "expires_at": "2099-01-01T00:00:00Z"}
	},
	"store_counters": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "kind": fmt.Sprintf("fixture_%d", n), "value": n}
	},
	"inventory_settings": func(s uuid.UUID, _ int) map[string]any {
		return map[string]any{"store_id": s}
	},
	"suppliers": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "name": fmt.Sprintf("Supplier %d", n), "currency": "QAR"}
	},
	"purchase_orders": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "number": n, "destination_location_id": fixedID(s, n, "location"), "currency": "QAR"}
	},
	"purchase_order_lines": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "purchase_order_id": fixedID(s, n, "po"), "inventory_item_id": fixedID(s, n, "item"),
			"qty": 1, "position": 1}
	},
	"inventory_transfers": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "number": n, "origin_location_id": fixedID(s, n, "location"),
			"destination_location_id": fixedID(s, n, "location2")}
	},
	"inventory_transfer_lines": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "transfer_id": fixedID(s, n, "transfer"), "inventory_item_id": fixedID(s, n, "item"),
			"qty": 1, "position": 1}
	},
	"stock_counts": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "number": n, "location_id": fixedID(s, n, "location")}
	},
	"stock_count_lines": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "stock_count_id": fixedID(s, n, "count"), "inventory_item_id": fixedID(s, n, "item"), "expected": 0}
	},
	"products": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "title": "Fixture", "handle": fmt.Sprintf("fixture-%d", n)}
	},
	"product_tags": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "product_id": fixedID(s, n, "product"), "tag": "fixture"}
	},
	"product_options": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "product_id": fixedID(s, n, "product"), "position": 2, "name": "Color"}
	},
	"product_option_values": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "option_id": fixedID(s, n, "option"), "position": 1, "value": "S"}
	},
	"variants": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "product_id": fixedID(s, n, "product"), "title": "Default Title",
			"price": 1000, "position": 1}
	},
	"product_media": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "product_id": fixedID(s, n, "product"), "kind": "external_video",
			"external_url": "https://www.youtube.com/watch?v=x", "position": 1}
	},
	"collections": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "kind": "manual", "title": "Fixture", "handle": fmt.Sprintf("fixture-%d", n)}
	},
	"collection_products": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "collection_id": fixedID(s, n, "collection"), "product_id": fixedID(s, n, "product")}
	},
	"publications": func(s uuid.UUID, _ int) map[string]any {
		return map[string]any{"store_id": s, "resource_type": "product", "resource_id": uuid.New(), "channel": "online_store"}
	},
	"metafield_definitions": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "owner_type": "product", "namespace": "custom",
			"key": fmt.Sprintf("k%d", n), "name": "K", "type": "single_line_text"}
	},
	"metafields": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "owner_type": "product", "owner_id": uuid.New(),
			"namespace": "custom", "key": fmt.Sprintf("k%d", n), "type": "single_line_text", "value": "x"}
	},
	"metaobject_definitions": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "type": fmt.Sprintf("fixture_%d", n), "name": "F"}
	},
	"metaobjects": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "definition_id": fixedID(s, n, "mo_def"), "type": fmt.Sprintf("type_%d", n),
			"handle": fmt.Sprintf("m-%d", n)}
	},
	"idempotency_keys": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "key": fmt.Sprintf("key-%d", n), "request_hash": "\\x00"}
	},
	"roles": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "name": fmt.Sprintf("Role %d", n), "permissions": []string{"orders.view"}}
	},
	"store_members": func(s uuid.UUID, _ int) map[string]any {
		return map[string]any{"store_id": s, "user_id": uuid.New(), "kind": "staff", "role_key": "support"}
	},
	"store_invitations": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "email": fmt.Sprintf("invitee%d@example.com", n),
			"token_hash": fmt.Sprintf("\\x%x", uuid.New()), "invited_by": uuid.New(), "expires_at": "2099-01-01T00:00:00Z"}
	},
	"ownership_transfers": func(s uuid.UUID, _ int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "from_user_id": uuid.New(), "to_user_id": uuid.New(),
			"token_hash": fmt.Sprintf("\\x%x", uuid.New()), "expires_at": "2099-01-01T00:00:00Z", "cancelled_at": "2026-01-01T00:00:00Z"}
	},
	"assets": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "kind": "image", "purpose": "library",
			"filename": fmt.Sprintf("f%d.jpg", n), "content_type": "image/jpeg", "size_bytes": 10, "public": true, "status": "ready"}
	},
	"uploads": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "purpose": "library", "filename": fmt.Sprintf("u%d.jpg", n),
			"content_type": "image/jpeg", "size_bytes": 10, "storage_key": "k", "expires_at": "2099-01-01T00:00:00Z"}
	},
	"asset_references": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "asset_id": fixedID(s, n, "asset"), "ref_type": "product", "ref_id": fmt.Sprintf("p%d", n)}
	},
	"github_installations": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "installation_id": 5000 + n, "account_login": fmt.Sprintf("acct%d", n)}
	},
	"theme_git_connections": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "theme_id": fixedID(s, n, "theme"), "installation_id": 1000 + n,
			"repo": "acme/theme", "branch": fmt.Sprintf("main%d", n)}
	},
	"theme_licenses": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "listing_id": "01a2a000-0000-7000-8000-000000000001", "theme_key": fmt.Sprintf("t%d", n),
			"price_minor": 0, "currency": "QAR"}
	},
	"theme_git_files": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "connection_id": fixedID(s, n, "gitconn"), "path": "layout/theme.liquid", "git_sha": "a", "theme_sha": "b"}
	},
	"event_destination_settings": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "aws_external_id": fmt.Sprintf("sooquna-test-%d", n)}
	},
	"model_metadata": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "asset_id": fixedID(s, n, "model"), "file_size": 1, "vertices": 8}
	},
	"storage_usage": func(s uuid.UUID, _ int) map[string]any {
		return map[string]any{"store_id": s, "bytes_used": 1}
	},
	"store_settings": func(s uuid.UUID, _ int) map[string]any {
		return map[string]any{"store_id": s, "legal_name": "Test LLC"}
	},
	"store_provisioning": func(s uuid.UUID, _ int) map[string]any {
		return map[string]any{"store_id": s}
	},
	"messages": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "type": "test", "recipient": fmt.Sprintf("r%d@example.com", n),
			"locale": "en", "event_id": fmt.Sprintf("e%d", n)}
	},
	"notification_settings": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "type": fmt.Sprintf("type_%d", n)}
	},
	"admin_notifications": func(s uuid.UUID, _ int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "type": "test", "title": "t"}
	},
	"admin_notification_reads": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "notification_id": fixedID(s, n, "notif"), "user_id": uuid.New()}
	},
	"user_notification_prefs": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "user_id": uuid.New(), "type": fmt.Sprintf("type_%d", n)}
	},
	"saved_views": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "resource": "orders", "name": fmt.Sprintf("View %d", n), "owner_user_id": uuid.New()}
	},
	"bulk_jobs": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "kind": fmt.Sprintf("test_%d", n)}
	},
	"audit_events": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "actor_type": "system", "action": fmt.Sprintf("test.event_%d", n)}
	},
	// WhatsApp inbox (specs-v2/58)
	"conversations": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": fixedID(s, n, "conversation"), "contact_phone": fmt.Sprintf("+9745000%04d", n)}
	},
	"conversation_messages": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "conversation_id": uuid.New(), "direction": "in", "type": "text", "text": fmt.Sprintf("hi %d", n)}
	},
	"inbox_send_keys": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "client_id": fmt.Sprintf("client-key-%d", n), "message_id": uuid.New()}
	},
	"inbox_inbound_keys": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "provider_message_id": fmt.Sprintf("wamid.%d", n)}
	},
	"inbox_quick_replies": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "shortcut": fmt.Sprintf("reply%d", n), "body": "Thanks!"}
	},
	"inbox_settings": func(s uuid.UUID, _ int) map[string]any {
		return map[string]any{"store_id": s}
	},
	"whatsapp_catalogs": func(s uuid.UUID, _ int) map[string]any {
		return map[string]any{"store_id": s, "catalog_id": "123456789"}
	},
	"whatsapp_broadcasts": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "name": fmt.Sprintf("Sale %d", n)}
	},
	"whatsapp_broadcast_messages": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "broadcast_id": fixedID(s, n, "broadcast"), "customer_id": uuid.New(),
			"phone": fmt.Sprintf("+9745100%04d", n)}
	},
	"push_subscriptions": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "id": uuid.New(), "user_id": uuid.New(), "platform": "web", "provider": "webpush",
			"endpoint": fmt.Sprintf("https://push.example/%d", n)}
	},
	"whatsapp_catalog_items": func(s uuid.UUID, n int) map[string]any {
		return map[string]any{"store_id": s, "retailer_id": fmt.Sprintf("item-%d", n), "hash": []byte{1, 2, 3}}
	},
}

func orderRow(s uuid.UUID, n int, id uuid.UUID) map[string]any {
	return map[string]any{"store_id": s, "id": id, "number": 90000 + n, "name": fmt.Sprintf("#F%d", n), "token": id.String(),
		"currency": "QAR", "subtotal": 100, "total": 100}
}

// orderPrereq is the order every order child table hangs off (numbers apart
// from the orders fixture's own).
func orderPrereq(s uuid.UUID, n int) []Row {
	r := orderRow(s, n, fixedID(s, n, "order"))
	r["number"], r["name"] = 80000+n, fmt.Sprintf("#P%d", n)
	return []Row{{"orders", r}}
}

func themePrereq(s uuid.UUID, n int) []Row {
	return []Row{{"themes", map[string]any{"store_id": s, "id": fixedID(s, n, "theme"), "name": "T", "role": "unpublished", "source": "upload"}}}
}

func blogPrereq(s uuid.UUID, n int) []Row {
	return []Row{{"blogs", map[string]any{"store_id": s, "id": fixedID(s, n, "blog"), "title": "B", "handle": fmt.Sprintf("pb-%d", n)}}}
}

func factOrderRow(s uuid.UUID, n int, id uuid.UUID) map[string]any {
	return map[string]any{"store_id": s, "order_id": id, "processed_at": "2026-10-16T10:00:00Z", "day": "2026-10-16", "name": fmt.Sprintf("#%d", n),
		"source": "web", "currency": "QAR", "gross": 100, "discounts": 0, "returns": 0, "net": 100, "shipping": 0, "tax": 0, "total": 100, "units": 1}
}

func flowPrereq(s uuid.UUID, n int) []Row {
	return []Row{{"marketing_flows", map[string]any{"store_id": s, "id": fixedID(s, n, "flow"), "name": "Flow", "trigger": map[string]any{"type": "first_order"}}}}
}

func giftCardRow(s, id uuid.UUID) map[string]any {
	return map[string]any{"store_id": s, "id": id, "code_hash": fmt.Sprintf("\\x%x", uuid.New()), "last4": "ABCD", "initial_value": 100, "balance": 100,
		"currency": "QAR", "source": "manual"}
}

func appRow(s, id uuid.UUID) map[string]any {
	return map[string]any{"store_id": s, "id": id, "kind": "custom", "name": "App", "api_version": "2026-10", "client_id": "ci_" + id.String()}
}

func appPrereq(s uuid.UUID, n int) []Row {
	return []Row{{"apps", appRow(s, fixedID(s, n, "app"))}}
}

// seedBatchRow: a finished batch (only one live batch per store is allowed).
func seedBatchRow(s uuid.UUID, n int) map[string]any {
	return map[string]any{"store_id": s, "id": fixedID(s, n, "seed_batch"), "kind": "merchant", "industry": "fashion", "status": "removed"}
}

func aiSessionPrereq(s uuid.UUID, n int) []Row {
	return []Row{{"ai_sessions", map[string]any{"store_id": s, "id": fixedID(s, n, "ai_session"), "user_id": "u"}}}
}

func aiJobPrereq(s uuid.UUID, n int) []Row {
	return append(aiSessionPrereq(s, n), Row{"ai_jobs", map[string]any{"store_id": s, "id": fixedID(s, n, "ai_job"),
		"session_id": fixedID(s, n, "ai_session"), "task_type": "meta", "status": "finished"}})
}

// aiChangesetPrereq uses its own job: a job has one changeset, and the
// ai_changesets fixture takes the shared one.
func aiChangesetPrereq(s uuid.UUID, n int) []Row {
	return append(aiSessionPrereq(s, n),
		Row{"ai_jobs", map[string]any{"store_id": s, "id": fixedID(s, n, "ai_item_job"), "session_id": fixedID(s, n, "ai_session"),
			"task_type": "meta", "status": "finished"}},
		Row{"ai_changesets", map[string]any{"store_id": s, "id": fixedID(s, n, "ai_changeset"),
			"job_id": fixedID(s, n, "ai_item_job"), "session_id": fixedID(s, n, "ai_session")}})
}

func connPrereq(s uuid.UUID, n int) []Row {
	return []Row{{"channel_connections", map[string]any{"store_id": s, "id": fixedID(s, n, "conn"), "channel": "amazon", "status": "disconnected"}}}
}
