package opsapi

import "slices"

// Perm is an ops permission, enforced here (never in the client).
type Perm string

const (
	PermStoresView         Perm = "ops.stores.view"
	PermStoresManage       Perm = "ops.stores.manage" // freeze, pause, cache, reindex, provisioning, notes
	PermStoresClose        Perm = "ops.stores.close"  // close, restore, deletion
	PermImpersonate        Perm = "ops.stores.impersonate"
	PermImpersonateApprove Perm = "ops.stores.impersonate_approve" // second operator for write sessions
	PermUsersView          Perm = "ops.users.view"
	PermUsersManage        Perm = "ops.users.manage" // sessions, password reset, disable, merge
	PermPartnersManage     Perm = "ops.partners.manage"
	PermBillingView        Perm = "ops.billing.view"
	PermBillingManage      Perm = "ops.billing.manage" // plans, trials, credits, promo codes
	PermPayoutsApprove     Perm = "ops.billing.payouts"
	PermTrustView          Perm = "ops.trust.view"
	PermTrustManage        Perm = "ops.trust.manage" // takedowns, blocklists, flag review
	PermPlatformView       Perm = "ops.platform.view"
	PermPlatformManage     Perm = "ops.platform.manage" // flags, announcements, maintenance, catalogs
	PermJobsView           Perm = "ops.jobs.view"
	PermJobsManage         Perm = "ops.jobs.manage"
	PermMetricsView        Perm = "ops.metrics.view"
	PermSupport            Perm = "ops.support"   // notes, canned responses
	PermPrivacy            Perm = "ops.privacy"   // data requests across stores
	PermOperators          Perm = "ops.operators" // operators, devices, enrollment
	PermAuditView          Perm = "ops.audit.view"
)

// Roles (spec 31 §1.7).
var roles = map[string][]Perm{
	"superadmin": nil, // everything
	"support": {PermStoresView, PermImpersonate, PermUsersView, PermUsersManage, PermBillingView, PermTrustView, PermPlatformView,
		PermJobsView, PermMetricsView, PermSupport, PermPrivacy},
	"finance": {PermStoresView, PermUsersView, PermPartnersManage, PermBillingView, PermBillingManage, PermPayoutsApprove,
		PermMetricsView, PermSupport},
	"trust_safety": {PermStoresView, PermStoresManage, PermImpersonate, PermImpersonateApprove, PermUsersView, PermUsersManage,
		PermTrustView, PermTrustManage, PermMetricsView, PermSupport, PermPrivacy},
	"engineer_readonly": {PermStoresView, PermUsersView, PermBillingView, PermTrustView, PermPlatformView, PermJobsView,
		PermMetricsView, PermAuditView},
}

// Roles lists the role keys.
func Roles() []string {
	return []string{"superadmin", "support", "finance", "trust_safety", "engineer_readonly"}
}

func ValidRole(r string) bool { _, ok := roles[r]; return ok }

func RoleHas(role string, p Perm) bool {
	perms, ok := roles[role]
	if !ok {
		return false
	}
	return role == "superadmin" || slices.Contains(perms, p)
}

// PermsOf lists a role's permissions (the UI hides what can't be used).
func PermsOf(role string) []Perm {
	if role == "superadmin" {
		return []Perm{PermStoresView, PermStoresManage, PermStoresClose, PermImpersonate, PermImpersonateApprove, PermUsersView,
			PermUsersManage, PermPartnersManage, PermBillingView, PermBillingManage, PermPayoutsApprove, PermTrustView, PermTrustManage,
			PermPlatformView, PermPlatformManage, PermJobsView, PermJobsManage, PermMetricsView, PermSupport, PermPrivacy, PermOperators,
			PermAuditView}
	}
	return slices.Clone(roles[role])
}
