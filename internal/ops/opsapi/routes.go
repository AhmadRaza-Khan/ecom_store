package opsapi

import (
	"net/http"

	"github.com/go-chi/chi/v5"
)

// routes is the signed-in surface. Every route declares its permission,
// whether it's destructive (fresh touch), and what the audit records.
func (s *Service) routes(r chi.Router) {
	h := func(method, pattern string, spec Spec, fn handlerFunc) { r.Method(method, pattern, s.wrap(spec, fn)) }
	get := func(pattern string, spec Spec, fn handlerFunc) { h(http.MethodGet, pattern, spec, fn) }
	post := func(pattern string, spec Spec, fn handlerFunc) { h(http.MethodPost, pattern, spec, fn) }
	put := func(pattern string, spec Spec, fn handlerFunc) { h(http.MethodPut, pattern, spec, fn) }
	patch := func(pattern string, spec Spec, fn handlerFunc) { h(http.MethodPatch, pattern, spec, fn) }
	del := func(pattern string, spec Spec, fn handlerFunc) { h(http.MethodDelete, pattern, spec, fn) }
	store := func(action string, perm Perm, reauth bool) Spec {
		return Spec{Action: action, Perm: perm, Reauth: reauth, Reason: true, TargetType: "store", TargetArg: "id"}
	}

	// Session.
	get("/me", Spec{Action: "me.view"}, s.httpMe)
	post("/auth/logout", Spec{Action: "auth.logout"}, s.httpLogout)
	post("/auth/reauth/begin", Spec{Action: "auth.reauth_begin"}, s.httpReauthBegin)
	post("/auth/reauth/finish", Spec{Action: "auth.reauth"}, s.httpReauthFinish)
	post("/devices/self/renew", Spec{Action: "devices.renew_self", TargetType: "device"}, s.httpRenewSelf)

	// Operators, devices, audit (superadmin).
	get("/operators", Spec{Action: "operators.list", Perm: PermOperators}, s.httpOperators)
	post("/operators", Spec{Action: "operators.create", Perm: PermOperators, Reauth: true, Reason: true, TargetType: "operator"}, s.httpCreateOperator)
	patch("/operators/{id}", Spec{Action: "operators.update", Perm: PermOperators, Reauth: true, Reason: true, TargetType: "operator", TargetArg: "id"}, s.httpUpdateOperator)
	post("/operators/{id}/setup-code", Spec{Action: "operators.setup_code", Perm: PermOperators, Reauth: true, Reason: true, TargetType: "operator", TargetArg: "id"}, s.httpSetupCode)
	get("/devices", Spec{Action: "devices.list", Perm: PermOperators}, s.httpDevices)
	post("/devices", Spec{Action: "devices.request", Perm: PermOperators, Reason: true, TargetType: "device"}, s.httpRequestDevice)
	post("/devices/{id}/approve", Spec{Action: "devices.approve", Perm: PermOperators, Reauth: true, Reason: true, TargetType: "device", TargetArg: "id"}, s.httpApproveDevice)
	post("/devices/{id}/revoke", Spec{Action: "devices.revoke", Perm: PermOperators, Reauth: true, Reason: true, TargetType: "device", TargetArg: "id"}, s.httpRevokeDevice)
	get("/audit", Spec{Action: "audit.view", Perm: PermAuditView}, s.httpAudit)
	get("/audit/verify", Spec{Action: "audit.verify", Perm: PermAuditView}, s.httpAuditVerify)

	// Stores.
	get("/stores", Spec{Action: "stores.search", Perm: PermStoresView}, s.httpSearchStores)
	get("/stores/{id}", Spec{Action: "stores.view", Perm: PermStoresView, TargetType: "store", TargetArg: "id"}, s.httpStore)
	get("/stores/{id}/timeline", Spec{Action: "stores.timeline", Perm: PermStoresView, TargetType: "store", TargetArg: "id"}, s.httpStoreTimeline)
	get("/stores/{id}/staff", Spec{Action: "stores.staff", Perm: PermStoresView, TargetType: "store", TargetArg: "id"}, s.httpStoreStaff)
	get("/stores/{id}/webhooks", Spec{Action: "stores.webhooks", Perm: PermStoresView, TargetType: "store", TargetArg: "id"}, s.httpStoreWebhooks)
	get("/stores/{id}/messages", Spec{Action: "stores.messages", Perm: PermStoresView, TargetType: "store", TargetArg: "id"}, s.httpStoreMessages)
	post("/stores/{id}/freeze", store("stores.freeze", PermStoresManage, true), s.storeStatus("frozen"))
	post("/stores/{id}/unfreeze", store("stores.unfreeze", PermStoresManage, true), s.storeStatus("active"))
	post("/stores/{id}/pause", store("stores.pause", PermStoresManage, true), s.storeStatus("paused"))
	post("/stores/{id}/close", store("stores.close", PermStoresClose, true), s.storeStatus("closed"))
	post("/stores/{id}/restore", store("stores.restore", PermStoresClose, true), s.httpRestoreStore)
	post("/stores/{id}/purge-cache", store("stores.purge_cache", PermStoresManage, false), s.httpPurgeCache)
	post("/stores/{id}/reindex", store("stores.reindex", PermStoresManage, false), s.httpReindex)
	post("/stores/{id}/reprovision", store("stores.reprovision", PermStoresManage, false), s.httpReprovision)
	post("/stores/{id}/storefront-password", store("stores.storefront_password_reset", PermStoresManage, true), s.httpResetStorefrontPassword)
	post("/stores/{id}/plan", store("stores.change_plan", PermBillingManage, true), s.httpChangePlan)
	post("/stores/{id}/trial", store("stores.extend_trial", PermBillingManage, false), s.httpExtendTrial)
	post("/stores/{id}/credits", store("stores.add_credit", PermBillingManage, true), s.httpAddCredit)
	get("/stores/{id}/billing", Spec{Action: "stores.billing", Perm: PermBillingView, TargetType: "store", TargetArg: "id"}, s.httpStoreBilling)
	post("/stores/{id}/invoices", store("stores.invoice_issue", PermBillingManage, true), s.httpManualInvoice)
	post("/stores/{id}/billing/collection", store("stores.billing_collection", PermBillingManage, true), s.httpStoreCollection)
	get("/stores/{id}/notes", Spec{Action: "stores.notes", Perm: PermStoresView, TargetType: "store", TargetArg: "id"}, s.httpNotes)
	post("/stores/{id}/notes", Spec{Action: "stores.note_add", Perm: PermSupport, TargetType: "store", TargetArg: "id"}, s.httpAddNote)
	post("/stores/{id}/takedown", store("trust.takedown", PermTrustManage, true), s.httpTakedown)
	post("/stores/{id}/warn", store("trust.warn", PermTrustManage, false), s.httpWarn)
	post("/stores/{id}/deletion", store("deletions.schedule", PermStoresClose, true), s.httpScheduleDeletion)

	// Support sessions.
	post("/stores/{id}/impersonations", Spec{Action: "impersonation.start", Perm: PermImpersonate, Reauth: true, Reason: true, Ticket: true,
		TargetType: "store", TargetArg: "id"}, s.httpStartImpersonation)
	get("/impersonations", Spec{Action: "impersonation.list", Perm: PermImpersonate}, s.httpImpersonations)
	post("/impersonations/{sid}/approve", Spec{Action: "impersonation.approve", Perm: PermImpersonateApprove, Reauth: true, Reason: true,
		TargetType: "impersonation", TargetArg: "sid"}, s.httpApproveImpersonation)
	post("/impersonations/{sid}/reject", Spec{Action: "impersonation.reject", Perm: PermImpersonateApprove, Reason: true,
		TargetType: "impersonation", TargetArg: "sid"}, s.httpRejectImpersonation)
	post("/impersonations/{sid}/end", Spec{Action: "impersonation.end", Perm: PermImpersonate, TargetType: "impersonation", TargetArg: "sid"}, s.httpEndImpersonation)
	r.Handle("/impersonations/{sid}/proxy/*", s.wrap(Spec{Action: "impersonation.request", Perm: PermImpersonate, TargetType: "impersonation",
		TargetArg: "sid", Stream: true}, s.httpImpersonationProxy))

	// Users.
	get("/users", Spec{Action: "users.search", Perm: PermUsersView}, s.httpSearchUsers)
	get("/users/{id}", Spec{Action: "users.view", Perm: PermUsersView, TargetType: "user", TargetArg: "id"}, s.httpUser)
	user := func(action string) Spec {
		return Spec{Action: action, Perm: PermUsersManage, Reauth: true, Reason: true, TargetType: "user", TargetArg: "id"}
	}
	post("/users/{id}/sessions/revoke", user("users.revoke_sessions"), s.httpRevokeUserSessions)
	post("/users/{id}/password-reset", user("users.force_password_reset"), s.httpForcePasswordReset)
	post("/users/{id}/disable", user("users.disable"), s.httpSetUserStatus("suspended"))
	post("/users/{id}/enable", user("users.enable"), s.httpSetUserStatus("active"))
	post("/users/{id}/merge", user("users.merge"), s.httpMergeUsers)

	// Partners and payouts.
	get("/partners", Spec{Action: "partners.list", Perm: PermPartnersManage}, s.httpPartners)
	get("/partners/{id}", Spec{Action: "partners.view", Perm: PermPartnersManage, TargetType: "organization", TargetArg: "id"}, s.httpPartner)
	partner := func(action string) Spec {
		return Spec{Action: action, Perm: PermPartnersManage, Reauth: true, Reason: true, TargetType: "organization", TargetArg: "id"}
	}
	post("/partners/{id}/approve", partner("partners.approve"), s.httpPartnerStatus("approved"))
	post("/partners/{id}/suspend", partner("partners.suspend"), s.httpPartnerStatus("suspended"))
	get("/theme-store/queue", Spec{Action: "theme_store.queue", Perm: PermPartnersManage}, s.httpThemeQueue)
	get("/theme-store/versions/{id}", Spec{Action: "theme_store.version", Perm: PermPartnersManage, TargetType: "theme_version", TargetArg: "id"}, s.httpThemeVersion)
	post("/theme-store/versions/{id}/decision", Spec{Action: "theme_store.decide", Perm: PermPartnersManage, Reason: true, TargetType: "theme_version", TargetArg: "id"}, s.httpThemeDecide)
	get("/theme-store/listings", Spec{Action: "theme_store.listings", Perm: PermPartnersManage}, s.httpThemeListings)
	get("/theme-store/listings/{id}", Spec{Action: "theme_store.listing", Perm: PermPartnersManage, TargetType: "theme_listing", TargetArg: "id"}, s.httpThemeListing)
	post("/theme-store/listings/{id}/status", Spec{Action: "theme_store.listing_status", Perm: PermPartnersManage, Reauth: true, Reason: true, TargetType: "theme_listing", TargetArg: "id"}, s.httpThemeListingStatus)
	post("/theme-store/listings/{id}/revenue-share", Spec{Action: "theme_store.revenue_share", Perm: PermBillingManage, Reauth: true, Reason: true, TargetType: "theme_listing", TargetArg: "id"}, s.httpThemeRevenueShare)
	post("/theme-store/reviews/{id}/hidden", Spec{Action: "theme_store.review_hidden", Perm: PermPartnersManage, Reason: true, TargetType: "theme_review", TargetArg: "id"}, s.httpThemeReviewHidden)
	// The App Store (specs-v2/43 §6) and the kill switch (31).
	get("/app-store/queue", Spec{Action: "app_store.queue", Perm: PermPartnersManage}, s.httpAppQueue)
	get("/app-store/apps", Spec{Action: "app_store.apps", Perm: PermPartnersManage}, s.httpAppSearch)
	get("/app-store/apps/{id}", Spec{Action: "app_store.app", Perm: PermPartnersManage, TargetType: "partner_app", TargetArg: "id"}, s.httpAppDetail)
	post("/app-store/submissions/{id}/decision", Spec{Action: "app_store.decide", Perm: PermPartnersManage, Reason: true, TargetType: "app_submission", TargetArg: "id"}, s.httpAppDecide)
	get("/app-store/listings", Spec{Action: "app_store.listings", Perm: PermPartnersManage}, s.httpAppListings)
	post("/app-store/apps/{id}/listing-status", Spec{Action: "app_store.listing_status", Perm: PermPartnersManage, Reauth: true, Reason: true, TargetType: "partner_app", TargetArg: "id"}, s.httpAppListingStatus)
	post("/app-store/apps/{id}/badge", Spec{Action: "app_store.badge", Perm: PermPartnersManage, Reason: true, TargetType: "partner_app", TargetArg: "id"}, s.httpAppBadge)
	post("/app-store/apps/{id}/revenue-share", Spec{Action: "app_store.revenue_share", Perm: PermBillingManage, Reauth: true, Reason: true, TargetType: "partner_app", TargetArg: "id"}, s.httpAppRevenueShare)
	post("/app-store/reviews/{id}/hidden", Spec{Action: "app_store.review_hidden", Perm: PermPartnersManage, Reason: true, TargetType: "app_review", TargetArg: "id"}, s.httpAppReviewHidden)
	post("/app-store/apps/{id}/kill-switch", Spec{Action: "app_store.kill_switch", Perm: PermTrustManage, Reauth: true, Reason: true, TargetType: "partner_app", TargetArg: "id"}, s.httpAppKill)
	post("/app-store/versions/{id}/kill-switch", Spec{Action: "app_store.version_kill_switch", Perm: PermTrustManage, Reauth: true, Reason: true, TargetType: "app_version", TargetArg: "id"}, s.httpAppVersionKill)
	get("/billing/purchase-refunds", Spec{Action: "billing.purchase_refunds", Perm: PermBillingView}, s.httpPurchaseRefunds)
	post("/billing/purchase-refunds/{id}/paid", Spec{Action: "billing.purchase_refund_paid", Perm: PermBillingManage, Reauth: true, Reason: true, TargetType: "platform_payment", TargetArg: "id"}, s.httpPurchaseRefundPaid)
	get("/payouts", Spec{Action: "payouts.list", Perm: PermPayoutsApprove}, s.httpPayouts)
	post("/payouts/generate", Spec{Action: "payouts.generate", Perm: PermPayoutsApprove, Reason: true}, s.httpGeneratePayouts)
	post("/payouts/{id}/approve", Spec{Action: "payouts.approve", Perm: PermPayoutsApprove, Reauth: true, Reason: true, TargetType: "payout", TargetArg: "id"}, s.httpApprovePayout)
	post("/payouts/{id}/paid", Spec{Action: "payouts.mark_paid", Perm: PermPayoutsApprove, Reauth: true, Reason: true, TargetType: "payout", TargetArg: "id"}, s.httpMarkPaid)
	get("/payouts/bank-file", Spec{Action: "payouts.bank_file", Perm: PermPayoutsApprove, Stream: true}, s.httpBankFile)

	// Billing.
	get("/billing/overview", Spec{Action: "billing.overview", Perm: PermBillingView}, s.httpBillingOverview)
	get("/billing/invoices", Spec{Action: "billing.invoices", Perm: PermBillingView}, s.httpBillingInvoices)
	get("/billing/invoices/{id}", Spec{Action: "billing.invoice", Perm: PermBillingView, TargetType: "platform_invoice", TargetArg: "id"}, s.httpBillingInvoice)
	post("/billing/invoices/{id}/mark-paid", Spec{Action: "billing.invoice_mark_paid", Perm: PermBillingManage, Reauth: true, Reason: true, TargetType: "platform_invoice", TargetArg: "id"}, s.httpMarkInvoicePaid)
	post("/billing/invoices/{id}/void", Spec{Action: "billing.invoice_void", Perm: PermBillingManage, Reauth: true, Reason: true, TargetType: "platform_invoice", TargetArg: "id"}, s.httpVoidInvoice)
	post("/billing/invoices/{id}/refund", Spec{Action: "billing.invoice_refund", Perm: PermBillingManage, Reauth: true, Reason: true, TargetType: "platform_invoice", TargetArg: "id"}, s.httpRefundInvoice)
	get("/billing/payments", Spec{Action: "billing.payments", Perm: PermBillingView}, s.httpBillingPayments)
	get("/billing/webhooks", Spec{Action: "billing.webhooks", Perm: PermBillingView}, s.httpBillingWebhooks)
	post("/billing/run", Spec{Action: "billing.run_cycle", Perm: PermBillingManage, Reason: true}, s.httpStoreBillingRun)
	get("/billing/gateway", Spec{Action: "billing.gateway", Perm: PermBillingView}, s.httpGatewaySettings)
	put("/billing/gateway", Spec{Action: "billing.gateway_save", Perm: PermBillingManage, Reauth: true, Reason: true, TargetType: "billing_gateway"}, s.httpSaveGatewaySettings)
	post("/billing/gateway/test", Spec{Action: "billing.gateway_test", Perm: PermBillingManage}, s.httpTestGateway)
	get("/billing/subscriptions", Spec{Action: "billing.subscriptions", Perm: PermBillingView}, s.httpSubscriptions)
	get("/billing/plans", Spec{Action: "billing.plans", Perm: PermBillingView}, s.httpPlans)
	post("/billing/plans", Spec{Action: "billing.plan_version", Perm: PermBillingManage, Reauth: true, Reason: true, TargetType: "plan"}, s.httpCreatePlanVersion)
	patch("/billing/plans/{id}", Spec{Action: "billing.plan_update", Perm: PermBillingManage, Reauth: true, Reason: true, TargetType: "plan", TargetArg: "id"}, s.httpUpdatePlan)
	post("/billing/plans/{id}/migrate", Spec{Action: "billing.plan_migrate", Perm: PermBillingManage, Reauth: true, Reason: true, TargetType: "plan", TargetArg: "id"}, s.httpMigratePlan)
	get("/billing/credits", Spec{Action: "billing.credits", Perm: PermBillingView}, s.httpCredits)
	get("/billing/promo-codes", Spec{Action: "billing.promo_codes", Perm: PermBillingView}, s.httpPromoCodes)
	put("/billing/promo-codes/{code}", Spec{Action: "billing.promo_code_save", Perm: PermBillingManage, Reason: true, TargetType: "promo_code", TargetArg: "code"}, s.httpSavePromoCode)

	// Trust & safety.
	get("/trust/flags", Spec{Action: "trust.flags", Perm: PermTrustView}, s.httpTrustFlags)
	post("/trust/flags/{fid}/review", Spec{Action: "trust.flag_review", Perm: PermTrustManage, Reason: true, TargetType: "trust_flag", TargetArg: "fid"}, s.httpReviewFlag)
	get("/trust/templates", Spec{Action: "trust.templates", Perm: PermTrustView}, s.httpNoticeTemplates)
	get("/trust/enforcements", Spec{Action: "trust.enforcements", Perm: PermTrustView}, s.httpEnforcements)
	get("/trust/blocklist", Spec{Action: "trust.blocklist", Perm: PermTrustView}, s.httpBlocklist)
	post("/trust/blocklist", Spec{Action: "trust.blocklist_add", Perm: PermTrustManage, Reason: true, TargetType: "blocklist"}, s.httpAddBlock)
	del("/trust/blocklist/{bid}", Spec{Action: "trust.blocklist_remove", Perm: PermTrustManage, Reason: true, TargetType: "blocklist", TargetArg: "bid"}, s.httpRemoveBlock)
	get("/trust/keywords", Spec{Action: "trust.keywords", Perm: PermTrustView}, s.httpKeywords)
	put("/trust/keywords", Spec{Action: "trust.keywords_save", Perm: PermTrustManage, Reason: true}, s.httpSaveKeywords)

	// Platform.
	get("/platform/flags", Spec{Action: "platform.flags", Perm: PermPlatformView}, s.httpFlags)
	put("/platform/flags/{key}", Spec{Action: "platform.flag_save", Perm: PermPlatformManage, Reason: true, TargetType: "feature_flag", TargetArg: "key"}, s.httpSaveFlag)
	del("/platform/flags/{key}", Spec{Action: "platform.flag_delete", Perm: PermPlatformManage, Reason: true, TargetType: "feature_flag", TargetArg: "key"}, s.httpDeleteFlag)
	get("/platform/announcements", Spec{Action: "platform.announcements", Perm: PermPlatformView}, s.httpAnnouncements)
	post("/platform/announcements", Spec{Action: "platform.announcement_create", Perm: PermPlatformManage, TargetType: "announcement"}, s.httpSaveAnnouncement)
	put("/platform/announcements/{aid}", Spec{Action: "platform.announcement_update", Perm: PermPlatformManage, TargetType: "announcement", TargetArg: "aid"}, s.httpSaveAnnouncement)
	post("/platform/announcements/{aid}/end", Spec{Action: "platform.announcement_end", Perm: PermPlatformManage, TargetType: "announcement", TargetArg: "aid"}, s.httpEndAnnouncement)
	get("/platform/maintenance", Spec{Action: "platform.maintenance", Perm: PermPlatformView}, s.httpMaintenance)
	put("/platform/maintenance", Spec{Action: "platform.maintenance_set", Perm: PermPlatformManage, Reauth: true, Reason: true}, s.httpSetMaintenance)
	get("/platform/jobs", Spec{Action: "platform.jobs", Perm: PermJobsView}, s.httpJobs)
	post("/platform/jobs/{jid}/retry", Spec{Action: "platform.job_retry", Perm: PermJobsManage, Reason: true, TargetType: "job", TargetArg: "jid"}, s.httpRetryJob)
	r.Handle("/platform/riverui/*", s.wrap(Spec{Action: "platform.riverui", Perm: PermJobsView, Stream: true}, s.httpRiverUI))
	get("/platform/webhooks", Spec{Action: "platform.webhooks_health", Perm: PermPlatformView}, s.httpWebhooksHealth)
	get("/platform/email", Spec{Action: "platform.email_health", Perm: PermPlatformView}, s.httpEmailHealth)
	get("/platform/themes", Spec{Action: "platform.themes", Perm: PermPlatformView}, s.httpLibraryThemes)
	patch("/platform/themes/{tid}", Spec{Action: "platform.theme_update", Perm: PermPlatformManage, Reason: true, TargetType: "library_theme", TargetArg: "tid"}, s.httpUpdateLibraryTheme)
	get("/platform/taxonomy", Spec{Action: "platform.taxonomy", Perm: PermPlatformView}, s.httpTaxonomy)
	get("/platform/tax-rates", Spec{Action: "platform.tax_rates", Perm: PermPlatformView}, s.httpTaxRates)
	get("/platform/providers", Spec{Action: "platform.providers", Perm: PermPlatformView}, s.httpProviders)
	put("/platform/providers", Spec{Action: "platform.providers_save", Perm: PermPlatformManage, Reauth: true, Reason: true}, s.httpSaveProviders)

	// Support, metrics, privacy, deletions.
	get("/support/canned", Spec{Action: "support.canned", Perm: PermSupport}, s.httpCanned)
	put("/support/canned/{cid}", Spec{Action: "support.canned_save", Perm: PermSupport, TargetType: "canned_response", TargetArg: "cid"}, s.httpSaveCanned)
	del("/support/canned/{cid}", Spec{Action: "support.canned_delete", Perm: PermSupport, TargetType: "canned_response", TargetArg: "cid"}, s.httpDeleteCanned)
	get("/metrics", Spec{Action: "metrics.view", Perm: PermMetricsView}, s.httpMetrics)
	get("/ai/metrics", Spec{Action: "ai_metrics.view", Perm: PermMetricsView}, s.httpAIMetrics)
	get("/privacy/requests", Spec{Action: "privacy.requests", Perm: PermPrivacy}, s.httpPrivacyRequests)
	get("/deletions", Spec{Action: "deletions.list", Perm: PermStoresClose}, s.httpDeletions)
	post("/deletions/{id}/cancel", Spec{Action: "deletions.cancel", Perm: PermStoresClose, Reason: true, TargetType: "store", TargetArg: "id"}, s.httpCancelDeletion)
	post("/deletions/{id}/approve", Spec{Action: "deletions.approve", Perm: PermStoresClose, Reauth: true, Reason: true, TargetType: "store", TargetArg: "id"}, s.httpApproveDeletion)
	get("/deletions/{id}/export", Spec{Action: "deletions.export_download", Perm: PermStoresClose, TargetType: "store", TargetArg: "id", Stream: true}, s.httpDeletionExport)
}
