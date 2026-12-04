package storeexport

import "sort"

// policy says how one tenant table is exported. Every tenant table has one:
// TestEveryTableHasAPolicy fails on a new table until it's decided here.
type policy struct {
	skip   string   // why the table is left out ("" = exported)
	redact []string // columns left out of an exported table
}

const (
	credentials = "credentials and secrets"
	transient   = "short-lived working state"
	logs        = "technical logs"
	derived     = "rebuilt from other tables"
	themeFiles  = "theme internals (themes download from Online store > Themes)"
)

var tables = map[string]policy{
	// Catalog
	"products": {}, "variants": {}, "product_options": {}, "product_option_values": {}, "product_media": {}, "product_tags": {},
	"collections": {}, "collection_products": {}, "publications": {}, "metafield_definitions": {}, "metafields": {},
	"metaobject_definitions": {}, "metaobjects": {}, "product_reviews": {}, "review_votes": {},
	"product_sales_ranks":        {skip: derived},
	"assets":                     {redact: []string{"staging_key"}},
	"asset_references":           {},
	"model_metadata":             {},
	"event_destination_settings": {},
	"uploads":                    {skip: transient},
	"storage_usage":              {skip: derived},
	// Inventory and purchasing
	"inventory_items": {}, "inventory_levels": {}, "inventory_adjustments": {}, "inventory_settings": {},
	"inventory_transfers": {}, "inventory_transfer_lines": {}, "stock_counts": {}, "stock_count_lines": {},
	"purchase_orders": {}, "purchase_order_lines": {}, "suppliers": {}, "locations": {},
	"inventory_reservations": {skip: transient},
	"stock_notifications":    {redact: []string{"token_hash"}}, "review_media": {}, "bundle_components": {}, "mix_match_bundles": {}, "selling_plans": {}, "preorder_settings": {}, "preorder_holds": {skip: "short-lived working state"}, "order_balance_requests": {redact: []string{"payment_link_token_hash"}}, "launch_events": {}, "launch_event_actions": {}, "theme_publish_schedules": {}, "channel_connections": {redact: []string{"credentials_encrypted"}}, "channel_listings": {}, "channel_category_mappings": {}, "channel_orders": {}, "channel_sync_issues": {},
	"pos_pairing_codes": {skip: "short-lived pairing codes"}, "pos_devices": {redact: []string{"device_token_hash"}},
	"pos_staff_pins": {redact: []string{"pin_hash"}}, "pos_sessions": {skip: "short-lived sign-ins"}, "pos_shifts": {}, "pos_cash_movements": {},
	"pos_offline_sales": {}, "pos_receipt_templates": {},
	// Combined listings
	"combined_listings": {}, "combined_listing_children": {}, "combined_listing_settings": {},
	// Rewards and referrals
	"loyalty_programs": {}, "loyalty_accounts": {}, "loyalty_transactions": {}, "referrals": {},
	// Flow automation
	"workflows": {}, "workflow_versions": {}, "workflow_runs": {}, "workflow_run_steps": {skip: logs},
	// Customers
	"customers": {}, "customer_addresses": {}, "customer_tags": {}, "customer_events": {}, "customer_marketing_consents": {},
	"customer_identities": {}, "customer_settings": {}, "segments": {}, "privacy_requests": {}, "wishlist_items": {},
	"segment_members":         {skip: derived},
	"customer_credentials":    {skip: credentials},
	"customer_otp_challenges": {skip: credentials},
	"customer_sessions":       {skip: credentials},
	"customer_tokens":         {skip: credentials},
	// Orders, checkout and payments
	"orders": {redact: []string{"token"}}, "order_lines": {}, "order_tags": {}, "order_events": {},
	"order_change_settings": {}, "order_customer_requests": {}, "order_action_challenges": {skip: credentials},
	"post_purchase_offers": {}, "post_purchase_offer_views": {},
	"fulfillment_orders": {}, "fulfillment_order_lines": {}, "fulfillments": {}, "fulfillment_lines": {},
	"refunds": {}, "refund_lines": {}, "return_requests": {}, "draft_orders": {}, "shipments": {},
	"checkouts":              {redact: []string{"token"}},
	"payment_attempts":       {redact: []string{"checkout_token", "gateway_session", "card_token_enc"}},
	"payment_transactions":   {},
	"carts":                  {skip: transient},
	"cart_lines":             {skip: transient},
	"delivery_slot_holds":    {skip: transient},
	"delivery_slot_capacity": {},
	"checkout_settings":      {},
	"payment_providers":      {redact: []string{"credentials_enc"}},
	"carrier_accounts":       {redact: []string{"credentials_enc"}},
	"gateway_webhook_events": {skip: logs},
	// Discounts and gift cards
	"discounts": {}, "discount_codes": {}, "discount_redemptions": {},
	"gift_cards":             {redact: []string{"code_hash", "code_enc"}},
	"gift_card_transactions": {},
	// Shipping and taxes
	"shipping_profiles": {}, "shipping_profile_variants": {}, "shipping_location_groups": {}, "shipping_zones": {},
	"shipping_rates": {}, "shipping_packages": {}, "local_delivery_areas": {}, "local_delivery_settings": {},
	"tax_settings": {}, "tax_registrations": {}, "store_tax_overrides": {},
	// Invoices
	"invoices": {}, "invoice_series": {}, "invoice_settings": {}, "einvoice_submissions": {},
	// Online store content
	"pages": {}, "blogs": {}, "articles": {}, "comments": {}, "menus": {}, "redirects": {}, "policies": {},
	"contact_submissions": {}, "online_store_prefs": {}, "translations": {}, "store_locales": {},
	"search_filters": {}, "search_settings": {}, "search_synonyms": {}, "search_terms": {},
	"themes":              {},
	"theme_files":         {skip: themeFiles},
	"theme_blobs":         {skip: themeFiles},
	"theme_file_versions": {skip: themeFiles},
	"theme_snapshots":     {skip: themeFiles},
	// GitHub sync (specs-v2/47): links to the merchant's GitHub, reconnected after an import.
	"github_installations": {skip: "links to an outside account"}, "theme_git_connections": {skip: "links to an outside account"},
	"theme_git_files": {skip: transient},
	// Theme store licenses (specs-v2/47): bought by this store, not moved with its data.
	"theme_licenses":      {skip: "purchases belong to the store that paid"},
	"theme_editor_drafts": {skip: themeFiles},
	"domains":             {redact: []string{"verification_token"}},
	"domain_check_logs":   {skip: logs},
	// Marketing and analytics
	"campaigns": {}, "marketing_flows": {}, "marketing_flow_runs": {}, "report_schedules": {}, "custom_pixels": {},
	"marketing_messages":          {redact: []string{"token"}},
	"feeds":                       {redact: []string{"token"}},
	"customer_event_integrations": {redact: []string{"credentials"}},
	"analytics_settings":          {},
	"rollup_daily_sales":          {}, "rollup_daily_traffic": {}, "rollup_product_daily": {},
	"fact_orders":        {skip: derived},
	"fact_order_lines":   {skip: derived},
	"fact_refunds":       {skip: derived},
	"analytics_events":   {skip: logs},
	"analytics_sessions": {skip: logs},
	"conversion_events":  {skip: logs},
	// Notifications and messaging
	"messages": {}, "notification_settings": {},
	// WhatsApp inbox
	"conversations": {}, "conversation_messages": {}, "inbox_quick_replies": {}, "inbox_settings": {},
	"inbox_send_keys": {skip: transient}, "inbox_inbound_keys": {skip: transient},
	// WhatsApp catalog
	"whatsapp_catalogs": {}, "whatsapp_catalog_items": {skip: transient},
	"whatsapp_broadcasts": {}, "whatsapp_broadcast_messages": {},
	"push_subscriptions":       {skip: credentials},
	"whatsapp_settings":        {redact: []string{"credentials", "verify_token"}},
	"admin_notifications":      {skip: transient},
	"admin_notification_reads": {skip: transient},
	"user_notification_prefs":  {skip: transient},
	// Staff, apps and the activity log
	"store_members": {}, "roles": {}, "audit_events": {}, "saved_views": {},
	"apps":                    {redact: []string{"client_secret_enc"}},
	"webhook_subscriptions":   {},
	"store_invitations":       {redact: []string{"token_hash"}},
	"api_tokens":              {skip: credentials},
	"app_authorization_codes": {skip: credentials},
	"webhook_signing_keys":    {skip: credentials},
	"ownership_transfers":     {skip: credentials},
	"review_requests":         {redact: []string{"token_hash"}},
	"api_request_logs":        {skip: logs},
	"webhook_deliveries":      {skip: logs},
	"idempotency_keys":        {skip: transient},
	"bulk_jobs":               {skip: transient},
	"bulk_operations":         {skip: transient},
	// Store settings
	"store_settings":         {redact: []string{"storefront_password_hash"}},
	"store_features":         {},
	"store_apps":             {}, // installed apps (specs-v2/43)
	"store_app_embeds":       {}, // app embeds on or off, with settings (specs-v2/43)
	"store_function_configs": {}, // app functions on or off, with settings (specs-v2/43)
	"store_app_extensions":   {}, // checkout extensions and app pixels on or off, with settings (specs-v2/43)
	"app_charges":            {}, // what apps charge the store, as the merchant approved it (specs-v2/43)
	"app_usage_records":      {},
	"product_files":          {}, // files sold with digital products (specs 13 §5)
	"order_downloads":        {},
	"store_counters":         {skip: derived},
	// AI Builder: the merchant's conversations and the changes made with it
	"ai_sessions": {}, "ai_messages": {}, "ai_jobs": {}, "ai_changesets": {}, "ai_changeset_items": {},
	"ai_calls":      {skip: logs},
	"ai_tool_calls": {skip: logs},
	// specs-v2/54
	"ai_requests": {skip: logs}, "ai_brand_profiles": {}, "ai_image_edits": {},
	"assistant_conversations": {}, "assistant_messages": {redact: []string{"content"}},
	// Sample data bookkeeping and provisioning
	"seed_batches":       {skip: transient},
	"seed_records":       {skip: transient},
	"store_provisioning": {skip: transient},
}

// Exported lists the exported tables, sorted.
func Exported() []string {
	var out []string
	for t, p := range tables {
		if p.skip == "" {
			out = append(out, t)
		}
	}
	sort.Strings(out)
	return out
}
