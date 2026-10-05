// Package authz decides what a principal may do in a store (specs 03):
// membership, roles, effective permissions, location scope, and the declared
// permission of every Admin API route.
package authz

import (
	"slices"
	"sort"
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
	OnlineContent   Permission = "online_store.content"
	DomainsManage   Permission = "domains.manage"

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

	StoreDelete   Permission = "store.delete"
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
	{"inventory", []Permission{InventoryView, InventoryAdjust, InventoryTransfer, PurchaseOrdersManage}},
	{"customers", []Permission{CustomersView, CustomersEdit, CustomersDelete, CustomersExport, CustomersViewPII}},
	{"discounts", []Permission{DiscountsView, DiscountsManage}},
	{"gift_cards", []Permission{GiftCardsView, GiftCardsIssue, GiftCardsDeactivate}},
	{"marketing", []Permission{MarketingView, MarketingManage}},
	{"analytics", []Permission{AnalyticsView, ReportsFinancial}},
	{"online_store", []Permission{ThemesView, ThemesCustomize, ThemesEditCode, ThemesPublish, OnlineContent, DomainsManage}},
	{"settings", []Permission{SettingsGeneral, SettingsPayments, SettingsShipping, SettingsTaxes, SettingsCheckout, SettingsNotifications, SettingsMarkets, SettingsFiles}},
	{"staff", []Permission{StaffView, StaffManage}},
	{"billing", []Permission{BillingView, BillingManage}},
	{"apps", []Permission{AppsManage}},
	{"store", []Permission{StoreDelete, StoreTransfer}},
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
var OwnerOnly = map[Permission]bool{StoreDelete: true, StoreTransfer: true}

// OwnerDefault is held by the owner and granted to others only explicitly.
var OwnerDefault = map[Permission]bool{BillingManage: true}

// CollaboratorForbidden: agencies never get these (specs 05).
var CollaboratorForbidden = map[Permission]bool{
	BillingManage: true, StaffManage: true, StoreTransfer: true, StoreDelete: true,
}

// StepUp lists permissions whose actions need a recent (re-)authentication
// (specs 01 §2, 03 §4).
var StepUp = map[Permission]bool{
	SettingsPayments: true, StaffManage: true, AppsManage: true, StoreDelete: true, StoreTransfer: true,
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
	admin := without(All(), StoreDelete, StoreTransfer, BillingManage)
	roles := []SystemRole{
		{"admin", admin},
		{"store_manager", without(admin, StaffManage, AppsManage, SettingsPayments, BillingView, DomainsManage, ThemesEditCode)},
		{"orders_fulfilment", []Permission{HomeView, OrdersView, OrdersViewAll, OrdersEdit, OrdersCreate, OrdersFulfill, OrdersCancel,
			ReturnsManage, ProductsView, InventoryView, CustomersView, CustomersViewPII}},
		{"product_manager", []Permission{HomeView, ProductsView, ProductsEdit, ProductsDelete, ProductsCostView, InventoryView,
			InventoryAdjust, SettingsFiles, OnlineContent}},
		{"marketing", []Permission{HomeView, MarketingView, MarketingManage, DiscountsView, DiscountsManage, AnalyticsView,
			CustomersView, ProductsView, OnlineContent}},
		{"support", []Permission{HomeView, OrdersView, OrdersViewAll, OrdersEdit, ReturnsManage, CustomersView, CustomersEdit,
			CustomersViewPII, ProductsView, GiftCardsView}},
		{"accountant", []Permission{HomeView, OrdersView, OrdersViewAll, OrdersExport, ReportsFinancial, AnalyticsView,
			GiftCardsView, BillingView, SettingsTaxes, ProductsView, ProductsCostView}},
		{"warehouse", []Permission{HomeView, OrdersView, OrdersFulfill, ProductsView, InventoryView, InventoryAdjust,
			InventoryTransfer, PurchaseOrdersManage}},
	}
	m := make(map[string]SystemRole, len(roles))
	for _, r := range roles {
		m[r.Key] = r
	}
	return m
}()

// ScopePermissions maps Admin API resource scopes (custom apps, module 30) to
// permissions. A token's permissions are these, ANDed with the installing
// user's permissions at grant time.
var ScopePermissions = map[string][]Permission{
	"read_orders":     {OrdersView, OrdersViewAll},
	"write_orders":    {OrdersEdit, OrdersCreate, OrdersFulfill, OrdersCancel},
	"read_products":   {ProductsView},
	"write_products":  {ProductsEdit, ProductsDelete},
	"read_inventory":  {InventoryView},
	"write_inventory": {InventoryAdjust, InventoryTransfer},
	"read_customers":  {CustomersView},
	"write_customers": {CustomersEdit},
	"read_discounts":  {DiscountsView},
	"write_discounts": {DiscountsManage},
	"read_content":    {ThemesView},
	"write_content":   {OnlineContent},
	"read_analytics":  {AnalyticsView},
}
