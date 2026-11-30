// Package authz decides what a principal may do in a store (specs 03):
// membership, roles, effective permissions, location scope, and the declared
// permission of every Admin API route.
package authz

import (
	"slices"
	"sort"
	"strings"
)

// Permission is a stable string key. Never rename a key: stored roles and API
// scopes refer to them.
type Permission string

const (
	HomeView Permission = "home.view"

	OrdersView    Permission = "orders.view"
	OrdersEdit    Permission = "orders.edit"
	OrdersCreate  Permission = "orders.create"
	OrdersRefund  Permission = "orders.refund"
	OrdersFulfill Permission = "orders.fulfill"
	OrdersCancel  Permission = "orders.cancel"
	OrdersExport  Permission = "orders.export"
	OrdersViewAll Permission = "orders.view_all"
	ReturnsManage Permission = "returns.manage"

	ProductsView     Permission = "products.view"
	ProductsEdit     Permission = "products.edit"
	ProductsDelete   Permission = "products.delete"
	ProductsCostView Permission = "products.cost_view"

	ReviewsView     Permission = "reviews.view"
	ReviewsModerate Permission = "reviews.moderate"

	InventoryView        Permission = "inventory.view"
	InventoryAdjust      Permission = "inventory.adjust"
	InventoryTransfer    Permission = "inventory.transfer"
	PurchaseOrdersManage Permission = "purchase_orders.manage"

	CustomersView    Permission = "customers.view"
	CustomersEdit    Permission = "customers.edit"
	CustomersDelete  Permission = "customers.delete"
	CustomersExport  Permission = "customers.export"
	CustomersViewPII Permission = "customers.view_pii"

	DiscountsView   Permission = "discounts.view"
	DiscountsManage Permission = "discounts.manage"

	GiftCardsView       Permission = "gift_cards.view"
	GiftCardsIssue      Permission = "gift_cards.issue"
	GiftCardsDeactivate Permission = "gift_cards.deactivate"

	MarketingView   Permission = "marketing.view"
	MarketingManage Permission = "marketing.manage"

	AnalyticsView    Permission = "analytics.view"
	ReportsFinancial Permission = "reports.financial"

	ThemesView      Permission = "online_store.themes.view"
	ThemesEditCode  Permission = "online_store.themes.edit_code"
	ThemesCustomize Permission = "online_store.themes.customize"
	ThemesPublish   Permission = "online_store.themes.publish"
	// LaunchpadManage: timed sale events and scheduled theme publishing (specs-v2/57).
	LaunchpadManage Permission = "launchpad.manage"
	// ChannelsManage: marketplace connections, listings and their orders (specs-v2/62).
	ChannelsManage Permission = "channels.manage"
	// Point of sale (specs-v2/39): selling on a registered device, and the
	// POS-only powers (discounts and price changes at the till, refunds,
	// cash, shift reports). PosManage: devices, PINs and receipts in the admin.
	PosAccess           Permission = "pos.access"
	PosDiscountApply    Permission = "pos.discount_apply"
	PosPriceOverride    Permission = "pos.price_override"
	PosRefund           Permission = "pos.refund"
	PosCashManage       Permission = "pos.cash_manage"
	PosViewShiftReports Permission = "pos.view_shift_reports"
	PosManage           Permission = "pos.manage"
	// AutomationManage: workflows that act on the store's events (specs-v2/55).
	AutomationManage Permission = "automation.manage"
	// AIUse: the AI features: drafts, the assistant, image tools, the AI
	// builder (specs-v2/54). Each result is still saved with the field's own
	// permission.
	AIUse Permission = "ai.use"
	// LoyaltyManage: the rewards program, points adjustments and referrals
	// (specs-v2/50). Seeing a customer's points needs customers.view.
	LoyaltyManage Permission = "loyalty.manage"
	OnlineContent Permission = "online_store.content"
	DomainsManage Permission = "domains.manage"

	SettingsGeneral       Permission = "settings.general"
	SettingsPayments      Permission = "settings.payments"
	SettingsShipping      Permission = "settings.shipping"
	SettingsTaxes         Permission = "settings.taxes"
	SettingsCheckout      Permission = "settings.checkout"
	SettingsNotifications Permission = "settings.notifications"
	SettingsMarkets       Permission = "settings.markets"
	SettingsFiles         Permission = "settings.files"

	StaffView   Permission = "staff.view"
	StaffManage Permission = "staff.manage"

	BillingView   Permission = "billing.view"
	BillingManage Permission = "billing.manage"

	AppsManage Permission = "apps.manage"

	InboxView  Permission = "inbox.view"  // read WhatsApp conversations (specs-v2/58)
	InboxReply Permission = "inbox.reply" // reply, assign, label, close

	StoreDelete   Permission = "store.delete"
	StoreExport   Permission = "store.export"
	StoreTransfer Permission = "store.transfer"
)

// Group is a UI section of the permission picker.
type Group struct {
	Key         string
	Permissions []Permission
}

// Catalog is every permission, grouped for the invite dialog (specs 03 §4).
var Catalog = []Group{
	{"home", []Permission{HomeView}},
	{"orders", []Permission{OrdersView, OrdersViewAll, OrdersEdit, OrdersCreate, OrdersRefund, OrdersFulfill, OrdersCancel, OrdersExport, ReturnsManage}},
	{"products", []Permission{ProductsView, ProductsEdit, ProductsDelete, ProductsCostView}},
	{"reviews", []Permission{ReviewsView, ReviewsModerate}},
	{"inventory", []Permission{InventoryView, InventoryAdjust, InventoryTransfer, PurchaseOrdersManage}},
	{"customers", []Permission{CustomersView, CustomersEdit, CustomersDelete, CustomersExport, CustomersViewPII}},
	{"discounts", []Permission{DiscountsView, DiscountsManage}},
	{"gift_cards", []Permission{GiftCardsView, GiftCardsIssue, GiftCardsDeactivate}},
	{"marketing", []Permission{MarketingView, MarketingManage}},
	{"analytics", []Permission{AnalyticsView, ReportsFinancial}},
	{"online_store", []Permission{ThemesView, ThemesCustomize, ThemesEditCode, ThemesPublish, OnlineContent, DomainsManage, LaunchpadManage}},
	{"settings", []Permission{SettingsGeneral, SettingsPayments, SettingsShipping, SettingsTaxes, SettingsCheckout, SettingsNotifications, SettingsMarkets, SettingsFiles}},
	{"staff", []Permission{StaffView, StaffManage}},
	{"billing", []Permission{BillingView, BillingManage}},
	{"channels", []Permission{ChannelsManage}},
	{"automation", []Permission{AutomationManage}},
	{"ai", []Permission{AIUse}},
	{"loyalty", []Permission{LoyaltyManage}},
	{"pos", []Permission{PosAccess, PosDiscountApply, PosPriceOverride, PosRefund, PosCashManage, PosViewShiftReports, PosManage}},
	{"apps", []Permission{AppsManage}},
	{"inbox", []Permission{InboxView, InboxReply}},
	{"store", []Permission{StoreDelete, StoreTransfer, StoreExport}},
}

var all = func() map[Permission]bool {
	m := map[Permission]bool{}
	for _, g := range Catalog {
		for _, p := range g.Permissions {
			m[p] = true
		}
	}
	return m
}()

// Valid reports whether p is in the catalog.
func (p Permission) Valid() bool { return all[p] }

// All returns every permission, sorted.
func All() []Permission {
	out := make([]Permission, 0, len(all))
	for p := range all {
		out = append(out, p)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// OwnerOnly can never be granted to staff or collaborators.
var OwnerOnly = map[Permission]bool{StoreDelete: true, StoreTransfer: true, StoreExport: true}

// OwnerDefault is held by the owner and granted to others only explicitly.
var OwnerDefault = map[Permission]bool{BillingManage: true}

// CollaboratorForbidden: agencies never get these (specs 05).
var CollaboratorForbidden = map[Permission]bool{
	BillingManage: true, StaffManage: true, StoreTransfer: true, StoreDelete: true, StoreExport: true,
}

// StepUp lists permissions whose actions need a recent (re-)authentication
// (specs 01 §2, 03 §4).
var StepUp = map[Permission]bool{
	SettingsPayments: true, StaffManage: true, AppsManage: true, StoreDelete: true, StoreTransfer: true, StoreExport: true,
}

// SystemRole is a read-only role template versioned in code.
type SystemRole struct {
	Key         string
	Permissions []Permission
}

func without(ps []Permission, drop ...Permission) []Permission {
	return slices.DeleteFunc(slices.Clone(ps), func(p Permission) bool { return slices.Contains(drop, p) })
}

// SystemRoles (specs 03 §5). Admin is everything except owner-only and
// owner-default permissions.
var SystemRoles = func() map[string]SystemRole {
	admin := without(All(), StoreDelete, StoreTransfer, StoreExport, BillingManage)
	roles := []SystemRole{
		{"admin", admin},
		{"store_manager", without(admin, StaffManage, AppsManage, SettingsPayments, BillingView, DomainsManage, ThemesEditCode)},
		{"orders_fulfilment", []Permission{HomeView, OrdersView, OrdersViewAll, OrdersEdit, OrdersCreate, OrdersFulfill, OrdersCancel,
			ReturnsManage, ProductsView, InventoryView, CustomersView, CustomersViewPII}},
		{"product_manager", []Permission{HomeView, ProductsView, ProductsEdit, ProductsDelete, ProductsCostView, InventoryView,
			InventoryAdjust, SettingsFiles, OnlineContent, ReviewsView, ReviewsModerate, AIUse}},
		{"marketing", []Permission{HomeView, MarketingView, MarketingManage, DiscountsView, DiscountsManage, AnalyticsView,
			CustomersView, ProductsView, OnlineContent, ReviewsView, ReviewsModerate, AIUse, LoyaltyManage}},
		{"support", []Permission{HomeView, OrdersView, OrdersViewAll, OrdersEdit, ReturnsManage, CustomersView, CustomersEdit,
			CustomersViewPII, ProductsView, GiftCardsView, InboxView, InboxReply, ReviewsView, ReviewsModerate}},
		{"accountant", []Permission{HomeView, OrdersView, OrdersViewAll, OrdersExport, ReportsFinancial, AnalyticsView,
			GiftCardsView, BillingView, SettingsTaxes, ProductsView, ProductsCostView}},
		{"warehouse", []Permission{HomeView, OrdersView, OrdersFulfill, ProductsView, InventoryView, InventoryAdjust,
			InventoryTransfer, PurchaseOrdersManage}},
		// pos_staff: sells at the till (specs-v2/39); discounts, refunds and
		// cash stay with managers unless granted.
		{"pos_staff", []Permission{HomeView, PosAccess, OrdersView, ProductsView, InventoryView, CustomersView, CustomersEdit}},
	}
	m := make(map[string]SystemRole, len(roles))
	for _, r := range roles {
		m[r.Key] = r
	}
	return m
}()

// APIScope is an Admin API resource scope (custom and partner apps, module
// 30): read_<key> grants Read, write_<key> grants Read and Write. On a GET an
// app holds only read permissions, so a permission shared by reading and
// writing (online_store.content) can't be used to write with a read scope.
type APIScope struct {
	Key         string       `json:"key"`
	Read        []Permission `json:"-"`
	Write       []Permission `json:"-"`
	ReadOnly    bool         `json:"read_only,omitempty"` // no write_ scope
	Description string       `json:"description"`
}

// APIScopes are the resource scopes apps can ask for.
var APIScopes = []APIScope{
	{Key: "products", Read: []Permission{ProductsView}, Write: []Permission{ProductsEdit, ProductsDelete},
		Description: "Products, variants, images, collections, their custom fields and the product taxonomy."},
	{Key: "inventory", Read: []Permission{InventoryView, PurchaseOrdersManage}, Write: []Permission{InventoryAdjust, InventoryTransfer, PurchaseOrdersManage},
		Description: "Stock levels, adjustments, transfers, suppliers and purchase orders."},
	{Key: "locations", Read: []Permission{InventoryView}, Write: []Permission{SettingsGeneral},
		Description: "Warehouses, shops and pickup points."},
	{Key: "customers", Read: []Permission{CustomersView}, Write: []Permission{CustomersEdit, CustomersDelete},
		Description: "Customers, their addresses, custom fields and segments (contact details need read_customer_pii)."},
	{Key: "loyalty", Read: []Permission{CustomersView}, Write: []Permission{LoyaltyManage},
		Description: "The rewards program: settings, members' points and history, adjustments, reward codes and referrals."},
	{Key: "orders", Read: []Permission{OrdersView, OrdersViewAll}, Write: []Permission{OrdersCreate, OrdersEdit, OrdersCancel, OrdersRefund},
		Description: "Orders (create, change and edit their items), payments and transactions, refunds and abandoned checkouts (the last 60 days without read_all_orders)."},
	{Key: "draft_orders", Read: []Permission{OrdersView}, Write: []Permission{OrdersCreate},
		Description: "Draft orders."},
	{Key: "fulfillments", Read: []Permission{OrdersView}, Write: []Permission{OrdersFulfill},
		Description: "Fulfillment orders, fulfillments, shipping labels and tracking."},
	{Key: "returns", Read: []Permission{OrdersView}, Write: []Permission{ReturnsManage},
		Description: "Return requests."},
	{Key: "discounts", Read: []Permission{DiscountsView}, Write: []Permission{DiscountsManage},
		Description: "Discounts and discount codes."},
	{Key: "gift_cards", Read: []Permission{GiftCardsView}, Write: []Permission{GiftCardsIssue, GiftCardsDeactivate},
		Description: "Gift cards and their balances."},
	{Key: "content", Read: []Permission{OnlineContent, SettingsGeneral}, Write: []Permission{OnlineContent, SettingsGeneral},
		Description: "Pages, blogs, articles, menus, redirects and policies."},
	{Key: "themes", Read: []Permission{ThemesView}, Write: []Permission{ThemesPublish, ThemesEditCode, ThemesCustomize},
		Description: "Themes and theme files."},
	{Key: "files", Read: []Permission{SettingsFiles}, Write: []Permission{SettingsFiles},
		Description: "Files and uploads."},
	{Key: "markets", Read: []Permission{SettingsMarkets}, Write: []Permission{SettingsMarkets},
		Description: "Markets and their currencies, languages and domains."},
	{Key: "translations", Read: []Permission{OnlineContent, SettingsGeneral}, Write: []Permission{OnlineContent},
		Description: "Languages and translated content."},
	{Key: "reports", Read: []Permission{AnalyticsView, ReportsFinancial}, ReadOnly: true,
		Description: "Analytics reports."},
	{Key: "shipping", Read: []Permission{SettingsShipping}, ReadOnly: true,
		Description: "Shipping profiles, zones, rates, local delivery and pickup."},
	{Key: "reviews", Read: []Permission{ReviewsView}, Write: []Permission{ReviewsModerate},
		Description: "Product and store reviews, their photos and replies."},
	{Key: "launchpad", Read: []Permission{LaunchpadManage}, Write: []Permission{LaunchpadManage},
		Description: "Launch events (timed sales) and scheduled theme publishing."},
	{Key: "metaobjects", Read: []Permission{ProductsView, OnlineContent}, Write: []Permission{ProductsEdit, OnlineContent, SettingsGeneral},
		Description: "Metafields, their definitions, and metaobjects."},
}

// Special scopes beyond the resources.
const (
	ScopeAllOrders   = "read_all_orders"   // orders older than 60 days
	ScopeCustomerPII = "read_customer_pii" // customer names, emails, phones and addresses
)

// ScopeKeys lists every scope string an app may request.
func ScopeKeys() []string {
	out := make([]string, 0, len(APIScopes)*2+2)
	for _, s := range APIScopes {
		out = append(out, "read_"+s.Key)
		if !s.ReadOnly {
			out = append(out, "write_"+s.Key)
		}
	}
	return append(out, ScopeAllOrders, ScopeCustomerPII)
}

// ScopeResource finds a resource scope.
func ScopeResource(key string) (APIScope, bool) {
	for _, s := range APIScopes {
		if s.Key == key {
			return s, true
		}
	}
	return APIScope{}, false
}

// ScopePermissionsFor is what a set of granted scopes allows: read
// permissions only, or read and write for a mutating request.
func ScopePermissionsFor(scopes []string, write bool) []Permission {
	seen := map[Permission]bool{}
	var out []Permission
	add := func(ps []Permission) {
		for _, p := range ps {
			if !seen[p] {
				seen[p] = true
				out = append(out, p)
			}
		}
	}
	for _, sc := range scopes {
		switch sc {
		case ScopeCustomerPII:
			add([]Permission{CustomersViewPII})
			continue
		case ScopeAllOrders:
			continue
		}
		kind, key, ok := strings.Cut(sc, "_")
		if !ok {
			continue
		}
		r, ok := ScopeResource(key)
		if !ok {
			continue
		}
		switch kind {
		case "read":
			add(r.Read)
		case "write":
			add(r.Read)
			if write {
				add(r.Write)
			}
		}
	}
	return out
}

// HasScope reports read (or write) access to a resource: write_x includes read_x.
func HasScope(scopes []string, resource string, write bool) bool {
	if slices.Contains(scopes, "write_"+resource) {
		return true
	}
	return !write && slices.Contains(scopes, "read_"+resource)
}
